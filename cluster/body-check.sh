# Applies the patch of the kit to the commit of the run and proves it: build, vets, Gazelle, the checks, then TESTS.
set -uo pipefail
export GOTOOLCHAIN=auto TMPDIR=/work/tmp OUT=/work/out; mkdir -p "$TMPDIR/bin" "$OUT"
. "$RT_INPUTS/settings"; bad=0
step() { local name=$1; shift; echo "== $name: $(date -u +%T)"; "$@" >"$OUT/$name.log" 2>&1; local code=$?; echo "== $name: exit $code, $(wc -l <"$OUT/$name.log") lines, $(date -u +%T)"; [ $code = 0 ] || head -c 9000 "$OUT/$name.log"; return $code; }
git config user.name check; git config user.email check@example.invalid
git update-index -q --refresh; git apply --index --whitespace=nowarn "$RT_INPUTS/patch" || exit 70; git commit -qm patch; echo "== tree $(git rev-parse 'HEAD^{tree}')"
curl -fsSL --retry 3 -o $TMPDIR/bin/bazel https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 &&
  echo "bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  $TMPDIR/bin/bazel" | sha256sum -c - >/dev/null && chmod 0755 $TMPDIR/bin/bazel || exit 70
BZ="$TMPDIR/bin/bazel --host_jvm_args=-Xmx8g"
git diff --name-only --diff-filter=d HEAD~1 | grep '\.go$' | grep -v testdata/ | xargs -r gofmt -l | tee "$OUT/gofmt.txt"; [ ! -s "$OUT/gofmt.txt" ] || { echo "== gofmt: names files"; bad=1; }
[ -z "${UPDATE-}" ] || { step update bash -c "$UPDATE" || bad=1; tail -c 1500 "$OUT/update.log"; git add -A; git diff --cached --binary >"$OUT/update.patch"; git diff --cached --stat; git diff --cached --quiet || git commit -qm update; }
if [ -n "${ONLY-}" ]; then
  (cd packages/envoy && step only bash -c "$ONLY") || { bad=1; tail -c 9000 "$OUT/only.log"; }
  tail -n "${LINES_SHOWN-60}" "$OUT/only.log" | cut -c1-500
  echo "== red $bad, $(date -u +%T)"; exit $bad
fi
if [ -n "${AB-}" ]; then
  head=$(git rev-parse HEAD); base=$(git rev-parse HEAD~1)
  for round in ${ROUNDS-1 2}; do for side in base head; do
    git checkout -q "${!side}"
    step "ab-$side-$round" $BZ test --noshow_progress --keep_going --nocache_test_results --test_output=errors $AB || bad=1
    grep -E '^//|^Executed' "$OUT/ab-$side-$round.log"
    grep -E 'gave up waiting|^ *[a-z_0-9]+_test\.go:[0-9]+: |--- FAIL' "$OUT/ab-$side-$round.log" | cut -c1-400 | sort | uniq -c | sort -rn | head -40
  done; done
  [ -n "${SHORT-}" ] || { echo "== red $bad, $(date -u +%T)"; exit $bad; }
fi
if [ -n "${SHORT-}" ]; then
  step gazelle $BZ run --noshow_progress //:gazelle || bad=1
  git add -A; git diff --cached --quiet && echo "== Gazelle changes nothing" || { echo "== Gazelle changes the tree"; git diff --cached; bad=1; }
  (cd packages/envoy && step build go build ./...) || bad=1
  (cd packages/envoy && step notes go run ./cmd/architecture-check ../../.dispatch/architecture) || { tail -20 "$OUT/notes.log"; bad=1; }
  [ -z "${TWICE-}" ] || step twice $BZ test --noshow_progress --keep_going --nocache_test_results --runs_per_test=2 --test_output=errors $TWICE || { head -c 20000 "$OUT/twice.log"; bad=1; }
  [ -z "${TWICE-}" ] || grep -E '^//|^Executed|Stats over' "$OUT/twice.log"
  echo "== red $bad, $(date -u +%T)"; exit $bad
fi
(cd packages/envoy && step build go build ./...) || bad=1
for tags in "" testhooks testhooks,e2e testhooks,multiprocess natslive; do (cd packages/envoy && step "vet-${tags:-plain}" go vet -tags "$tags" ./...) || bad=1; done
[ -z "${INFRA-}" ] || { (cd packages/envoy/infra && step vet-infra go vet ./...) || bad=1; }
step gazelle $BZ run --noshow_progress //:gazelle || bad=1
git add -A; git diff --cached --quiet || { echo "== Gazelle changes the tree"; git diff --cached | tee "$OUT/gazelle.patch" | head -c 20000; [ -z "${RT_STORE-}" ] || "$RT_STORE" put "$OUT/gazelle.patch" gazelle.patch >/dev/null; git commit -qm gazelle; }
step checks $BZ test --noshow_progress --keep_going --test_output=errors //packages/envoy/checks/... || { grep -E 'FAILED|NO STATUS|TIMEOUT|^ERROR' "$OUT/checks.log" | head -30; bad=1; }
[ -z "${NOTES-}" ] || { (cd packages/envoy && step notes go run ./cmd/architecture-check ../../.dispatch/architecture) || { tail -20 "$OUT/notes.log"; bad=1; }; }
[ -z "${TESTS-}" ] || step tests $BZ test --noshow_progress --keep_going --test_output=errors $TESTS || { grep -E 'FAILED|NO STATUS|TIMEOUT|^ERROR' "$OUT/tests.log" | head -40; bad=1; }
[ -z "${TESTS-}" ] || grep -E '^//|^Executed' "$OUT/tests.log" | head -80
[ -z "${GOTESTS-}" ] || { (cd packages/envoy && step gotests bash -c "$GOTESTS"); [ $? = 0 ] || bad=1; tail -c 4000 "$OUT/gotests.log"; }
echo "== red $bad, $(date -u +%T)"; exit $bad
