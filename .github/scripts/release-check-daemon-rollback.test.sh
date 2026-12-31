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
cat > "$5" <<'CHECKER'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$CHECKER_CALLS"
if [[ $1 == --records ]]; then
  if [[ $2 != --release ]]; then
    echo "candidate $3 is not a release of main, so the record is ignored"
    exit 0
  fi
  status=0 regular='^100(644|755) blob '
  if [[ ! $(git ls-tree --full-tree "$4" -- "$RECORDED") =~ $regular ]]; then
    echo "record names $RECORDED, which candidate $4 does not have as a regular file: delete the record" >&2
    status=1
  fi
  if [[ $(git ls-tree --full-tree "$3" -- "$RECORDED") =~ $regular ]]; then
    echo "record names $RECORDED, which previous release $3 ($(git rev-parse --verify "$3^{commit}")) already has: delete the record" >&2
    status=1
  fi
  exit $status
fi
CHECKER
chmod +x "$5"
SH
chmod +x "$work/bin/go"
export PATH=$work/bin:$PATH

repo=$work/repo
git init -q "$repo"
g() { git -C "$repo" -c user.name=test -c user.email=test@example.com -c commit.gpgsign=false -c core.hooksPath=/dev/null "$@"; }
echo 'the release before the recorded migration' > "$repo/README"
g add -A
g commit -q -m 'release before the recorded migration'
g tag legion-v1.0.0
mkdir -p "$repo/${RECORDED%/*}"
echo 'create table recorded (id integer);' > "$repo/$RECORDED"
g add -A
g commit -q -m 'the recorded migration'

failures=0
expect() {
  local name=$1 version=$2 want_status=$3 want_output=$4 want_calls=$5 reserved=${6:-} status=0 candidate
  candidate=$(g rev-parse HEAD)
  : > "$CHECKER_CALLS"
  (cd "$repo" && bash "$script" "$version" "$candidate" "$reserved") > "$work/output" 2>&1 || status=$?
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

expect 'a new migration' 1.0.0 0 '' $'--records refs/tags/legion-v1.0.0 CANDIDATE\n--replay refs/tags/legion-v1.0.0 CANDIDATE'
g tag legion-v1.1.0
expect 'a release of main, a new migration' 1.0.0 0 '' \
  $'--records --release refs/tags/legion-v1.0.0 CANDIDATE\n--replay refs/tags/legion-v1.0.0 CANDIDATE' legion-v1.1.0

g commit -q --allow-empty -m 'no new migration'
expect 'a test image, no new migration, the recorded file released' 1.1.0 0 'No new daemon migrations' '--records refs/tags/legion-v1.1.0 CANDIDATE'
g tag legion-v1.1.1
expect 'a release of main, no new migration, the recorded file released' 1.1.0 1 \
  "which previous release refs/tags/legion-v1.1.0 ($(g rev-parse --verify 'legion-v1.1.0^{commit}')) already has" \
  '--records --release refs/tags/legion-v1.1.0 CANDIDATE' legion-v1.1.1

g rm -q "$RECORDED"
g commit -q -m 'no new migration, the recorded file deleted'
expect 'a test image, no new migration, the recorded file deleted' 1.1.0 0 'No new daemon migrations' '--records refs/tags/legion-v1.1.0 CANDIDATE'
g tag legion-v1.1.2
expect 'a release of main, no new migration, the recorded file deleted' 1.1.0 1 'does not have as a regular file' \
  '--records --release refs/tags/legion-v1.1.0 CANDIDATE' legion-v1.1.2

if ((failures > 0)); then
  echo "$failures failures"
  exit 1
fi
echo 'release-check-daemon-rollback.test.sh: every case passed'
