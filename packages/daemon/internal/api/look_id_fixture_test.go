package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	hiddenLookID     = "LOOKIDSECRET77777777777777"
	hiddenCheckRoot  = "LEGION-208"
	hiddenCheckChild = "LEGION-209"
	// hiddenLookTaskFmt is a look's task as workflow's checkTask writes it: the issue, the check's
	// opening time twice and, on a line of its own, the look-id line (intake.LookIDLine).
	hiddenLookTaskFmt = "Production check of %s: child.\nRepository acme/widgets, pull request acme/widgets#42, merge commit merge-42. Look 1, woken by the merge. The check opened at `%s`: your report names it with check_opened_at `%s`.\n%s\nDo what the deployment instructions say to reach production."
)

// lookIDFixture is a live API server backed by a real Postgres store whose production check on
// LEGION-209 and tester claim's pending delivery both carry hiddenLookID.
type lookIDFixture struct {
	h        *harness
	openedAt time.Time
	token    claim.Token
	session  string
	secret   string
	task     string
}

// projectedLookState builds State directly from the store's real production check and claims, so
// GET /legion/v1/state (both default and ?view=observed) and GET /legion/v1/issues/{key}/record
// exercise ClaimViewOf and PendingTaskViewOf over the fixture's stored records. Its CheckView is
// the test's own copy of the projection's check view (projection's checkView), since api cannot
// import projection; internal/projection's TestTheProjectedCheckHoldsNoLookID holds the real one
// to the same search.
type projectedLookState struct {
	st      *store.Store
	records record.Store
}

func (p projectedLookState) State(ctx context.Context, tx pgx.Tx) (State, []supervise.Claim, error) {
	claims, err := snapshotClaimsTx(ctx, p.st, tx, testProject)
	if err != nil {
		return State{}, nil, err
	}
	check, err := p.records.NewestProductionCheck(ctx, tx, hiddenCheckChild)
	if err != nil {
		return State{}, nil, err
	}
	issueRow, err := p.records.Issue(ctx, tx, hiddenCheckChild)
	if err != nil {
		return State{}, nil, err
	}
	workers := map[claim.Role]PhaseView{}
	for _, c := range claims {
		if c.Issue != hiddenCheckChild {
			continue
		}
		cv := ClaimViewOf(c)
		workers[c.Role] = PhaseView{Claim: cv}
	}
	var checkView *CheckView
	if check != nil && check.Open() {
		next := check.BoundAt
		if check.WakeAt != nil {
			next = *check.WakeAt
		}
		checkView = &CheckView{
			Repo: check.Repo, PullRequest: check.Number, MergeCommit: check.MergeSHA,
			OpenedAt: check.OpenedAt, Role: string(check.Role), Looks: check.Looks,
			LookOpen: check.LookOpen, NextWakeAt: next, Last: check.Last,
		}
		if check.LastWakeAt != nil {
			checkView.LastWake = &CheckWakeView{Kind: check.LastWakeKind, Detail: check.LastWakeDetail, At: *check.LastWakeAt}
		}
	}
	issues := map[string]Issue{}
	if issueRow != nil {
		issues[hiddenCheckChild] = Issue{
			Key:        issueRow.Key,
			Tree:       issueRow.Tree,
			Phase:      issueRow.Phase,
			Generation: issueRow.Generation,
			Status:     issueRow.Status,
			Workers:    workers,
			Check:      checkView,
		}
	}
	return State{
		Daemon: DaemonInfo{Project: testProject},
		Issues: issues,
	}, claims, nil
}

// Record is the state's record of one issue, answered as State answers the whole state.
func (p projectedLookState) Record(ctx context.Context, tx pgx.Tx, _ string, _ *runtime.CallerPod) (State, []supervise.Claim, error) {
	return p.State(ctx, tx)
}

func (p projectedLookState) ObservedState(ctx context.Context, tx pgx.Tx) (State, []supervise.Claim, error) {
	return p.State(ctx, tx)
}

// Claim is the project's stored claim of token, read through tx from the store State reads the
// project's claims from.
func (p projectedLookState) Claim(ctx context.Context, tx pgx.Tx, token claim.Token) (supervise.Claim, bool, error) {
	return p.st.ClaimOfProjectTx(ctx, tx, testProject, token)
}

// newLookIDFixture builds a fixture with an open production check carrying hiddenLookID and a
// pending look task whose Delivery.LookID and Delivery.Task both hold hiddenLookID.
// When sent is false, the claim is launching with the task queued and unsent (DeliveredAt zero).
// When sent is true, the claim has registered, connected and readied so the task has been
// published to its role (DeliveredAt non-zero, still pending until a turn that takes it ends).
func newLookIDFixture(t *testing.T, sent bool) *lookIDFixture {
	t.Helper()
	h := newHarness(t)
	h.handoffs = &statusRecorder{}
	github := newHandoffGitHub(t)
	opened := checkOpenedAt.UTC().Truncate(time.Microsecond)
	cfg := workflow.Config{
		Project:              testDispatchProject,
		Repositories:         testRepositories,
		Steps:                config.DesignGateRootIssues.Steps(),
		ProductionCheckRole:  claim.RoleTester,
		ProductionCheckBound: 48 * time.Hour,
		Clock:                func() time.Time { return opened },
	}
	engine := workflow.New(record.NewStore(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	src := projectedLookState{st: h.store, records: record.NewStore()}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		State:             src,
		StateTransactions: h.store.Pool(),
		Steps:             cfg.Steps,
		Supervisor:        h.supervisor,
		BootTokens:        h.tokens,
		Project:           testProject,
		DispatchProject:   testDispatchProject,
		OperatorToken:     testOperatorToken,
		Controller:        h.store,
		Grants:            credential.New(nil),
		Pool:              h.store.Pool(),
		Record:            record.NewStore(),
		Releaser:          h.runtime,
		Trees:             h.store,
		ReleaseRecords:    h.store,
		ClaimActivity:     h.store,
		Handlers:          []intake.Handler{engine},
		Dispatch:          h.handoffs,
		Tokens:            handoffTokens{},
		GitHubAPI:         github.url,
	}).Handler

	parent := hiddenCheckRoot
	h.recordIssue(record.Issue{
		Key: hiddenCheckRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: hiddenCheckRoot, Project: testDispatchProject, Title: "root",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress",
	})
	h.recordIssue(record.Issue{
		Key: hiddenCheckChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: hiddenCheckRoot, Parent: &parent, Project: testDispatchProject, Title: "child",
		Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done",
	})

	check := record.ProductionCheck{
		Issue: hiddenCheckChild, Project: testDispatchProject, Tree: hiddenCheckRoot,
		Repo: "acme/widgets", Number: 42, MergeSHA: "merge-42", Role: claim.RoleTester,
		OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour),
		Looks: 1, LookOpen: true, LookWakeAt: &opened,
		LastWakeKind: "merge", LastWakeDetail: "merge-42", LastWakeAt: &opened,
		LookID: hiddenLookID, LookIDLook: 1, LookIDOpenedAt: opened, OpenedGeneration: 1,
	}
	if check.CurrentLookID() != hiddenLookID {
		t.Fatalf("fixture check.CurrentLookID() = %q, want %q", check.CurrentLookID(), hiddenLookID)
	}
	ctx := context.Background()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutProductionCheck(ctx, tx, check)
	}); err != nil {
		t.Fatalf("seed production check: %v", err)
	}

	token, boot := h.launchIn(hiddenCheckRoot, hiddenCheckChild, claim.RoleTester)
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	openedStr := opened.Format(time.RFC3339Nano)
	taskText := fmt.Sprintf(hiddenLookTaskFmt, hiddenCheckChild, openedStr, openedStr, intake.LookIDLine(hiddenLookID))
	if err := machine.Handle(ctx, supervise.RequestDeliver{
		Claim:      token,
		ID:         "outbox:look-1",
		Task:       taskText,
		Generation: 1,
		CheckLook:  supervise.CheckLook{Look: 1, OpenedAt: opened},
		LookID:     hiddenLookID,
	}); err != nil {
		t.Fatalf("queue look task on %s: %v", token, err)
	}

	f := &lookIDFixture{
		h:        h,
		openedAt: opened,
		token:    token,
		session:  "ses_tester_" + hiddenCheckChild,
		task:     taskText,
	}

	if !sent {
		c := machine.Claim()
		if c.Pending == nil || !c.Pending.DeliveredAt.IsZero() || c.Pending.LookID != hiddenLookID {
			t.Fatalf("unsent fixture pending = %+v, want queued unsent delivery carrying %q", c.Pending, hiddenLookID)
		}
		return f
	}

	// Register, connect and ready so the pending look task is published to the tester's role.
	h.conns.Register(token, fake.NewConn())
	if err := machine.Handle(ctx, supervise.StreamHello{Claim: token, Generation: machine.Claim().Generation}); err != nil {
		t.Fatalf("hello %s: %v", token, err)
	}
	reg := h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: boot, SessionID: f.session, OmpSessionFile: "/sessions/tester.jsonl", AgentID: "agent-tester", PluginContract: DaemonAPIVersion(),
	}, nil)
	if reg.Code != http.StatusOK {
		t.Fatalf("register %s = %d: %s", token, reg.Code, reg.Body)
	}
	var regResp claim.RegisterResponse
	decodeInto(t, reg, &regResp)
	f.secret = regResp.Secret

	ready := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: f.session, Secret: f.secret, Generation: machine.Claim().Generation,
	}, nil)
	if ready.Code != http.StatusNoContent {
		t.Fatalf("ready %s = %d: %s", token, ready.Code, ready.Body)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	c := machine.Claim()
	if c.Pending == nil || c.Pending.DeliveredAt.IsZero() || c.Pending.LookID != hiddenLookID {
		t.Fatalf("sent fixture pending = %+v, want sent delivery carrying %q", c.Pending, hiddenLookID)
	}
	if published := h.tasks.of("outbox:look-1"); len(published) == 0 || published[0].EventID == "" {
		t.Fatalf("sent fixture published %+v, want the look task stored for the tester's role", published)
	}
	return f
}
