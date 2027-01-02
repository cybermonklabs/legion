#!/bin/bash
# parts.sh <commit> <MOVE_CASES|OUTAGE_PARTS> <test> <part> <name> <count>: prints a commit whose package runs that part of the test under <count> targets, <name>_1 to _<count>
set -e
bash $TMPDIR/i7055/fault-commit.sh $1 packages/envoy/internal/roleservice/server/BUILD.bazel '# keep
SERVER_PROCESSES = {' "$2[\"$3\"].update({\"$5_%d\" % i: \"$4\" for i in range(1, $6 + 1)})

# keep
SERVER_PROCESSES = {" "aid: $3/$4 runs $6 times (INFRA-8535)"
