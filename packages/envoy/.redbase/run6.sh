set +e; set -o pipefail
f() { awk '!/go: downloading|storetest: dispatch_test_run|^=== (RUN|PAUSE|CONT)/'; }
show() { awk '/^(--- |    --- |ok|FAIL|PASS|\?)|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:/' | cut -c1-1500; }
G=./internal/dispatch/api/tests/going
t='^(TestARowWhoseItemLiesPastThePagesItsPlanReadsIsJudgedByItsWrite|TestAFastPlanChoosesASessionOfARosterOfThousandsWithinItsCalls|TestAPartThatStaysFailedGivesNoChoiceOfTheOtherParts)$'
echo "== new"
go build ./... && echo GREEN build
go vet ./internal/dispatch/goingplan ./internal/dispatch/api/going ./internal/dispatch/api/core && go vet -tags testhooks $G && echo GREEN vet
go test -count=1 -tags testhooks ./internal/dispatch/goingplan 2>&1 | f | show
go test -count=1 -timeout 25m -tags testhooks -run "$t" -v $G 2>&1 | f | show
go test -count=1 -timeout 40m -tags testhooks -run 'ChangedSince|SinceShown|Past|Listed|Roster|Review|Approv' $G 2>&1 | f | show
echo "== control: no list kept"
cp internal/dispatch/goingplan/calls.go "$OUT/calls-new.go"
python3 - internal/dispatch/goingplan/calls.go <<'EOF'
import sys
p=sys.argv[1]; s=open(p).read()
old='	if kept, held := lookups.Lists.kept(key); held {\n'
assert s.count(old)==1
open(p,'w').write(s.replace(old,'	if kept, held := lookups.Lists.kept(key); held && false {\n'))
EOF
go test -count=1 -timeout 25m -tags testhooks -run '^TestARowWhoseItemLiesPastThePagesItsPlanReadsIsJudgedByItsWrite$' -v $G 2>&1 | f | show
cp "$OUT/calls-new.go" internal/dispatch/goingplan/calls.go
