#!/usr/bin/env bash
# run.sh: vets, the three named tests, #16115's model as it is, the model with both approvals stored, and that model with one approval lost on purpose.
set -uo pipefail
M='^TestKeptDecisionsReachTheCurrentArchitectOnce$'; W=packages/daemon/internal/workflow/parked_decision.go
model() { local out; out=$(mktemp); (cd packages/daemon && go test ./internal/daemon -run "$M" -count 1 -v -timeout 40m) >"$out" 2>&1
  echo "MODEL $1: pass=$(grep -ac '^ *--- PASS' "$out") fail=$(grep -ac '^ *--- FAIL' "$out") skip=$(grep -ac '^ *--- SKIP' "$out") $(grep -ao 'APPROVALS .*' "$out")"
  grep -a '^ *--- FAIL\|^panic\|_test.go:[0-9]*:.*\(want\|lost\|owe\|reached none\|told\)\|^internal\|^FAIL\|^ok' "$out" | cut -c1-600 | head -${2:-40}; }
(cd packages/daemon && go vet ./internal/record/... ./internal/workflow/... ./internal/admit/ ./internal/store/... ./internal/daemon/ && go vet -tags e2e ./internal/record/... ./internal/workflow/... ./internal/admit/ ./internal/store/... ./internal/daemon/ && test -z "$(gofmt -l internal)") && echo "VETS pass" || echo "VETS FAIL"
(cd packages/daemon && for p in store daemon admit; do go test ./internal/$p -run "^(TestBothKeptApprovalsReachTheArchitectOnce|TestBothApprovalStepsAndTheirWayBackKeepWhatIsOwed|TestAReadmissionKeepsBothStepsApprovals)\$" -count 1 -v 2>&1 | grep -a "^--- \|^ *--- FAIL\|_test.go:[0-9]*:\|^ok\|^FAIL\|^panic" | cut -c1-500; done)
model "as #16115 has it"
python3 -I harness/patch.py && (cd packages/daemon && go vet ./internal/daemon/) && model "with both approvals stored" 60
cp $W /tmp/w.go
python3 -I - $W <<'P'
import sys; p=sys.argv[1]; s=open(p).read(); a="if err := e.oweApprovalAgain(ctx, tx, *root, forgotten.KeptApproval); err != nil {"; assert s.count(a)==1; open(p,"w").write(s.replace(a,"if err := error(nil); err != nil {"))
P
model "control: an unread end owes no approval again" 6
cp /tmp/w.go $W
python3 -I - $W <<'P'
import sys; p=sys.argv[1]; s=open(p).read(); a="\treturn e.oweApprovalAgain(ctx, tx, *root, approval)\n"; assert s.count(a)==1; open(p,"w").write(s.replace(a,"\treturn nil\n"))
P
model "control: a task taken back owes no approval again" 6
echo MODEL_END; exit 0
