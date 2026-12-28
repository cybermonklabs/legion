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
export CONTENT_CUTOVER_API_FIXTURE_BINARY=$fixture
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

"$wrapper" --check "$check" "$inner" -test.paniconexit0 -test.timeout="$((${TEST_TIMEOUT:?} - SECONDS - 5))s" "$@"
