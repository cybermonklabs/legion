#!/bin/bash
# fault-commit.sh <commit> <file> <text that stands there once> <text instead> <subject>: prints a commit with that fault on top, pushes nothing
set -e -o pipefail
X=$(mktemp -u $TMPDIR/idx.XXXX); S=$(mktemp $TMPDIR/src.XXXX); git show "$1:$2" > $S
B=$(python3 -I - "$S" "$3" "$4" <<'PY' | git hash-object -w --stdin
import sys
s = open(sys.argv[1]).read()
assert s.count(sys.argv[2]) == 1, s.count(sys.argv[2])
sys.stdout.write(s.replace(sys.argv[2], sys.argv[3]))
PY
); rm -f $S
GIT_INDEX_FILE=$X git read-tree $1; GIT_INDEX_FILE=$X git update-index --cacheinfo 100644,$B,$2; T=$(GIT_INDEX_FILE=$X git write-tree); rm -f $X
[ "$T" != "$(git rev-parse $1^{tree})" ]
git commit-tree $T -p $1 -m "$5

Legion-Role: implementer
Omp-Session: 01a2cfd8-d4d3-767f-b520-6ec80d914696"
