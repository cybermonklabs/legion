#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
run_script="$script_dir/capture-coverage-run.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

list=packages/daemon/internal/claudebridge/coverage-versions.json

mkdir -p "$work/bin"
cat >"$work/bin/bun" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
dir=$3
for platform in linux-x64 linux-arm64; do
  mkdir -p "$dir/node_modules/@anthropic-ai/claude-code-$platform"
  printf '#!/bin/sh\n' >"$dir/node_modules/@anthropic-ai/claude-code-$platform/claude"
  chmod +x "$dir/node_modules/@anthropic-ai/claude-code-$platform/claude"
done
echo "$*" >>"$FAKE_RECORD"
SH
cat >"$work/bin/go" <<'SH'
#!/usr/bin/env bash
echo "go $* claude=${LEGION_CAPTURE_COVERAGE_CLAUDE:-}" >>"$FAKE_RECORD"
for name in TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed TestALegionResumeKeepsTheRowsClaudeCodesLoaderWalks; do
  outcome=$FAKE_GO_OUTCOME
  if [[ $name == TestALegionResumeKeepsTheRowsClaudeCodesLoaderWalks ]]; then
    outcome=${FAKE_LOADER_OUTCOME:-$outcome}
  fi
  if [[ $outcome != missing ]]; then
    printf '{"Action":"output","Test":"%s","Output":"--- %s: %s\\n"}\n' "$name" "${outcome^^}" "$name"
    printf '{"Action":"%s","Test":"%s"}\n' "$outcome" "$name"
  fi
done
exit "${FAKE_GO_STATUS:-0}"
SH
chmod +x "$work/bin/bun" "$work/bin/go"

write_list() {
  local root=$1
  shift
  local entries=()
  for version in "$@"; do
    entries+=("\"$version\": { \"client_factory_calls\": 11 }")
  done
  local IFS=,
  printf '{%s}\n' "${entries[*]}" >"$root/$list"
}

fixture() {
  local root="$work/$1"
  shift
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/packages/daemon/internal/claudebridge"
  ln -s "$run_script" "$root/.github/scripts/capture-coverage-run.sh"
  git -C "$root" init -q
  git -C "$root" -c user.name=test -c user.email=test@example.invalid commit -q --allow-empty -m base
  if [ "$#" -gt 0 ]; then
    write_list "$root" "$@"
    git -C "$root" add "$list"
    git -C "$root" -c user.name=test -c user.email=test@example.invalid commit -q -m list
  fi
  echo "$root"
}

run() {
  local root=$1 base=$2
  shift 2
  set +e
  out=$(cd "$root" && PATH="$work/bin:$PATH" FAKE_RECORD="$root/record" RUNNER_TEMP="$root" BASE="$base" \
    ./.github/scripts/capture-coverage-run.sh "$@" 2>&1)
  status=$?
  set -e
  record=$(cat "$root/record" 2>/dev/null || true)
}

echo "case: CI can find added releases without installing or running them"
root=$(fixture list-added 2.1.310 2.1.311)
base=$(git -C "$root" rev-parse HEAD)
write_list "$root" 2.1.311 2.1.312
FAKE_GO_OUTCOME=fail run "$root" "$base" --list-added
check "exits 0" "$(is "$status" 0)"
check "prints only the added release" "$(is "$out" 2.1.312)"
check "does not invoke Bun or Go" "$(is "$record" "")"

echo "case: CI finds no added releases when a release is removed"
root=$(fixture list-no-additions 2.1.310 2.1.311)
base=$(git -C "$root" rev-parse HEAD)
write_list "$root" 2.1.311
FAKE_GO_OUTCOME=fail run "$root" "$base" --list-added
check "exits 0" "$(is "$status" 0)"
check "prints nothing" "$(is "$out" "")"
check "does not invoke Bun or Go" "$(is "$record" "")"

echo "case: an unknown option cannot start a native run"
root=$(fixture unknown-option 2.1.310)
base=$(git -C "$root" rev-parse HEAD)
write_list "$root" 2.1.310 2.1.311
FAKE_GO_OUTCOME=fail run "$root" "$base" --list-adde
check "exits 2" "$(is "$status" 2)"
check "does not invoke Bun or Go" "$(is "$record" "")"

echo "case: a change that adds a release runs the test against its binary"
root=$(fixture adds 2.1.310 2.1.311)
base=$(git -C "$root" rev-parse HEAD)
write_list "$root" 2.1.310 2.1.311 2.1.312
FAKE_GO_OUTCOME=pass run "$root" "$base"
check "exits 0" "$(is "$status" 0)"
check "installs the added release" "$(contains "$record" "add --cwd .*claude-code-2.1.312 --exact --no-save @anthropic-ai/claude-code@2.1.312")"
check "runs both named tests with the release's binary" \
  "$(contains "$record" "go -C packages/daemon test ./internal/claudebridge/ -run \^(TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed|TestALegionResumeKeepsTheRowsClaudeCodesLoaderWalks)\$ .* claude=.*claude-code-2.1.312/node_modules/@anthropic-ai/claude-code-linux-")"
check "runs no listed release again" "$(is "$(grep -c '^go ' <<<"$record")" 1)"
check "says the release passed" "$(contains "$out" "Claude Code 2.1.312: TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed passed")"
check "says the resumed-request test passed" "$(contains "$out" "Claude Code 2.1.312: TestALegionResumeKeepsTheRowsClaudeCodesLoaderWalks passed")"

for outcome in fail skip missing; do
  echo "case: control: capture passes but the resumed-request test ends $outcome"
  root=$(fixture "loader-$outcome" 2.1.310 2.1.311)
  base=$(git -C "$root" rev-parse HEAD)
  write_list "$root" 2.1.310 2.1.311 2.1.312
  FAKE_GO_OUTCOME=pass FAKE_LOADER_OUTCOME=$outcome run "$root" "$base"
  check "exits 1 for loader $outcome" "$(is "$status" 1)"
  check "names the missing loader pass" "$(contains "$out" "Claude Code 2.1.312: TestALegionResumeKeepsTheRowsClaudeCodesLoaderWalks ended")"
done

for outcome in fail skip missing; do
  echo "case: control: resumed request passes but the capture test ends $outcome"
  root=$(fixture "capture-$outcome" 2.1.310 2.1.311)
  base=$(git -C "$root" rev-parse HEAD)
  write_list "$root" 2.1.310 2.1.311 2.1.312
  FAKE_GO_OUTCOME=$outcome FAKE_LOADER_OUTCOME=pass run "$root" "$base"
  check "exits 1 for capture $outcome" "$(is "$status" 1)"
  check "names the missing capture pass" "$(contains "$out" "Claude Code 2.1.312: TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed ended")"
done

echo "case: control: the added release's test fails"
root=$(fixture fails 2.1.310 2.1.311)
base=$(git -C "$root" rev-parse HEAD)
write_list "$root" 2.1.310 2.1.311 2.1.312
FAKE_GO_OUTCOME=fail FAKE_GO_STATUS=1 run "$root" "$base"
check "exits 1" "$(is "$status" 1)"
check "names the release and the outcome" "$(contains "$out" "Claude Code 2.1.312: TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed ended fail")"

echo "case: control: the added release's test is skipped"
root=$(fixture skips 2.1.310 2.1.311)
base=$(git -C "$root" rev-parse HEAD)
write_list "$root" 2.1.310 2.1.311 2.1.312
FAKE_GO_OUTCOME=skip run "$root" "$base"
check "exits 1" "$(is "$status" 1)"
check "says a skip is no pass" "$(contains "$out" "ended skip (go test exited 0); a release joins the coverage list only on a pass")"

echo "case: control: go test fails after the test's pass"
root=$(fixture go-fails 2.1.310 2.1.311)
base=$(git -C "$root" rev-parse HEAD)
write_list "$root" 2.1.310 2.1.311 2.1.312
FAKE_GO_OUTCOME=pass FAKE_GO_STATUS=2 run "$root" "$base"
check "exits 1" "$(is "$status" 1)"

echo "case: a change that adds no release runs nothing"
root=$(fixture none 2.1.310 2.1.311)
base=$(git -C "$root" rev-parse HEAD)
FAKE_GO_OUTCOME=fail run "$root" "$base"
check "exits 0" "$(is "$status" 0)"
check "says why" "$(contains "$out" "this change adds no release to $list, so no coverage run is due")"
check "runs no test" "$(is "$record" "")"

echo "case: a list the base does not hold: every release is added"
root=$(fixture new-list)
base=$(git -C "$root" rev-parse HEAD)
write_list "$root" 2.1.310 2.1.311
FAKE_GO_OUTCOME=pass run "$root" "$base"
check "exits 0" "$(is "$status" 0)"
check "runs each release" "$(is "$(grep -c '^go ' <<<"$record")" 2)"

echo "case: a base this checkout does not hold"
root=$(fixture no-base 2.1.310 2.1.311)
FAKE_GO_OUTCOME=pass run "$root" 0123456789abcdef0123456789abcdef01234567
check "exits 1" "$(is "$status" 1)"
check "says the base is missing" "$(contains "$out" "is not in this checkout")"

echo "case: a base that names a list whose blob Git cannot read"
root=$(fixture missing-blob 2.1.310)
base=$(git -C "$root" rev-parse HEAD)
blob=$(git -C "$root" rev-parse "$base:$list")
rm "$root/.git/objects/${blob:0:2}/${blob:2}"
write_list "$root" 2.1.310 2.1.311
FAKE_GO_OUTCOME=pass run "$root" "$base" --list-added
check "fails to read the list" "$(is "$status" 128)"
check "does not invoke Bun or Go" "$(is "$record" "")"

echo "case: a run with no base"
root=$(fixture unset-base 2.1.310 2.1.311)
set +e
out=$(cd "$root" && env -u BASE PATH="$work/bin:$PATH" FAKE_RECORD="$root/record" RUNNER_TEMP="$root" \
  ./.github/scripts/capture-coverage-run.sh 2>&1)
status=$?
set -e
check "fails" "$(is "$status" 1)"
check "names BASE and what it must name" "$(contains "$out" "BASE names no commit: set it to the base commit")"

echo "case: the committed list: the run reads every release it holds"
root=$(fixture committed)
base=$(git -C "$root" rev-parse HEAD)
cp "$script_dir/../../$list" "$root/$list"
listed=$(python3 -c 'import json, sys; print(len(json.load(open(sys.argv[1]))))' "$root/$list")
FAKE_GO_OUTCOME=pass run "$root" "$base"
check "exits 0" "$(is "$status" 0)"
check "runs each of the $listed committed releases" "$(is "$(grep -c '^go ' <<<"$record")" "$listed")"

summary "capture-coverage-run.sh"
