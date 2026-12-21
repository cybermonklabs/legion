#!/usr/bin/env bash
# Tests for .github/scripts/pg-connection-ceiling.sh, the check that a CI Postgres service allows
# the connections a Dispatch test lane needs. The script holds no lane number: its room is the
# max_connections of postgres-service-settings.sh's command line less Postgres's default reserve
# of 3 (`--room` prints it). This test holds the code to the room: the connections program
# (//packages/envoy/internal/dispatch/store/cmd/connections), which prints
# testlimits.FullSizeServerConnections, must print a number at or below it. The control is a copy
# of the settings script whose ceiling leaves one connection too few, which the same comparison
# refuses by name.
#
# The service cases run the script beside this file from another directory, with stand-ins first
# on PATH that record every call: docker, which answers `docker exec <id> psql -U postgres -Atc
# <sql>` with STUB_RESERVED (3) for superuser_reserved_connections and STUB_ALLOWED (the settings'
# ceiling) for `show max_connections`; and bazel and go, which fail, so a script that built or ran
# the program fails each case that reaches it. A server that allows the room beyond its own reserve
# passes and prints each number; one that allows less, or reserves more, fails, naming them; a
# server that answers no number fails by name; and a call with no container id, or `--room` with
# more, is a usage error.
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

room=$(bash "$tool" --room)
ceiling=$((room + 3))

cat > "$work/bin/docker" <<'STUB'
#!/usr/bin/env bash
printf 'docker %s\n' "$*" >> "$STUB_LOG"
case "$*" in
  "exec c0ffee psql -U postgres -Atc select current_setting('superuser_reserved_connections')") echo "${STUB_RESERVED:-3}" ;;
  "exec c0ffee psql -U postgres -Atc show max_connections") echo "${STUB_ALLOWED:?}" ;;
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
  out=$(cd "$work/elsewhere" && PATH="$work/bin:$PATH" STUB_LOG="$work/calls" STUB_ALLOWED="${STUB_ALLOWED:-$ceiling}" \
    bash "$tool" "$@" 2> "$work/err") || status=$?
  err=$(< "$work/err")
  calls=$(< "$work/calls")
}

# room_problem <room>: why <room> leaves the code's connections no room, or nothing.
room_problem() {
  local code
  code=$("$program")
  case $code in
    '' | *[!0-9]*)
      echo "the connections program printed '$code', which is no number"
      return 0
      ;;
  esac
  [ "$code" -le "$1" ] ||
    echo "testlimits.FullSizeServerConnections is $code, and the settings leave $1 beyond the default reserve: raise max_connections in postgres-service-settings.sh to at least $((code + 3)), and every Postgres service's command: line with it"
}

echo "case: the settings leave room for the connections the code needs"
check "--room prints a number" "$(is "$([[ $room =~ ^[1-9][0-9]*$ ]] && echo yes)" yes)"
check "the room is postgres-service-settings.sh's max_connections less 3" \
  "$(contains "$(bash "$script_dir/postgres-service-settings.sh" --command)" "-c max_connections=$ceiling ")"
problem=$(room_problem "$room")
[ -z "$problem" ] || echo "  $problem"
check "testlimits.FullSizeServerConnections fits the room" "$(is "$problem" "")"
# The control: a settings copy whose ceiling leaves the code one connection short is refused,
# naming both numbers and the fix, through the script's own --room.
code=$("$program")
mkdir -p "$work/short"
sed "s/max_connections=$ceiling /max_connections=$((code + 2)) /" "$script_dir/postgres-service-settings.sh" > "$work/short/postgres-service-settings.sh"
cp "$tool" "$work/short/pg-connection-ceiling.sh"
short=$(bash "$work/short/pg-connection-ceiling.sh" --room)
check "control: the copy's room is one short" "$(is "$short" "$((code - 1))")"
check "control: the comparison refuses it, naming both numbers and the fix" \
  "$(contains "$(room_problem "$short")" "testlimits.FullSizeServerConnections is $code, and the settings leave $((code - 1)) beyond the default reserve: raise max_connections in postgres-service-settings.sh to at least $((code + 3))")"

echo "case: a server that allows the room beyond its reserve passes, with no bazel and no go"
STUB_ALLOWED=$((ceiling + 2)) check_ceiling c0ffee
check "exits 0" "$(is "$status" 0)"
check "prints each number" \
  "$(contains "$out" "pg-connection-ceiling: the service allows $((ceiling + 2)) with 3 reserved for superusers, $((ceiling - 1)) beyond the reserve; the settings' room is $ceiling less the default reserve of 3 = $room")"
check "runs no bazel and no go" "$(is "$(grep -c -E '^(bazel|go) ' <<<"$calls" || true)" 0)"
check "asks the named container for its reserve and its max_connections" \
  "$(is "$(grep -c '^docker exec c0ffee psql' <<<"$calls" || true)" 2)"
check_ceiling c0ffee
check "a server at the settings' ceiling with the default reserve passes" "$(is "$status" 0)"

echo "case: a server that allows less, or reserves more, fails, naming each number"
STUB_ALLOWED=$((ceiling - 1)) check_ceiling c0ffee
check "a smaller max_connections exits 1" "$(is "$status" 1)"
check "  and names what it allows and the room" \
  "$(contains "$out" "the service allows $((room - 1)) connections beyond its reserve ($((ceiling - 1)) with 3 reserved), and the lane needs the settings' room of $room")"
STUB_RESERVED=4 check_ceiling c0ffee
check "a larger reserve exits 1" "$(is "$status" 1)"
check "  and names it" "$(contains "$out" "($ceiling with 4 reserved)")"
check "runs no bazel and no go" "$(is "$(grep -c -E '^(bazel|go) ' <<<"$calls" || true)" 0)"

echo "case: a server that answers no number fails by name"
STUB_ALLOWED=off check_ceiling c0ffee
check "exits 1" "$(is "$status" 1)"
check "names the answer" "$(contains "$out" "the service's max_connections is 'off', which is no number")"
STUB_RESERVED=x check_ceiling c0ffee
check "an unreadable reserve exits 1" "$(is "$status" 1)"
check "  and names it" "$(contains "$out" "the service's superuser_reserved_connections is 'x', which is no number")"

echo "case: usage errors"
check_ceiling
check "no container id exits non-zero" "$(is "$([ "$status" -ne 0 ] && echo yes)" yes)"
check "  and names the argument" "$(contains "$err" "the service container id")"
check "  and runs nothing" "$(is "$calls" "")"
check_ceiling --room c0ffee
check "--room with more exits 2" "$(is "$status" 2)"
check "  and runs nothing" "$(is "$calls" "")"

summary "pg-connection-ceiling.sh holds a service to the settings' room, which holds testlimits.FullSizeServerConnections, asks the server alone with no bazel and no go, and fails by name on a short server, a larger reserve or an unreadable number"
