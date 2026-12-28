#!/usr/bin/env bash
set -euo pipefail

runfiles=${TEST_SRCDIR:?}
resolve() {
  local file=$runfiles/$1
  [[ -e $file ]] || { printf 'content-cutover-run: missing declared runfile %s\n' "$file" >&2; exit 1; }
  printf '%s\n' "$file"
}
builds=$(resolve "${CONTENT_CUTOVER_BUILDS:?}")
inner=$(resolve "${CONTENT_CUTOVER_INNER:?}")
fixture=$(resolve "${CONTENT_CUTOVER_FIXTURE:?}")
wrapper=$(resolve "${CONTENT_CUTOVER_WRAPPER:?}")
check=$(resolve "${CONTENT_CUTOVER_CHECK:?}")
head=$(<"$builds/HEAD_SHA")
base=$(<"$builds/BASELINE_SHA")
main=$(<"$builds/MAIN_SHA")
work=$(mktemp -d "${TEST_TMPDIR:?}/content-cutover.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/tmp" "$work/declared"
ln -s "$builds/base-dispatch" "$work/tmp/base-dispatch"
ln -s "$builds/head-dispatch" "$work/declared/head-dispatch"
export TMPDIR=$work/tmp HEAD_SHA=$head BASELINE_SHA=$base
export DISPATCH_TEST_DATABASE_URL=${LEGION_TEST_PG_DSN:?}
export DISPATCH_TEST_LAZY_TEMPLATES=1 GOMAXPROCS=2 GOMEMLIMIT=1536MiB
export EVIDENCE_DIR=${TEST_UNDECLARED_OUTPUTS_DIR:?}/content-cutover
export ENVOY_TEST_BINARIES
ENVOY_TEST_BINARIES=$(jq -nc --arg sha "$head" \
  '{command:"envoy-dispatch",binaries:[{flags:["-tags","testhooks","-ldflags",("-X main.buildCommit="+$sha)],path:"head-dispatch"}]}')
git init --quiet "$work/checkout"
printf '%s\n' "$builds/objects" > "$work/checkout/.git/objects/info/alternates"
git -C "$work/checkout" checkout --quiet --detach "$head"
git -C "$work/checkout" update-ref refs/remotes/origin/main "$main"
export CONTENT_CUTOVER_SOURCE_CHECKOUT=$work/checkout
export CONTENT_CUTOVER_BINARY_RUNFILES=$work/declared

# The path of a Unix socket holds 107 characters, which TEST_TMPDIR can take by itself.
sockets=$(mktemp -d /tmp/content-cutover.XXXXXX)
fixture_log=$TEST_UNDECLARED_OUTPUTS_DIR/content-cutover-fixture.log
(
  cd "$work/checkout/packages/envoy/internal/dispatch/api"
  # The fixture declares no data, so the checkout stands in for its runfiles tree.
  exec env -u TEST_TARGET -u RUNFILES_DIR TEST_SRCDIR="$work" TEST_WORKSPACE=checkout TMPDIR="$sockets" GO_TEST_WRAP=0 \
    DISPATCH_CONTENT_CUTOVER_FIXTURE_ENV_FILE="$work/fixture.env" \
    "$fixture" -test.run='^TestContentCutoverFixtureService$' -test.v -test.timeout="${TEST_TIMEOUT:?}s"
) > "$fixture_log" 2>&1 &
fixture_pid=$!
trap 'kill "$fixture_pid" 2>/dev/null || true; rm -rf -- "$work" "$sockets"' EXIT
until [[ -s $work/fixture.env ]]; do
  kill -0 "$fixture_pid" 2>/dev/null || { cat -- "$fixture_log" >&2; exit 1; }
  sleep 0.1
done
export "$(<"$work/fixture.env")"

status=0
"$wrapper" --check "$check" "$inner" -test.paniconexit0 -test.timeout="$((TEST_TIMEOUT - SECONDS - 5))s" "$@" || status=$?
kill "$fixture_pid" || true
if ! wait "$fixture_pid"; then
  cat -- "$fixture_log" >&2
  exit 1
fi
exit "$status"
