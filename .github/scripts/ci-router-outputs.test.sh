#!/usr/bin/env bash
# Tests GitHub expression interpolation and format() semantics in ci_router_outputs.py.
# Whole expressions retain their types; embedded expressions become text without splitting quoted
# delimiters. Doubled format braces stay literal, and missing substitutions are refused.
#
# Run from anywhere: .github/scripts/ci-router-outputs.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# value <outputs text> <name>: one output's value.
value() { sed -n "s/^$2=//p" <<<"$1"; }

echo "case: interpolation keeps whole-expression types and joins embedded expressions as text"
interpolated=$(PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import json
import sys
sys.path.insert(0, sys.argv[1])
from ci_router_outputs import Evaluator, Refused, interpolate

evaluator = Evaluator({})
values = {
    "adjacent": interpolate("${{ false }}${{ 0 }}${{ null }}", evaluator),
    "mixed": interpolate("before-${{ 'a}}''b' }}-${{ true }}-after", evaluator),
    "literal": interpolate("literal }} text", evaluator),
}
for name, expression in {
    "boolean": "${{ false }}",
    "number": "${{ 2.5 }}",
    "null": "${{ null }}",
    "array": "${{ fromJSON('[1,2]') }}",
    "object": """${{ fromJSON('{"legs":[1,2]}') }}""",
    "quoted": "${{ 'left}}''${{right' }}",
    "format": "${{ format('{{{0}}}', 'item') }}",
}.items():
    values[name] = interpolate(expression, evaluator)
try:
    interpolate("prefix-${{ 'not closed }}", evaluator)
    values["malformed_refused"] = False
except Refused:
    values["malformed_refused"] = True
for name, result in values.items():
    print(name + "=" + json.dumps(result, separators=(",", ":"), sort_keys=True))
PY
)
check "adjacent expressions use GitHub's boolean, number and null text" "$(is "$(value "$interpolated" adjacent)" '"false0"')"
check "mixed text preserves quoted closing delimiters and doubled quotes" "$(is "$(value "$interpolated" mixed)" "\"before-a}}'b-true-after\"")"
check "literal closing braces stay literal" "$(is "$(value "$interpolated" literal)" '"literal }} text"')"
check "a whole boolean stays a boolean" "$(is "$(value "$interpolated" boolean)" false)"
check "a whole number stays a number" "$(is "$(value "$interpolated" number)" 2.5)"
check "a whole null stays null" "$(is "$(value "$interpolated" null)" null)"
check "a whole array stays an array" "$(is "$(value "$interpolated" array)" '[1,2]')"
check "a whole object stays an object" "$(is "$(value "$interpolated" object)" '{"legs":[1,2]}')"
check "quoted delimiters and expression openers stay inside one expression" "$(is "$(value "$interpolated" quoted)" "\"left}}'\${{right\"")"
check "format still reads quoted doubled braces" "$(is "$(value "$interpolated" format)" '"{item}"')"
check "a malformed embedded expression is refused, not left as literal text" "$(is "$(value "$interpolated" malformed_refused)" true)"

echo "case: format() writes its values in, reads a doubled brace as one, and refuses a brace it cannot read"
formatted=$(PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import sys
sys.path.insert(0, sys.argv[1])
from ci_router_outputs import Evaluator, Refused

evaluator = Evaluator({"github": {"event_name": "schedule"}})
print("value=" + evaluator.evaluate("format('{{{0}}}-{1}-{0}', github.event_name, 2)"))
try:
    evaluator.evaluate("format('{0}-{1}', github.event_name)")
    print("refused=false")
except Refused as error:
    print("refused=true")
    print("error=" + str(error))
PY
)
check "each value written in, each doubled brace one brace" \
  "$(is "$(value "$formatted" value)" "{schedule}-2-schedule")"
check "a number past the values given is refused" "$(is "$(value "$formatted" refused)" true)"
check "  naming the brace" "$(contains "$(value "$formatted" error)" "format of '{0}-{1}' holds '{1}'")"

summary "ci_router_outputs.py's GitHub expression syntax"
