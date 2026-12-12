#!/usr/bin/env bash
# Test writer_hold_proofs.py's leg policy with native BEP coordinates in memory.
# No case runs Bazel, reads CI artifacts or reaches the network.
# Run from anywhere: bash .github/scripts/writer-hold-proofs.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
export PYTHONDONTWRITEBYTECODE=1

cases=$(python3 - "$script_dir" <<'PY'
import json
import sys

sys.path.insert(0, sys.argv[1])
import writer_hold_proofs as hold


IDENTITY = {"label": hold.DRIVER, "configuration": {"id": "runtime-config"},
            "run": 1, "attempt": 1, "shard": 1}
COORDINATES = f"{hold.DRIVER}: expected one unsharded result in run 1 attempt 1, found "
SHARDING = f"{hold.DRIVER}: expected no Bazel sharding, found summary shardCount "
RACE = "canonical Bazel command does not establish rules_go race=true:"


def judge_case(description, identities, *, shard_count=1, race="true", refusal=None):
    options = ([] if race is None else
               [{"optionName": "@@rules_go+//go/config:race", "optionValue": race}])
    events = [
        {"structuredCommandLine": {"commandLineLabel": "canonical", "sections": [
            {"optionList": {"option": options}},
        ]}},
        {"id": {"testSummary": {"label": hold.DRIVER}},
         "testSummary": {"shardCount": shard_count}},
    ]
    results = {hold.DRIVER: [(identity, {"status": "PASSED"}) for identity in identities]}
    report = {"reasons": []}
    policy = hold.judge_leg_policy(events, results, (hold.DRIVER,), report)
    reasons = report["reasons"]
    passed = (not reasons if refusal is None else
              len(reasons) == 1 and refusal in reasons[0])
    passed = passed and policy == {"race_options": options, "required_shards": {}}
    if not passed:
        print(f"    {description}: expected refusal {refusal!r}; "
              f"got {json.dumps({'report': report, 'policy': policy}, sort_keys=True)}",
              file=sys.stderr)
    print(f"{description}\t{str(passed).lower()}")


judge_case("a real unsharded driver result at run 1 attempt 1 shard 1 is accepted", [IDENTITY])

for field in ("run", "attempt", "shard"):
    for value in (0, 2, None, True, "1", 1.0):
        identity = dict(IDENTITY, **{field: value})
        judge_case(f"driver {field}={value!r} is refused", [identity], refusal=COORDINATES)
    identity = dict(IDENTITY)
    del identity[field]
    judge_case(f"a missing driver {field} is refused", [identity], refusal=COORDINATES)

judge_case("duplicate driver results are refused", [IDENTITY, dict(IDENTITY)], refusal=COORDINATES)
judge_case("an empty driver result list is refused", [], refusal=COORDINATES)
for field in ("run", "attempt", "shard"):
    judge_case(f"an additional driver {field} 2 result is refused",
               [IDENTITY, dict(IDENTITY, **{field: 2})], refusal=COORDINATES)

for count in (0, 2, 4, True, "1", 1.0):
    judge_case(f"driver summary shardCount={count!r} is refused", [IDENTITY],
               shard_count=count, refusal=SHARDING)

judge_case("a driver result without race=true is refused", [IDENTITY], race="false", refusal=RACE)
judge_case("a driver result without a race option is refused", [IDENTITY], race=None, refusal=RACE)
PY
)

while IFS=$'\t' read -r description result; do
  check "$description" "$result"
done <<< "$cases"

summary "writer_hold_proofs.py native driver coordinates and race policy"
