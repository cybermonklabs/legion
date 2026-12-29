#!/usr/bin/env bash
# run2.sh: the model with both approvals stored, each failing case in full, a replay of each failing seed, then one control.
set -uo pipefail
P=packages/daemon/internal/workflow/parked_decision.go
model() { local name=$1 cut=$2 re=${3:-'^TestKeptDecisionsReachTheCurrentArchitectOnce$'} count=${4:-1}; out=$(mktemp); (cd packages/daemon && go test ./internal/daemon -run "$re" -count "$count" -v -timeout 40m) >"$out" 2>&1
  echo "MODEL $name: pass=$(grep -ac '^ *--- PASS' "$out") fail=$(grep -ac '^ *--- FAIL' "$out") $(grep -ao 'APPROVALS .*' "$out" | tail -1)"
  grep -a '^ *--- FAIL' "$out"
  python3 -I - "$out" "$cut" <<'P'
import re,sys
lines=open(sys.argv[1],errors="replace").read().split("\n"); cut=int(sys.argv[2]); shown=0; i=0
while i<len(lines) and shown<4:
    if re.search(r"_test\.go:\d+: ",lines[i]) and not re.search(r"_test\.go:\d+: seed \d+: |APPROVALS|seeds of|the runs that|the hand-overs|seeds reached",lines[i]):
        block=[lines[i]]; i+=1
        while i<len(lines) and not re.match(r"\s*(=== |--- |\w+_test\.go:\d+: )",lines[i]) and not lines[i].startswith("{"): block.append(lines[i]); i+=1
        if len(block)>cut: block=block[:4]+["..."]+block[-cut:]
        print("\n".join("FAILED| "+b[:700] for b in block)); shown+=1
    else: i+=1
P
}
python3 -I harness/patch.py && (cd packages/daemon && go vet ./internal/daemon/) || exit 1
model "with both approvals stored" 260
seeds=$(grep -ao '^ *--- FAIL: .*seeds/seed-[0-9]*' "$out" | grep -o '[0-9]*$' | sort -u)
for s in $seeds; do LEGION_KEPT_PROPERTY_SEED=$s model "replay of seed $s, 5 times" 0 "" 5; done
python3 -I - $P <<'E2'
import sys; p=sys.argv[1]; s=open(p).read(); a="\t_, approvals, err := e.store.UnclaimedKept(ctx, tx, tree)\n"; assert s.count(a)==1
open(p,"w").write(s.replace(a,"\tif tree != \"\" {\n\t\treturn nil\n\t}\n"+a))
E2
model "control: no message queues the next one" 0
echo MODEL_END; exit 0
