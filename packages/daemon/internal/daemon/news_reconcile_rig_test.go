package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const reconcileRoot = "LEGION-600"

type noStoredEventsDispatch struct {
	dispatch.Client
	t testing.TB
}

func (d *noStoredEventsDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "noStoredEventsDispatch", key, id)
}

type newsReconcileRig struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	records record.Store
	runner  *outbox
	sup     *supervisor
	rt      *fake.Runtime
}

func newNewsReconcileRig(t *testing.T) *newsReconcileRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	r := &newsReconcileRig{t: t, ctx: context.Background(), pool: pool, records: records, sup: sup, rt: rt}
	r.runner = &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		dispatch: &noStoredEventsDispatch{t: t}, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: time.Now,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + reconcileRoot}, nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	openTree(t, pool, "LEGION", reconcileRoot)
	r.member(reconcileRoot, "", phase.Reviewing)
	return r
}

func (r *newsReconcileRig) inTx(write func(pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(_ context.Context, tx pgx.Tx) error { return write(tx) }); err != nil {
		r.t.Fatalf("write the record: %v", err)
	}
}

func (r *newsReconcileRig) member(key, parent string, at phase.Phase) record.Issue {
	r.t.Helper()
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: reconcileRoot, Title: key, Phase: at, Generation: 1, Status: "in_progress", Rank: key}
	if key != reconcileRoot {
		issue.Parent = &parent
	}
	putOutboxIssue(r.t, r.pool, r.records, issue)
	return issue
}

func (r *newsReconcileRig) holder(issue string, role claim.Role, state supervise.ClaimState, by supervise.SuspendSource, given int64) claim.Token {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, role)
	r.inTx(func(tx pgx.Tx) error {
		if role != claim.RoleArchitect {
			if err := r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: issue, Role: role, Claim: token}); err != nil {
				return err
			}
		}
		_, err := tx.Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry, suspended_by)
			values ($1, 'legion', $2, $3, $4, 1, 'ses', '/sessions/ses.jsonl', $5, 1, 0, 0, 0, 0, $6, $7)`,
			string(token), reconcileRoot, issue, string(role), string(state), given, string(by))
		if err != nil {
			return err
		}
		if role != claim.RoleArchitect {
			_, err = recordtest.SeedEntry(r.ctx, tx, r.records, issue, role, record.RunEntry{Entry: 1, Task: "Work the phase."}, time.Time{})
		}
		return err
	})
	return token
}

func (r *newsReconcileRig) machine(issue string, role claim.Role, state supervise.ClaimState, by supervise.SuspendSource, given int64) *supervise.Machine {
	r.t.Helper()
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: mustClaimToken(r.t, issue, role), Project: "legion", Tree: reconcileRoot,
		Issue: issue, Role: role, State: state, Generation: 1, Session: "ses-" + string(role), SessionFile: "/tmp/" + string(role) + ".jsonl",
		SuspendedBy: by, GivenEntry: given}, "")
	if err != nil {
		r.t.Fatalf("create the %s claim of %s: %v", role, issue, err)
	}
	return machine
}
