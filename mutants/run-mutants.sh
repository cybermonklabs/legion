#!/usr/bin/env bash
# run-mutants.sh <shard> <shards>
#
# Plants each mutant patch of this shard alone and runs the one case its header names (layout:
# mutants/README.md). The patches of this directory, sorted by name (C collation), belong to shard
# k when their index mod <shards> is k. First, each distinct (# pkg, # run) of the shard runs once
# on the unplanted tree: each must pass, and must have run the named case, or the shard exits 3
# naming it. Then, for each patch: git apply, go test of its case, git apply -R. A mutant counts as
# CAUGHT only when the output holds "--- FAIL: <its top test>" and no build failure. One line per
# mutant: MUTANT <id> CAUGHT|SURVIVED|BUILD_FAILED|APPLY_FAILED. Exit 0 only when every mutant of
# the shard is CAUGHT; 1 when one is not; 2 on a usage or setup error; 3 when a control fails; 4
# when the tree cannot be put back to HEAD; 5 when the shard holds no patch (nothing was checked).
#
# Each go test runs with -timeout ${MUTANT_TEST_TIMEOUT:-20m}; a case that times out did not fail
# by its own assertion, so its mutant reads SURVIVED, with a line that names the timeout. The
# planted patch comes out after every mutant, a timed-out one included, and on SIGINT or SIGTERM,
# which also stop the running go test.
#
# Needs: go on PATH, DISPATCH_TEST_DATABASE_URL set, a checkout whose tracked files equal HEAD,
# this directory at <repository root>/mutants.
set -u
# Job control puts each go test in its own process group, so an interrupt can stop all of it.
set -m

usage() {
  echo "usage: run-mutants.sh <shard> <shards>  (0 <= shard < shards)" >&2
  exit 2
}
[ $# -eq 2 ] || usage
shard=$1
shards=$2
[[ $shard =~ ^[0-9]+$ && $shards =~ ^[1-9][0-9]*$ ]] || usage
[ "$shard" -lt "$shards" ] || usage

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P) || exit 2
root=$(cd "$here/.." && pwd -P) || exit 2
if ! top=$(git -C "$root" rev-parse --show-toplevel 2>/dev/null); then
  echo "run-mutants: $root is not in a git checkout" >&2
  exit 2
fi
if [ "$(cd "$top" && pwd -P)" != "$root" ]; then
  echo "run-mutants: $here is not <repository root>/mutants; the repository root is $top" >&2
  exit 2
fi
cd "$root" || exit 2
if ! command -v go >/dev/null; then
  echo "run-mutants: go is not on PATH" >&2
  exit 2
fi
if [ -z "${DISPATCH_TEST_DATABASE_URL:-}" ]; then
  echo "run-mutants: DISPATCH_TEST_DATABASE_URL is not set" >&2
  exit 2
fi
if ! git diff --quiet HEAD --; then
  echo "run-mutants: tracked files differ from HEAD before any mutant; it plants nothing onto them:" >&2
  git diff --stat HEAD -- >&2
  exit 2
fi
test_timeout=${MUTANT_TEST_TIMEOUT:-20m}
limit=()
if command -v timeout >/dev/null; then
  # A backstop for a build or a process that hangs past go test's own -timeout.
  limit=(timeout -k 60s 25m)
fi

# field <patch> <name>: the value of the patch's first "# <name>: " line.
field() {
  local line
  line=$(grep -m1 -- "^# $2: " "$1") || return 1
  printf '%s' "${line#"# $2: "}"
}

mapfile -t all < <(shopt -s nullglob; for p in "$here"/*.patch; do printf '%s\n' "$p"; done | LC_ALL=C sort)
mine=()
for i in "${!all[@]}"; do
  if [ $((i % shards)) -eq "$shard" ]; then
    mine+=("${all[$i]}")
  fi
done
echo "run-mutants: shard $shard of $shards: ${#mine[@]} of ${#all[@]} patches at $(git rev-parse HEAD)"
if [ "${#mine[@]}" -eq 0 ]; then
  echo "SHARD $shard/$shards: UNKNOWN: this shard holds no patch, so it checked nothing"
  exit 5
fi
for p in "${mine[@]}"; do
  run=$(field "$p" run) && pkg=$(field "$p" pkg) || {
    echo "run-mutants: $(basename "$p") has no '# run: ' or '# pkg: ' line" >&2
    exit 2
  }
  if [[ $run != ^Test* || $pkg != ./* ]]; then
    echo "run-mutants: $(basename "$p"): run '$run' or pkg '$pkg' is not a ^Test... regex and a ./ package" >&2
    exit 2
  fi
done

log=$(mktemp) || exit 2
planted=""
# putback takes the planted patch out and proves the tracked files are HEAD's again.
putback() {
  [ -n "$planted" ] || return 0
  local p=$planted
  planted=""
  if ! git apply -R "$p"; then
    echo "run-mutants: git apply -R $(basename "$p") failed; restoring its files from HEAD" >&2
    local touched=()
    mapfile -t touched < <(git apply --numstat "$p" | cut -f3)
    git checkout HEAD -- ${touched[@]+"${touched[@]}"}
  fi
  if ! git diff --quiet HEAD --; then
    echo "run-mutants: tracked files still differ from HEAD after taking $(basename "$p") out:" >&2
    git diff --stat HEAD -- >&2
    return 1
  fi
}
finish() {
  putback || echo "run-mutants: THE TREE IS NOT CLEAN" >&2
  rm -f "$log"
}
child=""
# stop ends the run on SIGINT or SIGTERM: it stops the go test's whole process group first, so
# the EXIT trap takes the planted patch out of a tree no test reads any more.
stop() {
  echo "run-mutants: interrupted" >&2
  if [ -n "$child" ]; then
    kill -TERM -- "-$child" 2>/dev/null
    wait "$child" 2>/dev/null
  fi
  exit 130
}
trap finish EXIT
trap stop INT TERM

# runcase <pkg> <run>: go test of the case, its output in $log; answers go test's exit code. It
# waits on a background job, as a trap runs at once only while the shell waits on one.
runcase() {
  (cd packages/envoy && exec ${limit[@]+"${limit[@]}"} go test -count=1 -timeout "$test_timeout" -v -run "$2" "$1") >"$log" 2>&1 &
  child=$!
  wait "$child"
  local rc=$?
  child=""
  return "$rc"
}
# names <run>: sets top and sub, the test and subtest names the run regex selects.
names() {
  top=${1%%/*}
  top=${top#^}
  top=${top%\$}
  sub=""
  if [[ $1 == */* ]]; then
    sub=${1#*/}
    sub=${sub#^}
    sub=${sub%\$}
  fi
}
show() {
  echo "----- $1 begin -----"
  cat "$log"
  echo "----- $1 end -----"
}

declare -A controlled=()
failed=0
for p in "${mine[@]}"; do
  pkg=$(field "$p" pkg)
  run=$(field "$p" run)
  key="$pkg $run"
  [ -z "${controlled[$key]:-}" ] || continue
  controlled[$key]=1
  names "$run"
  runcase "$pkg" "$run"
  rc=$?
  show "control $pkg $run"
  want="--- PASS: $top ("
  [ -z "$sub" ] || want="--- PASS: $top/$sub ("
  if [ "$rc" -eq 0 ] && grep -qF -- "$want" "$log"; then
    echo "CONTROL PASS $pkg $run"
  else
    echo "CONTROL FAIL $pkg $run (go test exit $rc; '$want' found: $(grep -cF -- "$want" "$log"))"
    failed=1
  fi
done
if [ "$failed" -ne 0 ]; then
  echo "SHARD $shard/$shards: a control failed on the unplanted tree; no mutant ran"
  exit 3
fi

caught=0
status=0
for p in "${mine[@]}"; do
  id=$(basename "$p" .patch)
  pkg=$(field "$p" pkg)
  run=$(field "$p" run)
  names "$run"
  if ! git apply --check "$p" >"$log" 2>&1; then
    show "mutant $id"
    echo "MUTANT $id APPLY_FAILED"
    status=1
    continue
  fi
  planted=$p
  if ! git apply "$p" >"$log" 2>&1; then
    putback || exit 4
    show "mutant $id"
    echo "MUTANT $id APPLY_FAILED"
    status=1
    continue
  fi
  runcase "$pkg" "$run"
  rc=$?
  putback || exit 4
  show "mutant $id ($pkg $run, go test exit $rc)"
  if grep -qF -- "panic: test timed out" "$log"; then
    echo "run-mutants: $id: the case ran past -timeout $test_timeout and failed by no assertion"
  fi
  if grep -qE -- '\[build failed\]|\[setup failed\]' "$log"; then
    result=BUILD_FAILED
  elif grep -qF -- "--- FAIL: $top (" "$log"; then
    result=CAUGHT
  else
    result=SURVIVED
  fi
  echo "MUTANT $id $result"
  if [ "$result" = CAUGHT ]; then
    caught=$((caught + 1))
  else
    status=1
  fi
done
echo "SHARD $shard/$shards: $caught of ${#mine[@]} mutants caught"
exit "$status"
