# breaks.sh: the tests of past-time search at #16104 c04bec2a, as it is and under each of 13 breaks of its code
set -uo pipefail
J=c04bec2a55054669f925cac02034a768308a8437; M=f35b6d70d9de0c3b8896c0aacc012bd4ca943433; [ "$(git rev-parse HEAD)" = $J ] || { echo NOT THE HEAD; exit 71; }
git cat-file -e "$M^{commit}" 2>/dev/null || git fetch -q --no-tags origin main || git fetch -q --no-tags https://github.com/cybermonklabs/legion.git main
M=$(git rev-parse "$M^{commit}") || exit 71
KIT=/work/tmp/kit; mkdir -p /work/out; [ -s $KIT/controls16.py ] || exit 71
D=./internal/dispatch; bad=0
echo "INPUT head=$J main=$M dirty=$(git status --porcelain | wc -l)"
tests() { local n=$1 want=$2 q rx l; shift 2; for q in "$@"; do rx=$(grep "^$q " $KIT/pkgs.txt | cut -d' ' -f2-); l=/work/out/$n.$(echo $q | tr / _).log
  (cd packages/envoy && go test -tags testhooks -count=1 -v -timeout 50m -run "$rx" $D/$q/) > $l 2>&1; local rc=$?
  echo "RUN $n $q exit=$rc passed=$(grep -c -- '^--- PASS' $l) failed=$(grep -c -- '^--- FAIL' $l) skipped=$(grep -c -- '^--- SKIP' $l)"
  grep -ahE '^--- FAIL' $l | sed -E 's/--- FAIL: (\S+) .*/\1/' | sort -u | paste -sd' ' | cut -c1-1500 | sed "s/^/FAILED $n $q: /"
  grep -aE -- '_test\.go:[0-9]+:|build failed|^panic|^[a-z_/.]+\.go:[0-9]+' $l | grep -avE 'storetest: |cloned from|level=(INFO|WARN|DEBUG)' | cut -c1-330 | head -8 | sed "s/^/  $n: /"
  grep -ahE '^--- (PASS|SKIP)' $l | sed -E "s/^--- (PASS|SKIP): (\S+) .*/NAME $n $q \1 \2/"
  grep -qaE 'build failed|no tests to run' $l && { echo "PROVES NOTHING $n $q"; bad=1; }; [ $want = any ] || [ $rc = 0 ] || bad=1; done; }
tests head pass api/tests/search api/tests/routes
for n in $(python3 $KIT/controls16.py list); do python3 $KIT/controls16.py $n || { bad=1; git checkout -q HEAD -- .; continue; }; git diff > /work/out/$n.patch; tests $n any api/tests/search; git checkout -q HEAD -- .; done
echo "BREAKS_DONE unexpected=$bad"; exit $bad
