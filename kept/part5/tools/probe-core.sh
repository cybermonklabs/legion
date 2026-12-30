#!/bin/bash
# Runs on the build service after probe-split.sh's setup: each start of module wayA's searches with every core property.
# usage: probe-core.sh [<processes at once>]
set -u
python3 -I - > /tmp/p/cores <<'P'
import json
core = "AtLeastOnce Order NoGapForStoredMessage NoRepeat NumberCurrent ChainIntact MailGoesOn WalkBackComplete LostEndSigned SignOnlyAfterLoss GapEntryFirst ServiceGapFirst RecordKeepsGap GapOnce GapNotForLoss LossTold"
starts = {p: f'initProfile("{p}")' for p in "twoOwners takeoverClose leaderLag allMeet mboxRestore unloadable agedOut behindList badEntry listEnds rights noQuorum lateCopy readPause logCut tinyQuiet tinyLost tinyLoss logRestore".split()}
starts |= {p: f'initRowLoss("{p}")' for p in "rowLoss rowLossZero rowAged rowAgedZero rowRenew rowAgedPub".split()}
starts |= {p: f'initBegan("{p}")' for p in "rowBegan rowBeganLost rowRestored rowRestoredNew".split()}
for name, start in starts.items():
    open(f"tests/models/way-a/core_{name}.qnt", "w").write(f'module core_{name} {{\n  import wayA.* from "./way_a"\n  action init: bool = {start}\n  action step: bool = systemStep\n}}\n')
    more = " LiveSecrecy LateCopySecrecy" if name in ("lateCopy", "readPause") else ""
    for seed in ("0x51a7", "0x7a11", "0xc0de"):
        print(name, seed, core + more, sep="\n")
P
core() { s=$(date +%s%N); /tmp/quint run tests/models/way-a/core_$1.qnt --main=core_$1 --backend=rust --n-threads=1 --max-samples=600 --max-steps=60 --seed=$2 --invariants $3 --mbt --out-itf=/tmp/x/c-$1-$2.json --verbosity=1 > /tmp/x/c-$1-$2.log 2>&1; c=$?
  echo "== core $1 $2: exit $c $(( ($(date +%s%N)-s)/1000000 )) ms $(grep -E '❌' /tmp/x/c-$1-$2.log | tr '\n' ' ')"; if [ $c != 0 ]; then grep -q '❌' /tmp/x/c-$1-$2.log && echo "ITF $1-$2 $(gzip -9 -c /tmp/x/c-$1-$2.json | base64 -w0)" || tail -4 /tmp/x/c-$1-$2.log | cut -c1-300; fi; rm -f /tmp/x/c-$1-$2.json; }
export -f core
xargs -d '\n' -n3 -P ${1:-14} bash -c 'core "$@"' _ < /tmp/p/cores
rm -f tests/models/way-a/core_*.qnt
