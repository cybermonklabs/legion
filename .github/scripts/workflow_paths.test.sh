#!/usr/bin/env bash
# Tests for workflow_paths.py's YAML key-uniqueness boundary, not its CI path model.
# YAML mappings require unique keys; aliases refer to the same node. Valid aliases
# and merge overrides remain controls so the loader does not reject them as duplicates.
# https://yaml.org/spec/1.2.2/#321-representation-graph
# https://yaml.org/type/merge.html
# GitHub's workflow parser refuses a mapping key written as an alias, a merge key's
# alias among them, at the alias's own line (@actions/workflow-parser 0.3.61:
# https://registry.npmjs.org/@actions/workflow-parser/0.3.61).
#
# The real module is symlinked into the fixture and imported as the checkers import it.
# Run from anywhere: .github/scripts/workflow_paths.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

ln -s "$script_dir/workflow_paths.py" "$work/workflow_paths.py"

py() {
  local statements=$1
  shift
  PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$work" python3 -c "import sys
import workflow_paths as wp
$statements" "$@"
}

unique_load() {
  py 'import json, yaml
try:
    print(json.dumps(yaml.load(sys.argv[1], Loader=wp.UniqueKeyLoader), sort_keys=True))
except yaml.YAMLError as error:
    print("refused:", wp.one_line(error))' "$1"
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

summary "workflow_paths.py: YAML key uniqueness and valid alias/merge controls"
