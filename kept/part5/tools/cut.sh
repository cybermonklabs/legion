#!/bin/bash
# cut.sh <snapshot.qnt> <its sha256> <repository>: cut a snapshot of way A's model into the repository.
# It checks the hash, writes the files, checks them again, and brings trace.go to the snapshot's state. The splitter
# names each fault, run, module and comment that has no place yet; add those to faults.txt, refused.txt, groups.txt,
# plan.txt or rewrites.txt beside this script and run it again. It writes nothing outside the repository.
set -euo pipefail
[ $# = 3 ] || { echo "usage: cut.sh <snapshot.qnt> <sha256> <repository>" >&2; exit 2; }
here=$(cd "$(dirname "$0")" && pwd); go=packages/envoy/modelreplay/waya/trace.go
python3 -I "$here/split-model.py" "$1" "$2" "$3"
python3 -I "$here/split-model.py" --verify "$1" "$2" "$3" > /dev/null && echo "verified"
if grep -q 'readBegan' "$1" && ! grep -q 'readBegan' "$3/$go"; then git -C "$3" apply "$here/trace-go.patch" && echo "changed $go"; fi
grep -n 'No scripted run' "$3/tests/models/way-a/README.md" && { echo "the faults above need a run, a search or a reason in faults.txt"; exit 1; }
echo "next: a new testdata/stored-copy.itf for waya, if the state changed (probe-traces.sh), and the targets"
