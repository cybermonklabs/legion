//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type composedVerdictAttestation struct {
	Issue       string       `json:"issue"`
	Task        string       `json:"task"`
	Attester    string       `json:"attester"`
	Repo        *string      `json:"repo"`
	PullRequest *int         `json:"pull_request"`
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
	accepted := f.submitWorkerReport(reviewer, composedWorkerReportInput{Facts: verdict, Replay: true})
	if accepted.Run != reviewer.start.Attempt || accepted.Commit != pull.head || accepted.Verdict != "pass" {
		t.Fatalf("the reviewer's verdict was kept for %s at %s with verdict %q, want attempt %s at %s with a pass",
			accepted.Run, accepted.Commit, accepted.Verdict, reviewer.start.Attempt, pull.head)
	}

	if !f.board.stop() {
		t.Fatal("scratch Dispatch did not stop for the restart after the verdict")
	}
	f.board.start()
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

	daemon := scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)}
	var listed []composedVerdictAttestation
	var raw []byte
	matches := func() []composedVerdictAttestation {
		raw = f.callWith(f.clients[f.home], "verdict-attestations", http.MethodGet, "/api/v2/issues/"+issue+"/attestations", nil, http.StatusOK)
		var answer struct {
			Attestations []composedVerdictAttestation `json:"attestations"`
		}
		if err := json.Unmarshal(raw, &answer); err != nil {
			t.Fatalf("read the attestations of %s: %v: %s", issue, err, raw)
		}
		listed = answer.Attestations
		var found []composedVerdictAttestation
		for _, a := range listed {
			if a.Report != nil && *a.Report == accepted.ID {
				found = append(found, a)
			}
		}
		return found
	}
	var found []composedVerdictAttestation
	testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		found = matches()
		return len(found) > 0
	})
	if len(found) == 0 {
		t.Fatalf("the daemon of %s published no attestation of the review verdict %s by launch %s at the reviewed commit %s of %s; Dispatch lists %s; the daemon's outbox holds %s",
			f.home.cfg.Project, accepted.ID, reviewer.start.Attempt, pull.head, issue, raw, composedVerdictOutbox(t, f))
	}
	if testwait.Holds(2*time.Second, testwait.Poll, func() bool {
		found = matches()
		return len(found) > 1
	}) || len(found) != 1 {
		t.Fatalf("Dispatch lists %d attestations of the one review verdict %s, want one: %s", len(found), accepted.ID, raw)
	}
	a := found[0]
	if a.Issue != issue || a.Task != "a" || a.Attester != "review" || a.Verdict != "pass" || a.Writer != daemon ||
		a.ReadHead != pull.head || a.SourceHead != pull.head {
		t.Fatalf("the attestation of verdict %s is %+v, want the review's pass of task a at %s written by %s", accepted.ID, a, pull.head, daemon.ID)
	}
	for _, other := range listed {
		if other.Attester == "review" && other.Verdict == "pass" && (other.ReadHead != pull.head || other.Writer != daemon) {
			t.Fatalf("a review pass is attested at %s by %s, want only the reviewed commit %s by %s: %s", other.ReadHead, other.Writer.ID, pull.head, daemon.ID, raw)
		}
	}
	f.finish([]composedWorkerStart{r.work.start, r.review.start, r.next.start, reviewer.start},
		[]report.Receipt{r.implementation, r.failure, correction, accepted})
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
