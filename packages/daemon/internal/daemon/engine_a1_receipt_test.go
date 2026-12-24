package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestA1ConnectionTakesWorkOnlyAfterEngineReplay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		projected bool
		live      bool
	}{
		{name: "old claim during recovery", projected: true},
		{name: "current claim after replay", projected: true, live: true},
		{name: "unprojected legacy claim during recovery"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, rt, _ := newEngineRequestFixture(t)
			ctx := pg.Worker(t.Context(), pg.ClassSupervise)
			const issue, task = "TEST-216", "Continue the pending A1 task."
			if tc.projected {
				if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: issue, Project: "TEST",
						Status: "in_progress", Revision: 10, RunEpoch: 2, Mode: "a1", ModeEpoch: 1, Legion: true, AppliedEventSeq: 10})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			putOutboxIssue(t, w.pool, w.records, record.Issue{Key: issue, Project: "TEST", Tree: issue,
				Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
				Phase: phase.Implementing, Status: "in_progress", Generation: 4, LastDispatchSeq: 10})
			w.engineFeed = &engineFeedSubscriptionCount{}
			w.engineProjectionLive.Store(tc.live)
			sup := w.outbox.supervisor
			sup.deps.EngineOwnsIssue = func(ctx context.Context, issue string) (bool, error) {
				return record.EngineOwnsIssue(ctx, w.pool, issue)
			}
			c := supervise.Claim{Token: "legion-test-test-216-implementer", Project: "test", Issue: issue, Tree: issue,
				Role: claim.RoleImplementer, Generation: 1, ServingGeneration: 4, State: supervise.StateRegistered,
				Session: "ses-a1", SessionFile: t.TempDir() + "/a1.jsonl",
				Pending: &supervise.Delivery{ID: "a1-pending", Task: task, Generation: 4, Phase: phase.Implementing}}
			loc, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: c.Token, Project: c.Project, Issue: issue, Tree: issue,
				Role: c.Role, Generation: c.Generation})
			if err != nil {
				t.Fatal(err)
			}
			c.Locator = &loc
			machine, _, err := createPinnedForTest(t, sup, ctx, c, "")
			if err != nil {
				t.Fatal(err)
			}
			seedSessionClaim(t, w.pool, string(c.Token), c.Project, issue, issue, c.Session)
			conn := fake.NewConn()
			sup.deps.Conns.(*fake.Conns).Register(c.Token, conn)

			readyErr := machine.Handle(ctx, supervise.RequestReady{Claim: c.Token, Generation: c.Generation, Session: c.Session})
			testwait.Returns(t, "the ready decision to finish sending", machine.Wait)
			if tc.live || !tc.projected {
				prompts := conn.Prompts()
				if readyErr != nil || len(prompts) != 1 || prompts[0].Message != task {
					t.Fatalf("current A1 ready returned %v and sent %+v; want the pending task once", readyErr, prompts)
				}
				return
			}
			if !errors.Is(readyErr, errEngineProjectionUnavailable) || len(conn.Prompts()) != 0 {
				t.Fatalf("A1 ready during replay returned %v and sent %+v; want a snapshot wait and no prompt", readyErr, conn.Prompts())
			}
			hello := supervise.StreamHello{Claim: c.Token, Generation: c.Generation}
			helloErr := machine.Handle(ctx, hello)
			testwait.Returns(t, "the reconnect decision to finish sending", machine.Wait)
			if prompts := conn.Prompts(); len(prompts) != 0 {
				t.Fatalf("A1 reconnect after a refused ready received %+v while the engine projection was stale", prompts)
			}
			if !errors.Is(helloErr, errEngineProjectionUnavailable) {
				t.Fatalf("A1 reconnect during replay returned %v; want a snapshot wait", helloErr)
			}

			if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: issue, Project: "TEST",
					Status: "in_progress", Revision: 12, RunEpoch: 3, Mode: "a1", ModeEpoch: 1, Legion: true, AppliedEventSeq: 12})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			w.engineProjectionLive.Store(true)
			helloErr = machine.Handle(ctx, hello)
			testwait.Returns(t, "the old connection after replay to finish", machine.Wait)
			if !errors.Is(helloErr, supervise.ErrStartLeft) || len(conn.Prompts()) != 0 {
				t.Fatalf("old A1 reconnect after replay returned %v and sent %+v; want a stale-run refusal and no prompt", helloErr, conn.Prompts())
			}
		})
	}
}
