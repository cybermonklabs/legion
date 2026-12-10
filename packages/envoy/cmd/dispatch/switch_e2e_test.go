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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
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

	server := startSwitchServer(t, func(w http.ResponseWriter, r *http.Request) bool {
		return answerCheckEvidence(t, w, r, head, *run)
	}, nil)
	rig, process, requests := server.rig, server.process, server.requests
	key := server.storeGatedIssue(t, head)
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

// switchReads is how many times TestTheBuiltServerSendsNoReadRequestFromTheResultsRead reads the
// issue's results: every read finds the copy without the head, so a read path that asked intake
// for such a head on any read, however its asks are spaced, asks at least once.
const switchReads = 5

// The CI head backfill's lease and the line each of its passes logs (ciHeadBackfillLease and
// ciHeadBackfillPassLine in internal/dispatch/delivery), and the namespace of every lease
// duty.Exclusive takes (leaseNamespace in internal/dispatch/duty, "LOOP"), the first key of the
// lease's advisory lock.
const (
	ciHeadBackfillLease    = "ci-head-backfill"
	ciHeadBackfillPassLine = "msg=ci_head_backfill_pass"
	dutyLeaseNamespace     = int32(0x4C4F4F50)
)

// TestTheBuiltServerSendsNoReadRequestFromTheResultsRead starts the server of
// TestTheBuiltServerAnswersCIFromTheCopyWithNoGitHubRequest (startSwitchServer) beside the CI store
// (cievidence.BucketName), made with the listener's configuration (makeCIStore), which Dispatch's grant
// lets the server open and put a read request in. The issue's open head is stored, and intake
// publishes no revision of it, so the copy holds none. `dispatch results --issue <key>` runs
// switchReads times, and each shows gate unread at that head. The copy then holds that head's row
// (ci_heads), the one row of the table, with no revision and no ask, and the CI store holds no key
// under ci.ask.: the reads enrolled the head and asked intake nothing.
//
// Two mechanics make that a fact of the read path alone, and a run of the test keeps both:
//
//   - The CI head backfill, the copy's one asker, runs a pass at once when the server starts and
//     then once a period, under its lease (delivery.CIHeadBackfill.Run). The test holds that
//     lease, the ci-head-backfill advisory lock, on a database connection of its own, taken
//     before the server starts and held for the whole test (holdLease), so every try of the
//     backfill's, the one at the start included, finds it held and skips, and the server logs no
//     line of a backfill pass. No timing setting does this: the hold is the duty package's own
//     exclusion, and it names no period, where a record of a served period in duty_passes would
//     hold off only the periods it names, on the boundaries the server's clock draws.
//   - A read enrolls the head on a run detached from the request (the API's enrollCIHeads), so a
//     read has answered before its enrolment, or an ask beside it, is written. The test waits until
//     the head's row is in the copy, then stops the server, whose shutdown waits for every run the
//     reads handed its background work, and only then, the row required first, reads the CI store:
//     an ask the read path made would be in it by then.
func TestTheBuiltServerSendsNoReadRequestFromTheResultsRead(t *testing.T) {
	t.Parallel()
	head := revisionHead(switchPullRequest)
	copyKey := delivery.CIHeadOf(head.Owner+"/"+head.Repo, head.SHA)
	server := startSwitchServer(t, func(http.ResponseWriter, *http.Request) bool { return false }, func(rig *revisionsRig) {
		makeCIStore(t, rig)
		holdLease(t, rig.database, ciHeadBackfillLease)
	})
	rig, process := server.rig, server.process
	refused := testwait.Until(t, "the CI head backfill's first try to find its lease held", func() (withOutput[[]string], bool) {
		lines := backfillLeaseRefusals(process)
		return readWith(lines, process.Output), len(lines) > 0
	}).read
	t.Logf("the CI head backfill found its lease held: %s", refused[0])
	key := server.storeGatedIssue(t, head)

	const unread = "- gate (before_merge): no result: "
	for read := range switchReads {
		answer := runDispatchCLI(t, process, 90*time.Second, "results", "--issue", key)
		if answer.code != 0 || !strings.Contains(answer.stdout, unread) {
			t.Fatalf("read %d of dispatch results --issue %s shows no line %q, gate unread at a head the copy holds no revision of: %s", read+1, key, unread, answer)
		}
		t.Logf("read %d of dispatch results --issue %s: exit 0 in %s, %d bytes", read+1, key, answer.took.Round(time.Millisecond), len(answer.stdout))
	}
	testwait.Until(t, "the copy to hold the row of the head the reads enrolled", func() (withOutput[bool], bool) {
		var enrolled bool
		if err := rig.database.Pool.QueryRow(t.Context(), `select exists (select 1 from ci_heads where repo = $1 and head_sha = $2)`,
			copyKey.Repo, copyKey.HeadSHA).Scan(&enrolled); err != nil {
			t.Fatalf("read whether the copy holds %s@%s: %v", copyKey.Repo, copyKey.HeadSHA, err)
		}
		return readWith(enrolled, process.Output), enrolled
	})
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")

	rows, err := rig.database.Pool.Query(t.Context(),
		`select repo, head_sha, revision is not null, enrolled_at is not null, asked_at is not null from ci_heads`)
	if err != nil {
		t.Fatalf("read the copy's heads: %v", err)
	}
	type copiedHeadRow struct {
		repo, sha                string
		revised, enrolled, asked bool
	}
	heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (copiedHeadRow, error) {
		var held copiedHeadRow
		err := row.Scan(&held.repo, &held.sha, &held.revised, &held.enrolled, &held.asked)
		return held, err
	})
	if err != nil {
		t.Fatalf("read the copy's heads: %v", err)
	}
	if len(heads) != 1 || heads[0] != (copiedHeadRow{repo: copyKey.Repo, sha: copyKey.HeadSHA, enrolled: true}) {
		t.Fatalf("ci_heads holds %+v; want the one row of %s@%s, enrolled, with no revision and no ask", heads, copyKey.Repo, copyKey.HeadSHA)
	}
	t.Logf("ci_heads holds the one row %+v", heads[0])

	if asks := readRequestKeys(t, rig); len(asks) > 0 {
		t.Errorf("the CI store holds the read requests %q (the head's is %s), and the CI head backfill made no pass: the results read asked intake", asks, cievidence.AskKey(head))
	}
	if passes := process.logLines(ciHeadBackfillPassLine); len(passes) > 0 {
		t.Errorf("the server logged %d CI head backfill passes while the test held their lease: %v", len(passes), passes)
	}
	if ran := process.logLines(`msg="dispatch duty: leased pass ran"`, "lease="+ciHeadBackfillLease+" "); len(ran) > 0 {
		t.Errorf("the CI head backfill ran under its lease while the test held it: %v", ran)
	}
	t.Logf("the CI head backfill found its lease held %d times and made no pass", len(backfillLeaseRefusals(process)))
}

// makeCIStore makes the CI store (cievidence.BucketName) with the configuration the listener
// opens it with (internal/cistore's Open: file storage, one replica, a TTL of 7 days), on a
// connection of the rig's NATS admin. The test makes it itself rather than through the listener's
// package, which no Dispatch file imports (the one-writer search).
func makeCIStore(t *testing.T, rig *revisionsRig) {
	t.Helper()
	conn := testnats.Connect(t, rig.nats.AdminURL)
	t.Cleanup(conn.Close)
	testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{
		Bucket: cievidence.BucketName, Replicas: 1, Storage: natsgo.FileStorage, TTL: 7 * 24 * time.Hour,
	})
}

// holdLease takes the lease name as duty.Exclusive takes a lease, a session-level advisory lock of
// the duty package's namespace and the name's hashtext, on a connection of the test's own to the
// server's database, and holds it until the test ends, when the connection closes. duty.LeaseHeld,
// which reads the lock under the duty package's own namespace, must then read the lease held, so
// the lock the test holds is that lease and no other.
func holdLease(t *testing.T, database *store.Store, name string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("connect to hold the lease %s: %v", name, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	var taken bool
	if err := conn.QueryRow(t.Context(), `select pg_try_advisory_lock($1, hashtext($2))`, dutyLeaseNamespace, name).Scan(&taken); err != nil || !taken {
		t.Fatalf("take the lease %s: taken %t, %v", name, taken, err)
	}
	if held, err := duty.LeaseHeld(t.Context(), database.Pool, name); err != nil || !held {
		t.Fatalf("the duty package reads the lease %s held %t (%v) once the test took it: the lock the test holds is not that lease", name, held, err)
	}
}

// backfillLeaseRefusals is each line of the process's log that says a try of the CI head backfill
// found its lease held by another session: duty.Exclusive's skip, which names no period when the
// lease was refused and the period when the period was served.
func backfillLeaseRefusals(process *dispatchProcess) []string {
	var refused []string
	for _, line := range process.logLines(`msg="dispatch duty: leased pass skipped"`, "lease="+ciHeadBackfillLease) {
		if _, period := logAttributes(line)["period"]; !period {
			refused = append(refused, line)
		}
	}
	return refused
}

// readRequestKeys is each key of the CI store under ci.ask., the read requests it holds
// (cievidence.AskKey).
func readRequestKeys(t *testing.T, rig *revisionsRig) []string {
	t.Helper()
	ciStore, err := rig.admin.KeyValue(cievidence.BucketName)
	if err != nil {
		t.Fatalf("open the CI store %s: %v", cievidence.BucketName, err)
	}
	keys, err := ciStore.Keys()
	if err != nil && !errors.Is(err, natsgo.ErrNoKeysFound) {
		t.Fatalf("list the keys of the CI store %s: %v", cievidence.BucketName, err)
	}
	t.Logf("the CI store %s holds %d keys: %q", cievidence.BucketName, len(keys), keys)
	var asks []string
	for _, key := range keys {
		if strings.HasPrefix(key, "ci.ask.") {
			asks = append(asks, key)
		}
	}
	return asks
}

// switchServer is the server of this file's tests and what they read it through: the
// running-server rig of ci_parity_e2e_test.go (revisionsRig) with its process, and the GitHub
// stand-in's record of every request (recordedGitHub).
type switchServer struct {
	rig      *revisionsRig
	process  *dispatchProcess
	requests *recordedGitHub
}

// startSwitchServer starts the server of this file's tests: a GitHub stand-in that answers the
// App's installation and token and, for every other request, answer (startRecordedGitHub); the
// running-server rig of ci_parity_e2e_test.go with Dispatch's durable on the revisions stream; and
// the server built from this checkout on it, as the Dispatch NATS user under Dispatch's grant, with
// a throwaway App key, DISPATCH_GITHUB_API_BASE at the stand-in and the delivery reconcile every
// second. before, where not nil, runs once the rig's NATS server and database exist and before the
// server starts. It returns once the server's revisions reader has bound its durable.
func startSwitchServer(t *testing.T, answer func(w http.ResponseWriter, r *http.Request) bool, before func(rig *revisionsRig)) *switchServer {
	t.Helper()
	github, requests := startRecordedGitHub(t, answer)
	_, pemText := githubapptest.Key(t)
	rig := startRevisionsRig(t)
	rig.addDurable(t, cievidence.DispatchDurable, 0)
	if before != nil {
		before(rig)
	}
	rig.startDispatch(t, cievidence.DispatchDurable, map[string]string{
		"DISPATCH_APP_CLIENT_ID":                    "Iv1.switche2e",
		"DISPATCH_APP_PEM_B64":                      pemText,
		"DISPATCH_GITHUB_API_BASE":                  github,
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": time.Second.String(),
	})
	rig.awaitReaderLines(t, revisionsBoundLine, cievidence.DispatchDurable, 1)
	return &switchServer{rig: rig, process: rig.process, requests: requests}
}

// storeGatedIssue makes the issue this file's tests read and answers its key: an issue of the
// project GATE whose Verification document is switchVerification, made through the server's API,
// and its open pull request switchPullRequest at head, stored attributed to it by the writer every
// intake stores a head with (delivery.UpsertPullRequestHead), as read now (checked_at) under this
// build's attribution rule, so no delivery reconcile pass reads it again from GitHub.
func (s *switchServer) storeGatedIssue(t *testing.T, head cievidence.Head) string {
	t.Helper()
	repo := head.Owner + "/" + head.Repo
	s.process.createProject(t, "GATE", "Gated by CI")
	key, _ := s.process.createIssueIn(t, "GATE", "A change CI gates", "Ship the change once its CI passes.")
	upload, err := json.Marshal(map[string]string{"name": "verification.md", "content": switchVerification})
	if err != nil {
		t.Fatal(err)
	}
	s.process.call(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", string(upload), http.StatusCreated)
	attributed, checked := key, time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), s.rig.database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: switchPullRequest, HeadSHA: head.SHA, HeadRef: "gate-change", BaseRef: "main", State: "open",
		IssueKey: &attributed, AttributionSource: "title", AttributionComplete: true, Title: key + ": A change CI gates",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, switchPullRequest), CheckedAt: &checked,
	}); err != nil {
		t.Fatalf("store the head of %s#%d: %v", repo, switchPullRequest, err)
	}
	return key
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
