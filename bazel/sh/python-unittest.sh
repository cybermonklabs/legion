#!/usr/bin/env bash
set -euo pipefail
directory=${1:?}
shift
root=$TEST_TMPDIR/root
mkdir -p "$root"
cp -RL "$TEST_SRCDIR/_main/." "$root/"
chmod -R u+w "$root"
cd "$root/$directory"
exec python3 -B -c '
import cProfile, io, pstats, sys, unittest
sys.argv = ["unittest", "-v"] + sys.argv[1:]
profile = cProfile.Profile()
code = 0
try:
    profile.runcall(unittest.main, module=None)
except SystemExit as error:
    code = error.code
for key, count in (("cumulative", 90), ("tottime", 40)):
    out = io.StringIO()
    pstats.Stats(profile, stream=out).sort_stats(key).print_stats(count)
    print("PROFILE-" + key, out.getvalue(), file=sys.stderr)
sys.exit(code)
' "$@"
