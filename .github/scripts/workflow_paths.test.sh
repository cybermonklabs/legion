#!/usr/bin/env bash
# Tests for workflow_paths.py's YAML loader and the directories its walk() skips;
# .github/ci-notes/README.md describes the scope.
# Run from anywhere: .github/scripts/workflow_paths.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

ln -s "$script_dir/workflow_paths.py" "$work/workflow_paths.py"

unique_load() {
  PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$work" python3 -c 'import sys, json, yaml
import workflow_paths as wp
try:
    print(json.dumps(yaml.load(sys.argv[1], Loader=wp.UniqueKeyLoader), sort_keys=True))
except yaml.YAMLError as error:
    print("refused:", wp.one_line(error))' "$1"
}

walked() {
  PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$work" python3 -c 'import workflow_paths as wp
print(" ".join(sorted(wp.walk())))'
}

echo "case: UniqueKeyLoader refuses repeated written scalar keys, including aliases"
check "a key written twice is refused, naming the line of each copy" \
  "$(contains "$(unique_load $'app: [a]\nsite: [b]\napp: [c]\n')" \
    "^refused: the mapping key 'app' of line 3 is the key of line 1 again")"
check "a key written again as an alias of it is refused, naming the alias's line and the alias" \
  "$(contains "$(unique_load $'site: [b]\n&name app: [a]\n*name : [c]\n')" \
    "^refused: the mapping key 'app' of line 3, written as the alias \*name, is the key of line 2 again")"
check "and so in a flow mapping" \
  "$(contains "$(unique_load '{ &name app: [a], *name : [c] }')" "^refused: the mapping key 'app' of line 1, written as the alias \*name, is the key of line 1 again")"
check "an alias of a key anchored in another mapping, beside the plain key, is refused on the alias's line" \
  "$(contains "$(unique_load $'a:\n  x: 1\n  &k app: [x]\nb:\n  app: [y]\n  *k : [z]\n')" "^refused: the mapping key 'app' of line 6, written as the alias \*k, is the key of line 5 again")"
check "an alias of a value that repeats a plain key is refused on the alias's line" \
  "$(contains "$(unique_load $'anchor: &k app\napp: [y]\n*k : [z]\n')" "^refused: the mapping key 'app' of line 3, written as the alias \*k, is the key of line 2 again")"
check "an alias of a key anchored in another mapping, alone in its own, is read" \
  "$(is "$(unique_load $'a:\n  x: 1\n  &k app: [x]\nb:\n  *k : [z]\n')" '{"a": {"app": ["x"], "x": 1}, "b": {"app": ["z"]}}')"
check "an alias as a value is read" \
  "$(is "$(unique_load $'shared: &shared [go.work]\napp:\n  - *shared\n  - mod/**\n')" \
    '{"app": [["go.work"], "mod/**"], "shared": ["go.work"]}')"
check "an anchored key aliased only as a value is read" \
  "$(is "$(unique_load $'site: [b]\n&name app: [a]\nother: [*name]\n')" \
    '{"app": ["a"], "other": ["app"], "site": ["b"]}')"
check "a merge key whose mapping a written key overrides is read" \
  "$(is "$(unique_load $'base: &base\n  app: a\n  site: b\nover:\n  <<: *base\n  app: c\n')" \
    '{"base": {"app": "a", "site": "b"}, "over": {"app": "c", "site": "b"}}')"
check "and so is an anchored merge key no alias names" \
  "$(is "$(unique_load $'site: [b]\n&merge <<: {}\n')" '{"site": ["b"]}')"

echo "case: UniqueKeyLoader refuses a merge key written as an alias"
# The loader refuses the first key-position alias of a merge-tagged scalar at the alias's line.
check "an alias of a merge key is refused, naming its line, the alias and the merge key's line" \
  "$(contains "$(unique_load $'site: [b]\n&merge <<: {}\n*merge : {}\n')" \
    "^refused: the mapping key '<<' of line 3 is the merge key of line 2 written as an alias (\*merge)")"
check "alias refusal precedes the constructor's merge-value error for a scalar value" \
  "$(contains "$(unique_load $'site: first\n&m <<: {}\n*m : value\n')" \
    "^refused: the mapping key '<<' of line 3 is the merge key of line 2 written as an alias (\*m)")"
check "and so where it is written twice" \
  "$(contains "$(unique_load $'site: [b]\n&merge <<: {}\n*merge : {}\n*merge : {}\n')" "^refused: the mapping key '<<' of line 3 is the merge key of line 2 written as an alias (\*merge)")"

echo "case: walk() lists every file of the tree, version control, dependencies and CodeGraph's index apart"
# No version control records a file of this tree, so each one stands for a file a change has not
# snapshotted yet, and the walk lists it all the same. .codegraph is CodeGraph's index, whose
# files (a warm-up's lock among them) come and go while it is built: nothing under it is listed,
# its .gitignore neither, while packages/codegraph, the same name without the dot, is walked.
root="$work/tree"
mkdir -p "$root/packages/app/src" "$root/.git/objects" "$root/node_modules/dep" "$root/elsewhere" \
  "$root/.codegraph" "$root/packages/codegraph"
echo '{}' > "$root/package.json"
echo 'export {};' > "$root/packages/app/src/index.ts"
echo 'object' > "$root/.git/objects/one"
echo 'module.exports = {};' > "$root/node_modules/dep/index.js"
echo 'linked' > "$root/elsewhere/file.txt"
echo 'lock' > "$root/.codegraph/legion-warm.lock"
printf '*\n!.gitignore\n' > "$root/.codegraph/.gitignore"
echo 'export {};' > "$root/packages/codegraph/index.ts"
ln -s ../../elsewhere "$root/packages/app/linked"
check "every file, by its path from the working directory, with no skipped directory and no symlinked one" \
  "$(is "$(cd "$root" && walked)" 'elsewhere/file.txt package.json packages/app/src/index.ts packages/codegraph/index.ts')"

summary "workflow_paths.py: YAML key uniqueness, valid alias/merge controls and the directories walk() skips"
