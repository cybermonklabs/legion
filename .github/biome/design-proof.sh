#!/usr/bin/env bash
set -euo pipefail
source_head=$1
fault_head=$2
main_base=$3
proof_head=$(git rev-parse HEAD)
git fetch --deepen=6 --no-tags origin "$proof_head"
[[ $(git rev-parse HEAD^) == "$fault_head" ]]
[[ $(git rev-parse "$fault_head^") == "$source_head" ]]
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
echo "ordinary Biome:"
node_modules/.bin/biome --version
echo "design Biome:"
design_biome=scripts/node_modules/@biomejs/biome/bin/biome
"$design_biome" --version
scratch=$(mktemp -d)
ready="$scratch/ready"
mkdir "$ready"

# Read the real PR shell step and the real Bazel wrapper arguments; do not recreate either command.
python3 - "$scratch" <<'PY'
from pathlib import Path
import re
import sys
scratch = Path(sys.argv[1])
workflow = Path('.github/workflows/ci.yaml').read_text()
assert '.github/scripts/edited-migrations-base.sh > "$RUNNER_TEMP/base.txt"' in workflow
unit = workflow.split('      - name: Check the whole tree with Biome\n', 1)[1].split('\n      - ', 1)[0]
body = unit.split('        run: |\n', 1)[1].split('\n\n', 1)[0]
assert body and '.github/scripts/check-biome-tree.sh --design' in body
(scratch / 'pr.sh').write_text('\n'.join(line[10:] for line in body.splitlines()) + '\n')
family = Path('.github/scripts/families/tree_checks.bzl').read_text()
unit = family.split('name = "check_biome_tree",', 1)[1].split('\n    )', 1)[0]
field = lambda name: re.findall(r'"([^"]+)"', re.search(rf'{name} = \[(.*?)\]', unit, re.S)[1])
assert field('env_inherit') == ['CI_COMPARISON_KIND', 'LEGION_BASE_SHA']
argv = ['.github/scripts/' + re.search(r'src = "([^"]+)"', unit)[1], *field('args')]
assert argv[-2:] == ['.github/scripts/check-biome-tree.sh', '--design']
(scratch / 'bazel-argv').write_text('\n'.join(argv) + '\n')
PY
mapfile -t bazel_argv < "$scratch/bazel-argv"

run() {
  local name=$1
  shift
  local status=0
  printf '\n=== %s ===\n' "$name"
  TIMEFORMAT='elapsed %3R s'
  time "$@" > "$scratch/$name.log" 2>&1 || status=$?
  cat "$scratch/$name.log"
  printf 'case=%s exit=%s\n' "$name" "$status"
  printf '%s\n' "$status" > "$scratch/$name.status"
}

# Run failures first so a miswired check cannot give a clean verdict on the fixtures.
run no-receipt env RUNNER_TEMP="$ready" bash -e "$scratch/pr.sh"
: > "$ready/base.txt"
run empty-receipt env RUNNER_TEMP="$ready" bash -e "$scratch/pr.sh"
printf '%040d\n' 1 > "$ready/base.txt"
run unavailable env RUNNER_TEMP="$ready" bash -e "$scratch/pr.sh"
run missing-env env -u LEGION_BASE_SHA -u CI_COMPARISON_KIND .github/scripts/check-biome-tree.sh --design

# Probe startup and rules directly first; an ordinary formatter issue cannot hide Grit output here.
run grammar "$design_biome" lint --config-path=biome.design.jsonc --only=plugin --colors=off --max-diagnostics=none --changed --since="$source_head" .
if [[ $(grep -c '× design/' "$scratch/grammar.log") != 20 ]] ||
  ! grep -q '^packages/proof-editor/src/design-proof.ts:3:' "$scratch/grammar.log" ||
  ! grep -q '^packages/proof-editor/src/design-proof.ts:4:' "$scratch/grammar.log"; then
  printf '%s\n' 'Design diagnostics did not reach the expected scratch boundaries; no whole-tree passes were attempted.' >&2
  exit 1
fi
printf '%s\n' "$source_head" > "$ready/base.txt"
printf 'PR comparison base receipt: %s\n' "$(cat "$ready/base.txt")"
run fault-pr env RUNNER_TEMP="$ready" bash -e "$scratch/pr.sh"
cp "$ready/base.txt" "$scratch/targets-base.txt"
printf 'Targets comparison base receipt: %s\n' "$(cat "$scratch/targets-base.txt")"
run fault-train env LEGION_BASE_SHA="$(cat "$scratch/targets-base.txt")" "${bazel_argv[@]}"

# The normal design configuration remains selected; only the grammar of one plugin is broken.
plugin=.github/biome/design/free-element-prop.grit
cp "$plugin" "$scratch/plugin"
printf 'language js\n\nno_such_biome_function()\n' > "$plugin"
printf 'Fault injected in %s:\n' "$plugin"
sha256sum "$scratch/plugin" "$plugin"
run broken-plugin env LEGION_BASE_SHA="$source_head" .github/scripts/check-biome-tree.sh --design
cp "$scratch/plugin" "$plugin"
cmp "$scratch/plugin" "$plugin"

sha256sum "$plugin"
printf '%s\n' "$fault_head" > "$scratch/targets-base.txt"
printf 'Clean targets comparison base receipt: %s\n' "$(cat "$scratch/targets-base.txt")"
run clean-train env LEGION_BASE_SHA="$(cat "$scratch/targets-base.txt")" "${bazel_argv[@]}"
git switch --detach "$source_head"
printf 'Source-only comparison base receipt: %s\n' "$main_base"
run no-files env LEGION_BASE_SHA="$main_base" "${bazel_argv[@]}"
run no-base env -u LEGION_BASE_SHA CI_COMPARISON_KIND=none "${bazel_argv[@]}"
run ordinary-regression bash .github/scripts/check-biome-tree.test.sh

git diff --name-status "$main_base" "$source_head"
git diff --name-only --diff-filter=AMR "$main_base" "$source_head" -- '*AGENTS.md' '*ARCHITECTURE.md' '*CLAUDE.md' '*SKILL.md'
git diff --numstat "$main_base" "$source_head" -- packages/dispatch/web/src/AGENTS.md
git diff --exit-code "$main_base" "$source_head" -- ARCHITECTURE.md

python3 - "$scratch" "$source_head" "$fault_head" "$main_base" <<'PY'
from collections import Counter
from pathlib import Path
import re
import sys
work, source, fault, main = Path(sys.argv[1]), *sys.argv[2:]
app = 'packages/dispatch/web/src/design-proof.tsx'
editor = 'packages/proof-editor/src/design-proof.ts'
css = 'packages/proof-editor/src/design-proof.css'
expected = Counter({(app, line, rule): 1 for line, rule in {
    7: 'native-control', 8: 'native-control', 9: 'native-control', 10: 'native-control',
    11: 'colour', 12: 'corner', 13: 'spacing', 14: 'type', 15: 'spacing',
    21: 'native-control', 28: 'free-element-prop', 29: 'free-element-prop', 30: 'free-element-prop',
}.items()})
expected.update({(editor, line, 'native-control'): 1 for line in [3, 4]})
expected.update({(css, line, rule): 1 for line, rule in {2: 'layer', 3: 'spacing', 4: 'corner', 5: 'colour', 6: 'type'}.items()})

def status(name):
    return int((work / f'{name}.status').read_text())

def log(name):
    return (work / f'{name}.log').read_text()

errors = []
def require(check, message):
    if not check:
        errors.append(message)

for name in ['no-receipt', 'empty-receipt', 'unavailable', 'missing-env']:
    require(status(name) == 2, f'{name} did not refuse with status 2')
require('quality-base' in log('no-receipt'), 'missing receipt diagnostic')
require('quality-base' in log('empty-receipt'), 'empty receipt diagnostic')
require('names no commit' in log('unavailable'), 'unavailable commit diagnostic')
require('requires LEGION_BASE_SHA' in log('missing-env'), 'missing base environment diagnostic')
for name in ['grammar', 'fault-pr', 'fault-train']:
    actual = Counter((file, int(line), rule) for file, line, rule in re.findall(
        r'^([^\s:]+):(\d+):\d+\s+[^\n]*\n(?:\s*\n)*[^\n]*design/([-\w]+):', log(name), re.M))
    require(status(name) == 1, f'{name}: expected ordinary design diagnostics and status 1, got {status(name)}')
    require(actual == expected, f'{name}: missing={expected - actual}; unexpected={actual - expected}')
    if name != 'grammar':
        require(f'design lint base={source}, files=6' in log(name), f'{name}: no canonical six-file receipt')
        require('Use the shared spacing scale: 4, 8, 12, 16, 24 or 32 px' in log(name), f'{name}: the padding diagnostic does not name the allowed scale')
require(status('broken-plugin') != 0 and 'Failed to compile the Grit plugin' in log('broken-plugin'), 'broken-plugin did not fail in the Grit compiler')
for name, base in [('no-files', main), ('no-base', 'none')]:
    require(status(name) == 0 and f'design lint not applicable (base={base}, files=0)' in log(name), f'{name}: no exact not-applicable receipt')
require(status('clean-train') == 0 and f'design lint base={fault}, files=3' in log('clean-train'), 'clean three-file receipt missing')
require(status('ordinary-regression') == 0, 'the existing ordinary checker tests failed')
print('judge errors:', *errors, sep='\n')
sys.exit(bool(errors))
PY
