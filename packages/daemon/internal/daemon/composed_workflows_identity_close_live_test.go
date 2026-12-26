//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type identityProtectedPull struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Head       string `json:"head"`
	Merge      string `json:"merge"`
	State      string `json:"state"`
	Base       string `json:"base"`
	Protected  bool   `json:"protected"`
}

type identityCloseFixture struct {
	Pull        identityProtectedPull
	Check       string
	Program     string
	ObservePass func() string
}

type identityCloseRequest struct {
	ID       string `json:"request_id"`
	Revision int64  `json:"expected_revision"`
}

type identityCloseRecord struct {
	Issue            string       `json:"issue"`
	ID               string       `json:"request_id"`
	ExpectedRevision int64        `json:"expected_revision"`
	Actor            scratchActor `json:"actor"`
	Outcome          string       `json:"outcome"`
	Code             *string      `json:"code"`
	Reason           string       `json:"reason"`
	Revision         int64        `json:"revision"`
	AnsweredAt       time.Time    `json:"answered_at"`
}

type identityCloseReply struct {
	identityCloseRecord
	Error string `json:"error"`
}

type identityCloseBlocker struct {
	Rule  string   `json:"rule"`
	Keys  []string `json:"keys"`
	Count int      `json:"count"`
}

type identityCloseState struct {
	Issue       string                 `json:"issue"`
	Revision    int64                  `json:"revision"`
	State       string                 `json:"state"`
	Blockers    []identityCloseBlocker `json:"blockers"`
	Disposition *string                `json:"disposition"`
	Request     *identityCloseRecord   `json:"request"`
}

func (s identityCloseState) blocksOn(rule, key string) bool {
	return slices.ContainsFunc(s.Blockers, func(b identityCloseBlocker) bool {
		return b.Rule == rule && b.Count > 0 && slices.Contains(b.Keys, key)
	})
}

func (d identityDispatch) readClose(issue string) identityCloseState {
	t := d.rig.t
	t.Helper()
	state := identityRequest[identityCloseState](t, scratchDispatchClient, d.rig.baseURL, http.MethodGet,
		identityIssuePath(issue)+"/close", nil, signedInAsThePerson, http.StatusOK)
	if state.Issue != issue || state.Revision <= 0 || state.Blockers == nil || state.State != "open" && state.State != "closed" {
		t.Fatalf("verified close did not read the recorded state for %s: %+v", issue, state)
	}
	return state
}

func (d identityDispatch) requestClose(issue string, request identityCloseRequest, status int) identityCloseReply {
	t := d.rig.t
	t.Helper()
	return identityRequest[identityCloseReply](t, d.client, d.rig.baseURL, http.MethodPost,
		identityIssuePath(issue)+"/close", request, func(*http.Request) {}, status)
}

type identityProductionCheck struct {
	ID         string `json:"block_id"`
	Issue      string `json:"issue_key"`
	Repository string `json:"repo"`
	When       string `json:"when"`
	Subject    string `json:"subject"`
	Program    string `json:"program"`
	Bases      []struct {
		Kind       string `json:"kind"`
		Repository string `json:"repo"`
		Branch     string `json:"branch"`
		Merge      string `json:"merge_commit"`
	} `json:"compared_with"`
	ComparedNothing string `json:"compared_nothing"`
	Standing        struct {
		Answer  string   `json:"answer"`
		Reason  string   `json:"reason"`
		Commit  string   `json:"commit"`
		Results []string `json:"results"`
		Deploy  *struct {
			Program string `json:"program"`
			Commit  string `json:"commit"`
		} `json:"deploy"`
	} `json:"pass_stands"`
	Results []identityProductionResult `json:"results"`
}

type identityProductionResult struct {
	ID         string `json:"id"`
	Issue      string `json:"issue_key"`
	CheckIssue string `json:"check_issue_key"`
	Check      string `json:"check_block_id"`
	Commit     string `json:"commit_sha"`
	Verdict    string `json:"verdict"`
}

func (d identityDispatch) productionCheckAtMerge(child string, f identityCloseFixture) identityProductionCheck {
	t := d.rig.t
	t.Helper()
	read := identityRequest[struct {
		Issue  string                    `json:"issue"`
		Checks []identityProductionCheck `json:"checks"`
	}](t, scratchDispatchClient, d.rig.baseURL, http.MethodGet, "/api/v1/issues/"+child+"/results", nil, signedInAsThePerson, http.StatusOK)
	var check identityProductionCheck
	for _, row := range read.Checks {
		if row.ID == f.Check && row.Issue == child {
			if check.ID != "" {
				t.Fatalf("production check %s appears twice on %s: %+v", f.Check, child, read)
			}
			check = row
		}
	}
	if read.Issue != child || check.ID == "" || check.Repository != f.Pull.Repository || check.When != "after_merge" ||
		check.Subject != "production" || check.Program != f.Program || check.Standing.Deploy == nil ||
		check.Standing.Deploy.Program != f.Program || check.Standing.Deploy.Commit != f.Pull.Merge {
		t.Fatalf("%s did not read production check %s for %s at containing merge %s: %+v", child, f.Check, f.Program, f.Pull.Merge, read)
	}
	exactBasis := false
	for _, basis := range check.Bases {
		exactBasis = exactBasis || basis.Kind == "branch" && basis.Branch == f.Pull.Base &&
			basis.Merge == f.Pull.Merge && (basis.Repository == "" || basis.Repository == f.Pull.Repository)
	}
	if !exactBasis {
		t.Fatalf("production check %s has no protected-branch basis for %s: %+v (compared_nothing: %q)", f.Check, f.Pull.Merge, check.Bases, check.ComparedNothing)
	}
	return check
}

func (d identityDispatch) verifyIdentityClose(parent string, selected, child identityWorkflow, f identityCloseFixture, browser identityCloseBrowser) {
	t := d.rig.t
	t.Helper()
	pull := f.Pull
	if !child.Open || !pull.Protected || pull.State != "merged" || pull.Repository == "" || pull.Number <= 0 || pull.Base == "" ||
		len(pull.Head) != 40 || len(pull.Merge) != 40 || f.Check == "" || f.Program == "" || f.ObservePass == nil ||
		!slices.Contains(child.PullRequests, pull) {
		t.Fatalf("verified close requires the protected containing merge and the pending production check on %s: %+v", child.Issue, pull)
	}
	const pendingCode = "CLOSE_CHECK_PENDING"
	const childOpenCode = "CLOSE_CHILD_OPEN"
	issue := child.Issue
	parentPending := d.readClose(parent)
	pending := d.readClose(issue)
	if parentPending.State != "open" || !parentPending.blocksOn(childOpenCode, issue) ||
		pending.State != "open" || pending.Disposition != nil || !pending.blocksOn(pendingCode, f.Check) {
		t.Fatalf("the exact pending check must keep %s and %s open: parent %+v, child %+v", parent, issue, parentPending, pending)
	}
	pendingCheck := d.productionCheckAtMerge(issue, f)
	if standing := pendingCheck.Standing; standing.Answer != "unknown" || standing.Reason != "no_result_from_deploy" || len(standing.Results) != 0 {
		t.Fatalf("production check %s does not lack a result at the current deploy: %+v", f.Check, standing)
	}
	actor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(d.rig.cfg.Project)}
	refusedRequest := identityCloseRequest{ID: uuid.NewString(), Revision: pending.Revision}
	refused := d.requestClose(issue, refusedRequest, http.StatusConflict)
	if refused.Issue != issue || refused.ID != refusedRequest.ID || refused.ExpectedRevision != pending.Revision || refused.Revision != pending.Revision ||
		refused.Actor != actor || refused.AnsweredAt.IsZero() || refused.Outcome != "refused" || refused.Code == nil || *refused.Code != pendingCode ||
		!strings.Contains(refused.Reason, f.Check) || refused.Error != refused.Reason {
		t.Fatalf("verified close did not record the exact pending refusal: %+v", refused)
	}
	pendingReplay := d.requestClose(issue, refusedRequest, http.StatusConflict)
	if !reflect.DeepEqual(pendingReplay, refused) {
		t.Fatalf("pending replay returned %+v, want the original refusal %+v", pendingReplay, refused)
	}
	changed := refusedRequest
	changed.Revision--
	changedReply := d.requestClose(issue, changed, http.StatusConflict)
	if changedReply.Code == nil || *changedReply.Code != "CLOSE_REQUEST_REUSED" || changedReply.ID != "" || changedReply.Error == "" {
		t.Fatalf("changed revision retry returned %+v, want refusal without a new record", changedReply)
	}
	stillPending := d.readClose(issue)
	latestPending := stillPending.Request
	if stillPending.State != "open" || stillPending.Revision != pending.Revision || stillPending.Disposition != nil ||
		!stillPending.blocksOn(pendingCode, f.Check) || latestPending == nil || latestPending.Actor != actor ||
		latestPending.Outcome != "refused" || latestPending.Code == nil || *latestPending.Code != pendingCode ||
		!strings.Contains(latestPending.Reason, f.Check) {
		t.Fatalf("the issue did not retain its pending close state and a matching refusal: %+v", stillPending)
	}
	composedCapture(t, "identity-close-pending.json", map[string]any{
		"parent": parentPending, "child": stillPending, "workflow": child, "delivery": pull,
		"check": pendingCheck, "refusal": refused, "refusal_replay": pendingReplay,
		"changed_request_refusal": changedReply,
	})
	keys := []string{child.slot(t, identityWork).Key, child.slot(t, identityReview).Key}
	browser.send(t, map[string]any{
		"repository": pull.Repository, "merge": pull.Merge, "pull": pull, "close": refused.identityCloseRecord,
		"check_basis": pendingCheck, "blockers": stillPending.Blockers, "attempts": identityAttemptsFor(child, keys...),
	})
	browser.await(t, "pending")
	beforeRefusal := d.readClose(issue)
	newRequest := identityCloseRequest{ID: uuid.NewString(), Revision: beforeRefusal.Revision}
	newRefusal := d.requestClose(issue, newRequest, http.StatusConflict)
	latest := d.readClose(issue)
	if newRefusal.Code == nil || *newRefusal.Code != pendingCode || newRefusal.ID != newRequest.ID ||
		latest.State != "open" || latest.Revision != beforeRefusal.Revision || latest.Request == nil ||
		!reflect.DeepEqual(*latest.Request, newRefusal.identityCloseRecord) ||
		!reflect.DeepEqual(latest.Blockers, beforeRefusal.Blockers) {
		t.Fatalf("the independent close request did not record the second pending refusal: %+v, %+v", newRefusal, latest)
	}
	if replay := d.requestClose(issue, newRequest, http.StatusConflict); !reflect.DeepEqual(replay, newRefusal) {
		t.Fatalf("the second request replay changed the original refusal: %+v", replay)
	}
	composedCapture(t, "identity-isolated-refusal.json", map[string]any{"before": beforeRefusal, "after": latest})
	browser.send(t, newRefusal.identityCloseRecord)
	browser.await(t, "refusal")
	resultID := f.ObservePass()
	verifiedCheck := d.productionCheckAtMerge(issue, f)
	if standing := verifiedCheck.Standing; resultID == "" || standing.Answer != "yes" || standing.Reason != "" ||
		standing.Commit != pull.Merge || !slices.Equal(standing.Results, []string{resultID}) ||
		!slices.ContainsFunc(verifiedCheck.Results, func(row identityProductionResult) bool {
			return row.ID == resultID && row.Issue == issue && row.CheckIssue == issue && row.Check == f.Check && row.Commit == pull.Merge && row.Verdict == "pass"
		}) {
		t.Fatalf("the upstream result %s did not stand as a pass for %s at %s: %+v", resultID, f.Check, pull.Merge, verifiedCheck)
	}
	var closed identityCloseState
	testwait.Eventually(t, "the daemon records the original child's verified close after the production pass", func() bool {
		closed = d.readClose(issue)
		return closed.State == "closed"
	})
	if closed.Request == nil {
		t.Fatalf("the daemon closed %s without its recorded answer: %+v", issue, closed)
	}
	accepted := *closed.Request
	closeRequest := identityCloseRequest{ID: accepted.ID, Revision: accepted.ExpectedRevision}
	refusalAfterPass := d.requestClose(issue, refusedRequest, http.StatusConflict)
	if !reflect.DeepEqual(refusalAfterPass, refused) {
		t.Fatalf("replaying the old request after production passed returned %+v, want %+v", refusalAfterPass, refused)
	}
	if accepted.Issue != issue || uuid.Validate(accepted.ID) != nil || accepted.ExpectedRevision <= pending.Revision ||
		accepted.Revision <= accepted.ExpectedRevision || accepted.Actor != actor || accepted.AnsweredAt.IsZero() ||
		accepted.Outcome != "closed" || accepted.Code != nil {
		t.Fatalf("verified close did not record the daemon's accepted close after the passing result: %+v", accepted)
	}
	acceptedReplay := d.requestClose(issue, closeRequest, http.StatusOK)
	if !reflect.DeepEqual(acceptedReplay.identityCloseRecord, accepted) || acceptedReplay.Error != "" {
		t.Fatalf("accepted close replay returned %+v, want %+v", acceptedReplay, accepted)
	}
	if closed.Disposition == nil || *closed.Disposition != "verified" || closed.Revision < accepted.Revision || len(closed.Blockers) != 0 {
		t.Fatalf("verified close read did not name the accepted request: %+v", closed)
	}
	closedEvent := d.identityVerifiedCloseEvent(issue, pending.Revision, accepted)
	parentAfter := d.readClose(parent)
	if parentAfter.blocksOn(childOpenCode, issue) {
		t.Fatalf("parent %s did not reflect the verified close of %s: %+v", parent, issue, parentAfter)
	}
	closedChild := d.read(issue)
	beforeAttempts, afterAttempts := identityAttemptsFor(child, keys...), identityAttemptsFor(closedChild, keys...)
	composedCapture(t, "identity-closed-attempt-comparison.json", map[string]any{"before": beforeAttempts, "after": afterAttempts})
	if closedChild.Open || closedChild.Plan.ID != child.Plan.ID || len(beforeAttempts) == 0 || len(beforeAttempts) != len(afterAttempts) {
		t.Fatalf("verified close changed the original attempt population of %s: before %+v, after %+v", issue, beforeAttempts, afterAttempts)
	}
	for index, before := range beforeAttempts {
		after := afterAttempts[index]
		if !before.Current && after.Current {
			t.Fatalf("verified close made replaced attempt %s current", after.ID)
		}
		if !identitySameAttempt(before, after, true) {
			t.Fatalf("verified close changed the original attempt record of %s: before %+v, after %+v", issue, before, after)
		}
	}
	composedCapture(t, "identity-close-verified.json", map[string]any{
		"parent": parentAfter, "child": closed, "workflow": closedChild,
		"event": closedEvent, "delivery": pull, "check": verifiedCheck, "result_id": resultID,
		"old_refusal_replay": refusalAfterPass, "accepted_replay": acceptedReplay,
	})
	d.readComposedSteps(parent, selected, closedChild)
	browser.send(t, map[string]any{"close": accepted, "result_id": resultID, "parent_open": parentAfter.State == "open"})
	browser.await(t, "closed")
	if err := browser.input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := browser.command.Wait(); err != nil {
		t.Fatalf("identity Chromium: %v (see %s)", err, browser.log)
	}
}

func (d identityDispatch) identityVerifiedCloseEvent(issue string, since int64, accepted identityCloseRecord) scratchEvent {
	t := d.rig.t
	t.Helper()
	path := fmt.Sprintf("%s/events?after=%d", identityIssuePath(issue), since)
	page := identityRequest[struct {
		Items []scratchEvent `json:"items"`
		Total int            `json:"total"`
	}](t, scratchDispatchClient, d.rig.baseURL, http.MethodGet, path, nil, signedInAsThePerson, http.StatusOK)
	if len(page.Items) == 0 || len(page.Items) != page.Total {
		t.Fatalf("could not count all events of %s after %d: read %d of %d", issue, since, len(page.Items), page.Total)
	}
	var events []scratchEvent
	for _, event := range page.Items {
		if event.Type == "issue.closed" {
			events = append(events, event)
		}
	}
	if len(events) != 1 || events[0].ID <= 0 || events[0].Seq <= accepted.ExpectedRevision || events[0].Seq > accepted.Revision {
		t.Fatalf("%s did not close once in the accepted request's revision interval: %+v", issue, events)
	}
	var payload struct {
		Key   string `json:"key"`
		Close struct {
			Disposition string       `json:"disposition"`
			Request     string       `json:"request_id"`
			Actor       scratchActor `json:"actor"`
		} `json:"close"`
	}
	if err := json.Unmarshal(events[0].Payload, &payload); err != nil || payload.Key != issue || payload.Close.Disposition != "verified" ||
		payload.Close.Request != accepted.ID || payload.Close.Actor != accepted.Actor || events[0].Actor != accepted.Actor {
		t.Fatalf("issue.closed does not name the original verified close of %s: %s (%v)", issue, events[0].Payload, err)
	}
	return events[0]
}

type identityCloseBrowser struct {
	command *exec.Cmd
	input   io.WriteCloser
	output  *json.Decoder
	log     string
}

func (b identityCloseBrowser) send(t *testing.T, value any) {
	t.Helper()
	if err := json.NewEncoder(b.input).Encode(value); err != nil {
		t.Fatalf("send observation to identity Chromium: %v (see %s)", err, b.log)
	}
}

func (b identityCloseBrowser) await(t *testing.T, want string) {
	t.Helper()
	var answer struct {
		Phase string `json:"phase"`
	}
	if err := b.output.Decode(&answer); err != nil || answer.Phase != want {
		t.Fatalf("identity Chromium phase %q, want %q: %v (see %s)", answer.Phase, want, err, b.log)
	}
}

func (d identityDispatch) startIdentityCloseBrowser() identityCloseBrowser {
	t := d.rig.t
	t.Helper()
	if _, err := os.Stat(filepath.Join(d.rig.scratch.webDist, "index.html")); err != nil {
		t.Fatalf("the running Dispatch needs its web build: %v", err)
	}
	root := liveCLICheckout(t)
	output := composedEvidence(t)
	command := exec.CommandContext(testwait.Context(t), "bun", filepath.Join(root, "packages", "dispatch", "e2e", "composed-identity.ts"),
		"--live-verified-close", d.rig.baseURL, output)
	command.Dir = root
	logPath := filepath.Join(output, "identity-live-browser.log")
	command.Stderr = evidenceFile(t, logPath)
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	live, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	})
	return identityCloseBrowser{command: command, input: input, output: json.NewDecoder(live), log: logPath}
}
