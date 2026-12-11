package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

func TestTheSeedsDependencyWriteTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	f := newSeedLockFixture(t)
	ctx := context.Background()
	other := seedLockProject + "-2"
	if _, err := f.database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title) values ($1, $2, 2, 'The dependency')`, other, seedLockProject); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, f.database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{
			graphstore.IssueNode(seedLockIssue, seedLockProject, seedAuthor, baseTime),
			graphstore.IssueNode(other, seedLockProject, seedAuthor, baseTime),
		}, nil)
	}); err != nil {
		t.Fatal(err)
	}
	f.run.plan.projects[0].Issues = 2
	f.run.plan.issues = []issuePlan{
		{Key: seedLockIssue, Project: 0, Number: 1, CreatedAt: baseTime},
		{Key: other, Project: 0, Number: 2, CreatedAt: baseTime},
	}
	f.run.plan.sizes.BlockedBy = 1
	owner := lockstep.HoldOwner(t, f.database, &lockstep.Hold{Name: "the project's owner", Step: lockstep.StepOwner}, store.ProjectOwner(seedLockProject))
	node := lockstep.HoldRow(t, f.database, &lockstep.Hold{Name: "the existing issue node", Step: lockstep.StepNode}, `select 1 from graph_nodes where kind = 'issue' and id = $1 for no key update`, seedLockIssue)
	tuples := &lockstep.Hold{Name: "the dependency append", Step: lockstep.StepTuple, Taken: true, Statement: seedTupleAppend}
	lockstep.Begin(t, f.database, tuples)
	if _, err := tuples.Tx.Exec(ctx, `lock table graph_tuples in share mode`); err != nil {
		t.Fatal(err)
	}
	row := &lockstep.Hold{Name: "the dependency projection", Step: lockstep.StepProjection, Taken: true, Statement: `copy "issue_links"`}
	lockstep.Begin(t, f.database, row)
	if _, err := row.Tx.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, seedLockIssue, other); err != nil {
		t.Fatal(err)
	}
	pid, done := f.startWrite(t, f.run.writeIssueLinks)
	lockstep.Follow(t, f.database, "writeIssueLinks", pid, done, []*lockstep.Hold{owner, node, tuples, row})
	var agrees bool
	if err := f.database.Pool.QueryRow(ctx, `select exists (
		select 1 from issue_links l join graph_tuples t on t.from_kind = l.node_kind
		and t.from_id = l.node_address and t.kind = 'needs' and t.to_kind = 'issue' and t.to_id = l.target_key
		where l.issue_key = $1 and l.target_key = $2 and t.asserted and t.at = l.created_at
	)`, seedLockIssue, other).Scan(&agrees); err != nil || !agrees {
		t.Fatalf("the seed's dependency fact and projection agree=%t, err=%v", agrees, err)
	}
}
