#!/usr/bin/env bash
set -euo pipefail

if (( $# > 1 )) || [[ $# == 1 && $1 != --list-added ]]; then
  printf 'usage: BASE=<base commit> bash %s [--list-added]\n' "$0" >&2
  exit 2
fi

base=${BASE:?BASE names no commit: set it to the base commit whose coverage list this run compares against}
cd "$(dirname "$0")/../.."
list=packages/daemon/internal/claudebridge/coverage-versions.json
test_names=(TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed TestALegionResumeKeepsTheRowsClaudeCodesLoaderWalks)
test_pattern="^($(IFS='|'; echo "${test_names[*]}"))\$"
work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/capture-coverage.XXXXXX")

if ! base_commit=$(git rev-parse --verify --quiet --end-of-options "$base^{commit}"); then
  echo "::error::the base commit $base is not in this checkout, so the releases this change adds to $list cannot be told"
  exit 1
fi
base_entry=$(git ls-tree "$base_commit" -- "$list")
if [[ -n $base_entry ]]; then
  git show "$base_commit:$list" >"$work/base.json"
else
  echo '{}' >"$work/base.json"
fi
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
if [[ ${1:-} == --list-added ]]; then
  [[ -z $added ]] || printf '%s\n' "$added"
  exit 0
fi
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
    -run "$test_pattern" -count=1 -timeout 35m -json >"$work/$version.json"
  go_status=$?
  set -e
  if python3 - "$work/$version.json" "$version" "$go_status" "${test_names[@]}" <<'PY'; then
import json
import sys

path, version, status, *names = sys.argv[1:]
status = int(status)
outcomes = dict.fromkeys(names)
with open(path, encoding="utf-8") as f:
    for line in f:
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            print(line, end="")
            continue
        if event.get("Output"):
            print(event["Output"], end="")
        name = event.get("Test")
        if name in outcomes and event.get("Action") in ("pass", "fail", "skip"):
            outcomes[name] = event["Action"]
failed = status != 0
if status:
    print(f"::error::Claude Code {version}: go test exited {status}")
for name, outcome in outcomes.items():
    if outcome == "pass":
        print(f"Claude Code {version}: {name} passed")
    else:
        print(f"::error::Claude Code {version}: {name} ended {outcome or 'without a result'} (go test exited {status}); "
              f"a release joins the coverage list only on a pass")
        failed = True
raise SystemExit(int(failed))
PY
    :
  else
    failed=1
  fi
  echo "::endgroup::"
done
exit "$failed"
