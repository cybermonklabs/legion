#!/usr/bin/env bash
# Tests for .github/scripts/pg-connection-ceiling.sh, the check that a CI Postgres service allows
# the connections a Dispatch test lane needs. It takes that number from Bazel, `bazel run
# --config=ci //packages/envoy/internal/dispatch/store/cmd/connections` from the checkout's root,
# and runs no go: a stand-in go first on PATH records each call and fails, so a script that ran
# `go run` for the number fails each case that reaches it. A server that allows the number plus
# its superuser reserve passes and prints both; one that allows less fails, naming both numbers
# and the fix; a failed `bazel run`, a program that prints no number and a server that answers no
# number each fail by name; and a call with no container id is a usage error.
#
# Each case runs the script beside this file from another directory, with stand-ins first on PATH
# that record every call: bazel, which answers that one `run` with STUB_SERVER (1000 by default)
# and exits STUB_BAZEL_EXIT (0 by default); docker, which answers `docker exec <id> psql -U postgres
# -Atc <sql>` with STUB_RESERVED (3) for superuser_reserved_connections and STUB_ALLOWED for `show
# max_connections`; and go.
#
# Run from anywhere: .github/scripts/pg-connection-ceiling.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tool="$script_dir/pg-connection-ceiling.sh"
root=$(cd "$script_dir/../.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin" "$work/elsewhere"

cat > "$work/bin/bazel" <<'STUB'
#!/usr/bin/env bash
printf 'bazel %s in %s\n' "$*" "$PWD" >> "$STUB_LOG"
[ "$*" = "run --config=ci //packages/envoy/internal/dispatch/store/cmd/connections" ] || {
  echo "stand-in bazel: no answer for $*" >&2
  exit 2
}
echo "INFO: Running command line: bazel-bin/packages/envoy/internal/dispatch/store/cmd/connections/connections_/connections" >&2
[ "${STUB_BAZEL_EXIT:-0}" = 0 ] || exit "$STUB_BAZEL_EXIT"
printf '%s\n' "${STUB_SERVER-1000}"
STUB
cat > "$work/bin/docker" <<'STUB'
#!/usr/bin/env bash
printf 'docker %s\n' "$*" >> "$STUB_LOG"
case "$*" in
  "exec c0ffee psql -U postgres -Atc select current_setting('superuser_reserved_connections')") echo "${STUB_RESERVED:-3}" ;;
  "exec c0ffee psql -U postgres -Atc show max_connections") echo "${STUB_ALLOWED:-1055}" ;;
  *) echo "stand-in docker: no answer for $*" >&2; exit 2 ;;
esac
STUB
cat > "$work/bin/go" <<'STUB'
#!/usr/bin/env bash
printf 'go %s\n' "$*" >> "$STUB_LOG"
echo "stand-in go: the check runs no go" >&2
exit 97
STUB
chmod +x "$work/bin/bazel" "$work/bin/docker" "$work/bin/go"

# check_ceiling [<container>]: runs the script from $work/elsewhere, its stdout in $out, stderr in
# $err, exit status in $status, and the stand-ins' calls in $calls.
check_ceiling() {
  : > "$work/calls"
  status=0
  out=$(cd "$work/elsewhere" && PATH="$work/bin:$PATH" STUB_LOG="$work/calls" bash "$tool" "$@" 2> "$work/err") || status=$?
  err=$(< "$work/err")
  calls=$(< "$work/calls")
}

echo "case: a server that allows the lane's connections passes, with the number from Bazel and no go"
check_ceiling c0ffee
check "exits 0" "$(is "$status" 0)"
check "prints both numbers and what the server allows" \
  "$(is "$out" "pg-connection-ceiling: 1000 connections the suite needs (testlimits.FullSizeServerConnections) + 3 reserved for superusers = 1003; the service allows 1055")"
check "takes the number from bazel run of the connections program, from the checkout's root" \
  "$(is "$(sed -n 1p <<<"$calls")" "bazel run --config=ci //packages/envoy/internal/dispatch/store/cmd/connections in $root")"
check "runs no go" "$(is "$(grep -c '^go ' <<<"$calls" || true)" 0)"
check "asks the named container for its reserve and its max_connections" \
  "$(is "$(grep -c '^docker exec c0ffee psql' <<<"$calls" || true)" 2)"
STUB_ALLOWED=1003 check_ceiling c0ffee
check "a server that allows exactly the number passes" "$(is "$status" 0)"

echo "case: a server that allows less fails, naming both numbers and the fix"
STUB_ALLOWED=1002 check_ceiling c0ffee
check "exits 1" "$(is "$status" 1)"
check "names what it allows and what the lane needs" \
  "$(contains "$out" "the service allows 1002 connections, and this lane needs 1003")"
check "runs no go" "$(is "$(grep -c '^go ' <<<"$calls" || true)" 0)"

echo "case: a failed bazel run fails by name, before docker is asked"
STUB_BAZEL_EXIT=1 check_ceiling c0ffee
check "exits 1" "$(is "$status" 1)"
check "names the build" \
  "$(contains "$out" "bazel run --config=ci //packages/envoy/internal/dispatch/store/cmd/connections failed")"
check "asks docker nothing" "$(is "$(grep -c '^docker ' <<<"$calls" || true)" 0)"
check "runs no go" "$(is "$(grep -c '^go ' <<<"$calls" || true)" 0)"

echo "case: a program that prints no number fails by name"
for printed in '' 'many' '10 20'; do
  STUB_SERVER=$printed check_ceiling c0ffee
  check "'$printed' exits 1" "$(is "$status" 1)"
  check "  names what it printed" "$(contains "$out" "printed '$printed', which is no number")"
done

echo "case: a server that answers no number fails by name"
STUB_ALLOWED=off check_ceiling c0ffee
check "exits 1" "$(is "$status" 1)"
check "names the answer" "$(contains "$out" "the service answered 'off' for max_connections, which is no number")"

echo "case: no container id is a usage error"
check_ceiling
check "exits non-zero" "$(is "$([ "$status" -ne 0 ] && echo yes)" yes)"
check "names the argument" "$(contains "$err" "the service container id")"
check "runs nothing" "$(is "$calls" "")"

summary "pg-connection-ceiling.sh takes the lane's number from Bazel's build of the connections program, runs no go, and fails by name on a short server or an unreadable number"
