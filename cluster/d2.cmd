env | grep -iE 'PG_DSN|POSTGRES|NATS' | sed -E 's#://[^@]*@#://#'
( cd packages/daemon
echo "== golden"; go test ./internal/api -update -count=1 2>&1 | tail -60
echo "== schema"; go run ./cmd/legion-state-contract --out ../contracts/schemas/daemon-state ) 
echo "== gazelle"; $BZ run --noshow_progress //:gazelle 2>&1 | tail -5
git add -A; git status --short; git diff --cached --stat
echo "== api again"; ( cd packages/daemon; go test ./internal/api ./internal/admit ./internal/blockers ./internal/record ./internal/intake ./cmd/legion ./internal/dispatch -count=1 2>&1 | grep -vE '^ok|no test files' | tail -200 )
