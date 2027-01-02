set +e; set -o pipefail
f() { awk '!/go: downloading|storetest: dispatch_test_run/'; }
t='^TestAPartThatStaysFailedGivesNoChoiceOfTheOtherParts$'
echo "== new"
go build ./... && echo GREEN build
go vet -tags testhooks ./internal/dispatch/api/tests/going && echo GREEN vet
go test -count=1 -timeout 25m -tags testhooks -run "$t" -v ./internal/dispatch/api/tests/going 2>&1 | f | awk '/^(--- |ok|FAIL|PASS)|_test\.go:[0-9]+:/' | cut -c1-2000
echo "== failed part kept"
cp agentloop/parts.go "$OUT/parts-new.go"
python3 -I - <<'EOF'
p = "agentloop/parts.go"
s = open(p).read()
cut = "\t\t\tcase got.Fault != \"\":\n\t\t\t\tfound.Fault, found.Detail = got.Fault, got.Detail\n\t\t\t\tstop()\n"
assert s.count(cut) == 1
open(p, "w").write(s.replace(cut, ""))
EOF
go test -count=1 -timeout 25m -tags testhooks -run "$t" ./internal/dispatch/api/tests/going 2>&1 | f | awk '/^(--- |ok|FAIL|PASS)|_test\.go:[0-9]+:/' | cut -c1-2000
cp "$OUT/parts-new.go" agentloop/parts.go
