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

codex_login() {
  sed '/^\[\[ -t 0 \]\]/d; /^roster >/,$d' "$here/../scripts/smoke-codex-shared.sh" >"$watch/smoke.sh"
  CODEX_SMOKE_VERSION=1.0.0 bash "$watch/smoke.sh"
}

codex_config() {
  CODEX_SMOKE_CONFIG=$watch/given/token codex_login
}

prepare() {
  stand_in dispatch <<<''
  stand_in tmux <<<''
  stand_in codex <<'STANDIN'
case $* in
  --version) echo 'codex-cli 1.0.0' ;;
  'login status') exit 1 ;;
  login) printf '%s\n' "$sign_in" >"$CODEX_HOME/auth.json" ;;
esac
! grep -qsF -- "$sign_in" "${CODEX_HOME:-}"/{auth.json,config.toml} || echo signed >>"$watch/calls"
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

for run in codex_login codex_config; do count watched_run "$run" 200 folder "$run"; done
count no_memory
summary "no smoke keeps a sign-in in a saved folder"
