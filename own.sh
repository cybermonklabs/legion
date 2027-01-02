set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
go test -tags testhooks -json -count=3 -run 'TestASaveOfAPlanOfAKnownPullRequestDoesNotWaitForTheIssueThatItNames|TestASyncThatADeposedDaemonStartedAnswersNoOtherCaller' ./internal/dispatch/api/tests/legion > /tmp/a.json 2>/tmp/a.err; echo "O legion exit $?"
python3 - <<'P'
import json
for l in open('/tmp/a.json'):
    try: e=json.loads(l)
    except: continue
    if e.get('Test') and e['Action'] in('pass','fail') and '/' not in e['Test']: print('O',e['Action'],e['Test'],e.get('Elapsed'))
    elif e['Action']=='output' and '_test.go:' in e.get('Output',''): print('O  ',e['Output'].strip()[:300])
P
