package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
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

func TestLayoutOlderSeedOwesAnOlderPluginNoTask(t *testing.T) {
	t.Parallel()
	older := api.TaskPluginFloor() - 1

	t.Run("the operator's retry launches it, and its first task is the operator's", func(t *testing.T) {
		t.Parallel()
		r := newPauseDaemonRig(t, nil)
		recordOutboxWrites(t, r.pool)
		a := layoutRigSeeds(r).seed(r.ctx, t, 1, layoutOlderSeedPhase)
		issue := r.issue(1)
		r.boot()
		if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(a)+"/retry", nil, true); status != http.StatusOK && status != http.StatusAccepted {
			t.Fatalf("the operator's retry of %s = %d; body %s", a, status, body)
		}
		r.eventually("the retry's launch of "+string(a), func() bool { return len(r.rt.launchesOf(a)) == 1 })
		relaunch := lastLaunch(t, r.rt.Runtime, a)
		sh := r.dialShim(relaunch.BootToken)
		r.eventually("the hello of "+string(a)+" to reach its machine", func() bool {
			return r.claim(a).State == supervise.StateShimConnected
		})
		const session, sessionFile = "ses-layout-older", "/sessions/layout-older.jsonl"
		status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
			BootToken: relaunch.BootToken, SessionID: session, OmpSessionFile: sessionFile,
			AgentID: "layout-older", PluginContract: older,
		}, false)
		if status != http.StatusOK {
			t.Fatalf("register %s on plugin contract %d = %d; body %s", a, older, status, body)
		}
		var registered claim.RegisterResponse
		if err := json.Unmarshal(body, &registered); err != nil {
			t.Fatalf("decode the registration of %s %s: %v", a, body, err)
		}
		if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
			ClaimToken: a, SessionID: session, Secret: registered.Secret, Generation: registered.Generation,
		}, false); status != http.StatusNoContent {
			t.Fatalf("ready %s = %d; body %s", a, status, body)
		}
		readied := terminalEventID(supervise.Claim{Token: a, Generation: registered.Generation}, supervise.StateReady)
		awaitLayoutSeedFact(t, r, readied)
		handled := make(chan struct{})
		r.supervisor().drained(a, handled)
		testwait.Receive(t, "every event posted to "+string(a)+" before the mark handled", handled)
		if c := r.claim(a); c.PluginContract != older || c.Pending != nil || c.State != supervise.StateReady {
			t.Fatalf("%s registered contract %d and is %s holding %+v; want contract %d and ready for its first task, owed none",
				a, c.PluginContract, c.State, c.Pending, older)
		}
		requireNoLayoutSeedTasks(t, r, issue, older)
		for _, launch := range r.rt.launches() {
			if launch.claim != a && launch.claim != r.controller() {
				t.Fatalf("the daemon launched %s beside %s and the project's controller; want the retried implementer alone", launch.claim, a)
			}
		}
		const marker = "claude-layout-seed-marker: end your turn with one line saying you wait on the capture driver."
		r.deliver(a, marker)
		sent, prompt := firstTaskPrompt(t, r, sh, a)
		if sent.Task != marker || sent.MinPluginContract != 0 || sent.Phase != "" || prompt.DeliveryID != sent.ID ||
			!strings.Contains(prompt.Message, marker) {
			t.Fatalf("%s's first prompt is %+v for the task %+v; want the operator's task, with no plugin floor", a, prompt, sent)
		}
		requireNoLayoutSeedTasks(t, r, issue, older)
	})

	t.Run("a boot over its idle claim queues it no task", func(t *testing.T) {
		t.Parallel()
		r := newPauseDaemonRig(t, nil)
		recordOutboxWrites(t, r.pool)
		issue := layoutRigSeeds(r).issue(r.ctx, t, 1, layoutOlderSeedPhase)
		kept := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
		kept.PluginContract = older
		if _, err := r.st.AdmitClaim(r.ctx, kept); err != nil {
			t.Fatalf("record the idle implementer of %s: %v", issue, err)
		}
		writePrompt(t, r.cfg, kept.Token)
		r.rt.holdPod(issue)
		r.boot()
		awaitLayoutSeedFact(t, r, olderPluginTaskEventID(kept, api.TaskPluginFloor()))
		requireNoLayoutSeedTasks(t, r, issue, older)
		handled := make(chan struct{})
		r.supervisor().drained(kept.Token, handled)
		testwait.Receive(t, "every event posted to "+string(kept.Token)+" before the mark handled", handled)
		if c := r.claim(kept.Token); c.PluginContract != older || c.Pending != nil || c.State != supervise.StateIdle || len(r.rt.launchesOf(kept.Token)) != 0 {
			t.Fatalf("%s registered contract %d and is %s holding %+v after %d launches; want contract %d and idle, holding nothing, never relaunched",
				kept.Token, c.PluginContract, c.State, c.Pending, len(r.rt.launchesOf(kept.Token)), older)
		}
	})
}
