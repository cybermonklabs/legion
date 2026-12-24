set -u
cd /work/src/packages/envoy
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" DISPATCH_PG_STAT_DATABASE_URL="$LEGION_TEST_PG_DSN"
echo "GOTEST HEAD $(git rev-parse HEAD)"
names=$(cd internal/dispatch/api && grep -ho '^func Test[A-Za-z0-9_]*' check_states*_test.go results_ci*_test.go gate_results*_test.go | sed 's/^func //' | sort -u | paste -sd'|')
go test -json -p 4 -count=1 -timeout 70m -run "^(${names})\$" ./internal/dispatch/api > /work/tmp/gotest.json 2> /work/tmp/gotest.err; c=$?
echo "GOTEST EXIT $c"
python3 - <<'EOF'
import json, collections
counts = collections.Counter(); failed = []; out = collections.defaultdict(list); build = []
for line in open("/work/tmp/gotest.json", errors="replace"):
    try:
        e = json.loads(line)
    except ValueError:
        continue
    a, t = e.get("Action"), e.get("Test")
    if a == "build-output":
        build.append(e.get("Output", "").rstrip())
    if t and a in ("pass", "fail", "skip"):
        if "/" not in t:
            counts[a] += 1
        if a == "fail":
            failed.append(t)
    if t and a == "output":
        o = e.get("Output", "")
        if ("_test.go:" in o and "storetest:" not in o) or o.lstrip().startswith("--- FAIL") or "panic" in o:
            out[t.split("/")[0]].append(o.rstrip()[:1500])
print("GOTEST SUMMARY passed %d failed %d skipped %d" % (counts["pass"], counts["fail"], counts["skip"]))
for b in build[:60]:
    print("GOTEST BUILD " + b)
for t in failed:
    print("GOTEST FAILED " + t)
seen = set()
for t in failed:
    top = t.split("/")[0]
    if top in seen:
        continue
    seen.add(top)
    for o in out[top][-40:]:
        print("GOTESTOUT " + top + " " + o)
EOF
grep -v '^go: downloading' /work/tmp/gotest.err | tail -30 | sed 's/^/GOTEST ERR /'
exit $c
