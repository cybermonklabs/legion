set -uo pipefail
git fetch --quiet --filter=blob:none origin main
echo "HEAD $(git rev-parse HEAD)"; echo "MAIN WITHOUT THIS CHANGE $(git merge-base HEAD origin/main)"
ls packages/daemon/internal/store/migrations | grep -c decisions_step_gone
grep -rn 'design-gate-rows' packages/daemon/internal --include='*.go' | cut -c1-160
bad=0
printf '%s' "$ZT" | base64 -d | tar xz -C /tmp
cp /tmp/zt_filter_test.go packages/daemon/internal/daemon/zt_filter_test.go
if [ ! -f packages/dispatch/web/dist/index.html ]; then mkdir -p packages/dispatch/web/dist; echo '<!doctype html><title>zt</title>' > packages/dispatch/web/dist/index.html; fi
run() { name=$1; echo "=== RUN-SET $name"; (cd packages/daemon && go test ./internal/daemon -v -count=1 -timeout 15m -run '^TestZTFilter$' > /tmp/$name.log 2>&1); rc=$?; case $name in control-*) [ $rc != 0 ] || bad=1;; *) [ $rc = 0 ] || bad=1;; esac; echo "RUN-SET $name exit=$rc"; grep -E 'zt_filter_test|^(=== RUN|--- |PASS|FAIL|ok|panic|SKIP|#)|answer [0-9]+|\.go:[0-9]+:[0-9]+:' /tmp/$name.log | cut -c1-900 | head -80; [ $rc = 0 ] || { echo "--- warnings of the daemon"; grep -E '"level":"(WARN|ERROR)"' /tmp/$name.log | sed -E 's/"time":"[^"]*",?//' | cut -c1-500 | sort | uniq -c | sort -rn | head -12; }; }
run filter
python3 - <<'PX'
import re
n=0
for p in ('outbox.go','store_design_gates.go'):
    f='packages/daemon/internal/record/'+p; s=open(f).read(); t=s.replace('return !gate.Step.Valid()','return false').replace('if !gate.Step.Valid() {','if false {'); n+=s!=t; open(f,'w').write(t)
assert n==2
PX
git diff --stat -- packages/daemon/internal/record
run control-no-filter
echo "SUMMARY bad=$bad"; exit $bad
