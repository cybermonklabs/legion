set +e; set -o pipefail
f() { awk '!/go: downloading|storetest: dispatch_test_run|^=== (RUN|PAUSE|CONT)/'; }
show() { awk '/^(--- |    --- |ok|FAIL|PASS|\?)|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:/' | cut -c1-1500; }
G=./internal/dispatch/api/tests/going
Q=./going/question
u='^TestAPlanReadsAListOfThreeThousandRowsInFifteenPagesOfTwoHundred$'
s='^TestARowWhoseItemLiesPastThePagesItsPlanReadsIsJudgedByItsWrite$'
echo "== new"
go build ./... && echo GREEN build
go vet ./internal/dispatch/api/going ./internal/dispatch/api/core $Q && go vet -tags testhooks $G ./internal/dispatch/api/apitest/testserver && echo GREEN vet
go test -count=1 $Q 2>&1 | f | show
go test -count=1 -run "$u" -v $Q 2>&1 | f | show
go test -count=1 -timeout 25m -tags testhooks -run "$s" -v $G 2>&1 | f | show
go test -count=1 -timeout 40m -tags testhooks -run 'ChangedSince|SinceShown|Past|Listed|Roster|Review|Approv' $G 2>&1 | f | show
echo "== control: the server's cap not taken"
cp internal/dispatch/api/going/going_plan_lookups.go "$OUT/lookups-new.go"
python3 - internal/dispatch/api/going/going_plan_lookups.go <<'EOF'
import sys
p=sys.argv[1]; s=open(p).read()
old='	if rows := s.Deps.PlanListedRows; rows > 0 {\n'
assert s.count(old)==1
open(p,'w').write(s.replace(old,'	if rows := s.Deps.PlanListedRows; rows > 0 && false {\n'))
EOF
go test -count=1 -timeout 25m -tags testhooks -run "$s" -v $G 2>&1 | f | show
cp "$OUT/lookups-new.go" internal/dispatch/api/going/going_plan_lookups.go
echo "== control: a plan reads 16 pages"
cp going/question/pages.go "$OUT/pages-new.go"
python3 - going/question/pages.go <<'EOF'
import sys
p=sys.argv[1]; s=open(p).read()
old='	paged.Pages = ListedRows / paged.Limit\n'
assert s.count(old)==1
open(p,'w').write(s.replace(old,'	paged.Pages = ListedRows/paged.Limit + 1\n'))
EOF
go test -count=1 -run "$u" -v $Q 2>&1 | f | show
cp "$OUT/pages-new.go" going/question/pages.go
