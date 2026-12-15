package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// TestACIHeadIsAnsweredFromTheCopyAlone walks one head of the parity rig's repository through
// GET /api/v2/ci/heads/{owner}/{repo}/{sha}: a head the copy has no record of, the same head once a
// writer's results read enrolled it, a revision that is a partial view, a revision with a re-run of
// a check, and both revisions delivered again. Each read is sent as alice and as both read-only
// token kinds, which must answer alice's bytes, and each must ask the GitHub stand-in nothing and
// leave every table of the copy as it was. The results read between them is the control of both
// checks: it asks the stand-in for the head's runs and enrolls the head, so a counter or a snapshot
// that could not move would fail there.
func TestACIHeadIsAnsweredFromTheCopyAlone(t *testing.T) {
	t.Parallel()
	rig := newCIParityRigWithReadTokens(t, func(*testServerOptions) {})
	callers := rig.readOnlyCallers(t)
	sha := fmt.Sprintf("%040x", 0xc1ead)
	target := "/api/v2/ci/heads/" + ciParityRepo + "/" + sha
	const outputTitle, outputSummary = "go-checks failed in a private step", "The summary of a private step."
	read := func(t *testing.T, what string) string {
		t.Helper()
		asked, rows := rig.github.asked.Load(), rig.copyRows(t)
		answered := httptest.NewRecorder()
		rig.handler.ServeHTTP(answered, newDispatchRequest(t, http.MethodGet, target, nil, "alice"))
		if answered.Code != http.StatusOK {
			t.Fatalf("%s: GET %s answered %d %s, want 200", what, target, answered.Code, answered.Body.String())
		}
		body := answered.Body.String()
		decodeStrict[ciHeadV2](t, answered)
		if strings.Contains(body, outputTitle) || strings.Contains(body, outputSummary) {
			t.Errorf("%s: the answer carries a run's output text: %s", what, body)
		}
		for _, caller := range callers {
			again := httptest.NewRecorder()
			rig.handler.ServeHTTP(again, caller.request(t, target))
			if again.Code != http.StatusOK || again.Body.String() != body {
				t.Errorf("%s: %s answered %d %s, want alice's 200 %s", what, caller.who, again.Code, again.Body.String(), body)
			}
		}
		if now := rig.github.asked.Load(); now != asked {
			t.Errorf("%s: the reads asked the GitHub stand-in %d times, want none", what, now-asked)
		}
		if now := rig.copyRows(t); now != rows {
			t.Errorf("%s: the reads changed the copy's tables from %v to %v", what, rows, now)
		}
		return body
	}
	want := func(t *testing.T, what, body string, answer ciHeadV2) {
		t.Helper()
		answer.Repo, answer.SHA = ciParityRepo, sha
		wanted, err := json.Marshal(answer)
		if err != nil {
			t.Fatalf("encode the wanted answer: %v", err)
		}
		if !jsonEqual(t, json.RawMessage(body), string(wanted)) {
			t.Fatalf("%s: answered %s, want %s", what, body, wanted)
		}
	}

	want(t, "a head the copy has no record of", read(t, "a head the copy has no record of"),
		ciHeadV2{Unread: new(ciHeadAbsent)})

	issue := rig.issue(t, "A head the copy has no record of")
	rig.open(t, issue, 700, sha)
	rig.lists(sha, completedRun(70, ciParityRunName, "success"))
	asked, rows := rig.github.asked.Load(), rig.copyRows(t)
	rig.wantOutcome(t, "the writer's results read of the head", issue, "head_absent")
	if rig.github.asked.Load() == asked {
		t.Fatal("UNKNOWN: the writer's results read asked the GitHub stand-in nothing, so its count proves nothing of the head read's")
	}
	if rig.copyRows(t) == rows {
		t.Fatal("UNKNOWN: the writer's results read enrolled nothing, so the copy's snapshot proves nothing of the head read's")
	}
	want(t, "a head a results read enrolled", read(t, "a head a results read enrolled"),
		ciHeadV2{Unread: new(ciHeadNotHeld)})

	failed := ciCopiedRun(100, "failure")
	failed.Output = cievidence.Output{Title: outputTitle, Summary: outputSummary}
	failed.CheckSuiteID, failed.WorkflowEvent = 1000, "pull_request"
	external := delivery.CopiedCheck{CheckRun: cievidence.CheckRun{AppID: 99, ID: 8, Name: "external", Status: cievidence.RunQueued}}
	partial := delivery.CIHeadRevision{Head: ciParityHead(sha), Revision: 1, RevisionAt: time.Now().UTC(),
		Checks: []delivery.CopiedCheck{failed, external}}
	if applied := rig.revise(t, partial); !applied.Applied {
		t.Fatal("the copy applied no first revision of the head")
	}
	externalRun := ciHeadCheckV2{Name: "external", AppID: 99, CheckRunID: 8, Status: "queued", Revision: 1}
	failedRun := func(revision int64) ciHeadCheckV2 {
		return ciHeadCheckV2{Name: ciParityRunName, AppID: ciParityAppID, AppSlug: new("github-actions"), CheckRunID: 100,
			CheckSuiteID: new(int64(1000)), WorkflowEvent: new("pull_request"), Status: "completed", Conclusion: new("failure"),
			CompletedAt: new(ciParityCompletedAt.UTC()), URL: new(ciRunURL(100)), Revision: revision}
	}
	want(t, "a partial view", read(t, "a partial view"), ciHeadV2{
		Held: true, Revision: new(int64(1)), Settled: new(false), Complete: new(false),
		Checks: []ciHeadCheckV2{externalRun, failedRun(1)},
	})

	rerun := delivery.CIHeadRevision{Head: ciParityHead(sha), Revision: 2, Settled: true, Complete: true, RevisionAt: time.Now().UTC(),
		Checks: []delivery.CopiedCheck{failed, ciCopiedRun(101, "success")}}
	if applied := rig.revise(t, rerun); !applied.Applied {
		t.Fatal("the copy applied no revision of the head's re-run")
	}
	settled := read(t, "a re-run")
	want(t, "a re-run", settled, ciHeadV2{
		Held: true, Revision: new(int64(2)), Settled: new(true), Complete: new(true),
		Checks: []ciHeadCheckV2{externalRun, failedRun(2), {Name: ciParityRunName, AppID: ciParityAppID,
			AppSlug: new("github-actions"), CheckRunID: 101, Status: "completed", Conclusion: new("success"),
			CompletedAt: new(ciParityCompletedAt.UTC()), URL: new(ciRunURL(101)), Revision: 2}},
	})

	for _, replayed := range []delivery.CIHeadRevision{partial, rerun} {
		what := fmt.Sprintf("revision %d delivered again", replayed.Revision)
		if applied := rig.revise(t, replayed); applied.Applied {
			t.Fatalf("%s: the copy applied it", what)
		}
		if again := read(t, what); again != settled {
			t.Errorf("%s: answered %s, want the answer before it, %s", what, again, settled)
		}
	}
}
