#!/usr/bin/env bash

set -euo pipefail

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

if ! declare -F usage >/dev/null; then
  usage() {
    cat >&2 <<'USAGE'
Usage: {BASELINE_SHA=<commit> | BASELINE_BINARY=<path>} [BASELINE_EXTRA_ENV=$'NAME=value\n...'] \
         LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<db>?sslmode=disable \
         bash e2e/acceptance/lib-baseline.sh --selftest
       (BASELINE_SHA is the commit of the release this branch lands after, and has no default:
       only the caller knows which release that is. BASELINE_BINARY, set instead, boots that
       prebuilt server and builds none. BASELINE_EXTRA_ENV is one NAME=value per line, given to
       every server. LEGION_WORKSPACE names the checkout the commit is read from; unset, this
       file's own. Sourced instead, it gives baseline_start, baseline_stop_server and baseline_stop)
USAGE
  }
fi

baseline_workspace=""
baseline_commit=""
baseline_binary=""
baseline_extra_env=()
baseline_work=""
baseline_database=""
baseline_database_url=""
baseline_database_owned=""
baseline_url=""
baseline_token=""
baseline_signin_key=""
baseline_pid=""
baseline_log=""
baseline_boot_pid=""
baseline_boot_url=""

readonly baseline_listen_limit=180

readonly -a baseline_harness_names=(
  DATABASE_URL DISPATCH_AGENT_TOKEN DISPATCH_DEV_SIGNIN DISPATCH_DEV_SIGNIN_SHARED_KEY
  DISPATCH_IDENTITY DISPATCH_INSECURE_COOKIE DISPATCH_LISTEN_FD DISPATCH_LISTEN_HOST
  DISPATCH_NATS_DISABLED DISPATCH_PORT DISPATCH_SERVER_URL DISPATCH_WEB_DIST ENVOY_URL HOME PATH
  TMPDIR XDG_CACHE_HOME XDG_CONFIG_HOME XDG_DATA_HOME
)

baseline_refuse() {
  printf 'lib-baseline.sh: %s\n' "$*" >&2
  usage
  exit 2
}

baseline_fail() {
  printf 'lib-baseline.sh: %s\n' "$*" >&2
  if [[ -n "$baseline_log" && -s "$baseline_log" ]]; then
    printf 'lib-baseline.sh: the last lines of %s:\n' "$baseline_log" >&2
    tail -n 20 "$baseline_log" >&2
  fi
  exit 1
}

baseline_psql() {
  local url="$1"
  shift
  (
    unset PGHOSTADDR
    exec psql "$url" -X -v ON_ERROR_STOP=1 "$@"
  )
}

baseline_dsn_for() {
  local name="$1" rest="$LEGION_TEST_PG_DSN" query=""
  case "$rest" in
    postgres://*/* | postgresql://*/*) ;;
    *) baseline_refuse "LEGION_TEST_PG_DSN must be a postgres:// or postgresql:// URL naming a database" ;;
  esac
  case "$rest" in
    *\?*)
      query="?${rest#*\?}"
      rest="${rest%%\?*}"
      ;;
  esac
  printf '%s/%s%s\n' "${rest%/*}" "$name" "$query"
}

baseline_applied_versions() {
  baseline_psql "$1" -tAc 'select version from schema_migrations' | LC_ALL=C sort ||
    baseline_fail "could not read schema_migrations"
}

baseline_compare_versions() {
  local missing added
  local -a versions
  missing="$(LC_ALL=C comm -23 <(printf '%s' "$1") <(printf '%s' "$2"))" || {
    printf 'comm could not compare the two lists of versions, which must be sorted as text\n'
    return 1
  }
  if [[ -n "$missing" ]]; then
    mapfile -t versions < <(printf '%s' "$missing")
    printf "baseline versions this branch's database lacks: %d\n" "${#versions[@]}"
    printf '  %s\n' "${versions[@]}"
    return 1
  fi
  added="$(LC_ALL=C comm -13 <(printf '%s' "$1") <(printf '%s' "$2"))" || {
    printf 'comm could not compare the two lists of versions, which must be sorted as text\n'
    return 1
  }
  if [[ -z "$added" ]]; then
    printf 'this branch added no migration over the baseline\n'
    return 0
  fi
  mapfile -t versions < <(printf '%s' "$added")
  printf 'versions this branch added over the baseline: %d\n' "${#versions[@]}"
  printf '  %s\n' "${versions[@]}"
}

baseline_require_sha_or_binary() {
  [[ -n "${BASELINE_SHA:-}" || -n "${BASELINE_BINARY:-}" ]] ||
    baseline_refuse "BASELINE_SHA is unset: set it to the commit of the release this branch" \
      "lands after (any revision this repository resolves to one), or set BASELINE_BINARY to a" \
      "server already built from it. It has no default: only the caller knows that release"
}

baseline_read_extra_env() {
  local line name reserved number=0
  baseline_extra_env=()
  [[ -n "${BASELINE_EXTRA_ENV:-}" ]] || return 0
  while IFS= read -r line; do
    number=$((number + 1))
    [[ "$line" =~ [^[:space:]] ]] || continue
    [[ "$line" == *=* ]] ||
      baseline_refuse "BASELINE_EXTRA_ENV line $number holds no '=':" \
        "each line is one NAME=value pair"
    name="${line%%=*}"
    [[ "$name" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] ||
      baseline_refuse "BASELINE_EXTRA_ENV line $number names '$name'," \
        "which is not a shell identifier ([A-Za-z_][A-Za-z0-9_]*)"
    for reserved in "${baseline_harness_names[@]}"; do
      [[ "$name" != "$reserved" ]] ||
        baseline_refuse "BASELINE_EXTRA_ENV line $number names $name," \
          "which the harness sets itself for every server it boots"
    done
    baseline_extra_env+=("$line")
  done <<<"$BASELINE_EXTRA_ENV"
}

# listening_addr LOG: prints the address the first listening line of LOG names, the line a Dispatch
# server writes once it serves, and fails where LOG holds none yet. The line is read by its fields
# (lib.sh's `line_fields`), its message `dispatch: listening` and its addr 127.0.0.1:<port>, in
# either form a build writes: slog's text line, as this tree's server writes it, or one JSON object
# of a build that writes its lines in that form. A JSON line still being written does not parse, so
# it is read on a later call.
listening_addr() {
  local addr
  addr="$(jq -Rrn "$entry_fields"'first(inputs | line_fields
    | select(.message == "dispatch: listening") | .addr | strings)' "$1" 2>/dev/null)" || return 1
  [[ -n "$addr" ]] || return 1
  printf '%s\n' "$addr"
}

baseline_boot() {
  local name="$1" binary="$2" database_url="$3"
  local held="$baseline_workspace/scripts/e2e/lib/held-port.py" held_python
  [[ -r "$held" ]] || baseline_fail "$held is missing: it holds the port each server here serves on"
  # shellcheck source-path=SCRIPTDIR source=../../../../scripts/e2e/lib/host-tools.sh
  . "$(dirname "${BASH_SOURCE[0]}")/../../../../scripts/e2e/lib/host-tools.sh"
  held_python=$(host_tool python3) || baseline_fail "python3 has no path of its own; host_tool said why above"
  baseline_log="$baseline_work/logs/$name.log"
  : >"$baseline_log" || baseline_fail "could not write $baseline_log"
  (
    set +x
    # shellcheck disable=SC2031 # this shell's own PATH, which lib.sh's subshell never changed
    local variable saved_path="$PATH"
    local -a exported
    mapfile -t exported < <(compgen -e)
    for variable in "${exported[@]}"; do
      unset "$variable" 2>/dev/null || true
    done
    # shellcheck disable=SC2031 # the PATH saved above, which lib.sh's subshell never changed
    export PATH="$saved_path"
    # shellcheck disable=SC2031 # the server's HOME, set here; lib.sh's subshell sets its own
    export HOME=/nonexistent
    export XDG_CACHE_HOME=/nonexistent
    export XDG_CONFIG_HOME=/nonexistent
    export XDG_DATA_HOME=/nonexistent
    # shellcheck disable=SC2030 # the server's TMPDIR is this run's own work directory; the shell
    # shellcheck disable=SC2031 # the server's TMPDIR, set here; lib.sh's subshell sets its own
    export TMPDIR="$baseline_work"
    # shellcheck disable=SC2030 # the server's DATABASE_URL is the database it serves; the shell
    export DATABASE_URL="$database_url"
    export DISPATCH_AGENT_TOKEN="$baseline_token"
    export DISPATCH_DEV_SIGNIN=1
    export DISPATCH_DEV_SIGNIN_SHARED_KEY="$baseline_signin_key"
    export DISPATCH_IDENTITY=cookie
    export DISPATCH_INSECURE_COOKIE=1
    export DISPATCH_LISTEN_HOST=127.0.0.1
    export DISPATCH_NATS_DISABLED=1
    export DISPATCH_WEB_DIST="$baseline_work/web-dist"
    export ENVOY_URL=http://127.0.0.1:1
    exec env "${baseline_extra_env[@]}" "$held_python" "$held" exec --fd-env DISPATCH_LISTEN_FD \
      --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
      -- "$binary"
  ) >>"$baseline_log" 2>&1 &
  baseline_boot_pid=$!
  baseline_boot_url=""
  local waited=0 addr=""
  while [[ "$waited" -lt "$baseline_listen_limit" ]]; do
    addr="$(listening_addr "$baseline_log")" && break
    kill -0 "$baseline_boot_pid" 2>/dev/null ||
      baseline_fail "the $name server exited before it listened"
    sleep 1
    waited=$((waited + 1))
  done
  [[ -n "$addr" ]] ||
    baseline_fail "the $name server did not report that it was listening within ${baseline_listen_limit}s"
  baseline_boot_url="http://$addr"
}

baseline_stop_pid() {
  local pid="${1:-}" waited=0
  [[ -n "$pid" ]] || return 0
  case "$pid" in
    *[!0-9]*) return 0 ;;
  esac
  kill -TERM "$pid" 2>/dev/null || return 0
  while [[ "$waited" -lt 50 ]]; do
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.2
    waited=$((waited + 1))
  done
  kill -KILL "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
}

baseline_stop_server() {
  baseline_stop_pid "$baseline_pid"
  baseline_pid=""
  baseline_url=""
}

baseline_drop_database() {
  local refusal
  if [[ -z "$baseline_database_owned" ]]; then
    baseline_database=""
    baseline_database_url=""
    return 0
  fi
  [[ -n "$baseline_database" ]] || return 0
  refusal="$(baseline_psql "$LEGION_TEST_PG_DSN" -q \
    -c "drop database if exists \"$baseline_database\" with (force)" 2>&1)" ||
    printf 'lib-baseline.sh: could not drop the database %s: %s\n' "$baseline_database" "$refusal" >&2
  baseline_database=""
  baseline_database_url=""
  baseline_database_owned=""
}

baseline_stop() {
  baseline_stop_server
  baseline_drop_database
  [[ -z "$baseline_work" ]] || rm -rf "$baseline_work"
  baseline_work=""
  baseline_log=""
  baseline_token=""
  baseline_signin_key=""
}

baseline_start() {
  # shellcheck disable=SC2031 # the run's own DATABASE_URL, which no server's subshell changes
  local given_database_url="${DATABASE_URL:-}" given_token="${DISPATCH_TOKEN:-}"
  local given_binary="${BASELINE_BINARY:-}" sha="${BASELINE_SHA:-}"
  baseline_require_sha_or_binary
  [[ -n "$given_database_url" ]] || require_env LEGION_TEST_PG_DSN
  if [[ -n "$given_binary" ]]; then
    require_commands env jq openssl psql python3 sleep
  else
    require_commands env git go jq openssl psql python3 sleep tar
  fi
  baseline_read_extra_env
  baseline_workspace="${LEGION_WORKSPACE:-}"
  if [[ -z "$baseline_workspace" ]]; then
    baseline_workspace="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../../.." && pwd)" ||
      baseline_refuse "could not find the checkout this file is part of; set LEGION_WORKSPACE"
  fi
  if [[ -n "$given_binary" ]]; then
    [[ -f "$given_binary" && -x "$given_binary" ]] ||
      baseline_refuse "BASELINE_BINARY '$given_binary' is not an executable file"
    case "$given_binary" in
      /*) baseline_binary="$given_binary" ;;
      *) baseline_binary="$PWD/$given_binary" ;;
    esac
    baseline_commit=""
  else
    git -C "$baseline_workspace" rev-parse --git-dir >/dev/null 2>&1 ||
      baseline_refuse "$baseline_workspace holds no git repository to read the commit out of"
    baseline_commit="$(git -C "$baseline_workspace" rev-parse --verify --quiet "${sha}^{commit}")" ||
      baseline_refuse "BASELINE_SHA '$sha' names no commit of $baseline_workspace"
  fi
  if [[ -n "$given_database_url" ]]; then
    baseline_database=""
    baseline_database_url="$given_database_url"
  else
    baseline_database="dispatch_baseline_$(date +%s)_$$"
    baseline_database_url="$(baseline_dsn_for "$baseline_database")"
  fi

  # shellcheck disable=SC2031 # this shell's own TMPDIR, which the subshell above never changed
  baseline_work="$(mktemp -d "${TMPDIR:-/tmp}/dispatch-baseline.XXXXXXXX")" ||
    baseline_fail "could not make a work directory under ${TMPDIR:-/tmp}"
  mkdir -p "$baseline_work/tree" "$baseline_work/bin" "$baseline_work/logs" "$baseline_work/web-dist" ||
    baseline_fail "could not make this run's directories under $baseline_work"
  if [[ -z "$given_binary" ]]; then
    git -C "$baseline_workspace" archive "$baseline_commit" | tar -x -C "$baseline_work/tree" ||
      baseline_fail "could not take the tree of $baseline_commit out of $baseline_workspace"
    go -C "$baseline_work/tree/packages/envoy" build -tags testhooks -ldflags "-X main.buildCommit=$baseline_commit" \
      -o "$baseline_work/bin/dispatch-baseline" ./cmd/dispatch ||
      baseline_fail "the ./cmd/dispatch of $baseline_commit did not build"
    baseline_binary="$baseline_work/bin/dispatch-baseline"
  fi

  if [[ -z "$given_database_url" ]]; then
    baseline_psql "$LEGION_TEST_PG_DSN" -q -c "create database \"$baseline_database\"" >/dev/null ||
      baseline_fail "could not create the database $baseline_database on the server LEGION_TEST_PG_DSN names"
    baseline_database_owned=1
  fi
  baseline_token="$given_token"
  if [[ -z "$baseline_token" ]]; then
    baseline_token="$(openssl rand -hex 24)" || baseline_fail "could not make an agent bearer"
  fi
  baseline_signin_key="$(openssl rand -hex 32)" || baseline_fail "could not make a dev sign-in key"

  baseline_boot baseline-server "$baseline_binary" "$baseline_database_url"
  baseline_pid="$baseline_boot_pid"
  baseline_url="$baseline_boot_url"
  if [[ -n "$baseline_commit" ]]; then
    printf 'baseline commit %s\n' "$baseline_commit"
  else
    printf 'baseline binary %s\n' "$baseline_binary"
  fi
  printf 'baseline database %s\n' "$baseline_database_url"
  printf 'baseline server %s\n' "$baseline_url"
}

if [[ "${BASH_SOURCE[0]}" != "$0" ]]; then
  return 0
fi

[[ "${1:-}" == "--selftest" && $# -eq 1 ]] || {
  printf 'lib-baseline.sh: --selftest is the one argument this script takes\n' >&2
  usage
  exit 2
}
baseline_require_sha_or_binary
require_commands comm git go sort

pass() { printf 'PASS: %s %s\n' "$1" "$2"; }
fail() {
  printf 'FAIL: %s %s: %s\n' "$1" "$2" "$3" >&2
  exit 1
}

refusal_status=0
refusal="$(
  unset BASELINE_SHA BASELINE_BINARY DATABASE_URL LEGION_TEST_PG_DSN
  baseline_start 2>&1 >/dev/null
)" || refusal_status=$?
refusal_line="${refusal%%$'\n'*}"
[[ "$refusal_status" -eq 2 ]] ||
  fail refusal "baseline_start with neither BASELINE_SHA nor BASELINE_BINARY exits 2" \
    "it exited $refusal_status, saying first: $refusal_line"
[[ "$refusal_line" == *BASELINE_SHA* ]] ||
  fail refusal "baseline_start with neither BASELINE_SHA nor BASELINE_BINARY names BASELINE_SHA" \
    "the first line it printed on stderr was: $refusal_line"
pass refusal \
  "baseline_start with neither BASELINE_SHA nor BASELINE_BINARY exits 2 and names BASELINE_SHA"

branch_pid=""
cleanup() {
  local code=$?
  trap - EXIT INT TERM
  baseline_stop_pid "$branch_pid"
  branch_pid=""
  baseline_stop
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

baseline_start

baseline_versions="$(baseline_applied_versions "$baseline_database_url")" ||
  fail baseline "read the versions in the baseline database's schema_migrations" "psql refused it"
mapfile -t baseline_version_list < <(printf '%s' "$baseline_versions")
baseline_count="${#baseline_version_list[@]}"
printf 'baseline schema_migrations holds %d versions\n' "$baseline_count"
[[ "$baseline_count" -gt 0 ]] ||
  fail baseline "the baseline server migrated its own database" "schema_migrations is empty"
if [[ -n "$baseline_commit" ]]; then
  baseline_booted="the server built from $baseline_commit"
else
  baseline_booted="the prebuilt server $baseline_binary"
fi
pass baseline "$baseline_booted migrated its own database: $baseline_count migrations applied"

baseline_stop_server

branch_commit="$(git -C "$baseline_workspace" rev-parse HEAD)" ||
  fail upgrade "read the commit this branch's server is stamped with" \
    "git rev-parse HEAD failed in $baseline_workspace"
go -C "$baseline_workspace/packages/envoy" build -tags testhooks -ldflags "-X main.buildCommit=$branch_commit" \
  -o "$baseline_work/bin/dispatch-branch" ./cmd/dispatch ||
  fail upgrade "build this branch's ./cmd/dispatch" "go build exited non-zero"
baseline_boot branch-server "$baseline_work/bin/dispatch-branch" "$baseline_database_url"
branch_pid="$baseline_boot_pid"
pass upgrade "this branch's server booted over the baseline's database at $baseline_boot_url"

branch_versions="$(baseline_applied_versions "$baseline_database_url")" ||
  fail upgrade "read the versions in the branch's schema_migrations" "psql refused it"
mapfile -t branch_version_list < <(printf '%s' "$branch_versions")
printf 'branch schema_migrations holds %d versions\n' "${#branch_version_list[@]}"

comparison="$(baseline_compare_versions "$baseline_versions" "$branch_versions")" ||
  fail upgrade "this branch's database holds every migration the baseline applied" "$comparison"
printf '%s\n' "$comparison"
pass upgrade "this branch's database holds every migration the baseline applied"
