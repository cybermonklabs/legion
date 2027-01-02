package daemon

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const layoutOlderSeedPhase = phase.Testing

type layoutSeedPlace struct {
	st                        *store.Store
	board                     *liveDispatch
	stateDir, ptoken, project string
	repo, branch              string
}

func (p layoutSeedPlace) issue(ctx context.Context, t *testing.T, number int, at phase.Phase) string {
	t.Helper()
	issue := fmt.Sprintf("%s-%d", p.project, number)
	status := workflow.PhaseStatus(at)
	if status == "" {
		t.Fatalf("phase %s names no Dispatch status to seed %s with", at, issue)
	}
	records := record.NewStore()
	member := record.Issue{Key: issue, Repo: p.repo, DefaultBranch: p.branch, GitHubRepo: p.repo, Project: p.project, Tree: issue,
		Title: "Claude plugin layout capture", Phase: at, Generation: 1, Status: status, DispatchStatus: status,
		HandedOver: true, Rank: "U"}
	if err := seedTransact(ctx, p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, member, at); err != nil {
			return err
		}
		return (&liveProof{records: records}).admit(ctx, tx, issue)
	}); err != nil {
		t.Fatalf("record issue %s: %v", issue, err)
	}
	if _, err := p.st.OpenTreeLifecycle(ctx, p.ptoken, issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", issue, err)
	}
	p.board.place(issue, status, "", true)
	return issue
}

func (p layoutSeedPlace) seed(ctx context.Context, t *testing.T, number int, at phase.Phase) claim.Token {
	t.Helper()
	issue := p.issue(ctx, t, number, at)
	token, err := claim.NewToken(p.ptoken, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.st.AdmitClaim(ctx, supervise.Claim{Token: token, Project: p.ptoken, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateQueued}); err != nil {
		t.Fatalf("record the queued implementer of %s: %v", issue, err)
	}
	writePrompt(t, config.Config{StateDir: p.stateDir}, token)
	return token
}

func layoutRigSeeds(r *pauseDaemonRig) layoutSeedPlace {
	return layoutSeedPlace{st: r.st, board: r.board, stateDir: r.cfg.StateDir, ptoken: r.project, project: r.cfg.Project,
		repo: liveRepo, branch: "main"}
}

func awaitLayoutSeedFact(t *testing.T, r *pauseDaemonRig, eventID string) {
	t.Helper()
	r.eventually("the workflow's handling of "+eventID, func() bool {
		var done bool
		err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			done, err = r.records.Processed(ctx, tx, terminalSource, eventID)
			return err
		})
		if err != nil {
			t.Fatalf("read whether %s was handled: %v", eventID, err)
		}
		return done
	})
}

func requireNoLayoutSeedTasks(t *testing.T, r *pauseDaemonRig, issue string, older int) {
	t.Helper()
	starts := textRows(t, r.pool, `select payload::text from outbox_written
		where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = $2
		and (coalesce(payload->>'task', '') <> '' or (payload->>'minPluginContract')::integer > 0) order by id`,
		issue, string(claim.RoleImplementer))
	if len(starts) != 0 {
		t.Fatalf("the workflow wrote task starts %s for %s's implementer on plugin contract %d, want none", starts, issue, older)
	}
}
