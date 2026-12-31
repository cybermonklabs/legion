#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
script=$here/release-check-daemon-rollback.sh
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export LEGION_TEST_PG_DSN=postgres://replay.invalid/unused
export CHECKER_CALLS=$work/checker-calls
export RECORDED=packages/daemon/internal/store/migrations/20990101000000_recorded.up.sql
mkdir -p "$work/bin"
cat > "$work/bin/go" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [[ $# -ne 6 || $1 != -C || $3 != build || $4 != -o || $6 != ./packages/daemon/cmd/migration-rollback-check ]]; then
  echo "go stub: unexpected arguments: $*" >&2
  exit 2
fi
if [[ -n ${GO_BUILD_FAILS:-} ]]; then
  echo 'go stub: the build failed' >&2
  exit 1
fi
cat > "$5" <<'CHECKER'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$CHECKER_CALLS"
if [[ $1 == --records ]]; then
  if [[ $2 != --release ]]; then
    echo "candidate $2 is not a release of main, so the record is ignored"
    exit 0
  fi
  if [[ $(git ls-tree --full-tree "$3" -- "$RECORDED") == 100644\ blob\ * ]]; then
    exit 0
  fi
  echo "record names $RECORDED, which candidate $3 does not have as a regular file" >&2
  exit 1
fi
if [[ $1 == --replay && -n ${REPLAY_REFUSES:-} ]]; then
  echo 'Daemon rollback check: the previous release tests fail on the candidate-migrated schema' >&2
  exit 1
fi
CHECKER
chmod +x "$5"
SH
chmod +x "$work/bin/go"
export PATH=$work/bin:$PATH

repo=$work/repo
git init -q "$repo"
g() { git -C "$repo" -c user.name=test -c user.email=test@example.com -c commit.gpgsign=false -c core.hooksPath=/dev/null "$@"; }
mkdir -p "$repo/${RECORDED%/*}"
echo 'create table recorded (id integer);' > "$repo/$RECORDED"
g add -A
g commit -q -m 'release with the recorded migration'
g tag legion-v1.0.0

failures=0
no_verdict='Daemon rollback check gave no verdict: '
expect() {
  local name=$1 want_status=$2 want_output=$3 want_calls=$4 reserved=${5:-} status=0 candidate
  candidate=$(g rev-parse HEAD)
  : > "$CHECKER_CALLS"
  (cd "$repo" && bash "$script" 1.0.0 "$candidate" "$reserved") > "$work/output" 2>&1 || status=$?
  local calls=${want_calls//CANDIDATE/$candidate}
  if [[ $want_status == 0 && $status != 0 || $want_status != 0 && $status == 0 ]]; then
    printf 'FAIL %s: the wrapper exited %s, want %s\n%s\n' "$name" "$status" "$want_status" "$(<"$work/output")"
    failures=$((failures + 1))
  fi
  if [[ -n $want_output ]] && ! grep -qF -- "$want_output" "$work/output"; then
    printf 'FAIL %s: the output lacks %q\n%s\n' "$name" "$want_output" "$(<"$work/output")"
    failures=$((failures + 1))
  fi
  if grep -qF -- "$no_verdict" "$work/output"; then
    printf 'FAIL %s: the check gave a verdict, but the output says it gave none\n%s\n' "$name" "$(<"$work/output")"
    failures=$((failures + 1))
  fi
  if [[ $(<"$CHECKER_CALLS") != "$calls" ]]; then
    printf 'FAIL %s: the checker ran with\n%s\nwant\n%s\n' "$name" "$(<"$CHECKER_CALLS")" "$calls"
    failures=$((failures + 1))
  fi
}

g commit -q --allow-empty -m 'no new migration'
expect 'no new migration, the recorded file present' 0 'No new daemon migrations' '--records CANDIDATE'
g tag legion-v1.0.1
expect 'a release of main, no new migration, the recorded file present' 0 'No new daemon migrations' '--records --release CANDIDATE' legion-v1.0.1

g rm -q "$RECORDED"
g commit -q -m 'no new migration, the recorded file deleted'
expect 'a test image, no new migration, the recorded file deleted' 0 'No new daemon migrations' '--records CANDIDATE'
g tag legion-v1.0.2
expect 'a release of main, no new migration, the recorded file deleted' 1 'does not have as a regular file' '--records --release CANDIDATE' legion-v1.0.2

g switch -q --detach legion-v1.0.0
echo 'create table added (id integer);' > "$repo/${RECORDED%/*}/20990101000001_added.up.sql"
g add -A
g commit -q -m 'a new migration'
expect 'a new migration' 0 '' $'--records CANDIDATE\n--replay refs/tags/legion-v1.0.0 CANDIDATE'
g tag legion-v1.0.3
expect 'a release of main, a new migration' 0 '' $'--records --release CANDIDATE\n--replay refs/tags/legion-v1.0.0 CANDIDATE' legion-v1.0.3
REPLAY_REFUSES=1 expect 'a new migration that the replay refuses' 1 'fail on the candidate-migrated schema' \
  $'--records CANDIDATE\n--replay refs/tags/legion-v1.0.0 CANDIDATE'

expect_no_verdict() {
  local name=$1 reason=$2 status=0
  shift 2
  : > "$CHECKER_CALLS"
  (cd "$repo" && bash "$script" "$@") > "$work/output" 2>&1 || status=$?
  if [[ $status != 1 ]]; then
    printf 'FAIL %s: the wrapper exited %s, want 1\n%s\n' "$name" "$status" "$(<"$work/output")"
    failures=$((failures + 1))
  fi
  if ! grep -F -- "$no_verdict" "$work/output" | grep -v '^::error::' | grep -F -- "$reason" > /dev/null; then
    printf 'FAIL %s: the output lacks a line that starts %q and names %q\n%s\n' \
      "$name" "$no_verdict" "$reason" "$(<"$work/output")"
    failures=$((failures + 1))
  fi
  if ! grep -- "^::error::$no_verdict" "$work/output" | grep -F -- "$reason" > /dev/null; then
    printf 'FAIL %s: the output lacks an ::error:: annotation that says the check gave no verdict and names %q\n%s\n' \
      "$name" "$reason" "$(<"$work/output")"
    failures=$((failures + 1))
  fi
  if [[ -s $CHECKER_CALLS ]]; then
    printf 'FAIL %s: the checker ran with\n%s\n' "$name" "$(<"$CHECKER_CALLS")"
    failures=$((failures + 1))
  fi
}
head=$(g rev-parse HEAD)
expect_no_verdict 'a missing previous version' 'previous published Legion version'
expect_no_verdict 'an empty previous version' 'previous published Legion version' '' "$head" ''
expect_no_verdict 'an empty candidate' 'candidate commit' 1.0.0 '' ''
expect_no_verdict 'a candidate that is not a full commit id' '[[ $# -le 3 && $candidate =~' 1.0.0 main ''
expect_no_verdict 'a previous version that is not a version' '[[ $version =~' 1.0 "$head" ''
expect_no_verdict 'a checkout that is not the candidate' \
  'The daemon rollback check did not receive the selected image commit.' 1.0.0 "$(g rev-parse legion-v1.0.0)" ''
expect_no_verdict 'a reserved tag at another commit' "Reserved daemon tag legion-v1.0.2 is not at $head." \
  1.0.0 "$head" legion-v1.0.2
expect_no_verdict 'an image commit without the previous release' \
  "Image commit $head does not contain the published daemon release legion-v1.0.2" 1.0.2 "$head" ''
GO_BUILD_FAILS=1 expect_no_verdict 'a checker build that fails' 'go -C "$root" build -o' 1.0.0 "$head" ''

if ((failures > 0)); then
  echo "$failures failures"
  exit 1
fi
echo 'release-check-daemon-rollback.test.sh: every case passed'
