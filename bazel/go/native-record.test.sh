#!/usr/bin/env bash
# A native adapter's child records never stand in for the wrapper's own record. wrapper.sh runs
# the adapter with LEGION_GO_CASE_RECORD set to casecap/go-<the wrapper's pid>.jsonl and gives
# that record alone to the case cap checker, the real //bazel/casecap:check here. Each case
# leaves a complete child record, one case at the default cap, at the top of casecap beside the
# wrapper's record, as a child Go process of the adapter writes it. The test timing report reads
# every top casecap go-<n>.jsonl record of a passed attempt, so a wrapper that passed without a
# complete record of its own would let a missing or cut record through as a pass.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
wrapper=$script_dir/wrapper.sh
checker=${RUNFILES_DIR:-${TEST_SRCDIR:?}}/${NATIVE_RECORD_CHECKER:?}
[[ -x $checker ]] || { echo "missing case cap checker $checker" >&2; exit 1; }
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/native-record.XXXXXX")
trap 'rm -rf "$work"' EXIT
ln -s "$checker" "$work/check"
cat >"$work/adapter" <<'SH'
#!/usr/bin/env bash
set -eu
own=$LEGION_GO_CASE_RECORD
bash -c 'printf "%s\n" "{\"case\":\"TestChild\",\"status\":\"pass\",\"seconds\":60}" "{\"complete\":true}" \
  >"$1/go-$$.jsonl"; printf "%s\n" "$1/go-$$.jsonl"' child "$(dirname "$own")" >"$NATIVE_RECORD_CHILD"
[ "$(cat "$NATIVE_RECORD_CHILD")" != "$own" ] || exit 3
case $NATIVE_RECORD_MODE in
  missing) ;;
  open) printf '%s\n' '{"case":"TestOwn","status":"pass","seconds":1}' >"$own" ;;
  complete) printf '%s\n' '{"case":"TestOwn","status":"pass","seconds":1}' '{"complete":true}' >"$own" ;;
  over) printf '%s\n' '{"case":"TestOwn","status":"pass","seconds":61}' '{"complete":true}' >"$own" ;;
  *) exit 3 ;;
esac
SH
chmod +x "$work/adapter"

# run_case <mode> <want status: 0 or nonzero> <text the wrapper's stderr must hold, or "">
run_case() {
  local mode=$1 want=$2 text=$3 outputs status=0
  outputs=$work/$mode
  mkdir -p "$outputs/casecap"
  env -u LEGION_GO_CASE_ADAPTER -u TESTBRIDGE_TEST_ONLY -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX \
    NATIVE_RECORD_MODE="$mode" NATIVE_RECORD_CHILD="$work/$mode.child" \
    LEGION_CASE_CAPS=default LEGION_CASE_CAP_TARGET=//fixture:native_test LEGION_CASE_CAP_CHECK=check \
    LEGION_GO_CASE_RUNFILES="$work" TEST_UNDECLARED_OUTPUTS_DIR="$outputs" \
    "$wrapper" --native adapter /bin/true >"$work/$mode.out" 2>"$work/$mode.err" || status=$?
  local child
  child=$(cat "$work/$mode.child")
  if [[ $child != "$outputs"/casecap/go-*.jsonl || ! -s $child ]]; then
    echo "$mode: the adapter left no child record at the top of casecap ($child)" >&2
    exit 1
  fi
  if [[ $want == 0 && $status != 0 ]] || [[ $want != 0 && $status == 0 ]]; then
    echo "$mode: wrapper exited $status, want $want; its stderr:" >&2
    cat "$work/$mode.err" >&2
    exit 1
  fi
  if [[ -n $text ]] && ! grep -qF -- "$text" "$work/$mode.err"; then
    echo "$mode: wrapper stderr lacks \"$text\"; it holds:" >&2
    cat "$work/$mode.err" >&2
    exit 1
  fi
}

run_case missing nonzero 'cannot read records'
run_case open nonzero 'missing completion footer'
run_case over nonzero 'TestOwn"] took 61 s; cap 60 s'
run_case complete 0 ''
echo "native-record: a wrapper without a complete record of its own fails beside a complete child record"
