#!/usr/bin/env bash
set -euo pipefail

records=("$TEST_UNDECLARED_OUTPUTS_DIR"/casecap/go-*.jsonl)
[[ ${#records[@]} == 1 && -f ${records[0]} ]]
# Child/subtest and textual lookalikes are not independent top-level cases. XML
# is the report of this same binary and still includes the top-level case.
cases=$(grep '^{"case":' "${records[0]}" | cut -d '"' -f 4 | LC_ALL=C sort)
[[ $cases == $'Example\nFuzzCaseCapSeed\nTestCaseCapParallel\nTestCaseCapSkip\nTestCaseCapText' ]]
grep -Fq '"case":"TestCaseCapSkip","status":"skip"' "${records[0]}"
grep -Eq '^\{"complete":true,"outside_seconds":[0-9]+([.][0-9]+)?([eE][-+]?[0-9]+)?\}$' < <(tail -n 1 "${records[0]}")
grep -Fq 'name="TestCaseCapParallel"' "$XML_OUTPUT_FILE"
