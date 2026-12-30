#!/bin/bash
# make.sh <repository>: everything in the repository that comes from the snapshot which snapshot.txt names: the split
# model with its manifest, faults, README and targets, and the private wait's report with its control's patch. The
# report's numbers come from a search log, and only if the file that it names has the same modules wayAWritten* as the snapshot.
# The Go package's trace needs the build service: probe.sh makes it, newtrace.sh puts it in place.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd); read -r file sha searched < <(grep -v '^#' "$here/snapshot.txt")
"$here/cut.sh" "$file" "$sha" "$1"
log=$(grep -l '^# .*main=wayAWrittenRuleTlc\|module wayAWrittenRuleTlc$' "$searched"/results/hangsf/*/wa-hangs-tlc-rule-1.txt)
grep -q "^$(sha256sum < "$searched/way_a.qnt" | cut -d' ' -f1)  way_a.qnt$" "$(dirname "$log")/shas.txt" || { echo "the search log is of another file" >&2; exit 1; }
python3 -I "$here/same-modules.py" "$searched/way_a.qnt" "$file" wayAWritten
grep -q '^Model checking completed. No error has been found.$' "$log" || { echo "the search did not end without a violation" >&2; exit 1; }
states=$(sed -nE 's/^[0-9]+ states generated, ([0-9]+) distinct states found, 0 states left on queue\.$/\1/p' "$log")
depth=$(sed -nE 's/^The depth of the complete state graph search is ([0-9]+)\.$/\1/p' "$log")
"$here/mkwait.sh" "$1" "$states" "$depth" > /dev/null; echo "private-wait.json: $states states, depth $depth, from $log"
