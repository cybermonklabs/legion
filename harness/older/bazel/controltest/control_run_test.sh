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
  both) printf '%s\n' '=== RUN   TestTarget' 'fixture fault' 'second fault'; exit 1 ;;
  empty) exit 0 ;;
  timeout) printf '%s\n' '=== RUN   TestTarget' 'fixture fault'; exit 124 ;;
  name_only) printf '%s\n' '=== RUN   TestTarget' '    --- FAIL: TestTarget/fixture fault (0.00s)' 'different failure'; exit 1 ;;
  # As a Go test binary writes them with -test.v=test2json: ^V frames, ^O and ^N enclose an error,
  # ^[ escapes a marker byte in the test's own output.
  framed_noop) printf '\026%s\n' '=== RUN   TestTarget' '--- PASS: TestTarget (0.00s)'; exit 0 ;;
  framed_unknown) printf '\026%s\n' '=== RUN   TestTargetOther'; printf '\017%s\016\n' '    x_test.go:1: fixture fault'; exit 1 ;;
  framed_other) printf '\026%s\n' '=== RUN   TestTarget'; printf '\017%s\016\n' '    x_test.go:1: different failure'; exit 1 ;;
  framed_hit) printf '\026%s\n' '=== RUN   TestTarget'; printf '\017%s\016\n' '    x_test.go:1: fixture fault'; printf '\026%s\n' '--- FAIL: TestTarget (0.00s)'; exit 1 ;;
  framed_split) printf '\026%s\n' '=== RUN   TestTarget'; printf '\017%s\n' '    x_test.go:1: fixture'; printf '%s\016\n' ' fault'; exit 1 ;;
  framed_escaped) printf '\026%s\n' '=== RUN   TestTarget'; printf '%s\n' 'fixture fa'$'\033\026''ult'; exit 1 ;;
  framed_run_text) printf '%s\n' $'\033\026''=== RUN   TestTarget' 'fixture fault'; exit 1 ;;
esac
EOF
chmod +x "$work/fixture"

check() {
  local mode=$1 want_status=$2 want=$3 message=${4:-fixture fault} status=0
  bash "$runner" fixture '=== RUN   TestTarget' "$message" "$work/fixture" "$mode" >"$work/log" 2>&1 || status=$?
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
check framed_noop 1 'the test passed against the mutant'
check framed_unknown 1 'UNKNOWN: the run executed no test'
check framed_other 1 'the test failed with another message'
check framed_hit 0 'caught the expected failure'
check framed_split 1 'the test failed with another message'
check framed_escaped 1 'the test failed with another message'
check framed_run_text 1 'UNKNOWN: the run executed no test'
check both 0 'caught the expected failure' $'fixture fault\nsecond fault'
check hit 1 'the test failed with another message' $'fixture fault\nsecond fault'
check both 1 'the test failed with another message' $'fixture fault\nthird fault'
