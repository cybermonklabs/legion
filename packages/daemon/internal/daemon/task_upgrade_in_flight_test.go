package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAnInFlightIssueCrossesTheUpgradeOnItsOriginalTesterAttempt carries one issue that the release before left
// at its tester's step across the upgrade to the task engine, on real Dispatch behind a relay that can hold
// Dispatch's replies. The original tester's report waits in the daemon before conversion; the candidate converts
// the issue while that session is held, survives an interruption before Dispatch's commit and the loss of the
// import's and the report's replies, keeps the controller's pause, and continues at the review once the
// original attempt's report counts.
func TestAnInFlightIssueCrossesTheUpgradeOnItsOriginalTesterAttempt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	natsURL := workflowNATS(t)
	relay := newInFlightRelay(t)
	left := defaultStepsAtTesting
	left.countedImplementer = true
	r := seedLeftIssueRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL,
		env: []string{"DISPATCH_PROOF_ORIGINS=" + relay.server.URL}}), left)
	relay.forward(r.dispatch.base, r.key)
	client := typedPlanDispatchClient(t, r.cfg)
	branch := claim.IssueBranch(r.key)
	head := r.repo.Head(t, branch)
	r.repo.Identify(attestationRepositoryID)
	var pull struct {
		attestationPullObservation
		Title string `json:"title"`
	}
	r.hub(r.left.task, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, r.number), nil, http.StatusOK, &pull)
	if pull.ID == 0 || pull.Head.SHA != head {
		t.Fatalf("the retained pull %d does not stand at the tester's head %s: %+v", r.number, head, pull)
	}
	recordAttestationPull(r.tasksRig, attestationProvider(r.tasksRig), r.number, pull.ID, pull.Title, branch, head, r.repo.Head(t, "main"), pull.UpdatedAt)
	verification := r.document("verification.md", `:::check{#retained-proof when="before_merge" surface="cli" run="check retained work" negative_control="The check fails when the retained change is removed."}
Verify the change the earlier release left on the issue branch.
:::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	if _, err := r.st.Pool().Exec(ctx, `insert into project_pauses (project, began_at, by_kind, by_session, reason)
		values ($1, now() - interval '1 hour', 'controller', 'ses_controller', 'the controller paused the project before the upgrade')`, r.cfg.Project); err != nil {
		t.Fatalf("pause %s as the controller of the release before: %v", r.cfg.Project, err)
	}

	tester, session := r.token(claim.RoleTester), r.sessions[claim.RoleTester]
	run := releaseBeforeStepID(r.key, 1, left.task, "step", left.place, 0)
	implemented := store.LegacyTaskRun{Generation: 1, Task: left.task, Kind: "step", Place: 1, Starts: 1}.ID(r.key)
	facts := report.Facts{Summary: "Tested the retained change.", Verdict: "pass", Commit: head, Body: "{}"}
	if matched, err := store.StageLegacyTaskWorkflowReport(ctx, r.st.Pool(), r.key, tester, session, 1, facts); err != nil || !matched {
		t.Fatalf("stage the original tester's report through the earlier report route before conversion: matched %t, error %v", matched, err)
	}

	nothingImported := func(at string) {
		t.Helper()
		view := readTypedPlan(t, client, r.key)
		if view.Plan != nil && len(view.Plan.Tasks) != 0 || len(view.Attempts) != 0 || len(view.Tasks) != 0 {
			t.Fatalf("%s: Dispatch shows part of the import of %s: plan %+v, tasks %+v, attempts %+v",
				at, r.key, view.Plan, view.Tasks, view.Attempts)
		}
	}
	unreceived := func(at string) {
		t.Helper()
		staged, err := store.ReadTaskWorkflowReports(ctx, r.st.Pool(), r.key)
		if err != nil || len(staged) != 1 || staged[0].Attempt != run || staged[0].Session != session || staged[0].Launch != 1 {
			t.Fatalf("%s: the daemon does not keep the original tester's report awaiting Dispatch's receipt: %+v, %v", at, staged, err)
		}
	}
	notImported := func(at string) store.TaskWorkflowImportStage {
		t.Helper()
		stage, err := store.ReadTaskWorkflowImport(ctx, r.st.Pool(), r.key)
		if err != nil || stage.ID == "" || stage.Imported {
			t.Fatalf("%s: the daemon counts the import of %s as received: %+v, %v", at, r.key, stage, err)
		}
		return stage
	}
	launchedNothing := func(at string) {
		t.Helper()
		if launched := r.launchesSince(0); len(launched) != 0 {
			t.Fatalf("%s: the paused copy of %s launched %v, want nothing while the controller's pause stands", at, r.key, launched)
		}
	}
	held := func(signal <-chan struct{}) func() bool {
		return func() bool {
			select {
			case <-signal:
				return true
			default:
				return false
			}
		}
	}

	r.cfg.DispatchURL = relay.server.URL
	blocked, release := holdInFlightImportAtCommit(t, r.dispatch.database, r.key)
	r.boot()
	if !testwait.Holds(leftIssueWait, 50*time.Millisecond, blocked) {
		stage, err := store.ReadTaskWorkflowImport(ctx, r.st.Pool(), r.key)
		t.Fatalf("B did not bring the import of %s to Dispatch's commit while the original tester's session %s is held: staged payload %t, %v",
			r.key, session, len(stage.Payload) != 0, err)
	}
	nothingImported("at Dispatch's commit")
	unreceived("at Dispatch's commit")
	staged := notImported("at Dispatch's commit")
	launchedNothing("at Dispatch's commit")
	r.d.stop()
	testwait.WithinPolling(t, leftIssueWait, 50*time.Millisecond, "the stopped daemon's import transaction to roll back", func() bool { return !blocked() })
	nothingImported("after the interruption before Dispatch's commit")
	release()

	var payload map[string]any
	if err := json.Unmarshal(staged.Payload, &payload); err != nil {
		t.Fatalf("decode the staged import of %s: %v", r.key, err)
	}
	var refusal *dispatch.Error
	if _, err := client.ImportTaskWorkflow(ctx, r.key, misreportedImport(t, payload, implemented)); !errors.As(err, &refusal) || refusal.Status != http.StatusConflict {
		t.Fatalf("an import whose implementation report names another attempt = %v, want 409", err)
	}
	nothingImported("after the refused import")

	relay.loseImport.Store(true)
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	testwait.ReceiveWithin(t, leftIssueWait, "the lost reply of the committed import", "Dispatch must commit the import before its reply is lost", relay.lostImport)
	committed := readTypedPlan(t, client, r.key)
	original, found := taskAttemptOf(committed, run)
	if !found || len(original.Launches) != 1 || original.Launches[0].Session != session || original.Launches[0].Number != 1 || original.Report != nil {
		t.Fatalf("the committed import of %s does not hold the original tester attempt %s at launch 1 in session %s before its report: %+v",
			r.key, run, session, committed.Attempts)
	}
	if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
		stage, err := store.ReadTaskWorkflowImport(ctx, r.st.Pool(), r.key)
		return err != nil || stage.Imported
	}) {
		notImported("while the import's reply is lost")
	}
	unreceived("while the import's reply is lost")
	launchedNothing("while the import's reply is lost")
	r.d.stop()
	relay.loseImport.Store(false)

	relay.holdReport.Store(true)
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	if !testwait.Holds(leftIssueWait, 50*time.Millisecond, held(relay.heldReport)) {
		staged, err := store.ReadTaskWorkflowReports(ctx, r.st.Pool(), r.key)
		if err == nil && len(staged) == 0 {
			t.Fatalf("the daemon discarded the original tester's report of %s after the import, before Dispatch gave it a receipt", r.key)
		}
		t.Fatalf("B did not send Dispatch the original tester's report of %s after the import: reports awaiting a receipt %+v, %v", r.key, staged, err)
	}
	accepted, found := taskAttemptOf(readTypedPlan(t, client, r.key), run)
	if !found || accepted.Report == nil || !accepted.Report.ForLaunch(r.key, run, 1, session) || accepted.Report.Commit != head ||
		!accepted.Report.Facts.SameAs(facts) {
		t.Fatalf("Dispatch did not keep the original tester's report on attempt %s: %+v", run, accepted)
	}
	unreceived("while the report's reply is lost")
	launchedNothing("while the report's reply is lost")
	r.d.stop()
	relay.holdReport.Store(false)

	rebindHeldPorts(t, &r.cfg)
	r.boot()
	if !testwait.Holds(leftIssueWait, 50*time.Millisecond, func() bool {
		staged, err := store.ReadTaskWorkflowReports(ctx, r.st.Pool(), r.key)
		return err == nil && len(staged) == 0
	}) {
		staged, err := store.ReadTaskWorkflowReports(ctx, r.st.Pool(), r.key)
		t.Fatalf("the daemon did not recover the receipt of the original tester's report: awaiting %+v, %v", staged, err)
	}
	r.converted()
	if stage, err := store.ReadTaskWorkflowImport(ctx, r.st.Pool(), r.key); err != nil || stage.ID != staged.ID {
		t.Fatalf("the recovered import of %s is %+v, want the staged import %s: %v", r.key, stage.ID, staged.ID, err)
	}
	imports, keys := relay.seen()
	if len(imports) < 2 || slices.ContainsFunc(imports, func(body []byte) bool { return !bytes.Equal(body, imports[0]) }) {
		t.Fatalf("the retries after the interruptions sent %d imports of %s that differ", len(imports), r.key)
	}
	if len(keys) < 2 || slices.ContainsFunc(keys, func(key string) bool { return key != keys[0] }) {
		t.Fatalf("the retries of the original tester's report sent the keys %v, want one key", keys)
	}
	recovered := readTypedPlan(t, client, r.key)
	kept, found := taskAttemptOf(recovered, run)
	if !found || kept.Report == nil || kept.Report.ID != accepted.Report.ID || len(kept.Launches) != 1 ||
		kept.Launches[0].Session != session || kept.Launches[0].Number != 1 {
		t.Fatalf("the recovery replaced the original report %s or launch of %s: %+v", accepted.Report.ID, run, kept)
	}
	if testwait.Holds(3*time.Second, 100*time.Millisecond, func() bool { return len(r.launchesSince(0)) > 0 }) {
		t.Fatalf("the paused copy of %s launched %v, want nothing while the controller's pause stands", r.key, r.launchesSince(0))
	}
	if recovered.Plan == nil || len(recovered.Plan.Tasks) != 3 {
		t.Fatalf("the implementation, test and review of %s did not become three selected tasks: %+v", r.key, recovered.Plan)
	}
	implementation, test, review := recovered.Plan.Tasks[0], recovered.Plan.Tasks[1], recovered.Plan.Tasks[2]
	if implementation.Role != "implementer" || test.Role != "tester" || review.Role != "reviewer" ||
		!slices.Equal(test.Needs, []string{implementation.ID}) || !slices.Equal(review.Needs, []string{test.ID}) ||
		!slices.Equal(review.Attests, []string{implementation.ID}) {
		t.Fatalf("the converted graph of %s lost its ordered implementation, test and review: %+v", r.key, recovered.Plan.Tasks)
	}
	if slot := typedPlanSlot(t, recovered, implementation.ID); slot.Attempt != implemented || slot.Ready || slot.LaunchReady {
		t.Fatalf("the settled implementation of %s is offered again: slot %+v, want attempt %s held and not ready", r.key, slot, implemented)
	}
	if earlier, found := taskAttemptOf(recovered, implemented); !found || earlier.Decision != "pass" || earlier.Report == nil || earlier.Report.Commit != head {
		t.Fatalf("the earlier implementation of %s lost its passed result at %s: %+v", r.key, head, earlier)
	}
	if len(kept.Inputs) != 1 || kept.Inputs[0].Attempt != implemented || !kept.Inputs[0].Attests {
		t.Fatalf("the original tester attempt of %s tests %+v, want the earlier implementation %s", r.key, kept.Inputs, implemented)
	}
	if slot := typedPlanSlot(t, recovered, review.ID); slot.Attempt != "" || slot.Ready || slot.LaunchReady {
		t.Fatalf("the review of %s can start before the original test passes its check: %+v", r.key, slot)
	}
	var earlierRead struct {
		Tasks []struct {
			Steps []inFlightEarlierStep `json:"steps"`
		} `json:"tasks"`
	}
	r.person(http.MethodGet, "/api/v1/issues/"+r.key+"/steps", nil, http.StatusOK, &earlierRead)
	var earlierSteps []inFlightEarlierStep
	for _, task := range earlierRead.Tasks {
		earlierSteps = append(earlierSteps, task.Steps...)
	}
	if !slices.Contains(earlierSteps, inFlightEarlierStep{ID: implemented, Role: "implementer", Session: "ses_implementer_" + strings.ToLower(r.key), Result: "passed"}) ||
		!slices.Contains(earlierSteps, inFlightEarlierStep{ID: run, Role: "tester", Session: session}) {
		t.Fatalf("the earlier clients' read of %s's steps lost the passed implementation %s or the running test %s after the import: %+v",
			r.key, implemented, run, earlierSteps)
	}

	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]string{
		"check": "retained-proof", "verdict": "pass", "commit": head,
		"surface": "cli", "run": "check retained work", "observed": "The retained change passed the check.",
		"negative_control": "The check failed when the retained change was removed.",
	}, http.StatusCreated, nil)
	testwait.WithinPolling(t, leftIssueWait, 50*time.Millisecond, "the original tester's attempt to pass on its check", func() bool {
		attempt, _ := taskAttemptOf(readTypedPlan(t, client, r.key), run)
		return attempt.Decision == "pass"
	})
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true); status != http.StatusOK {
		t.Fatalf("resume %s = %d %s, want 200", r.cfg.Project, status, body)
	}
	r.meet(claim.RoleArchitect)
	r.resumedInItsSession(claim.RoleArchitect)
	r.resumedStep("the review after the original tester's pass")
	reviewed := r.walked[0]
	brief := taskIdentityPattern.FindStringSubmatch(reviewed.text)
	var identity reportTaskIdentity
	if brief == nil || json.Unmarshal([]byte(brief[1]), &identity) != nil || identity.Run == run || identity.Phase != "reviewing" || reviewed.token == tester {
		t.Fatalf("the first work after the pause is %s's %q, want a review of its own attempt after the tester's %s", reviewed.token, reviewed.text, run)
	}
	continued := readTypedPlan(t, client, r.key)
	if slot := typedPlanSlot(t, continued, review.ID); slot.Attempt != identity.Run {
		t.Fatalf("the review slot of %s holds %+v, want the reviewer's attempt %s", r.key, slot, identity.Run)
	}
	after, _ := taskAttemptOf(continued, run)
	if after.Report == nil || after.Report.ID != accepted.Report.ID || after.Decision != "pass" || len(after.Launches) != 1 {
		t.Fatalf("the review started with the original tester attempt at %+v, want its one launch and receipt %s", after, accepted.Report.ID)
	}
	reviewer := string(reviewed.token)
	want := []string{"Resume " + string(r.token(claim.RoleArchitect)), "Spawn " + reviewer}
	if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
		launched := r.launchesSince(0)
		slices.Sort(launched)
		return !slices.Equal(launched, want)
	}) {
		t.Fatalf("after the pause %s launched %v, want only %v: the original tester finished without a launch", r.key, r.launchesSince(0), want)
	}

	if _, err := store.StageLegacyTaskWorkflowReport(ctx, r.st.Pool(), r.key, tester, session, 1, facts); err != nil {
		t.Fatalf("a replay of the original tester's report through the earlier report route = %v, want its one receipt", err)
	}
	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	mark := len(r.rt.Calls())
	r.boot()
	if testwait.Holds(3*time.Second, 100*time.Millisecond, func() bool { return len(r.launchesSince(mark)) > 0 }) {
		t.Fatalf("the next boot of %s launched %v again", r.key, r.launchesSince(mark))
	}
	if staged, err := store.ReadTaskWorkflowReports(ctx, r.st.Pool(), r.key); err != nil || len(staged) != 0 {
		t.Fatalf("the replayed report of %s still waits for a receipt after the next boot: %+v, %v", r.key, staged, err)
	}
	replayed, _ := taskAttemptOf(readTypedPlan(t, client, r.key), run)
	imported, replayedKeys := relay.seen()
	if replayed.Report == nil || replayed.Report.ID != accepted.Report.ID || len(replayed.Launches) != 1 || len(imported) != len(imports) ||
		slices.ContainsFunc(replayedKeys, func(key string) bool { return key != keys[0] }) {
		t.Fatalf("the next boot of %s applied its work again: attempt %+v, %d imports (was %d), report keys %v",
			r.key, replayed, len(imported), len(imports), replayedKeys)
	}
}

type inFlightEarlierStep struct {
	ID      string `json:"id"`
	Role    string `json:"role"`
	Session string `json:"session"`
	Result  string `json:"result"`
}

type inFlightRelay struct {
	t          *testing.T
	server     *httptest.Server
	target     atomic.Pointer[url.URL]
	issue      atomic.Pointer[string]
	loseImport atomic.Bool
	holdReport atomic.Bool
	lostImport chan struct{}
	heldReport chan struct{}
	mu         sync.Mutex
	imports    [][]byte
	reportKeys []string
}

func newInFlightRelay(t *testing.T) *inFlightRelay {
	t.Helper()
	relay := &inFlightRelay{t: t, lostImport: make(chan struct{}, 1), heldReport: make(chan struct{}, 1)}
	proxy := &httputil.ReverseProxy{
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) { w.WriteHeader(http.StatusBadGateway) },
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(relay.target.Load())
			req.Out.Host = req.In.Host
			req.Out.Header.Set("Accept-Encoding", "identity")
		},
		ModifyResponse: relay.hold,
	}
	relay.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPut && req.Body != nil {
			body, err := io.ReadAll(req.Body)
			_ = req.Body.Close()
			if err != nil {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			relay.record(req, body)
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(relay.server.Close)
	return relay
}

func (relay *inFlightRelay) forward(base, issue string) {
	target, err := url.Parse(base)
	if err != nil {
		relay.t.Fatal(err)
	}
	relay.target.Store(target)
	relay.issue.Store(&issue)
}

func (relay *inFlightRelay) isImport(req *http.Request) bool {
	issue := relay.issue.Load()
	return issue != nil && req.Method == http.MethodPut && req.URL.Path == "/api/v2/issues/"+*issue+"/workflow/import"
}

func (relay *inFlightRelay) isReport(req *http.Request) bool {
	issue := relay.issue.Load()
	return issue != nil && req.Method == http.MethodPut && strings.HasPrefix(req.URL.Path, "/api/v2/issues/"+*issue+"/runs/") &&
		strings.HasSuffix(req.URL.Path, "/reports")
}

func (relay *inFlightRelay) record(req *http.Request, body []byte) {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	switch {
	case relay.isImport(req):
		relay.imports = append(relay.imports, body)
	case relay.isReport(req):
		relay.reportKeys = append(relay.reportKeys, req.Header.Get(dispatch.IdempotencyKeyHeader))
	}
}

func (relay *inFlightRelay) seen() ([][]byte, []string) {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	return slices.Clone(relay.imports), slices.Clone(relay.reportKeys)
}

func (relay *inFlightRelay) hold(reply *http.Response) error {
	if reply.StatusCode != http.StatusOK {
		return nil
	}
	switch {
	case relay.isImport(reply.Request) && relay.loseImport.Load():
		signalInFlight(relay.lostImport)
		return errInFlightReplyLost
	case relay.isReport(reply.Request) && relay.holdReport.Load():
		signalInFlight(relay.heldReport)
		<-reply.Request.Context().Done()
		return reply.Request.Context().Err()
	default:
		return nil
	}
}

var errInFlightReplyLost = errors.New("the relay lost Dispatch's reply")

func signalInFlight(signal chan struct{}) {
	select {
	case signal <- struct{}{}:
	default:
	}
}

func holdInFlightImportAtCommit(t *testing.T, database, issue string) (blocked func() bool, release func()) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("open the isolated Dispatch database to hold the import at its commit: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(testwait.Context(t)) })
	var issueSQL string
	if err := conn.QueryRow(ctx, `select quote_literal($1::text)`, issue).Scan(&issueSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `
		create function test_hold_in_flight_import() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(7201, 4188);
			return new;
		end $$;
		create constraint trigger test_hold_in_flight_import after insert on workflow_task_imports
		deferrable initially deferred for each row when (new.issue_key = `+issueSQL+`) execute function test_hold_in_flight_import();
		select pg_advisory_lock(7201, 4188);`); err != nil {
		t.Fatal(err)
	}
	blocked = func() bool {
		var waiting bool
		if err := conn.QueryRow(ctx, `select exists (select 1 from pg_locks
			where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())
			and classid = 7201 and objid = 4188 and objsubid = 2 and not granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	}
	release = func() {
		if _, err := conn.Exec(ctx, `drop trigger test_hold_in_flight_import on workflow_task_imports;
			drop function test_hold_in_flight_import();
			select pg_advisory_unlock(7201, 4188);`); err != nil {
			t.Fatal(err)
		}
	}
	return blocked, release
}

func misreportedImport(t *testing.T, payload map[string]any, attempt string) json.RawMessage {
	t.Helper()
	attempts, _ := payload["attempts"].([]any)
	changed := false
	for _, each := range attempts {
		row, _ := each.(map[string]any)
		if row["id"] != attempt {
			continue
		}
		receipt, _ := row["report"].(map[string]any)
		if receipt == nil {
			t.Fatalf("the staged import carries no report of the earlier implementation %s: %+v", attempt, row)
		}
		receipt["run"] = uuid.NewString()
		changed = true
	}
	if !changed {
		t.Fatalf("the staged import carries no attempt %s: %+v", attempt, attempts)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return body
}
