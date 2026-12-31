#!/usr/bin/env bash
# release-check-daemon-rollback.sh with the previous release named by its version, as the release
# job names it, or by its commit, as a rollback names the image it returns to, and with the record
# of the migrations the check accepts read before the replay.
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
previous=1.0.0
expect() {
  local name=$1 want_status=$2 want_output=$3 want_calls=$4 reserved=${5:-} status=0 candidate
  candidate=$(g rev-parse HEAD)
  : > "$CHECKER_CALLS"
  (cd "$repo" && bash "$script" "$previous" "$candidate" "$reserved") > "$work/output" 2>&1 || status=$?
  local calls=${want_calls//CANDIDATE/$candidate}
  if [[ $want_status == 0 && $status != 0 || $want_status != 0 && $status == 0 ]]; then
    printf 'FAIL %s: the wrapper exited %s, want %s\n%s\n' "$name" "$status" "$want_status" "$(<"$work/output")"
    failures=$((failures + 1))
  fi
  if [[ -n $want_output ]] && ! grep -qF -- "$want_output" "$work/output"; then
    printf 'FAIL %s: the output lacks %q\n%s\n' "$name" "$want_output" "$(<"$work/output")"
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

# The previous release named by its commit, as a rollback names the image it returns to.
released=$(g rev-parse 'legion-v1.0.0^{commit}')
aside=$(g rev-parse 'legion-v1.0.1^{commit}')
previous=$released
expect 'the previous release named by its commit' 0 '' $'--records CANDIDATE\n--replay '"$released"' CANDIDATE'
previous=${released^^}
expect 'the previous release named by its commit in upper case' 0 '' $'--records CANDIDATE\n--replay '"$released"' CANDIDATE'
previous=$aside
expect 'a previous commit that is not in the candidate history' 1 "does not contain the previous daemon release $aside" ''
previous=1.0.1
expect 'a previous version whose tag is not in the candidate history' 1 'Merge main into its branch' ''
previous=${released:0:12}
expect 'a short previous commit' 1 "The previous daemon release ${released:0:12} is neither" ''
previous=$(printf 'g%.0s' {1..40})
expect 'forty characters that are not hexadecimal' 1 '40-character commit' ''
previous=$(printf '%040d' 7)
expect 'forty hexadecimal digits that name no commit of the checkout' 1 'is not a commit of this checkout' ''
previous=$(g rev-parse HEAD)
g commit -q --allow-empty -m 'no new migration after the previous commit'
expect 'a previous commit with no new migration after it' 0 'No new daemon migrations' '--records CANDIDATE'
previous=0.0.0
expect 'no previous release' 0 'There is no previous published daemon release' ''

if ((failures > 0)); then
  echo "$failures failures"
  exit 1
fi
echo 'release-check-daemon-rollback.test.sh: every case passed'
