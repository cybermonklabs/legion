//go:build e2e

package main

// The built server's proof that Dispatch answers a check CI proves from its copy of intake's CI
// record and sends GitHub no request for it: the envoy-dispatch binary of this checkout, on a
// Postgres database of its own and a local NATS server whose users hold real per-connection
// grants, takes a revision as intake publishes it and answers `dispatch results` from what its
// consumer copied.
//
// It reuses the running-server rig of ci_parity_e2e_test.go (revisionsRig), the reader's own
// proof: the revisions stream and Dispatch's durable as the topology table declares them,
// Dispatch's grant (natsgrant.Dispatch), and its publish, which encodes the revision with the
// contract's own encoder (cievidence.EncodeRevision) and sends it on the head's subject of intake's
// stream (cievidence.HeadSubject). There is no recording of intake's revisions to replay, so the
// revision is encoded by the contract here, as that rig's revisions are. Nothing but the process's
// own consumer writes the copy's tables (ci_heads, ci_head_checks, ci_head_statuses).

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// switchPullRequest is the number of the issue's open pull request, and its head is
// revisionHead(switchPullRequest).
const switchPullRequest = 7

// switchVerification is the issue's Verification document: gate, a check CI proves, whose run is
// the revisions' go-checks (revisionRunName), with a negative control and no run, as a check CI
// proves must have, and before merge by default.
const switchVerification = "# Verification\n\n:::check{#gate ci_check=\"" + revisionRunName +
	"\" negative_control=\"Break one test and watch go-checks fail.\"}\nThe go-checks run passes at the head.\n:::\n"

// checkEvidencePath matches GitHub's paths of a commit's CI evidence: its check runs, its check
// suites and its statuses.
var checkEvidencePath = regexp.MustCompile(`^/repos/[^/]+/[^/]+/commits/[^/]+/(check-runs|check-suites|statuses|status)$`)

// rateReadingPath matches the paths of the GitHub requests the rate reading sends at the start
// (runRateReading): the App's installation list and, where that names no App, the App itself. Its
// next pass comes ten minutes later (githubrate.Interval), past the test's whole run.
var rateReadingPath = regexp.MustCompile(`^/app(/installations)?$`)

// deletedLoopLines are the lines a CI reconcile pass and a webhook redelivery sweep log, by the
// start of the message each is matched by: each pass's lines (`ci reconcile pass`, `... bound no
// CI record writer`, `... recorded no start`), each sweep's (`webhook redelivery sweep`, `...
// failed`), and the boot's line where either loop cannot run (`dispatch: CI reconcile off: ...`,
// `dispatch: webhook redelivery off: ...`). A server that answers CI from the copy runs neither
// loop, so it logs none of them.
var deletedLoopLines = []string{
	`msg="ci reconcile pass`,
	`msg="webhook redelivery sweep`,
	`msg="dispatch: CI reconcile off:`,
	`msg="dispatch: webhook redelivery off:`,
}

// TestTheBuiltServerAnswersCIFromTheCopyWithNoGitHubRequest starts the server with NATS, a
// throwaway App key and DISPATCH_GITHUB_API_BASE at a GitHub stand-in that records every request.
// The issue's Verification document holds gate, a check CI proves; its open pull request's head is
// stored attributed to it by the writer every intake stores a head with
// (delivery.UpsertPullRequestHead); and the test publishes one revision of that head as intake
// does, its go-checks run completed with failure, the record settled and complete. Once the
// process's consumer has copied it, `dispatch results --issue <key>` shows gate failed at that head,
// by ci. The stand-in took no request while the command ran and none ever of a commit's check
// runs, check suites or statuses. It answers those with the same failing run, so a server that
// reads the check from GitHub answers the same and fails on the count alone. The process logged no
// line of a CI reconcile pass or of a webhook redelivery sweep.
//
// The delivery reconcile runs every second here, before, during and after the read, and its pass
// sends GitHub nothing in this setup: the head is stored as read now (checked_at) under this
// build's attribution rule, so the head pass refreshes no row; the project names no default
// repository and the issue none, so the repair of CI-results runs reads no repository; and with no
// delivery settings the pass ends there. So every request the stand-in took over the whole run is
// one the rate reading sends at the start (rateReadingPath), and the test holds that, rather than
// trusting a pass to fall outside the read.
func TestTheBuiltServerAnswersCIFromTheCopyWithNoGitHubRequest(t *testing.T) {
	t.Parallel()
	head := revisionHead(switchPullRequest)
	repo := head.Owner + "/" + head.Repo
	_, _, failing := rebindRevisions(head)
	run := &failing.Record.CheckRuns[0]
	run.Conclusion = cievidence.ConclusionFailure
	run.Output = cievidence.Output{Title: "go-checks failed", Summary: "412 tests, 3 failures"}

	github, requests := startRecordedGitHub(t, func(w http.ResponseWriter, r *http.Request) bool {
		return answerCheckEvidence(t, w, r, head, *run)
	})
	_, pemText := githubapptest.Key(t)
	rig := startRevisionsRig(t)
	rig.addDurable(t, cievidence.DispatchDurable, 0)
	rig.startDispatch(t, cievidence.DispatchDurable, map[string]string{
		"DISPATCH_APP_CLIENT_ID":                    "Iv1.switche2e",
		"DISPATCH_APP_PEM_B64":                      pemText,
		"DISPATCH_GITHUB_API_BASE":                  github,
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": time.Second.String(),
	})
	rig.awaitReaderLines(t, revisionsBoundLine, cievidence.DispatchDurable, 1)
	process := rig.process

	process.createProject(t, "GATE", "Gated by CI")
	key, _ := process.createIssueIn(t, "GATE", "A change CI gates", "Ship the change once its CI passes.")
	upload, err := json.Marshal(map[string]string{"name": "verification.md", "content": switchVerification})
	if err != nil {
		t.Fatal(err)
	}
	process.call(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", string(upload), http.StatusCreated)
	attributed, checked := key, time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: switchPullRequest, HeadSHA: head.SHA, HeadRef: "gate-change", BaseRef: "main", State: "open",
		IssueKey: &attributed, AttributionSource: "title", AttributionComplete: true, Title: key + ": A change CI gates",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, switchPullRequest), CheckedAt: &checked,
	}); err != nil {
		t.Fatalf("store the head of %s#%d: %v", repo, switchPullRequest, err)
	}
	passesStored := awaitReconcilePassAfter(t, process, len(process.logLines(deliveryReconcileRan...)))

	rig.publish(t, failing)
	copied := rig.awaitHeadAt(t, head, int64(failing.Seq))
	wantRevision(t, copied, rig.statuses(t, delivery.CIHeadOf(repo, head.SHA)), failing)

	started := time.Now()
	passesBefore := len(process.logLines(deliveryReconcileRan...))
	read := runDispatchCLI(t, process, 90*time.Second, "results", "--issue", key)
	finished := time.Now()
	passes := awaitReconcilePassAfter(t, process, passesBefore)
	t.Logf("delivery reconcile passes: %d once the head was stored, %d when the read began, %d after it", passesStored, passesBefore, passes)
	t.Logf("dispatch results --issue %s: exit %d in %s, %d bytes", key, read.code, read.took.Round(time.Millisecond), len(read.stdout))
	if read.code != 0 {
		t.Fatalf("dispatch results --issue %s: %s", key, read)
	}
	want := fmt.Sprintf("- gate (before_merge): fail at %s by ci (CI run %s, %s)", head.SHA, revisionRunName, cievidence.ConclusionFailure)
	if _, line, shown := strings.Cut(read.stdout, want); shown {
		answer, _, _ := strings.Cut(line, "\n")
		t.Logf("the answer shows: %s%s", want, answer)
	} else {
		t.Errorf("dispatch results --issue %s shows no line %q, gate failed at the head of %s#%d:\n%s", key, want, repo, switchPullRequest, read.stdout)
	}

	t.Logf("the GitHub stand-in took %d requests before the read: %v", len(requests.within(time.Time{}, started)), requests.within(time.Time{}, started))
	if during := requests.within(started, finished); len(during) > 0 {
		t.Errorf("the GitHub stand-in took %d requests while dispatch results ran, want none: %v", len(during), during)
	}
	after := requests.within(finished, time.Time{})
	t.Logf("the GitHub stand-in took %d requests after the read: %v", len(after), after)
	for _, call := range requests.within(time.Time{}, time.Time{}) {
		switch {
		case checkEvidencePath.MatchString(call.path):
			t.Errorf("the server asked GitHub for a commit's CI evidence: %s at %s", call, call.at.Format(time.RFC3339Nano))
		case !rateReadingPath.MatchString(call.path):
			t.Errorf("the server sent GitHub %s at %s, which is no request of the rate reading's start", call, call.at.Format(time.RFC3339Nano))
		}
	}
	for _, line := range deletedLoopLines {
		if logged := process.logLines(line); len(logged) > 0 {
			t.Errorf("the server logged %d lines holding %s, of a loop that reads CI evidence or redelivers from GitHub: %v", len(logged), line, logged)
		}
	}
}

// awaitReconcilePassAfter waits until the process has logged two more delivery reconcile passes
// than counted, its count of them at some moment, so at least one pass began after that moment
// (one that ended after it may have begun before), and answers how many it has logged then.
func awaitReconcilePassAfter(t *testing.T, process *dispatchProcess, counted int) int {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("a delivery reconcile pass to begin after the %d already logged", counted), func() (withOutput[int], bool) {
		passes := len(process.logLines(deliveryReconcileRan...))
		return readWith(passes, process.Output), passes >= counted+2
	}).read
}

// answerCheckEvidence answers GitHub's listings of head's CI evidence as GitHub would hold it: its
// check runs, run alone, with the fields a reader of check runs takes, and no check suite and no
// status. It answers false for every other request.
func answerCheckEvidence(t *testing.T, w http.ResponseWriter, r *http.Request, head cievidence.Head, run cievidence.CheckRun) bool {
	commit := "/repos/" + head.Owner + "/" + head.Repo + "/commits/" + head.SHA
	if r.Method != http.MethodGet {
		return false
	}
	switch r.URL.Path {
	case commit + "/check-runs":
		body, err := json.Marshal(map[string]any{"total_count": 1, "check_runs": []map[string]any{{
			"id": run.ID, "name": run.Name, "head_sha": head.SHA, "status": run.Status, "conclusion": run.Conclusion,
			"started_at": run.StartedAt.Format(time.RFC3339), "completed_at": run.CompletedAt.Format(time.RFC3339),
			"html_url": run.URL, "output": map[string]string{"title": run.Output.Title, "summary": run.Output.Summary},
			"app": map[string]any{"id": run.AppID, "slug": run.AppSlug}, "check_suite": map[string]any{"id": run.CheckSuiteID},
		}}})
		if err != nil {
			t.Errorf("encode the check runs of %s: %v", head, err)
			return false
		}
		_, _ = w.Write(body)
	case commit + "/check-suites":
		_, _ = io.WriteString(w, `{"total_count":0,"check_suites":[]}`)
	case commit + "/statuses":
		_, _ = io.WriteString(w, `[]`)
	default:
		return false
	}
	return true
}
