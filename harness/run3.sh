#!/usr/bin/env bash
# run3.sh: 400 seeds of #16115's model as it is, with its bookkeeping repaired, and with both approvals stored; then three planted losses.
set -uo pipefail
D=packages/daemon/internal; T=$D/daemon/kept_decision_property_test.go
model() { local name=$1 runs=$2; out=$(mktemp); (cd packages/daemon && LEGION_KEPT_PROPERTY_RUNS=$runs go test ./internal/daemon -run '^TestKeptDecisionsReachTheCurrentArchitectOnce$' -count 1 -v -timeout 60m) >"$out" 2>&1
  echo "MODEL $name: leaves pass=$(grep -ac '^        --- PASS' "$out") fail=$(grep -ac '^        --- FAIL' "$out") $(grep -ao 'APPROVALS .*' "$out" | tail -1)"
  grep -a '^        --- FAIL' "$out" | head -12
  grep -a '_test\.go:[0-9]*: ' "$out" | grep -av '_test\.go:[0-9]*: seed [0-9]*: \|APPROVALS\|seeds of\|the runs that\|the hand-overs\|seeds reached' | sed 's/outbox:[0-9]*/outbox:N/; s/row [0-9]*/row N/; s/"catch-up[^"]*"/K/g' | cut -c1-260 | sort | uniq -c | sort -rn | head -8 | sed 's/^/  CAUSE /'
  grep -a '^panic\|build failed\|^# ' "$out" | head -5; }
model "as #16115 has it, 400 seeds" 400
python3 -I - $T <<'P'
import sys; p=sys.argv[1]; s=open(p).read()
a="\tif r.parkedOrWaiting() {\n\t\tr.readmit()\n\t}\n\tfor _, row := range r.claimable() {\n"; assert s.count(a)==1
open(p,"w").write(s.replace(a,"\tif r.parkedOrWaiting() {\n\t\tr.readmit()\n\t\tr.snapshotRows()\n\t}\n\tfor _, row := range r.claimable() {\n"))
P
model "with the start row recorded, 400 seeds" 400
python3 -I harness/patch.py && (cd packages/daemon && go vet ./internal/daemon/) || exit 1
model "with both approvals stored, 400 seeds" 400
fault() { local name=$1 file=$2; cp "$file" /tmp/keep.go; A="$3" B="$4" python3 -c '
import os,sys; p=sys.argv[1]; s=open(p).read(); a,b=os.environ["A"],os.environ["B"]; assert s.count(a)==1,(a,s.count(a)); open(p,"w").write(s.replace(a,b))' "$file" && model "planted: $name" 60; cp /tmp/keep.go "$file"; }
fault "an admission keeps the first approval alone" $D/admit/admit.go 'approved != nil && approved.Version < gate.LatestVersion &&' 'len(stale) == 0 && approved != nil && approved.Version < gate.LatestVersion &&'
fault "a told catch-up forgets by the versions alone" $D/record/store.go 'and step = $5 and readmitted_approvals.artifact = $6`,' "and (\$5 <> '' or \$6 = '')\`,"
fault "an unread end owes no approval again" $D/workflow/parked_decision.go 'if err := e.oweApprovalAgain(ctx, tx, *root, forgotten.KeptApproval); err != nil {' 'if err := error(nil); err != nil {'
echo MODEL_END; exit 0
