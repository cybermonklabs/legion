package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestRecordedNamesOmitsEndedTrees(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t, `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
 ('LEGION-301', 'LEGION-301', 'LEGION', 'open', 'implementing', 0, 'in_progress', '1', 0),
 ('LEGION-302', 'LEGION-302', 'LEGION', 'left', 'done', 0, 'done', '2', 0),
 ('LEGION-303', 'LEGION-303', 'LEGION', 'ended', 'done', 0, 'done', '3', 0);
insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started, cleanup_confirmed_at) values
 ('legion', 'LEGION-302', 1, 'workflow', false, null),
 ('legion', 'LEGION-303', 1, 'workflow', true, now() - interval '1 hour');
insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
 ('claim-open', 'legion', 'LEGION-301', 'LEGION-301', 'tester', 0, 'session-open', '', 'queued', 0, 0, 0, 0),
 ('claim-left', 'legion', 'LEGION-302', 'LEGION-302', 'tester', 0, 'session-left', '', 'queued', 0, 0, 0, 0),
 ('claim-ended', 'legion', 'LEGION-303', 'LEGION-303', 'tester', 0, 'session-ended', '', 'queued', 0, 0, 0, 0);
analyze claims; analyze issues`)
	var current map[supervise.Hold][]claim.Token
	err := Transact(context.Background(), f.st.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		current, _, _, err = recordedNames(ctx, tx, "legion", "LEGION", time.Now().UTC())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range []string{"session-open", "session-left"} {
		if len(current[supervise.Hold{Kind: supervise.HoldSessionID, Name: session}]) != 1 {
			t.Errorf("missing name %q", session)
		}
	}
	if len(current[supervise.Hold{Kind: supervise.HoldSessionID, Name: "session-ended"}]) != 0 {
		t.Error("retained the ended tree's session name")
	}
}
