package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestNativeParentResumesBothWaitsInItsOriginalSlot(t *testing.T) {
	ctx := t.Context()
	clock := new(hourClock)
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.AdmissionCap = 1
	cfg.Gates.Design = config.DesignGateOff.Steps()
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	listener := newNoticeListener()
	sent := make(chan acceptedWaitDelivery, 32)
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			var message listenerwire.SendRequest
			if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			select {
			case sent <- acceptedWaitDelivery{request: message, at: clock.Now()}:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, `{}`)
			return
		}
		listener.ServeHTTP(w, r)
	}))
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL

	origin, err := url.Parse(board.base)
	if err != nil {
		t.Fatal(err)
	}
	grants := &nativeSlotGrantTrace{byIssue: make(map[string][]string)}
	front := httptest.NewServer(grants.observe(httputil.NewSingleHostReverseProxy(origin)))
	t.Cleanup(front.Close)
	board.acceptProofsAt(front.URL)
	cfg.DispatchURL = front.URL
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": cfg.Project, "name": "Native issue slots"}, nil)
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository", map[string]string{"repo": liveRepo}, nil)
	client := typedPlanDispatchClient(t, cfg)
	parent := createBlockersIssue(t, board.base, cfg.Project, "Parent with a native task wait", "", nil)
	contender := createBlockersIssue(t, board.base, cfg.Project, "Independent candidate for the slot", "", nil)
	child := createBlockersIssue(t, board.base, cfg.Project, "Native child candidate", parent, nil)
	blocker := createUnhandedIssue(t, board.base, cfg.Project, "Ordinary linked dependency")
	setDispatchStatus(t, board.base, blocker, "in_progress")
	setDispatchStatus(t, board.base, child, "triage")
	setDispatchStatus(t, board.base, contender, "triage")
	tester := dispatch.WorkflowTask{ID: "check", Role: "tester", Type: "testing", Agent: "tester", Needs: []string{}, Merges: new(false)}
	delegate := dispatch.WorkflowTask{ID: "child", ChildIssue: child, Role: "implementer", Type: "implementation", Needs: []string{}, Merges: new(false)}
	for issue, tasks := range map[string][]dispatch.WorkflowTask{parent: {tester, delegate}, child: {tester}} {
		if _, err := client.PutTaskPlan(ctx, issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
		}); err != nil {
			t.Fatalf("select the native plan for %s: %v", issue, err)
		}
	}
	rt := fake.NewRuntime()
	rt.InPod = true
	built := &built{}
	o := fakeRuntime(rt, built)
	o.githubAPI, o.workflowTokens = github, &workflowTokenRecorder{}
	o.outboxSweep = 100 * time.Millisecond
	o.outboxNow = clock.Now
	d := startDaemon(t, cfg, o)
	setDispatchStatus(t, board.base, parent, "todo")

	pool := built.store.Pool()
	original := testwait.Until(t, "the parent to hold the only actual slot", func() (nativeWaitSlotRow, bool) {
		row, err := readNativeWaitSlot(ctx, pool, parent)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return row, err == nil
	})
	started := testwait.Until(t, "the admitted parent's native tester process", func() (store.SavedTaskLaunch, bool) {
		view := readTypedPlan(t, client, parent)
		work := typedPlanSlot(t, view, tester.ID)
		if work.Attempt == "" {
			return store.SavedTaskLaunch{}, false
		}
		launch, found, err := built.store.LatestTaskLaunch(ctx, parent, work.Key, work.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		return launch, found && launch.ProcessGeneration != 0 && slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool {
			return call.Spec.Claim == launch.Claim
		})
	})
	launch := lastLaunch(t, rt, started.Claim)
	sh := dialShim(t, built.address, launch.BootToken)
	session, secret := registerLaunch(t, d, launch)
	listener.holds(string(started.Claim), session)
	status, body := d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: started.Claim, SessionID: session, Secret: secret, Generation: launch.Generation,
	}, false)
	if status != http.StatusNoContent {
		t.Fatalf("ready native tester = %d %s, want 204", status, body)
	}
	prompt := sh.prompt()
	sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	awaitClaim := func(want supervise.ClaimState) {
		t.Helper()
		testwait.Eventually(t, "the original session "+session+" to become "+string(want), func() bool {
			held, found, err := built.store.ReadClaim(ctx, started.Claim)
			if err != nil {
				t.Fatal(err)
			}
			return found && held.State == want && held.Session == session && held.Generation == launch.Generation
		})
	}
	awaitClaim(supervise.StateWorking)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, parent, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the admitted parent's architect to launch", func() bool {
		return slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Claim == architect })
	})
	grant := architectGrants(t, d, lastLaunch(t, rt, architect), parent)
	status, body = d.request(http.MethodPost, "/legion/v1/gates/register", api.GateRegisterRequest{
		GrantID: grant(), Issue: parent, ArtifactID: dispatchPrimaryArtifact(t, board.base, parent), Version: 1,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the admitted parent's spec = %d %s", status, body)
	}
	initialGrants := grants.of(parent)
	if len(initialGrants) == 0 || !strings.HasPrefix(initialGrants[0], "legion:admission:") ||
		slices.ContainsFunc(initialGrants, func(key string) bool { return key != initialGrants[0] }) {
		t.Fatalf("the fresh parent had no single checked Dispatch grant identity: %v", initialGrants)
	}
	assertRetained := func(when string) {
		t.Helper()
		row, err := readNativeWaitSlot(ctx, pool, parent)
		if err != nil || row != original || row.releasedForWait {
			t.Fatalf("%s: parent's slot or local rank changed from %+v to %+v (%v)", when, original, row, err)
		}
		if got := grants.of(parent); !slices.Equal(got, initialGrants) {
			t.Fatalf("%s: the current parent requested another admission grant: before %v, after %v", when, initialGrants, got)
		}
		for _, candidate := range []string{child, contender} {
			if got := grants.of(candidate); len(got) != 0 {
				t.Fatalf("%s: %s requested checked grants %v before capacity was free", when, candidate, got)
			}
			if _, err := readNativeWaitSlot(ctx, pool, candidate); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("%s: %s has a slot or unreadable slot state: %v", when, candidate, err)
			}
		}
		saved, found, err := built.store.LatestTaskLaunch(ctx, parent, started.Task, started.Attempt)
		if err != nil || !found || saved.Launch != started.Launch || saved.Claim != started.Claim || saved.Session != session ||
			saved.ProcessGeneration != started.ProcessGeneration {
			t.Fatalf("%s: the native attempt changed launch, process, or session: %+v, found %t, error %v", when, saved, found, err)
		}
	}

	deadline := clock.Now().UTC().Truncate(time.Second).Add(25 * time.Second)
	status, body = d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{
		ClaimToken: started.Claim, SessionID: session, Secret: secret, WaitingOn: "the native test's retry time", WakeAt: deadline.Format(time.RFC3339),
	}, false)
	var declared api.WaitResponse
	if status != http.StatusOK || json.Unmarshal(body, &declared) != nil || declared.Wait == nil ||
		declared.Wait.TaskAttempt != started.Attempt || declared.Wait.TaskLaunch != started.Launch || !declared.Wait.WakeAt.Equal(deadline) {
		t.Fatalf("declare the exact native task's wait = %d %s", status, body)
	}
	waitID := declared.Wait.ID
	sh.send(shimwire.AgentEnd{})
	sh.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
	awaitClaim(supervise.StateIdle)
	setDispatchStatus(t, board.base, contender, "todo")
	setDispatchStatus(t, board.base, child, "todo")
	for _, candidate := range []string{child, contender} {
		view := readTypedPlan(t, client, candidate)
		if !view.Admission.Eligible || view.Status != "todo" {
			t.Fatalf("candidate %s is not eligible while the parent waits: %+v", candidate, view.Admission)
		}
	}
	if view := readTypedPlan(t, client, child); view.Parent == nil || view.Parent.Issue != parent || view.Parent.TaskKey == "" {
		t.Fatalf("the child is not bound under the admitted parent: %+v", view.Parent)
	}
	testwait.Eventually(t, "the daemon's line to include both eligible competitors", d.stateMeets(func(s api.State) bool {
		return slices.Contains(s.Admission.Waiting, child) && slices.Contains(s.Admission.Waiting, contender)
	}))
	readStandingWait := func(ended bool) bool {
		view := readTypedPlan(t, client, parent)
		return slices.ContainsFunc(view.TaskWaits(), func(wait report.TaskWait) bool {
			return wait.ID == waitID && wait.Attempt == started.Attempt && wait.Launch == started.Launch && wait.Session == session &&
				(wait.EndedAt != nil) == ended && wait.Current != ended
		})
	}
	if !readStandingWait(false) {
		t.Fatal("the exact Dispatch wait ended before both contenders reached the admission line")
	}
	assertRetained("while the declared wait stands beside both contenders")

	remaining := deadline.Sub(clock.Now())
	if remaining <= 0 {
		t.Fatal("the declared wait reached its deadline before both contenders were observed")
	}
	clock.pass(remaining)
	waitForWake := time.NewTimer(taskCutoverObservation)
	defer waitForWake.Stop()
waitNotice:
	for {
		select {
		case delivery := <-sent:
			message := delivery.request
			if !strings.Contains(message.Message, waitID) {
				continue
			}
			if delivery.at.Before(deadline) {
				t.Fatalf("native wait %s reached %s at %s before its deadline %s", waitID, session, delivery.at, deadline)
			}
			if message.TargetSession != session || message.IdempotencyKey == "" || message.Handoff == nil || *message.Handoff {
				t.Fatalf("the native wait delivery lost its original non-handoff session or identity: %+v", message)
			}
			break waitNotice
		case <-waitForWake.C:
			t.Fatalf("no delivery ending native wait %s reached session %s", waitID, session)
		}
	}
	testwait.Eventually(t, "Dispatch to confirm the exact wait ended", func() bool { return readStandingWait(true) })
	sh.send(shimwire.AgentStart{})
	awaitClaim(supervise.StateWorking)
	assertRetained("after a turn resumes on the original session")
	sh.send(shimwire.AgentEnd{})
	awaitClaim(supervise.StateIdle)
	if err := seedTransact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update issues set phase = $2 where key = $1`, parent, phase.Testing)
		if err != nil || tag.RowsAffected() != 1 {
			return fmt.Errorf("retain the previous phase beside the native task: changed %d rows, error %v", tag.RowsAffected(), err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	setLink := func(blockers []string) {
		t.Helper()
		var patch struct {
			LastSeq int64 `json:"last_seq"`
		}
		dispatchCall(t, board.base, http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"blocked_by": blockers}, &patch)
		if patch.LastSeq == 0 {
			t.Fatal("Dispatch did not return the exact link write sequence")
		}
		view := readTypedPlan(t, client, parent)
		if view.Plan == nil || view.PositionalPlan() || !slices.Equal(view.Admission.BlockedBy, blockers) ||
			slices.ContainsFunc(view.TaskWaits(), func(wait report.TaskWait) bool { return wait.EndedAt == nil && wait.Current }) {
			t.Fatalf("expected only the native links %v: admission %+v, task waits %+v", blockers, view.Admission, view.TaskWaits())
		}
		var visible record.VisibleBlockers
		var found bool
		if !testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool {
			read, err := store.ReadOnly(ctx, pool, "read current native link wait", func(ctx context.Context, tx pgx.Tx) (map[string]record.VisibleBlockers, error) {
				return record.NewStore().VisibleBlockers(ctx, tx, cfg.Project)
			})
			if err != nil {
				t.Fatal(err)
			}
			visible, found = read[parent]
			return found && visible.Revision >= patch.LastSeq && slices.Equal(visible.Keys, blockers)
		}) {
			t.Fatalf("daemon link mirror for %v at Dispatch write %d and view %d: blocker row %+v, found %t",
				blockers, patch.LastSeq, view.Revision, visible, found)
		}
	}
	setLink([]string{blocker})
	assertRetained("while the native link wait stands with no declared wait")
	setLink([]string{})
	sh.send(shimwire.AgentStart{})
	awaitClaim(supervise.StateWorking)
	assertRetained("after the link clears and the same session resumes")
	sh.send(shimwire.AgentEnd{})
	awaitClaim(supervise.StateIdle)
	assertRetained("before the explicit stop")

	setDispatchStatus(t, board.base, parent, "backlog")
	testwait.Eventually(t, "the real stop to release the original slot and admit the unrelated candidate", func() bool {
		_, parentErr := readNativeWaitSlot(ctx, pool, parent)
		row, otherErr := readNativeWaitSlot(ctx, pool, contender)
		if parentErr != nil && !errors.Is(parentErr, pgx.ErrNoRows) || otherErr != nil && !errors.Is(otherErr, pgx.ErrNoRows) {
			t.Fatalf("read slots after the explicit stop: parent %v, candidate %v", parentErr, otherErr)
		}
		return errors.Is(parentErr, pgx.ErrNoRows) && otherErr == nil && row.index == original.index && len(grants.of(contender)) != 0
	})
}

type nativeWaitSlotRow struct {
	index           int
	admitted        time.Time
	writer          string
	rank            string
	releasedForWait bool
}

func readNativeWaitSlot(ctx context.Context, pool *store.Pool, issue string) (nativeWaitSlotRow, error) {
	return store.ReadOnly(ctx, pool, "read native slot identity", func(ctx context.Context, tx pgx.Tx) (nativeWaitSlotRow, error) {
		var row nativeWaitSlotRow
		err := tx.QueryRow(ctx, `select s.index, s.admitted_at, s.xmin::text, i.rank, i.released_for_wait_at is not null
			from slots s join issues i on i.key = s.issue where s.issue = $1`, issue).
			Scan(&row.index, &row.admitted, &row.writer, &row.rank, &row.releasedForWait)
		return row, err
	})
}

type nativeSlotGrantTrace struct {
	mu      sync.Mutex
	byIssue map[string][]string
}

func (g *nativeSlotGrantTrace) of(issue string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.byIssue[issue])
}

func (g *nativeSlotGrantTrace) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if issue, ok := strings.CutPrefix(r.URL.Path, "/api/v2/issues/"); ok && r.Method == http.MethodPatch && !strings.Contains(issue, "/") {
			body, err := io.ReadAll(r.Body)
			r.Body.Close()
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			var patch struct {
				CheckAdmission bool `json:"check_admission"`
			}
			if err := json.Unmarshal(body, &patch); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if patch.CheckAdmission {
				g.mu.Lock()
				g.byIssue[issue] = append(g.byIssue[issue], r.Header.Get(dispatch.IdempotencyKeyHeader))
				g.mu.Unlock()
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		next.ServeHTTP(w, r)
	})
}

type blockerReadBeforeGraphProbe struct {
	record.Store
	calls []string
	bulk  int
	fail  bool
}

func (p *blockerReadBeforeGraphProbe) VisibleBlockers(ctx context.Context, tx pgx.Tx, project string) (map[string]record.VisibleBlockers, error) {
	p.bulk++
	return p.Store.VisibleBlockers(ctx, tx, project)
}

func (p *blockerReadBeforeGraphProbe) VisibleBlockersForIssue(ctx context.Context, tx pgx.Tx, project, issue string) (record.VisibleBlockers, error) {
	p.calls = append(p.calls, project+"/"+issue)
	if p.fail {
		var fault int
		return record.VisibleBlockers{}, tx.QueryRow(ctx, `select 1 / 0`).Scan(&fault)
	}
	return p.Store.VisibleBlockersForIssue(ctx, tx, project, issue)
}

func TestNativeBlockerReadFailureDoesNotPreemptTaskClose(t *testing.T) {
	const project, issue, other = "LEGION", "LEGION-583", "LEGION-584"
	ctx := t.Context()
	st := openOutboxStore(t, isolatedOutboxPool(t))
	pool := st.Pool()
	if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, $2, 'Native dependent', 'testing', 1, 'in_progress', 'A', 12)`, issue, project); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue); err != nil {
		t.Fatal(err)
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := store.LockAdmission(ctx, tx); err != nil {
			return err
		}
		return records.PutVisibleBlockers(ctx, tx, project, map[string]record.VisibleBlockers{
			issue: {Revision: 11, Keys: []string{"LEGION-585"}},
			other: {Revision: 12, Keys: []string{"LEGION-586"}},
		})
	})
	requests := make(chan dispatch.CloseRequest, 4)
	server := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/api/v2/issues/"+issue+"/close" {
			http.NotFound(out, req)
			return
		}
		var request dispatch.CloseRequest
		if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
			http.Error(out, err.Error(), http.StatusBadRequest)
			return
		}
		requests <- request
		_, _ = io.WriteString(out, `{}`)
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	reader := &blockerReadBeforeGraphProbe{Store: record.NewStore(), fail: true}
	w := &workflowRuntime{bootStore: st, pool: pool, records: reader, log: quietLogger(), dispatch: client,
		requestClose: client.RequestClose, dispatchProject: project, projectID: "legion", issueReconcileWake: make(chan struct{}, 1)}
	snapshot := dispatch.WorkflowSnapshot{
		Issue: issue, Project: project, Revision: 12, Open: true, Labeled: true, Status: "in_progress",
		Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan:      &dispatch.WorkflowPlan{ID: "selected", Generation: 1, Source: "owner", ArtifactID: new("owner-plan"), Version: new(1), Tasks: []dispatch.WorkflowTask{}},
		Tasks:     []dispatch.WorkflowTaskSlot{{Key: "removed-task", Cancelled: true, CancelReason: new("owner removed it")}},
	}
	err := w.applyTaskSnapshot(ctx, snapshot, client, nil)
	var postgres interface{ SQLState() string }
	if !errors.As(err, &postgres) || postgres.SQLState() != "22012" || len(reader.calls) != 1 || reader.calls[0] != project+"/"+issue || reader.bulk != 0 {
		t.Fatalf("the blocker-display query did not report its PostgreSQL error: point=%v, error=%v", reader.calls, err)
	}
	if w.owesIssueReconcile() || len(w.issueReconcileWake) != 0 {
		t.Fatalf("the failed query unexpectedly owed a keyed reconcile for %s", issue)
	}
	if len(requests) != 1 {
		t.Fatalf("blocker point-read failure suppressed the independent close: requests=%d", len(requests))
	}
	first := <-requests
	if first.RequestID == "" || first.ExpectedRevision != snapshot.Revision {
		t.Fatalf("faulted snapshot sent the wrong close request: %+v", first)
	}
	t.Log("the blocker point read returned SQLSTATE 22012 for retry after the independent close reached HTTP")
	reader.fail = false
	if err := w.applyTaskSnapshot(ctx, snapshot, client, nil); err != nil {
		t.Fatalf("retry the same eligible snapshot: %v", err)
	}
	if len(requests) != 1 || <-requests != first || len(w.issueReconcileWake) != 1 ||
		len(w.issueReconcileOwed.issues) != 1 || !w.issueReconcileOwed.issues[issue] ||
		len(reader.calls) != 2 || reader.calls[1] != project+"/"+issue || reader.bulk != 0 {
		t.Fatalf("retry changed the stable close request or keyed wake: owed=%+v point=%v bulk=%d", w.issueReconcileOwed, reader.calls, reader.bulk)
	}
	otherRow, err := store.ReadOnly(ctx, pool, "read the companion blocker", func(ctx context.Context, tx pgx.Tx) (record.VisibleBlockers, error) {
		return reader.Store.VisibleBlockersForIssue(ctx, tx, project, other)
	})
	if err != nil || otherRow.Revision != 12 || len(otherRow.Keys) != 1 || otherRow.Keys[0] != "LEGION-586" {
		t.Fatalf("retry changed the companion blocker: %+v, %v", otherRow, err)
	}
	t.Log("the recovered point lookup retried the stable HTTP close and queued only its issue")
}
