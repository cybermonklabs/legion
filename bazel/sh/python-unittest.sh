#!/usr/bin/env bash
set -euo pipefail

directory=${1:?usage: python-unittest.sh <directory> <module>...}
shift
[ "$#" -gt 0 ] || { echo "python-unittest.sh: no test module to run" >&2; exit 2; }
root=$TEST_TMPDIR/root
mkdir -p "$root"
cp -RL "$TEST_SRCDIR/_main/." "$root/"
# A remote worker's inputs are read-only and cp keeps their mode, but tests write into this copy.
chmod -R u+w "$root"
cd "$root/$directory"
# -B: the copy is new in each run, so bytecode written into it would never be read again.
exec python3 -B -m unittest -v "$@"
