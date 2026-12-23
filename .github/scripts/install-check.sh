#!/usr/bin/env bash
# install-check.sh: can what falconia installs still be installed?
# Run by .github/workflows/install-check.yml, inside an Arch container.
#
#   setup               use the ISO's pacman.conf, sync the package databases
#   upstream            every package falconia names exists and resolves
#   conflicts           no set has packages or files that conflict
#   install <edition>   install an edition into /mnt, in falconia's order
#   notify <check>      send $REPORT to Discord
#
# Problems are printed and collected in $REPORT, one per line. Downloads are
# retried; a mirror that stays down is reported as that, not as a bad package.
set -uo pipefail

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ISO_CONF=https://raw.githubusercontent.com/berserkarch/berserkarch/main/src/airootfs/etc/pacman.conf
CONF=${PACMAN_CONF:-/etc/pacman.conf}
WORK=${WORK:-/tmp/install-check}
REPORT=${REPORT:-$WORK/report.txt}
DB=$WORK/db ROOT=$WORK/root PKGSETS=$WORK/pkgsets
export CONF DB ROOT WORK

mkdir -p "$DB" "$ROOT" "$WORK/resolved"

problem() { printf '%s\n' "$*" | tee -a "$REPORT"; }
finish() {
  if [[ -s $REPORT ]]; then
    printf '::error::%s problem(s) found\n' "$(wc -l <"$REPORT")"
    exit 1
  fi
  echo "No problems found."
}
retry() { # command...
  local i
  for i in 1 2 3 4; do
    "$@" && return 0
    ((i < 4)) && { echo "failed, trying again in $((i * 20))s"; sleep $((i * 20)); }
  done
  return 1
}
# An empty database dir makes pacman resolve as if nothing were installed.
query() { pacman --config "$CONF" --dbpath "$DB" --root "$ROOT" --logfile /dev/null --noconfirm "$@"; }
as_root() { if ((EUID)); then fakeroot "$@"; else "$@"; fi; }
errors() { # file: the lines that say what went wrong, not pacman's prompts
  grep -E '^error|^warning: cannot resolve|are in conflict|unable to satisfy|exists in filesystem' "$1" |
    grep -vE 'failed to prepare transaction|failed to commit transaction' | sort -u | head -4 | paste -sd ';' | sed 's/;/; /g'
}
each() { xargs -0 -P "$(nproc)" -I{} bash -c "$1 \"\$1\"" _ {}; }

setup() {
  if [[ -z ${PACMAN_CONF:-} ]]; then
    # The mirrorlists and keyrings come from the image's own repos first:
    # the ISO's pacman.conf includes files that these packages own.
    retry pacman -Sy --noconfirm --needed archlinux-keyring berserk-keyring blackarch-keyring chaotic-keyring \
      berserk-mirrorlist blackarch-mirrorlist chaotic-mirrorlist &&
      retry curl -fsSL "$ISO_CONF" -o /etc/pacman.conf ||
      { problem "Setup: could not reach the mirrors or GitHub"; finish; }
  fi
  (cd "$HERE/../.." && go build -buildvcs=false -o "$PKGSETS" ./.github/scripts/pkgsets) || { problem "Setup: pkgsets does not build"; finish; }
  sync_db() { as_root pacman --config "$CONF" --dbpath "$DB" --root "$ROOT" --logfile /dev/null "$1" >"$WORK/sync.log" 2>&1; }
  retry sync_db -Sy && retry sync_db -Fy ||
    { tail -5 "$WORK/sync.log"; problem "Mirrors: could not sync the databases: $(grep -m1 error "$WORK/sync.log")"; finish; }
  echo "Synced: $(cd "$DB/sync" && find . -name '*.db' | wc -l) repos"
}

check_name() {
  local out
  if ! out=$(query -Sp --print-format '%r/%n' "$1" 2>&1); then
    printf 'BAD\t%s: %s\n' "$1" "$(errors <(printf '%s\n' "$out"))"
  elif ! grep -qxF -- "${1##*/}" "$WORK/known"; then
    printf 'NOTE\t%s is gone from the repos; pacman installs %s instead\n' "$1" \
      "$(query -Spdd --print-format '%r/%n' "$1" 2>/dev/null | paste -sd ' ')"
  fi
}

upstream() {
  { query -Slq; query -Sg | cut -d' ' -f1; } | sort -u >"$WORK/known"
  "$PKGSETS" names >"$WORK/names"
  echo "Checking $(wc -l <"$WORK/names") packages"
  tr '\n' '\0' <"$WORK/names" | each check_name | sort >"$WORK/upstream.txt"
  while IFS=$'\t' read -r kind text; do
    if [[ $kind == BAD ]]; then problem "$text"; else echo "::notice::$text"; fi
  done <"$WORK/upstream.txt"
  finish
}

# pacman -Sp skips conflict checking, so this runs the real transaction, with a
# downloader that always fails: it stops right after pacman has settled what it
# would install.
check_set() {
  local name=${1%%$'\t'*} f pkgs db
  f=$(printf '%s' "$name" | tr -c 'a-zA-Z0-9.' _)
  db=$WORK/tx/$f # its own database lock
  read -ra pkgs <<<"${1#*$'\t'}"
  mkdir -p "$db/cache" && ln -sfn "$DB/sync" "$db/sync"
  as_root pacman --config "$WORK/tx.conf" --dbpath "$db" --root "$ROOT" --cachedir "$db/cache" \
    --logfile /dev/null --noconfirm -S "${pkgs[@]}" >"$db/out" 2>"$db/err" </dev/null
  if grep -q 'error invoking external downloader' "$db/err"; then
    { echo "$name"; grep -oE '^[a-z0-9-]+/[^ ]+' "$db/out"; } >"$WORK/resolved/$f"
    # pacman drops a package for a rival that claims to provide it.
    sed -n "s/^warning: removing '\(.*\)' from target list because it conflicts with '\(.*\)'/pacman replaces \1 with \2/p" "$db/err" |
      while IFS= read -r l; do printf '%s\t%s\n' "$l" "$name"; done
  else
    printf '%s\t%s\n' "$(errors <(cat "$db/err" "$db/out"))" "$name"
  fi
}

conflicts() {
  rm -rf "$WORK"/resolved/* "$WORK/tx"
  # One mirror per repo: pacman would try the failing downloader on every one.
  pacman-conf --config "$CONF" | awk '/^\[/ { n = 0 } /^XferCommand/ || (/^Server/ && n++) { next }
    { print } /^\[options\]/ { print "XferCommand = /bin/false" }' >"$WORK/tx.conf"
  "$PKGSETS" sets >"$WORK/sets"
  echo "Checking $(wc -l <"$WORK/sets") package sets"
  # One line per distinct error, however many sets it breaks.
  tr '\n' '\0' <"$WORK/sets" | each check_set | sort >"$WORK/conflicts.txt"
  while IFS= read -r line; do problem "$line"; done < <(awk -F'\t' '
    { n[$1]++; if (n[$1] <= 3) s[$1] = s[$1] (n[$1] > 1 ? ", " : "") $2 }
    END { for (e in n) print s[e] (n[e] > 3 ? " and " n[e] - 3 " more sets" : "") ": " e }' "$WORK/conflicts.txt")
  echo "Comparing file lists"
  python3 "$HERE/file-conflicts.py" "$DB/sync" "$WORK/resolved" >"$WORK/files.txt" 2>"$WORK/files.err" || {
    while IFS= read -r line; do problem "$line"; done <"$WORK/files.txt"
    [[ -s $WORK/files.err ]] && problem "File check failed: $(tail -1 "$WORK/files.err")"
  }
  finish
}

install_edition() {
  local ed=$1 n=0 pkgs log what=(pacstrap bootloader desktop)
  mapfile -t STAGES < <("$PKGSETS" stages "$ed")
  ((${#STAGES[@]} == 3)) || { problem "$ed: no package lists"; finish; }
  mkdir -p /mnt/etc && cp "$CONF" /mnt/etc/pacman.conf # falconia copies it first too
  for pkgs in "${STAGES[@]}"; do
    log=$WORK/$ed-${what[n]}.log
    echo "::group::$ed: ${what[n]}"
    read -ra pkgs <<<"$pkgs"
    # --needed makes a retry pick up where a failed download stopped.
    stage() {
      if ((n == 0)); then pacstrap /mnt --needed "${pkgs[@]}"; else arch-chroot /mnt pacman -S --noconfirm --needed "${pkgs[@]}"; fi 2>&1 | tee "$log"
      return "${PIPESTATUS[0]}"
    }
    stage || { grep -qE 'failed retrieving|failed to retrieve|Could not resolve host|timed out' "$log" && retry stage; } || {
      echo "::endgroup::"
      problem "$ed, ${what[n]}: $(errors "$log")"
      finish
    }
    echo "::endgroup::"
    # pacman carries on, and exits 0, when a package's install script fails.
    grep -B3 'command failed to execute correctly' "$log" >"$WORK/scripts.txt" &&
      problem "$ed, ${what[n]}: an install script failed: $(grep -v '^--' "$WORK/scripts.txt" | head -4 | paste -sd ' ')"
    n=$((n + 1))
  done
  echo "$ed: $(pacman -r /mnt -Qq | wc -l) packages installed"
  finish
}

notify() {
  [[ -n ${DISCORD_CI_WEBHOOK:-} ]] || { echo "::warning::DISCORD_CI_WEBHOOK is not set, no message sent"; return 0; }
  [[ -s $REPORT ]] || echo "The job failed before it could check anything. See the run." >"$REPORT"
  CHECK=$1 python3 - "$REPORT" <<'PY' >"$WORK/discord.json"
import json, os, sys
lines = open(sys.argv[1]).read().splitlines()
text, shown = "", 0
for l in lines:
    l = "- " + l[:600]
    if len(text) + len(l) > 3500:
        break
    text, shown = text + l + "\n", shown + 1
if shown < len(lines):
    text += f"and {len(lines) - shown} more, see the run\n"
print(json.dumps({
    "username": "falconia install check",
    "allowed_mentions": {"parse": []},
    "embeds": [{
        "title": f"{os.environ['CHECK']} failed",
        "url": os.environ.get("RUN_URL"),
        "description": text,
        "color": 14423100,
    }],
}))
PY
  curl --fail-with-body -sS --max-time 30 --retry 3 -H 'Content-Type: application/json' -d @"$WORK/discord.json" "$DISCORD_CI_WEBHOOK"
}

export -f query errors as_root check_name check_set
export LC_ALL=C.UTF-8
cmd=${1:-}; shift || true
case $cmd in
  setup | upstream | conflicts) "$cmd" ;;
  install) install_edition "$1" ;;
  notify) notify "$*" ;;
  *) sed -n '2,11s/^# \{0,1\}//p' "$0"; exit 2 ;;
esac
