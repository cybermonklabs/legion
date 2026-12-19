package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestRecordedNamesOmitsEndedTrees(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t, `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
 ('LEGION-301', 'LEGION-301', 'LEGION', 'open', 'implementing', 0, 'in_progress', '1', 0),
 ('LEGION-302', 'LEGION-302', 'LEGION', 'parked', 'done', 0, 'backlog', '2', 0),
 ('LEGION-303', 'LEGION-303', 'LEGION', 'ended', 'done', 0, 'done', '3', 0);
insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
 ('claim-open', 'legion', 'LEGION-301', 'LEGION-301', 'tester', 0, 'session-open', '', 'retired', 0, 0, 0, 0),
 ('claim-parked', 'legion', 'LEGION-302', 'LEGION-302', 'tester', 0, 'session-parked', '', 'retired', 0, 0, 0, 0),
 ('claim-ended', 'legion', 'LEGION-303', 'LEGION-303', 'tester', 0, 'session-ended', '', 'retired', 0, 0, 0, 0);
analyze claims; analyze issues`)
	var current map[supervise.Hold][]claim.Token
	err := Transact(context.Background(), f.st.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		current, _, _, err = recordedNames(ctx, tx, "legion", "LEGION")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(current[supervise.Hold{Kind: supervise.HoldSessionID, Name: "session-open"}]) != 1 {
		t.Error(`missing name "session-open"`)
	}
	for _, session := range []string{"session-parked", "session-ended"} {
		if len(current[supervise.Hold{Kind: supervise.HoldSessionID, Name: session}]) != 0 {
			t.Errorf("retained %q, the name of a retired claim of a tree that left the workflow", session)
		}
	}
}
