#!/usr/bin/env bash
# Tests for .github/scripts/pg-connection-ceiling.sh, the check that a CI Postgres service allows
# the connections a Dispatch test lane needs. The script holds that number (`suite`, which
# `--suite` prints), and this test holds it to the code: the connections program
# (//packages/envoy/internal/dispatch/store/cmd/connections), which prints
# testlimits.FullSizeServerConnections, must print the same number. The control is a copy of the
# script that holds one less, which the same comparison refuses by name.
#
# The service cases run the script beside this file from another directory, with stand-ins first
# on PATH that record every call: docker, which answers `docker exec <id> psql -U postgres -Atc
# <sql>` with STUB_RESERVED (3) for superuser_reserved_connections and STUB_ALLOWED for `show
# max_connections`; and bazel and go, which fail, so a script that built or ran the program fails
# each case that reaches it. A server that allows the number plus its superuser reserve passes and
# prints both; one that allows less fails, naming both numbers and the fix; a server that answers
# no number fails by name; and a call with no container id, or `--suite` with more, is a usage
# error.
#
# Run from anywhere, with the program built:
#   PG_CONNECTION_CEILING_PROGRAM=<the connections program> .github/scripts/pg-connection-ceiling.test.sh
# The Bazel target sets it to the program's rootpath.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tool="$script_dir/pg-connection-ceiling.sh"
program=${PG_CONNECTION_CEILING_PROGRAM:?PG_CONNECTION_CEILING_PROGRAM must name the connections program}
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin" "$work/elsewhere"

cat > "$work/bin/docker" <<'STUB'
#!/usr/bin/env bash
printf 'docker %s\n' "$*" >> "$STUB_LOG"
case "$*" in
  "exec c0ffee psql -U postgres -Atc select current_setting('superuser_reserved_connections')") echo "${STUB_RESERVED:-3}" ;;
  "exec c0ffee psql -U postgres -Atc show max_connections") echo "${STUB_ALLOWED:-1055}" ;;
  *) echo "stand-in docker: no answer for $*" >&2; exit 2 ;;
esac
STUB
for name in bazel go; do
  cat > "$work/bin/$name" <<STUB
#!/usr/bin/env bash
printf '$name %s\n' "\$*" >> "\$STUB_LOG"
echo "stand-in $name: the check runs no $name" >&2
exit 97
STUB
done
chmod +x "$work/bin/docker" "$work/bin/bazel" "$work/bin/go"

# check_ceiling [<argument>...]: runs the script from $work/elsewhere, its stdout in $out, stderr
# in $err, exit status in $status, and the stand-ins' calls in $calls.
check_ceiling() {
  : > "$work/calls"
  status=0
  out=$(cd "$work/elsewhere" && PATH="$work/bin:$PATH" STUB_LOG="$work/calls" bash "$tool" "$@" 2> "$work/err") || status=$?
  err=$(< "$work/err")
  calls=$(< "$work/calls")
}

# pin_problem <script>: why the number <script> holds is not the program's, or nothing.
pin_problem() {
  local held code
  held=$(bash "$1" --suite)
  code=$("$program")
  case $code in
    '' | *[!0-9]*)
      echo "the connections program printed '$code', which is no number"
      return 0
      ;;
  esac
  [ "$held" = "$code" ] ||
    echo "pg-connection-ceiling.sh holds suite=$held, and testlimits.FullSizeServerConnections is $code: set its line suite= to $code, and raise max_connections in postgres-service-settings.sh where $code plus the reserve exceeds it"
}

echo "case: the number the script holds is the one the connections program prints"
problem=$(pin_problem "$tool")
[ -z "$problem" ] || echo "  $problem"
check "the script's suite is testlimits.FullSizeServerConnections" "$(is "$problem" "")"
suite=$(bash "$tool" --suite)
check "--suite prints a number" "$(is "$([[ $suite =~ ^[1-9][0-9]*$ ]] && echo yes)" yes)"
# The control: a copy that holds one less is refused, naming both numbers and the line.
sed "s/^suite=$suite\$/suite=$((suite - 1))/" "$tool" > "$work/short.sh"
check "control: the copy holds one less" "$(is "$(bash "$work/short.sh" --suite)" "$((suite - 1))")"
check "control: the comparison refuses it, naming both numbers and the line" \
  "$(contains "$(pin_problem "$work/short.sh")" "holds suite=$((suite - 1)), and testlimits.FullSizeServerConnections is $suite: set its line suite= to $suite")"

want=$((suite + 3))
echo "case: a server that allows the lane's connections passes, with no bazel and no go"
STUB_ALLOWED=$((want + 2)) check_ceiling c0ffee
check "exits 0" "$(is "$status" 0)"
check "prints both numbers and what the server allows" \
  "$(is "$out" "pg-connection-ceiling: $suite connections the suite needs (testlimits.FullSizeServerConnections) + 3 reserved for superusers = $want; the service allows $((want + 2))")"
check "runs no bazel and no go" "$(is "$(grep -c -E '^(bazel|go) ' <<<"$calls" || true)" 0)"
check "asks the named container for its reserve and its max_connections" \
  "$(is "$(grep -c '^docker exec c0ffee psql' <<<"$calls" || true)" 2)"
STUB_ALLOWED=$want check_ceiling c0ffee
check "a server that allows exactly the number passes" "$(is "$status" 0)"
STUB_ALLOWED=$((want + 1)) STUB_RESERVED=5 check_ceiling c0ffee
check "a larger reserve raises the number the server must allow" "$(is "$status" 1)"

echo "case: a server that allows less fails, naming both numbers and the fix"
STUB_ALLOWED=$((want - 1)) check_ceiling c0ffee
check "exits 1" "$(is "$status" 1)"
check "names what it allows and what the lane needs" \
  "$(contains "$out" "the service allows $((want - 1)) connections, and this lane needs $want")"
check "runs no bazel and no go" "$(is "$(grep -c -E '^(bazel|go) ' <<<"$calls" || true)" 0)"

echo "case: a server that answers no number fails by name"
STUB_ALLOWED=off check_ceiling c0ffee
check "exits 1" "$(is "$status" 1)"
check "names the answer" "$(contains "$out" "the service answered 'off' for max_connections, which is no number")"

echo "case: usage errors"
check_ceiling
check "no container id exits non-zero" "$(is "$([ "$status" -ne 0 ] && echo yes)" yes)"
check "  and names the argument" "$(contains "$err" "the service container id")"
check "  and runs nothing" "$(is "$calls" "")"
check_ceiling --suite c0ffee
check "--suite with more exits 2" "$(is "$status" 2)"
check "  and runs nothing" "$(is "$calls" "")"

summary "pg-connection-ceiling.sh holds the number the connections program prints, asks the server alone with no bazel and no go, and fails by name on a short server or an unreadable number"
