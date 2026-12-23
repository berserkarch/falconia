#!/usr/bin/env python3
"""Find files that two packages of the same set both own.

usage: file-conflicts.py <pacman sync dir> <resolved dir>

<resolved dir> has one file per package set: its name on the first line, then
one "repo/package" per line. Prints one line per clash and exits 1 if any.
"""
import collections
import pathlib
import subprocess
import sys
import tarfile

sync, resolved = map(pathlib.Path, sys.argv[1:3])

sets = {}
for f in resolved.iterdir():
    name, *pkgs = f.read_text().splitlines()
    sets[name] = set(pkgs)
wanted = set().union(*sets.values())

owners = collections.defaultdict(set)
seen = set()
for db in sorted(sync.glob("*.files")):
    # bsdtar reads whatever compression the repo uses.
    proc = subprocess.Popen(["bsdtar", "-cf", "-", "--format=pax", f"@{db}"], stdout=subprocess.PIPE)
    names = {}
    files = {}
    with tarfile.open(fileobj=proc.stdout, mode="r|") as tar:
        for m in tar:
            entry, _, kind = m.name.partition("/")
            if kind == "desc":
                text = tar.extractfile(m).read().decode()
                names[entry] = text.split("%NAME%\n", 1)[1].split("\n", 1)[0]
            elif kind == "files":
                files[entry] = tar.extractfile(m).read().decode(errors="replace")
    if proc.wait():
        sys.exit(f"could not read {db}")
    for entry, name in names.items():
        pkg = f"{db.stem}/{name}"
        if pkg not in wanted:
            continue
        seen.add(pkg)
        for path in files.get(entry, "").splitlines():
            if path and not path.endswith("/") and path != "%FILES%":
                owners[path].add(pkg)

if missing := wanted - seen:
    sys.exit("no file list for: " + " ".join(sorted(missing)[:20]))

clashes = collections.defaultdict(list)
for path, pkgs in owners.items():
    if len(pkgs) > 1:
        pkgs = sorted(pkgs)
        for i, a in enumerate(pkgs):
            for b in pkgs[i + 1:]:
                clashes[a, b].append(path)

bad = 0
for (a, b), paths in sorted(clashes.items()):
    hit = sorted(n for n, pkgs in sets.items() if a in pkgs and b in pkgs)
    if hit:
        bad += 1
        more = f" and {len(paths) - 1} more" if len(paths) > 1 else ""
        where = ", ".join(hit[:3]) + (f" and {len(hit) - 3} more sets" if len(hit) > 3 else "")
        print(f"{a} and {b} both own /{sorted(paths)[0]}{more} ({where})")
sys.exit(1 if bad else 0)
