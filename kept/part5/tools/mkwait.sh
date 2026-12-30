#!/bin/bash
# mkwait.sh <repository> <distinct states> <depth>: write the report of the whole search, and the control's patch,
# which makes the longest case one second longer than the wait.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd); r=tests/models/way-a/private-wait.json
python3 -I "$here/make-wait-report.py" "$1" "$2" "$3"
t=$(mktemp -d); mkdir -p "$t/a/$(dirname $r)" "$t/b/$(dirname $r)"
cp "$1/$r" "$t/a/$r"; sed 's/"seconds": 1784/"seconds": 1801/' "$1/$r" > "$t/b/$r"
(cd "$t"; diff -u --label "a/$r" --label "b/$r" "a/$r" "b/$r" > "$1/packages/envoy/modelreplay/waya/wait-above-bound.patch" || [ $? = 1 ])
cat "$1/packages/envoy/modelreplay/waya/wait-above-bound.patch"; rm -rf "$t"
