cd $TMPDIR/ow/videos-ws
export GOMEMLIMIT=5GiB GOFLAGS=-p=2 GOMAXPROCS=2
go -C packages/daemon test ./internal/taskway 2>&1 | tail -15
go -C packages/daemon test ./internal/daemon -run '^TestAWait' 2>&1 | tail -25
(cd packages/pi-legion && bun test $(ls scripts/skill-scenarios/*.test.ts 2>/dev/null | grep -iE "score|judge-prompt|outline") 2>&1 | grep -E "^\(fail|pass$|fail$" | tail -12)
(cd docs/site && ls scripts >/dev/null 2>&1; true)
bun scripts/semantic-line-breaks.ts packages/envoy/ARCHITECTURE.md packages/contracts/ARCHITECTURE.md 2>&1 | tail -3
