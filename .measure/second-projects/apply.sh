#!/usr/bin/env bash
# apply.sh <packages/envoy of a tree>: puts the rule for second projects into the registry, its tests and refs. Each edit
# refuses a text that it does not know. The tree then needs a render of the store's stages.
set -euo pipefail
here=$(dirname "$(readlink -f "$0")"); tree=$(readlink -f "$1")
python3 "$here/rule.py" "$tree"
python3 "$here/rule_tests.py" "$tree"
python3 "$here/refs_side.py" "$tree/internal/dispatch/refs"
gofmt -w "$tree"/internal/dispatch/store/row_security_second_projects.go "$tree"/internal/dispatch/store/row_security_second_projects_test.go "$tree"/internal/dispatch/refs/visibility_census_test.go
echo "APPLIED to $tree"
