#!/usr/bin/env bash
# Tests for the step of ci.yaml that selects the affected targets: the rule graphs that it saves for the
# inventory check, and a comparison base with a BUILD file that Bazel cannot load and the change repairs.
#
# Each case runs the step of the real workflow in a miniature repository. bazel and bazel-diff are
# stubs: bazel refuses a BUILD file with a repeated keyword argument, and bazel-diff hashes the
# text of each BUILD file. bazel/broken_base_test.py holds the stub's answers to the real Bazel's.
#
# Run from anywhere: .github/scripts/ci-select-affected.test.sh
# CI runs it as the Bazel test //:ci_select_affected_test.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repository=$script_dir/../..
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$repository/bazel/sh/test-lib.sh"

export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
trusted=$work/trusted
root=$work/root
bin=$work/bin
mkdir -p "$trusted/.github/scripts" "$trusted/bazel" "$bin" "$root"/{broken,healthy}
cp "$script_dir/ci-selection-inputs.py" "$trusted/.github/scripts/"
cp "$repository/bazel/bazel_patterns.py" "$trusted/bazel/"

python3 -B - "$script_dir/../workflows/ci.yaml" > "$work/step.sh" <<'PY'
import sys

import yaml

steps = yaml.safe_load(open(sys.argv[1]))["jobs"]["ci"]["steps"]
[step] = [step["run"] for step in steps if step.get("name") == "Select affected targets with bazel-diff"]
print(step)
PY

cat > "$bin/bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
events=/dev/null
for arg in "$@"; do
  [[ $arg != --build_event_json_file=* ]] || events=${arg#*=}
done
if [[ ${STUB_FAULT:-} == disk && $PWD == */base ]]; then
  echo 'ERROR: No space left on device' >&2
  exit 36
fi
for file in $(git ls-files -- '*BUILD.bazel'); do
  if ! python3 -c 'import sys; compile(open(sys.argv[1]).read(), *sys.argv[1:], "exec")' "$file" 2>/dev/null; then
    printf 'ERROR: package contains errors: %s\n' "${file%/*}" >&2
    {
      [[ ${STUB_FAULT:-} != fetch ]] ||
        echo '{"id":{"unconfiguredLabel":{"label":"//external:gone"}},"aborted":{"reason":"LOADING_FAILURE"}}'
      echo '{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"ANALYSIS_FAILURE","code":7}}}'
    } > "$events"
    exit 7
  fi
done
[[ " $* " != *' --output=streamed_jsonproto '* ]] || git rev-parse HEAD
STUB

cat > "$bin/bazel-diff" <<'STUB'
#!/usr/bin/env python3
import re
import subprocess
import sys
from pathlib import Path

mode, *args = sys.argv[1:]
flags = dict(zip(args, args[1:]))
if mode == "generate-hashes":
    tree = Path(flags["--workspacePath"])
    if subprocess.run([flags["--bazelPath"], "query", "//..."], cwd=tree).returncode:
        sys.exit("Error: Bazel query failed")
    Path(args[-1]).write_text("".join(
        f"//{file.parent.relative_to(tree)}:{rule[1]} {rule[0]!r}\n"
        for file in sorted(tree.glob("*/BUILD.bazel"))
        for rule in re.finditer(r'\w+\(\s*name = "(\w+)"[^)]*\)', file.read_text())
    ))
else:
    base, head = (set(Path(flags[flag]).read_text().splitlines()) for flag in ("--startingHashes", "--finalHashes"))
    Path(flags["--output"]).write_text("".join(f"{line.split()[0]}\n" for line in sorted(head - base)))
STUB
chmod +x "$bin/bazel" "$bin/bazel-diff"

commit() {
  git -C "$root" add -A
  git -C "$root" commit -q -m "$1"
  git -C "$root" rev-parse HEAD
}
git -C "$root" init -q
git -C "$root" config user.email test@example.com
git -C "$root" config user.name test
printf 'module(name = "fixture")\n' > "$root/MODULE.bazel"
printf '8.9.0\n' > "$root/.bazelversion"
printf 'go_test(\n    name = "steady",\n)\n' > "$root/healthy/BUILD.bazel"
printf 'go_test(\n    name = "twice",\n    tools = ["go"],\n    tools = ["go"],\n)\ngo_test(\n    name = "beside",\n)\n' \
  > "$root/broken/BUILD.bazel"
base=$(commit 'the base does not load')
sed -i 4d "$root/broken/BUILD.bazel"
repair=$(commit 'the change names the tools once')
printf 'go_test(\n    name = "added",\n)\n' >> "$root/healthy/BUILD.bazel"
later=$(commit 'a change on a base that loads')

select_affected() {
  local case=$1
  mkdir -p "$work/$case"
  : > "$work/$case/env"
  status=0
  output=$(cd "$root" && PATH="$bin:$PATH" STUB_FAULT="${2:-}" BAZEL="$bin/bazel" GITHUB_WORKSPACE="$trusted" \
    RUNNER_TEMP="$work/$case" GITHUB_ENV="$work/$case/env" LEGION_BASE_SHA="$from" TESTED_SHA="$to" \
    bash -e "$work/step.sh" 2>&1) || status=$?
  git -C "$root" worktree prune
}

saved_graph() {
  local file
  file=$(sed -n "s/^$1=//p" "$work/$2/env")
  [[ -z $file ]] || cat "$file"
}

echo "case: the base loads"
from=$repair to=$later
select_affected loads
check "the step passes" "$(is "$status" 0)"
check "it selects the added target" "$(is "$(cat "$work/loads/affected-targets.txt" 2>/dev/null)" //healthy:added)"
check "it saves the base's graph for the inventory check" "$(is "$(saved_graph LEGION_BASE_RULES loads)" "$repair")"
check "it saves the tested tree's graph" "$(is "$(saved_graph LEGION_TESTED_RULES loads)" "$later")"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: the change repairs a base that does not load"
git -C "$root" checkout -q --detach "$repair"
from=$base to=$repair
select_affected repair
check "the step passes" "$(is "$status" 0)"
check "it selects every target of the repaired package and no other" \
  "$(is "$(cat "$work/repair/affected-targets.txt" 2>/dev/null)" $'//broken:beside\n//broken:twice')"
check "a warning names the base and what it does not load" \
  "$(contains "$output" "::warning::The comparison base $base does not load //broken;")"
check "the tested tree keeps its files" "$(is "$(git -C "$root" status --porcelain)" "")"
check "it saves no graph of the emptied base" "$(is "$(saved_graph LEGION_BASE_RULES repair)" "")"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

for fault in disk fetch; do
  echo "case: the base is unread for another reason ($fault)"
  select_affected "$fault" "$fault"
  check "the step fails" "$(is "$([[ $status != 0 ]] && echo failed)" failed)"
  check "it records no complete selection" "$(is "$(<"$work/$fault/env")" "")"
  [[ $FAIL == 0 ]] || printf '%s\n' "$output"
done

summary "the selection step on a base that does not load"
