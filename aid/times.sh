#!/bin/bash
# times.sh <commit> <target> <test name> <count>: prints a commit whose package runs that test under <count> targets, <target>_1 to _<count>
set -e
B=packages/envoy/internal/roleservice/server/BUILD.bazel
bash $TMPDIR/i7055/fault-commit.sh $1 $B '# keep
SIDES_CASES = {' "OUTAGE_CASES |= {\"$2_%d\" % i: \"$3\" for i in range(1, $4 + 1)}

LISTENERS |= {\"$2_%d\" % i: label for target, label in LISTENERS.items() if OUTAGE_CASES[target] == \"$3\" for i in range(1, $4 + 1)}

# keep
SIDES_CASES = {" "aid: $3 runs $4 times (INFRA-8535)"
