//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type composedVerdictAttestation struct {
	Issue       string       `json:"issue"`
	Task        string       `json:"task"`
	Attester    string       `json:"attester"`
	Repo        *string      `json:"repo"`
	PullRequest *int         `json:"pull_request"`
	Step        string       `json:"step"`
	SourceHead  string       `json:"source_head"`
	ReadHead    string       `json:"read_head"`
	Verdict     string       `json:"verdict"`
	Report      *string      `json:"report"`
	Writer      scratchActor `json:"writer"`
}

//nolint:paralleltest // it sets LEGION_E2E_COMPOSED_EVIDENCE, where its scratch Dispatch and daemons write their logs.
func TestComposedReviewVerdictSettlesOnceAndIsAttestedByTheOwningDaemon(t *testing.T) {
	testdb.ServerDSN(t)
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if dir == "" {
			dir = t.TempDir()
		}
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", dir)
	}
	r := composedReviewFailure(t, "review-verdict-attested", true)
	f, listener, original := r.fixture, r.listener, r.pull
	issue := original.issue
	f.verdictAttestation("failed-review-attestation", issue, r.review.start.Attempt, r.failure, original.head, original.number)
	writes := f.auditAttestationWrites()

	pull := original
	pull.head = f.gitHome.Commit(t, pull.branch, map[string]string{"widget.txt": "the corrected widget case\n"}, "Correct the returned implementation")
	if pull.head == original.head {
		t.Fatal("the correction did not make a new commit")
	}
	pull.object = maps.Clone(original.object)
	head, ok := original.object["head"].(map[string]any)
	if !ok {
		t.Fatalf("the assigned pull has no head: %+v", original.object)
	}
	revised := maps.Clone(head)
	revised["sha"] = pull.head
	pull.object["head"], pull.object["mergeable"], pull.object["mergeable_state"] = revised, true, "blocked"
	pull.object["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	pull.object["requested_reviewers"], pull.object["requested_teams"] = []any{}, []any{}
	f.deliveryObservation(listener, "synchronize", pull, pull.object)
	testwait.Eventually(t, "Dispatch to record the corrected head of the assigned pull", func() bool {
		return slices.ContainsFunc(f.workflow("verdict-corrected-head", issue).PullRequests, func(observed composedOutsidePull) bool {
			return observed.Repository == composedSourceRepo && observed.Number == pull.number && observed.Head == pull.head
		})
	})
	correction := f.report(r.next, report.Facts{Summary: "Cover the widget case", Commit: pull.head, Body: `{}`, PullRequest: pull.result()})

	reviewer := f.nextWorkerDelivery(r.review)
	launched := f.workflow("verdict-new-launch", issue)
	f.assertStart(reviewer, issue, launched.slot(t, "review"))
	pending := composedReviewAttemptAt(t, launched, reviewer.start.Attempt)
	if reviewer.start.Attempt == r.review.start.Attempt || reviewer.start.Session != r.review.start.Session ||
		!pending.launchedAt(reviewer.start, pull.head) ||
		!slices.Contains(pending.Inputs, composedReviewInput{Attempt: correction.Run, Attests: true}) {
		t.Fatalf("the reviewer session %s was not launched again at the new commit %s for the correction %s: %+v",
			r.review.start.Session, pull.head, correction.Run, pending)
	}
	if pending.Report != nil || pending.PassStands || pending.Decision == "fail" {
		t.Fatalf("the failed verdict %s at %s decided the new review launch at %s: %+v", r.failure.ID, original.head, pull.head, pending)
	}

	f.reviewPassChecks(listener, pull, []composedReviewCheck{
		{name: "merge-window", state: "in_progress", id: 832},
		{name: "Dispatch verification", state: "queued", id: 833},
	})
	verdict := report.Facts{Summary: "The widget correction passes review", Commit: pull.head, Verdict: "pass", Body: `{"finding":"Widget case now covered"}`}
	first, lost := f.reviewVerdictWithLostReply(reviewer, verdict)
	if !f.board.stop() {
		t.Fatal("scratch Dispatch did not stop for the restart after the lost reply")
	}
	reviewRequests := f.relayDispatchGitHub()
	f.board.start()
	lost.retry(f)
	accepted := f.submitWorkerReport(reviewer, composedWorkerReportInput{Facts: verdict, Replay: true, AwaitNextTask: true})
	if accepted.ID != first.ID || accepted.Run != reviewer.start.Attempt || accepted.Commit != pull.head || accepted.Verdict != "pass" {
		t.Fatalf("the reviewer's own verdict under a new key was kept as receipt %s for %s at %s with verdict %q, want the one receipt %s of attempt %s at %s",
			accepted.ID, accepted.Run, accepted.Commit, accepted.Verdict, first.ID, reviewer.start.Attempt, pull.head)
	}
	f.assertSingleWorkerReport(f.name+"-verdict-after-restart", accepted)

	settled := f.workflow("verdict-after-restart", issue)
	decided := composedReviewAttemptAt(t, settled, reviewer.start.Attempt)
	if decided.Report == nil || decided.Report.ID != accepted.ID || decided.Report.Commit != pull.head ||
		decided.Report.Verdict != "pass" || decided.Decision == "fail" {
		t.Fatalf("after the restart Dispatch shows the review launch %s with report %+v and decision %q, want the one pass %s at %s",
			reviewer.start.Attempt, decided.Report, decided.Decision, accepted.ID, pull.head)
	}
	if !decided.PassStands {
		t.Fatalf("the pass %s at %s does not make the review ready while only merge-only checks are pending: %+v", accepted.ID, pull.head, decided)
	}
	if len(decided.CheckRead) != 1 || decided.CheckRead[0].Repository != composedSourceRepo || decided.CheckRead[0].Number != pull.number ||
		decided.CheckRead[0].Head != pull.head || decided.CheckRead[0].Reason != "merge_checks_pending" ||
		!slices.Equal(decided.CheckRead[0].Checks, []string{"Dispatch verification", "merge-window"}) {
		t.Fatalf("the readiness read of the pass is %+v, want one read of pull %d at the reviewed commit %s with its two merge-only checks pending",
			decided.CheckRead, pull.number, pull.head)
	}
	if earlier := composedReviewAttemptAt(t, settled, r.review.start.Attempt); earlier.Report == nil || earlier.Report.ID != r.failure.ID ||
		earlier.Report.Verdict != "fail" || earlier.Report.Commit != original.head || earlier.PassStands {
		t.Fatalf("the earlier launch %s lost its own failed verdict %s at %s: %+v", r.review.start.Attempt, r.failure.ID, original.head, earlier)
	}
	if !slices.ContainsFunc(settled.PullRequests, func(observed composedOutsidePull) bool {
		return observed.Repository == composedSourceRepo && observed.Number == pull.number && observed.Head == pull.head
	}) {
		t.Fatalf("the issue no longer holds its assigned pull %s#%d at the reviewed commit %s: %+v", composedSourceRepo, pull.number, pull.head, settled.PullRequests)
	}

	frame := f.observeOwnerAcceptance("verdict-acceptance-started", pull, accepted, r.ownerPrompts)
	acceptance := composedReviewAttemptAt(t, f.workflow("verdict-acceptance-open", issue), frame.TaskLaunch.Attempt)
	if acceptance.Report != nil || acceptance.PassStands || acceptance.Decision == "pass" {
		t.Fatalf("the review pass %s granted the architect's acceptance %s: %+v", accepted.ID, frame.TaskLaunch.Attempt, acceptance)
	}
	if closed := f.readClose("verdict-not-accepted", issue); closed.State != "open" || closed.Disposition != nil {
		t.Fatalf("Dispatch closed %s on the review pass alone: %+v", issue, closed)
	}

	f.verdictAttestation("passed-review-attestation", issue, reviewer.start.Attempt, accepted, pull.head, pull.number)
	daemon := scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)}
	raw, listed := f.verdictAttestations("verdict-attestations-after-pass", issue)
	for _, other := range listed {
		if other.Step == r.review.start.Attempt && other.Verdict == "pass" {
			t.Fatalf("the failed launch %s is attested as a pass after the new launch %s passed: %s", r.review.start.Attempt, reviewer.start.Attempt, raw)
		}
		if other.Attester == "review" && other.Verdict == "pass" && (other.ReadHead != pull.head || other.Writer != daemon) {
			t.Fatalf("a review pass is attested at %s by %s, want only the reviewed commit %s by %s: %s", other.ReadHead, other.Writer.ID, pull.head, daemon.ID, raw)
		}
	}

	stands := func(label string) {
		t.Helper()
		view := f.workflow(label, issue)
		now := composedReviewAttemptAt(t, view, reviewer.start.Attempt)
		if now.Report == nil || now.Report.ID != accepted.ID || now.Report.Verdict != "pass" || now.Report.Commit != pull.head ||
			now.Decision == "fail" || !now.PassStands {
			t.Fatalf("%s: the review launch %s holds report %+v with decision %q and pass_stands %t, want its one pass %s at %s standing",
				label, reviewer.start.Attempt, now.Report, now.Decision, now.PassStands, accepted.ID, pull.head)
		}
		if granted := composedReviewAttemptAt(t, view, frame.TaskLaunch.Attempt); granted.Report != nil || granted.Decision == "pass" {
			t.Fatalf("%s: the architect's acceptance %s was decided without the architect: %+v", label, frame.TaskLaunch.Attempt, granted)
		}
		f.verdictAttestation(label+"-attestation", issue, reviewer.start.Attempt, accepted, pull.head, pull.number)
	}
	f.reviewPassGitHubReview(listener, pull, "submitted", composedPersonReview(pull.head, "changes_requested", 813))
	f.awaitPullReadiness("verdict-changes-requested-readiness", issue, pull.number, pull.head, report.GitHubReadinessNo)
	stands("verdict-after-changes-requested")
	f.reviewPassGitHubReview(listener, pull, "submitted", composedPersonReview(pull.head, "approved", 814))
	f.awaitPullReadiness("verdict-approved-readiness", issue, pull.number, pull.head, report.GitHubReadinessYes)
	stands("verdict-after-github-approval")
	reviewRequests.open.Store(true)
	requested := maps.Clone(pull.object)
	requested["requested_reviewers"] = []any{map[string]any{"login": "second-writer", "type": "User", "id": 44}}
	requested["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	f.deliveryObservation(listener, "review_requested", pull, requested)
	f.awaitPullReadiness("verdict-open-request-readiness", issue, pull.number, pull.head, report.GitHubReadinessNo)
	stands("verdict-with-open-review-request")
	acceptanceBinding, err := composedReportBinding(frame.Message, composedWorkerStart{Issue: issue, Attempt: frame.TaskLaunch.Attempt, Launch: frame.TaskLaunch.Launch})
	if err != nil {
		t.Fatal(err)
	}
	if status, answer := f.probeReport("verdict-reviewer-reports-acceptance", lost.client, issue, frame.TaskLaunch.Attempt, report.Submission{
		Launch: frame.TaskLaunch.Launch, BindingID: acceptanceBinding, Facts: report.Facts{Summary: "Accept the reviewed correction", Commit: pull.head, Verdict: "pass"},
	}); status != http.StatusForbidden || !bytes.Contains(answer, []byte(`"code":"RUN_REPORT_FORBIDDEN"`)) {
		t.Fatalf("the reviewer session %s reported the architect's acceptance %s: HTTP %d %s", reviewer.start.Session, frame.TaskLaunch.Attempt, status, answer)
	}
	stands("verdict-after-reviewer-acceptance-refused")

	returned := f.returnReviewFromAcceptance(pull, frame)
	replacement := f.nextWorkerDelivery(reviewer)
	again := f.workflow("verdict-replacement-launch", issue)
	f.assertStart(replacement, issue, again.slot(t, "review"))
	awaiting := composedReviewAttemptAt(t, again, replacement.start.Attempt)
	if replacement.start.Attempt == reviewer.start.Attempt || !awaiting.launchedAt(replacement.start, pull.head) {
		t.Fatalf("the architect's return %s did not authorize a new review launch at the same commit %s: %+v", returned.ID, pull.head, awaiting)
	}
	lost.retry(f)
	if status, answer := f.probeReport("verdict-old-launch-on-new", lost.client, issue, replacement.start.Attempt, lost.submission); status != http.StatusConflict || !bytes.Contains(answer, []byte(`"code":"RUN_REPORT_CONFLICT"`)) {
		t.Fatalf("the earlier launch's pass under a new key was taken for the new review launch %s: HTTP %d %s", replacement.start.Attempt, status, answer)
	}
	if status, answer := f.probeReport("verdict-pass-at-earlier-commit", lost.client, issue, replacement.start.Attempt, report.Submission{
		Launch: replacement.start.Launch, BindingID: replacement.start.BindingID,
		Facts: report.Facts{Summary: "The widget correction passes at the earlier commit", Commit: original.head, Verdict: "pass", Body: `{}`},
	}); status != http.StatusBadRequest || !bytes.Contains(answer, []byte(`"code":"RUN_REPORT_INPUT"`)) {
		t.Fatalf("a pass at the earlier commit %s was kept for the new review launch %s at %s: HTTP %d %s", original.head, replacement.start.Attempt, pull.head, status, answer)
	}
	held := f.workflow("verdict-old-replay-on-new-launch", issue)
	if pending := composedReviewAttemptAt(t, held, replacement.start.Attempt); pending.Report != nil || pending.PassStands || pending.Decision == "pass" {
		t.Fatalf("the replay of the earlier pass %s decided the new review launch %s at %s: %+v", accepted.ID, replacement.start.Attempt, pull.head, pending)
	}
	if earlier := composedReviewAttemptAt(t, held, reviewer.start.Attempt); earlier.Report == nil || earlier.Report.ID != accepted.ID {
		t.Fatalf("the replay moved the earlier launch %s off its own pass %s: %+v", reviewer.start.Attempt, accepted.ID, earlier)
	}
	if early := writes.review(replacement.start.Attempt); len(early) != 0 {
		t.Fatalf("the daemon wrote %d attestations of the new review launch %s before its reviewer reported: %+v", len(early), replacement.start.Attempt, early)
	}
	renewed := report.Facts{Summary: "The widget correction passes a second review", Commit: pull.head, Verdict: "pass", Body: `{"finding":"Widget case still covered"}`}
	second, lostAgain := f.reviewVerdictWithLostReply(replacement, renewed)
	lostAgain.retry(f)
	resent := f.submitWorkerReport(replacement, composedWorkerReportInput{Facts: renewed, Replay: true})
	if resent.ID != second.ID || second.ID == accepted.ID || second.Run != replacement.start.Attempt || second.Commit != pull.head {
		t.Fatalf("the new review launch %s kept receipt %s and then %s at %s, want one receipt of its own apart from the earlier pass %s",
			replacement.start.Attempt, second.ID, resent.ID, second.Commit, accepted.ID)
	}
	f.assertSingleWorkerReport(f.name+"-replacement-verdict", second)
	differing := renewed
	differing.Verdict, differing.FailedTasks = "fail", []string{"a"}
	if status, answer := f.probeReport("verdict-daemon-second-verdict", f.clients[f.home], issue, replacement.start.Attempt, report.Submission{
		Launch: replacement.start.Launch, BindingID: replacement.start.BindingID, Session: replacement.start.Session, Facts: differing,
	}); status != http.StatusConflict || !bytes.Contains(answer, []byte(`"code":"RUN_REPORT_CONFLICT"`)) {
		t.Fatalf("the daemon's differing verdict for the new review launch %s was kept beside its pass %s: HTTP %d %s", replacement.start.Attempt, second.ID, status, answer)
	}
	f.assertSingleWorkerReport(f.name+"-replacement-verdict-after-daemon", second)
	renewedView := f.workflow("verdict-replacement-decided", issue)
	if now := composedReviewAttemptAt(t, renewedView, replacement.start.Attempt); now.Report == nil || now.Report.ID != second.ID || !now.PassStands {
		t.Fatalf("the new review launch %s does not stand on its own pass %s: %+v", replacement.start.Attempt, second.ID, now)
	}
	if earlier := composedReviewAttemptAt(t, renewedView, reviewer.start.Attempt); earlier.Report == nil || earlier.Report.ID != accepted.ID || earlier.PassStands {
		t.Fatalf("the earlier launch %s lost or revived its pass %s after the new launch passed: %+v", reviewer.start.Attempt, accepted.ID, earlier)
	}
	f.verdictAttestation("replacement-review-attestation", issue, replacement.start.Attempt, second, pull.head, pull.number)
	writes.exactly(map[string]report.Receipt{reviewer.start.Attempt: accepted, replacement.start.Attempt: second})
	f.finish([]composedWorkerStart{r.work.start, r.review.start, r.next.start, reviewer.start, replacement.start},
		[]report.Receipt{r.implementation, r.failure, correction, accepted, second})
}

func composedVerdictOutbox(t *testing.T, f *composedOutside) string {
	t.Helper()
	rows, err := f.home.pool.Query(t.Context(), `select kind, count(*) from outbox group by kind order by kind`)
	if err != nil {
		return fmt.Sprintf("unknown rows (%v)", err)
	}
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var kind string
		var n int
		if err := rows.Scan(&kind, &n); err != nil {
			return fmt.Sprintf("unknown rows (%v)", err)
		}
		kinds = append(kinds, fmt.Sprintf("%s %d", kind, n))
	}
	if len(kinds) == 0 {
		return "no rows"
	}
	return strings.Join(kinds, ", ")
}

func (f *composedOutside) verdictAttestations(label, issue string) ([]byte, []composedVerdictAttestation) {
	f.t.Helper()
	raw := f.callWith(f.clients[f.home], label, http.MethodGet, "/api/v2/issues/"+issue+"/attestations", nil, http.StatusOK)
	var answer struct {
		Attestations []composedVerdictAttestation `json:"attestations"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		f.t.Fatalf("read the attestations of %s: %v: %s", issue, err, raw)
	}
	return raw, answer.Attestations
}

func (f *composedOutside) verdictAttestation(label, issue, step string, receipt report.Receipt, head string, number int) {
	t := f.t
	t.Helper()
	daemon := scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)}
	var raw []byte
	var found []composedVerdictAttestation
	ofVerdict := func() bool {
		var listed []composedVerdictAttestation
		raw, listed = f.verdictAttestations(label, issue)
		found = found[:0]
		for _, a := range listed {
			if a.Step == step || a.Report != nil && *a.Report == receipt.HandoffID {
				found = append(found, a)
			}
		}
		return len(found) > 0
	}
	if !testwait.Holds(10*time.Second, testwait.Poll, ofVerdict) {
		t.Fatalf("the daemon of %s published no attestation of the %s verdict %s by launch %s at the reviewed commit %s of %s; Dispatch lists %s; the daemon's outbox holds %s",
			f.home.cfg.Project, receipt.Verdict, receipt.ID, step, head, issue, raw, composedVerdictOutbox(t, f))
	}
	if testwait.Holds(2*time.Second, testwait.Poll, func() bool { return ofVerdict() && len(found) > 1 }) || len(found) != 1 {
		t.Fatalf("Dispatch lists %d attestations of the one %s verdict %s by launch %s, want one: %s", len(found), receipt.Verdict, receipt.ID, step, raw)
	}
	a := found[0]
	if a.Issue != issue || a.Task != "a" || a.Attester != "review" || a.Step != step || a.Verdict != receipt.Verdict ||
		a.Report == nil || *a.Report != receipt.HandoffID || a.Writer != daemon ||
		a.Repo == nil || *a.Repo != composedSourceRepo || a.PullRequest == nil || *a.PullRequest != number ||
		a.SourceHead != head || a.ReadHead != head {
		t.Fatalf("the attestation of the %s verdict %s (report %s) by launch %s is %+v in %s, want the review of task a at %s on %s#%d written by %s",
			receipt.Verdict, receipt.ID, receipt.HandoffID, step, a, raw, head, composedSourceRepo, number, daemon.ID)
	}
	var pending int
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		if err := f.home.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = $2`,
			issue, string(record.OutboxKindAttestationRecord)).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return pending == 0
	}) {
		t.Fatalf("the daemon still holds %d attestation writes of %s after Dispatch listed the %s verdict %s", pending, issue, receipt.Verdict, receipt.ID)
	}
}

type composedLostReply struct {
	client        *http.Client
	url, path     string
	key           string
	submission    report.Submission
	payload       []byte
	status        int
	answer        []byte
	reviewSession string
}

func (f *composedOutside) workerClient(w composedWorker) *http.Client {
	t := f.t
	t.Helper()
	rt := f.workerRuntimes[f.home]
	rt.mu.Lock()
	var env []string
	for _, p := range rt.processes {
		if p.child != nil && p.child.command.Process != nil && p.child.command.Process.Pid == w.start.PID {
			env = slices.Clone(p.child.command.Env)
		}
	}
	rt.mu.Unlock()
	credential := map[string]string{}
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		if name == cipherclient.IdentityVar || name == cipherclient.MachineTokenFileVar || name == cipherclient.KeyDirVar {
			credential[name] = value
		}
	}
	if len(credential) != 3 {
		t.Fatalf("UNKNOWN: the process %d of session %s holds no broker credential the test can use: %v", w.start.PID, w.start.Session, credential)
	}
	getenv := getenvOf(credential)
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		t.Fatal(err)
	}
	key, err := cipherclient.MachineKey(getenv)
	if err != nil {
		t.Fatal(err)
	}
	session, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(f.broker.URL), Key: key, Subject: identity, Session: w.start.Session,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: quietLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Transport: cipherclient.NewTokenTransport(session, &http.Transport{DisableKeepAlives: true}), Timeout: 30 * time.Second}
}

func (l composedLostReply) send() (*http.Response, error) {
	request, err := http.NewRequest(http.MethodPut, l.url+l.path, bytes.NewReader(l.payload))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(dispatch.IdempotencyKeyHeader, l.key)
	return l.client.Do(request)
}

func (f *composedOutside) reviewVerdictWithLostReply(w composedWorker, facts report.Facts) (report.Receipt, composedLostReply) {
	t := f.t
	t.Helper()
	submission := report.Submission{Launch: w.start.Launch, BindingID: w.start.BindingID, Facts: facts}
	payload, err := json.Marshal(submission)
	if err != nil {
		t.Fatal(err)
	}
	lost := composedLostReply{
		client: f.workerClient(w), url: f.origin, path: "/api/v2/issues/" + w.start.Issue + "/runs/" + w.start.Attempt + "/reports",
		key: uuid.NewString(), submission: submission, payload: payload, reviewSession: w.start.Session,
	}
	type committed struct {
		status int
		body   []byte
	}
	answers := make(chan committed, 1)
	var dropped atomic.Bool
	f.proxy.mu.Lock()
	previous := f.proxy.intercept
	f.proxy.intercept = func(rw http.ResponseWriter, r *http.Request, upstream http.Handler) bool {
		if r.Method == http.MethodPut && r.URL.Path == lost.path && r.Header.Get(dispatch.IdempotencyKeyHeader) == lost.key && dropped.CompareAndSwap(false, true) {
			answer := httptest.NewRecorder()
			upstream.ServeHTTP(answer, r)
			answers <- committed{status: answer.Code, body: answer.Body.Bytes()}
			panic(http.ErrAbortHandler)
		}
		return previous != nil && previous(rw, r, upstream)
	}
	f.proxy.mu.Unlock()
	defer func() {
		f.proxy.mu.Lock()
		f.proxy.intercept = previous
		f.proxy.mu.Unlock()
	}()
	if response, err := lost.send(); err == nil {
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		t.Fatalf("the relay passed Dispatch's answer to the reviewer session %s: HTTP %d %s", w.start.Session, response.StatusCode, body)
	}
	got := testwait.ReceiveWithin(t, 20*time.Second, "Dispatch's answer to the reviewer's verdict", "the relay drops only an answer Dispatch gave", answers)
	var receipt report.Receipt
	if err := json.Unmarshal(got.body, &receipt); err != nil || got.status != http.StatusOK || !receipt.ForLaunch(w.start.Issue, w.start.Attempt, w.start.Launch, w.start.Session) ||
		!receipt.Facts.SameAs(facts) || receipt.Status != report.Accepted {
		t.Fatalf("Dispatch did not commit the reviewer's verdict before its reply was lost: HTTP %d %s (%v)", got.status, got.body, err)
	}
	lost.status, lost.answer = got.status, got.body
	composedCapture(t, f.name+"-lost-reply-"+lost.key+".json", json.RawMessage(got.body))
	return receipt, lost
}

func (l composedLostReply) retry(f *composedOutside) {
	t := f.t
	t.Helper()
	response, err := l.send()
	if err != nil {
		t.Fatalf("the reviewer session %s could not retry its verdict under key %s after the restart: %v", l.reviewSession, l.key, err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != l.status || response.Header.Get(dispatch.IdempotencyKeyHeader) != l.key ||
		response.Header.Get(dispatch.IdempotencyReplayedHeader) != "?1" || !bytes.Equal(body, l.answer) {
		t.Fatalf("the reviewer's retry under key %s after the restart got HTTP %d replayed %q: %s, want the original answer %s (%v)",
			l.key, response.StatusCode, response.Header.Get(dispatch.IdempotencyReplayedHeader), body, l.answer, err)
	}
	composedCapture(t, f.name+"-retried-reply-"+l.key+".json", json.RawMessage(body))
}

type composedReviewRequests struct {
	open atomic.Bool
}

func (f *composedOutside) relayDispatchGitHub() *composedReviewRequests {
	t := f.t
	t.Helper()
	target, err := url.Parse(f.board.github)
	if err != nil || f.board.github == "" {
		t.Fatalf("UNKNOWN: scratch Dispatch has no GitHub stand-in to relay: %q (%v)", f.board.github, err)
	}
	requests := &composedReviewRequests{}
	relay := httptest.NewServer(&httputil.ReverseProxy{
		Rewrite: func(out *httputil.ProxyRequest) {
			out.SetURL(target)
			out.Out.Header.Del("Accept-Encoding")
		},
		ModifyResponse: func(answer *http.Response) error {
			if !requests.open.Load() || answer.Request.URL.Path != "/graphql" {
				return nil
			}
			body, err := io.ReadAll(answer.Body)
			_ = answer.Body.Close()
			if err != nil {
				return err
			}
			body = bytes.ReplaceAll(body, []byte(`"reviewRequests":{"totalCount":0}`), []byte(`"reviewRequests":{"totalCount":1}`))
			answer.Body = io.NopCloser(bytes.NewReader(body))
			answer.ContentLength = int64(len(body))
			answer.Header.Set("Content-Length", strconv.Itoa(len(body)))
			return nil
		},
	})
	t.Cleanup(relay.Close)
	f.board.env = append(slices.Clone(f.board.env), "DISPATCH_GITHUB_API_BASE="+relay.URL)
	return requests
}

type composedReadinessPull struct {
	Repository      string                  `json:"repository"`
	Number          int                     `json:"number"`
	Head            string                  `json:"head"`
	GitHubReadiness *report.GitHubReadiness `json:"github_readiness"`
}

func (f *composedOutside) awaitPullReadiness(label, issue string, number int, head, state string) {
	t := f.t
	t.Helper()
	var seen []byte
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool {
		seen = f.call(label, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
		var view struct {
			PullRequests []composedReadinessPull `json:"pull_requests"`
		}
		if err := json.Unmarshal(seen, &view); err != nil {
			t.Fatalf("read the workflow of %s: %v", issue, err)
		}
		return slices.ContainsFunc(view.PullRequests, func(p composedReadinessPull) bool {
			return p.Repository == composedSourceRepo && p.Number == number && p.Head == head &&
				p.GitHubReadiness != nil && p.GitHubReadiness.Head == head && p.GitHubReadiness.State == state
		})
	}) {
		t.Fatalf("%s: Dispatch does not read GitHub readiness %s for %s#%d at the reviewed commit %s: %s", label, state, composedSourceRepo, number, head, seen)
	}
}

type composedAttestationWrites struct {
	f *composedOutside
}

func (f *composedOutside) auditAttestationWrites() composedAttestationWrites {
	t := f.t
	t.Helper()
	for _, statement := range []string{
		`create table composed_attestation_writes (id bigserial primary key, issue text not null, payload jsonb not null)`,
		`create function composed_attestation_write() returns trigger language plpgsql as $$
		begin
			insert into composed_attestation_writes (issue, payload) values (new.issue, new.payload);
			return new;
		end $$`,
		`create trigger composed_attestation_write after insert on outbox for each row
			when (new.kind = 'attestation_record') execute function composed_attestation_write()`,
	} {
		if _, err := f.home.pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("UNKNOWN: the test could not record the daemon's attestation writes: %v", err)
		}
	}
	return composedAttestationWrites{f: f}
}

func (w composedAttestationWrites) all() []record.AttestationRecord {
	t := w.f.t
	t.Helper()
	rows, err := w.f.home.pool.Query(t.Context(), `select payload from composed_attestation_writes order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var written []record.AttestationRecord
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatal(err)
		}
		var write record.AttestationRecord
		if err := json.Unmarshal(payload, &write); err != nil {
			t.Fatalf("read a daemon attestation write %s: %v", payload, err)
		}
		written = append(written, write)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return written
}

func (w composedAttestationWrites) review(step string) []record.AttestationRecord {
	var matched []record.AttestationRecord
	for _, write := range w.all() {
		if write.Attester == "review" && write.Step == step {
			matched = append(matched, write)
		}
	}
	return matched
}

func (w composedAttestationWrites) exactly(want map[string]report.Receipt) {
	t := w.f.t
	t.Helper()
	written := w.all()
	composedCapture(t, w.f.name+"-daemon-attestation-writes.json", written)
	counted := map[string]int{}
	for _, write := range written {
		receipt, ok := want[write.Step]
		if !ok || write.Attester != "review" || write.Verdict != receipt.Verdict || write.Report != receipt.HandoffID || write.ReadHead != receipt.Commit || write.Place != 1 {
			t.Fatalf("the daemon wrote an attestation %+v that matches no reported review verdict %v", write, want)
		}
		counted[write.Step]++
	}
	for step, receipt := range want {
		if counted[step] != 1 {
			t.Fatalf("the daemon wrote %d attestations of the %s verdict %s by launch %s, want one: %+v", counted[step], receipt.Verdict, receipt.ID, step, written)
		}
	}
}

func (f *composedOutside) returnReviewFromAcceptance(pull composedPull, frame composedOwnerAcceptance) report.Receipt {
	t := f.t
	t.Helper()
	launch := frame.TaskLaunch
	client, session := f.architectClient(composedTeam{rig: f.home, issue: pull.issue})
	binding, err := composedReportBinding(frame.Message, composedWorkerStart{Issue: pull.issue, Attempt: launch.Attempt, Launch: launch.Launch})
	if err != nil {
		t.Fatal(err)
	}
	write := report.Submission{Launch: launch.Launch, BindingID: binding, Facts: report.Facts{
		Summary: "Review the widget correction again at the same commit", Commit: pull.head, Verdict: "fail", FailedTasks: []string{"review"},
	}}
	key, err := dispatch.ForwardReportKey(pull.issue, launch.Attempt, write)
	if err != nil {
		t.Fatal(err)
	}
	answer := f.callKeyedWith(client, "verdict-acceptance-returns-review", http.MethodPut,
		"/api/v2/issues/"+pull.issue+"/runs/"+launch.Attempt+"/reports", key, write, http.StatusOK)
	var receipt report.Receipt
	if err := json.Unmarshal(answer, &receipt); err != nil || receipt.Status != report.Accepted ||
		!receipt.ForLaunch(pull.issue, launch.Attempt, launch.Launch, session) || !receipt.Facts.SameAs(write.Facts) {
		t.Fatalf("Dispatch did not record the architect's return of the review: %s (%v)", answer, err)
	}
	frame.stream.send(shimwire.AgentEnd{})
	frame.stream.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true, Status: "completed"})
	return receipt
}

func (f *composedOutside) probeReport(label string, client *http.Client, issue, run string, submission report.Submission) (int, []byte) {
	t := f.t
	t.Helper()
	payload, err := json.Marshal(submission)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPut, f.origin+"/api/v2/issues/"+issue+"/runs/"+run+"/reports", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(dispatch.IdempotencyKeyHeader, uuid.NewString())
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s: the report did not reach Dispatch: %v", label, err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	composedCapture(t, f.name+"-"+label+".json", map[string]any{"run": run, "status": response.StatusCode, "answer": string(body)})
	return response.StatusCode, body
}
