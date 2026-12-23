package steps

import (
	"falconia/data"
	"falconia/installer"
)

// RunInstall runs every remaining install step of s without the TUI, exactly as
// the TUI does. It returns the label of the step that failed, if one did.
//
// Nothing in falconia itself calls it: it is for the VM check in
// .github/scripts/vminstall, and it erases the configured disk without asking.
func RunInstall(s *installer.State, log installer.LineHandler) (string, error) {
	steps := buildSteps(s.Config)
	return runSteps(s, false, steps, log, func(i int) {
		log("==> done: " + steps[i].label)
	})
}

// runSteps runs steps in order, skipping those s has already completed, and
// calls done with the index of each one that finishes. Soft steps only log a
// warning when they fail; any other failure stops the install and returns the
// step's label. resumed means s came from an interrupted run, so its mounts are
// restored first.
func runSteps(s *installer.State, resumed bool, steps []installStep, log installer.LineHandler, done func(int)) (string, error) {
	// Persist progress after every step so the install can be resumed
	// with --resume if it fails, is quit, or the machine reboots.
	saving := true
	save := func() {
		if !saving {
			return
		}
		if err := installer.SaveState(s); err != nil {
			log("\033[33m⚠  Could not save resume state: " + err.Error() + "\033[0m")
		}
	}

	if resumed {
		log("Restoring install environment...")
		if err := installer.RestoreEnvironment(s, log); err != nil {
			return "Restore install environment", err
		}
	} else {
		save()
	}

	for i, step := range steps {
		if s.IsDone(step.key) {
			done(i)
			continue
		}
		if err := step.run(s.Config, log); err != nil {
			if step.soft {
				log("\033[33m⚠  " + step.label + " failed (non-fatal): " + err.Error() + " — continuing\033[0m")
			} else {
				// Release mounts, swap and LUKS so nothing holds the disk
				// when the user resumes or starts over.
				if s.IsDone(data.StepPartitionDisk) || step.key == data.StepPartitionDisk {
					installer.ReleaseDisk(s.Config, log)
				}
				return step.label, err
			}
		}
		if step.key == data.StepRemoveState {
			// Resume data is gone; don't write it back.
			saving = false
		}
		s.MarkDone(step.key)
		save()
		done(i)
	}
	return "", nil
}
