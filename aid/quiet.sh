#!/bin/bash
# quiet.sh <commit>: prints a commit with a test of the same outage of a store's leader without any move
set -e
bash $TMPDIR/i7055/fault-commit.sh $1 packages/envoy/internal/roleservice/server/group_move_outage_test.go 'func TestAMoveHoldsWhenTheLeaderOfAStoreStops' "$(cat $TMPDIR/i7055/quiet.go)

func TestAMoveHoldsWhenTheLeaderOfAStoreStops" 'aid: the leader of a store stops, and no group moves (INFRA-8535)'
