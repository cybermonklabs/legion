#!/usr/bin/env bash
# Test the CI password script with a fake docker. It checks the three SQL commands are
# passed together, in order, and that a failed exec or an unverified password fails the step.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

cat > "$work/docker" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$2" >> "$FAKE_DOCKER_LOG"
expected=(exec "$FAKE_CONTAINER" psql -U postgres -XqAt -w -v ON_ERROR_STOP=1
  -c 'set scram_iterations = 1'
  -c "alter role postgres password 'ci'"
  -c "select rolpassword like 'SCRAM-SHA-256\$1:%' from pg_authid where rolname = 'postgres'")
if [[ $# != "${#expected[@]}" ]]; then
  printf 'fake docker: expected %s arguments, got %s\n' "${#expected[@]}" "$#" >&2
  exit 2
fi
for arg in "${expected[@]}"; do
  if [[ $1 != "$arg" ]]; then
    printf 'fake docker: expected argument %q, got %q\n' "$arg" "$1" >&2
    exit 2
  fi
  shift
done
printf '%s\n' "$FAKE_RESPONSE"
exit "$FAKE_STATUS"
EOF
chmod +x "$work/docker"

run() {
  local response=$1 docker_status=$2
  shift 2
  : > "$work/docker.log"
  status=0
  out=$(PATH="$work:$PATH" FAKE_DOCKER_LOG="$work/docker.log" FAKE_CONTAINER="${1:-}" \
    FAKE_RESPONSE="$response" FAKE_STATUS="$docker_status" \
    "$script_dir/postgres-scram-one-iteration.sh" "$@" 2>&1) || status=$?
  calls=$(cat "$work/docker.log")
}

for container in c0ffee pg-stat-statements; do
  echo "case: $container confirms the stored password"
  run t 0 "$container"
  check 'exits 0' "$(is "$status" 0)"
  check 'reports t' "$(is "$out" "$container: postgres role has a one-iteration SCRAM-SHA-256 password: t")"
  check 'uses one psql session in the named container' "$(is "$calls" "$container")"
done

echo 'case: the server does not confirm the stored password'
run f 0 c0ffee
check 'exits 1' "$(is "$status" 1)"
check 'reports what it expected and what it read' "$(contains "$out" '^::error::c0ffee: .*expected t, got f')"
run '' 0 c0ffee
check 'an empty response exits 1' "$(is "$status" 1)"
check 'reports that no answer arrived' "$(contains "$out" '^::error::c0ffee: .*got no answer')"

echo 'case: docker exec fails'
run t 2 c0ffee
check 'exits 1, even if docker printed t' "$(is "$status" 1)"
check 'reports the failure and the container' "$(contains "$out" '^::error::c0ffee: could not set and verify')"

echo 'case: no container, an empty container name, or an extra argument'
for args in missing empty extra; do
  case $args in
    missing) run t 0 ;;
    empty) run t 0 '' ;;
    extra) run t 0 c0ffee 5433 ;;
  esac
  check "rejects $args" "$(is "$status" 1)"
  check 'prints usage' "$(contains "$out" '^::error::Usage: postgres-scram-one-iteration.sh <container id or name>$')"
  check 'does not call docker' "$(is "$calls" '')"
done

summary 'postgres-scram-one-iteration.sh'
