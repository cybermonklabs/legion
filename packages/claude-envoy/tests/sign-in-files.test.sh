#!/usr/bin/env bash
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
root=$(cd -- "$here/../../.." && pwd)
# shellcheck source=bazel/sh/test-lib.sh
. "$root/bazel/sh/test-lib.sh"
# shellcheck source=bazel/sh/sign-in-watch.sh
. "$root/bazel/sh/sign-in-watch.sh"
test_dir=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/sign-in-files.XXXXXXXX")
trap 'rm -rf -- "$test_dir"' EXIT

run_smoke() {
  sed "/^\[\[ -t 0 \]\]/d; $1" "$here/../scripts/smoke-codex-shared.sh" >"$watch/smoke.sh"
  cd "$watch/kept/work"
  CODEX_SMOKE_VERSION=1.0.0 bash "$watch/smoke.sh"
}

codex_login() { run_smoke "/^roster >/,\$d"; }

codex_unread_roster() { run_smoke ''; }

codex_unstopped_updater() { codex_login; }

codex_config() {
  CODEX_SMOKE_CONFIG=$watch/given/token codex_login
}

prepare() {
  stand_in dispatch <<<''
  stand_in tmux <<<''
  stand_in codex <<'STANDIN'
case $* in
  --version) echo 'codex-cli 1.0.0' ;;
  'plugin add '*)
    mkdir -p "$CODEX_HOME"/{secrets,shell_snapshots}
    tee "$CODEX_HOME"/{.credentials.json,secrets/gateway_oauth.json,shell_snapshots/1.sh} <<<"$sign_in" >/dev/null
    ;;
  'login status')
    if [[ $watch == */codex_unstopped_updater-* ]]; then
      mkdir -p "$CODEX_HOME/app-server-daemon"
      echo unreadable >"$CODEX_HOME/app-server-daemon/daemon-updater.pid"
    fi
    exit 1
    ;;
  login)
    rm -f "$CODEX_HOME/auth.json"
    printf '%s\n' "$sign_in" >"$CODEX_HOME/auth.json"
    ;;
esac
if [[ ${CODEX_HOME:-} == "$watch/kept/"* ]] && grep -qsF -- "$sign_in" "$CODEX_HOME"/{auth.json,config.toml}; then echo signed >>"$watch/calls"; fi
STANDIN
}

no_memory() (
  watch_sign_in "$test_dir/no-memory"
  prepare
  stand_in mktemp <<<"[[ \$* != *' /dev/shm'* ]] || exit 1; exec $(command -v mktemp) \"\$@\""
  status=0
  codex_login >"$watch/output" 2>&1 || status=$?
  FAIL=0
  check "codex-login, without a folder in /dev/shm: it ended as UNKNOWN" "$(is "$status" 2)"
  check "codex-login, without a folder in /dev/shm: Codex did not sign in" \
    "$(grep -qx signed "$watch/calls" && echo false || echo true)"
  exit "$FAIL"
)

earlier_runs() (
  watch_sign_in "$test_dir/earlier-runs"
  prepare
  eval "$(sed -n '/^process_start() {/,/^}/p' "$here/../scripts/smoke-codex-shared.sh")"
  namespace=$(readlink /proc/self/ns/pid)
  runs=/dev/shm/codex-smoke.${namespace//[^0-9]/}
  : &
  ended=$!
  wait "$ended"
  gone=$(mktemp -d "$runs.$ended.1.XXXXXX")
  reused=$(mktemp -d "$runs.$$.1.XXXXXX")
  live=$(mktemp -d "$runs.$$.$(process_start $$ test shell).XXXXXX")
  elsewhere=$(mktemp -d "/dev/shm/codex-smoke.0.$ended.1.XXXXXX")
  trap 'rm -rf -- "$gone" "$reused" "$live" "$elsewhere"' EXIT
  status=0
  codex_login >"$watch/output" 2>&1 || status=$?
  FAIL=0
  check "codex-login, beside earlier smokes: it ended well" "$(is "$status" 0)"
  check "codex-login, beside earlier smokes: it deleted the folder of each smoke that ended" \
    "$([ ! -e "$gone" ] && [ ! -e "$reused" ] && echo true || echo false)"
  check "codex-login, beside earlier smokes: it left the folder of a running smoke" "$([ -d "$live" ] && echo true || echo false)"
  check "codex-login, beside earlier smokes: it left a folder of another process namespace" \
    "$([ -d "$elsewhere" ] && echo true || echo false)"
  exit "$FAIL"
)

for run in codex_login codex_config; do count watched_run "$run" 200 folder "$run"; done
for run in codex_unread_roster codex_unstopped_updater; do count watched_run "$run" unusable folder "$run"; done
count no_memory
count earlier_runs
summary "no smoke keeps a sign-in in a saved folder"
