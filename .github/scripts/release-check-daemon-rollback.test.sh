#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
script=$here/release-check-daemon-rollback.sh
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
unset "${!GIT_@}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ATTR_NOSYSTEM=1
export HOME=$work XDG_CONFIG_HOME=$work/.config
export LEGION_TEST_PG_DSN=postgres://replay.invalid/unused
export CHECKER_CALLS=$work/checker-calls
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
if [[ $1 == --records && -n $CHECKER_REFUSAL ]]; then
  echo "$CHECKER_REFUSAL" >&2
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
echo 'the release before the new migration' > "$repo/README"
g add -A
g commit -q -m 'release before the new migration'
g tag legion-v1.0.0
migration=packages/daemon/internal/store/migrations/20990101000000_new.up.sql
mkdir -p "$repo/${migration%/*}"
echo 'create table new_table (id integer);' > "$repo/$migration"
g add -A
g commit -q -m 'a new migration'

refusal='the stub checker refuses the records'
failures=0
expect() {
  local name=$1 version=$2 want_status=$3 want_output=$4 want_calls=$5 reserved=${6:-} refuse=${7:-} status=0 candidate
  candidate=$(g rev-parse HEAD)
  : > "$CHECKER_CALLS"
  (cd "$repo" && CHECKER_REFUSAL=$refuse bash "$script" "$version" "$candidate" "$reserved") > "$work/output" 2>&1 || status=$?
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

expect 'a test image, a new migration' 1.0.0 0 '' $'--records refs/tags/legion-v1.0.0 CANDIDATE\n--replay refs/tags/legion-v1.0.0 CANDIDATE'
g tag legion-v1.1.0
expect 'a release of main, a new migration' 1.0.0 0 '' \
  $'--records --release refs/tags/legion-v1.0.0 CANDIDATE\n--replay refs/tags/legion-v1.0.0 CANDIDATE' legion-v1.1.0
expect 'a release of main whose records step refuses, a new migration' 1.0.0 1 "$refusal" \
  '--records --release refs/tags/legion-v1.0.0 CANDIDATE' legion-v1.1.0 "$refusal"

g commit -q --allow-empty -m 'no new migration'
expect 'a test image, no new migration' 1.1.0 0 'No new daemon migrations' '--records refs/tags/legion-v1.1.0 CANDIDATE'
expect 'a test image whose records step refuses, no new migration' 1.1.0 1 "$refusal" \
  '--records refs/tags/legion-v1.1.0 CANDIDATE' '' "$refusal"
g tag legion-v1.1.1
expect 'a release of main, no new migration' 1.1.0 0 'No new daemon migrations' \
  '--records --release refs/tags/legion-v1.1.0 CANDIDATE' legion-v1.1.1
expect 'a release of main whose records step refuses, no new migration' 1.1.0 1 "$refusal" \
  '--records --release refs/tags/legion-v1.1.0 CANDIDATE' legion-v1.1.1 "$refusal"

if ((failures > 0)); then
  echo "$failures failures"
  exit 1
fi
echo 'release-check-daemon-rollback.test.sh: every case passed'
