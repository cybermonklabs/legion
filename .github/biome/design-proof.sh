#!/usr/bin/env bash
set -euo pipefail
source_head=$1
fault_head=$2
main_base=$3
mode=${4:?red, probe, or exact}
[[ $mode == red || $mode == probe || $mode == exact ]]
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

# Probe the actual isolated checker first so ordinary formatting cannot hide Grit output.
design=("$design_biome" lint --config-path=biome.design.jsonc --only=plugin --colors=off --max-diagnostics=none --changed)
run grammar "${design[@]}" --since="$source_head" .
run clean-grammar "${design[@]}" --since="$fault_head" .
if [[ $mode == red ]]; then
  run fixture-format node_modules/.bin/biome format --colors=off --max-diagnostics=none \
    packages/dispatch/web/src/design-review-{fault,clean}.tsx \
    packages/proof-editor/src/design-review-{fault,clean}.{ts,css}
else
  run narrow-ordinary node_modules/.bin/biome check --skip=plugin --colors=off --max-diagnostics=none \
    .github/biome/design/{native-control,literal-style,literal-css}.grit \
    packages/dispatch/web/src/design-review-{fault,clean}.tsx \
    packages/proof-editor/src/design-review-{fault,clean}.{ts,css}
fi

if [[ $mode == exact ]]; then
  if [[ $(cat "$scratch/grammar.status") != 1 ||
    $(grep -c '× design/' "$scratch/grammar.log") != 38 ||
    $(cat "$scratch/clean-grammar.status") != 0 ||
    $(cat "$scratch/narrow-ordinary.status") != 0 ]]; then
    printf '%s\n' 'Preflight failed: no whole-tree passes were attempted.' >&2
    if grep -q 'Failed to compile the Grit plugin' "$scratch/grammar.log"; then
      for plugin in .github/biome/design/{native-control,literal-style,literal-css}.grit; do
        node -e 'const fs=require("fs"); const c=JSON.parse(fs.readFileSync("biome.design.jsonc")); c.plugins=["./"+process.argv[1]]; fs.writeFileSync("proof-single.jsonc", JSON.stringify(c));' "$plugin"
        run "${plugin##*/}-grammar" "$design_biome" lint --config-path=proof-single.jsonc --only=plugin \
          --verbose --colors=off --max-diagnostics=none --changed --since="$source_head" .
      done
    fi
    exit 1
  fi
  run no-receipt env RUNNER_TEMP="$ready" bash -e "$scratch/pr.sh"
  : > "$ready/base.txt"
  run empty-receipt env RUNNER_TEMP="$ready" bash -e "$scratch/pr.sh"
  printf '%040d\n' 1 > "$ready/base.txt"
  run unavailable env RUNNER_TEMP="$ready" bash -e "$scratch/pr.sh"
  run missing-env env -u LEGION_BASE_SHA -u CI_COMPARISON_KIND .github/scripts/check-biome-tree.sh --design
  printf '%s\n' "$source_head" > "$ready/base.txt"
  printf 'PR comparison base receipt: %s\n' "$source_head"
  run fault-pr env RUNNER_TEMP="$ready" bash -e "$scratch/pr.sh"
  printf 'Targets comparison base receipt: %s\n' "$source_head"
  run fault-train env LEGION_BASE_SHA="$source_head" "${bazel_argv[@]}"

  plugin=.github/biome/design/free-element-prop.grit
  cp "$plugin" "$scratch/plugin"
  printf 'language js\n\nno_such_biome_function()\n' > "$plugin"
  sha256sum "$scratch/plugin" "$plugin"
  run broken-plugin env LEGION_BASE_SHA="$source_head" .github/scripts/check-biome-tree.sh --design
  cp "$scratch/plugin" "$plugin"
  cmp "$scratch/plugin" "$plugin"
  sha256sum "$plugin"

  printf 'Clean targets comparison base receipt: %s\n' "$fault_head"
  run clean-train env LEGION_BASE_SHA="$fault_head" "${bazel_argv[@]}"
  git switch --detach "$source_head"
  printf 'Source-only comparison base receipt: %s\n' "$main_base"
  run no-files env LEGION_BASE_SHA="$main_base" "${bazel_argv[@]}"
  run no-base env -u LEGION_BASE_SHA CI_COMPARISON_KIND=none "${bazel_argv[@]}"
fi
git diff --name-status "$source_head^" "$source_head"
git diff --exit-code "$main_base" "$source_head" -- '*AGENTS.md' '*ARCHITECTURE.md' '*CLAUDE.md' '*SKILL.md'

python3 - "$scratch" "$source_head" "$fault_head" "$main_base" "$mode" <<'PY'
from collections import Counter
from pathlib import Path
import re
import sys
work, source, fault, main, mode = Path(sys.argv[1]), *sys.argv[2:]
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
original = expected.copy()
review_app = 'packages/dispatch/web/src/design-review-fault.tsx'
expected.update({(review_app, line, rule): 1 for line, rule in {
    15: 'native-control', 22: 'native-control', 28: 'native-control',
    31: 'spacing', 32: 'spacing', 33: 'spacing', 34: 'type', 35: 'type',
    36: 'spacing', 37: 'corner', 38: 'layer', 39: 'type', 40: 'colour', 41: 'spacing',
}.items()})
expected[('packages/proof-editor/src/design-review-fault.ts', 3, 'native-control')] = 1
review_css = 'packages/proof-editor/src/design-review-fault.css'
expected.update({(review_css, 2, 'type'): 1, (review_css, 3, 'colour'): 1, (review_css, 4, 'colour'): 1})

def status(name):
    return int((work / f'{name}.status').read_text())

def log(name):
    return (work / f'{name}.log').read_text()

errors = []
def require(check, message):
    if not check:
        errors.append(message)

def diagnostics(name):
    return Counter((file, int(line), rule) for file, line, rule in re.findall(
        r'^([^\s:]+):(\d+):\d+\s+[^\n]*\n(?:\s*\n)*[^\n]*design/([-\w]+):', log(name), re.M))

def expect_findings(name):
    actual = diagnostics(name)
    print(f'{name}: {actual.total()} findings, {original.total()} original and {(actual - original).total()} added')
    require(status(name) == 1, f'{name}: expected design diagnostics and status 1, got {status(name)}')
    require(actual == expected, f'{name}: missing={expected - actual}; unexpected={actual - expected}')
    require('Failed to compile the Grit plugin' not in log(name) and
            'Unsupported' not in log(name), f'{name}: Grit selector or compiler error')

expect_findings('grammar')
actual_clean = diagnostics('clean-grammar')
require(status('clean-grammar') == 0 and not actual_clean and
        'Checked 6 files' in log('clean-grammar'), f'clean-grammar: expected six files and no findings; got {actual_clean}')
if mode == 'red':
    require(not (original - diagnostics('grammar')), 'old source lost an original positive diagnostic')
if mode == 'probe':
    require(status('narrow-ordinary') == 0, 'changed rules or new fixtures failed ordinary Biome')
if mode == 'exact':
    for name in ['no-receipt', 'empty-receipt', 'unavailable', 'missing-env']:
        require(status(name) == 2, f'{name} did not refuse with status 2')
    require('quality-base' in log('no-receipt'), 'missing receipt diagnostic')
    require('quality-base' in log('empty-receipt'), 'empty receipt diagnostic')
    require('names no commit' in log('unavailable'), 'unavailable commit diagnostic')
    require('requires LEGION_BASE_SHA' in log('missing-env'), 'missing base environment diagnostic')
    for name in ['fault-pr', 'fault-train']:
        expect_findings(name)
        require(f'design lint base={source}, files=12' in log(name), f'{name}: no canonical twelve-file receipt')
        require('Use the shared spacing scale: 4, 8, 12, 16, 24 or 32 px' in log(name), f'{name}: the padding diagnostic does not name the allowed scale')
    require(status('broken-plugin') == 1 and 'Failed to compile the Grit plugin' in log('broken-plugin') and
            f'design lint base={source}, files=unknown' in log('broken-plugin'), 'broken-plugin did not fail in the Grit compiler')
    for name, base in [('no-files', main), ('no-base', 'none')]:
        require(status(name) == 0 and f'design lint not applicable (base={base}, files=0)' in log(name), f'{name}: no exact not-applicable receipt')
    require(status('clean-train') == 0 and f'design lint base={fault}, files=6' in log('clean-train'), 'clean six-file receipt missing')
print('judge errors:', *errors, sep='\n')
sys.exit(bool(errors))
PY
