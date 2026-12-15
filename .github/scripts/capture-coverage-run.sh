#!/usr/bin/env bash
# The Claude Code coverage run (.github/ci-notes/ci-job-test-x86_64.md#the-claude-code-coverage-run): for
# each Claude Code release this change adds to the bridge's coverage list
# (packages/daemon/internal/claudebridge/coverage-versions.json, read at HEAD and at BASE), install
# that release and run the coverage test against its own binary,
# TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed. The test scans the
# binary's direct client-factory calls against the count the list gives and drives each known
# model caller through the bridge's capture. A release passes only on that test's own pass
# event: a skip, which is what the test does without a binary, fails here like a failure.
# A change that adds no release runs nothing and passes.
#
# Run in the checkout: BASE=<commit> .github/scripts/capture-coverage-run.sh, where BASE is the
# commit the change is measured against. Its Bazel target (//.github/scripts:capture_coverage_run)
# runs it through .github/scripts/with-legion-base.sh, which sets BASE from LEGION_BASE_SHA.
# Installs under $RUNNER_TEMP (or TMPDIR) with bun, and runs go from packages/daemon.
set -euo pipefail

base=${BASE:?BASE names no commit: run this through .github/scripts/with-legion-base.sh, which sets it from LEGION_BASE_SHA}
cd "$(dirname "$0")/../.."
list=packages/daemon/internal/claudebridge/coverage-versions.json
test_name=TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed
work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/capture-coverage.XXXXXX")

if ! git cat-file -e "$base^{commit}" 2>/dev/null; then
  echo "::error::the base commit $base is not in this checkout, so the releases this change adds to $list cannot be told"
  exit 1
fi
git show "$base:$list" >"$work/base.json" 2>/dev/null || echo '{}' >"$work/base.json"
added=$(python3 - "$list" "$work/base.json" <<'PY'
import json
import sys

def releases(path):
    with open(path, encoding="utf-8") as f:
        listed = json.load(f)
    if not isinstance(listed, dict):
        raise SystemExit(f"::error file={path}::{path} is not a JSON object of releases")
    return set(listed)

print(" ".join(sorted(releases(sys.argv[1]) - releases(sys.argv[2]))))
PY
)
if [ -z "$added" ]; then
  echo "this change adds no release to $list, so no coverage run is due"
  exit 0
fi

case $(uname -m) in
  x86_64) platform=linux-x64 ;;
  aarch64) platform=linux-arm64 ;;
  *) echo "::error::no Claude Code platform package for $(uname -m)"; exit 1 ;;
esac

failed=0
for version in $added; do
  echo "::group::coverage run of Claude Code $version"
  dir="$work/claude-code-$version"
  mkdir -p "$dir"
  bun add --cwd "$dir" --exact --no-save "@anthropic-ai/claude-code@$version"
  binary="$dir/node_modules/@anthropic-ai/claude-code-$platform/claude"
  if [ ! -x "$binary" ]; then
    echo "::error::installing @anthropic-ai/claude-code@$version left no $platform binary at $binary"
    failed=1
    echo "::endgroup::"
    continue
  fi
  set +e
  LEGION_CAPTURE_COVERAGE_CLAUDE=$binary go -C packages/daemon test ./internal/claudebridge/ \
    -run "^$test_name\$" -count=1 -timeout 35m -json >"$work/$version.json"
  go_status=$?
  set -e
  if python3 - "$work/$version.json" "$test_name" "$version" "$go_status" <<'PY'; then
import json
import sys

path, name, version, status = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4])
outcome = None
with open(path, encoding="utf-8") as f:
    for line in f:
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            print(line, end="")
            continue
        if event.get("Output"):
            print(event["Output"], end="")
        if event.get("Test") == name and event.get("Action") in ("pass", "fail", "skip"):
            outcome = event["Action"]
if outcome == "pass" and status == 0:
    print(f"Claude Code {version}: {name} passed")
    raise SystemExit(0)
print(f"::error::Claude Code {version}: {name} ended {outcome or 'without a result'} (go test exited {status}); "
      f"a release joins the coverage list only on a pass")
raise SystemExit(1)
PY
    :
  else
    failed=1
  fi
  echo "::endgroup::"
done
exit "$failed"
