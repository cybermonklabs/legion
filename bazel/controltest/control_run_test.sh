#!/usr/bin/env bash
set -euo pipefail

runner=${1:?control_run.sh path required}
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/control-run.XXXXXXXX")
trap 'rm -rf "$work"' EXIT

cat >"$work/fixture" <<'EOF'
#!/usr/bin/env bash
case "$1" in
  noop) printf '%s\n' '=== RUN   TestTarget'; exit 0 ;;
  unknown) printf '%s\n' '=== RUN   TestTargetOther' 'fixture fault'; exit 1 ;;
  other) printf '%s\n' '=== RUN   TestTarget' 'different failure'; exit 1 ;;
  hit) printf '%s\n' '=== RUN   TestTarget' 'fixture fault'; exit 1 ;;
  empty) exit 0 ;;
  timeout) printf '%s\n' '=== RUN   TestTarget' 'fixture fault'; exit 124 ;;
  name_only) printf '%s\n' '=== RUN   TestTarget' '    --- FAIL: TestTarget/fixture fault (0.00s)' 'different failure'; exit 1 ;;
esac
EOF
chmod +x "$work/fixture"

check() {
  local mode=$1 want_status=$2 want=$3 status=0
  bash "$runner" fixture '=== RUN   TestTarget' 'fixture fault' "$work/fixture" "$mode" >"$work/log" 2>&1 || status=$?
  if [[ $status != "$want_status" ]] || ! grep -Fxq "control fixture: $want" "$work/log"; then
    printf 'fixture %s: exit %s, want %s; want verdict %s\n' "$mode" "$status" "$want_status" "$want" >&2
    cat "$work/log" >&2
    exit 1
  fi
  printf 'fixture %s: %s\n' "$mode" "$want"
}

check noop 1 'the test passed against the mutant'
check unknown 1 'UNKNOWN: the run executed no test'
check other 1 'the test failed with another message'
check hit 0 'caught the expected failure'
check empty 1 'UNKNOWN: the run executed no test'
check timeout 1 'the test failed with another message'
check name_only 1 'the test failed with another message'
