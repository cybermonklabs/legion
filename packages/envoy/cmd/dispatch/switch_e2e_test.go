//go:build e2e

package main

// The built server's proof that Dispatch answers a check CI proves from its copy of intake's CI
// record and sends GitHub no request for it: the envoy-dispatch binary of this checkout, on a
// Postgres database of its own and a local NATS server whose users hold real per-connection
// grants, takes intake's revisions as intake's publisher sent them and answers `dispatch results`
// from what its consumer copied.
//
// It reuses the running-server rig of ci_revisions_rig_e2e_test.go (revisionsRig), the rig of the
// reader's own proof: the revisions stream and Dispatch's durable as the topology table declares
// them, and Dispatch's grant (natsgrant.Dispatch). The revisions are the messages intake's
// revisions publisher sent, as the recorder beside the file pulled them from a durable on intake's
// stream (recordedRevisionsFile); the test publishes each through the rig's admin connection, its
// payload byte for byte on the subject it was recorded on. Nothing but the process's own consumer
// writes the copy's tables (ci_heads, ci_head_checks, ci_head_statuses).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The recording TestTheBuiltServerAnswersCIFromTheCopyWithNoGitHubRequest reads, from this
// package's directory: intake's revisions, each line one message as the recorder beside the file
// (internal/dispatch/delivery/testdata/ci-revisions-recorder) pulled it from a durable on intake's
// stream, the JSON object {"subject":…,"data":…} whose data is the standard base64 of the exact
// payload; and GitHub's own answers for each head the revisions carry, its check runs
// (<sha>.json) and its commit statuses (<sha>-statuses.json), which capture.txt there describes.
const (
	recordedRevisionsFile = "../../internal/dispatch/delivery/testdata/ci-revisions.jsonl"
	recordedGitHubDir     = "../../internal/dispatch/api/testdata/ci-parity"
)

// recordedHead is the head of the recording the issue is gated on, and recordedPullRequest the
// number GitHub gave its pull request, which the test stores open: its newest recorded revision is
// complete, its run merge-window (recordedGateRun) concluded failure and its run ci-results /
// go-checks (recordedGoRun) success, and GitHub's recorded check runs there show the same two
// conclusions.
var recordedHead = cievidence.Head{Owner: "cybermonklabs", Repo: "legion", SHA: "fdeb97c8b5c8b644ec0d81e735de01d1017d4167"}

const recordedPullRequest = 8044

// The runs the checks of recordedVerification name and the checks' words.
const (
	recordedGateRun  = "merge-window"
	recordedGoRun    = "ci-results / go-checks"
	recordedGateText = "The merge window admits the change at its head."
	recordedGoText   = "The Go checks pass at the head."
)

// recordedVerification is the Verification document of the issue gated on recordedHead: gate and
// go, two checks CI proves, on the runs merge-window and ci-results / go-checks, each with a
// negative control and no run, as a check CI proves must have, and before merge by default.
const recordedVerification = "# Verification\n\n" +
	":::check{#gate ci_check=\"" + recordedGateRun + "\" negative_control=\"Open the change outside its merge window and watch merge-window fail.\"}\n" +
	recordedGateText + "\n:::\n\n" +
	":::check{#go ci_check=\"" + recordedGoRun + "\" negative_control=\"Break one Go test and watch go-checks fail.\"}\n" +
	recordedGoText + "\n:::\n"

// switchPullRequest is the number of the open pull request of the issue
// TestTheBuiltServerSendsNoReadRequestFromTheResultsRead reads, and its head is
// revisionHead(switchPullRequest).
const switchPullRequest = 7

// switchVerification is the Verification document of the issue
// TestTheBuiltServerSendsNoReadRequestFromTheResultsRead reads: gate, a check CI proves, whose run is
// the go-checks of ci_revisions_rig_e2e_test.go's revisions (revisionRunName), with a negative
// control and no run, as a check CI proves must have, and before merge by default.
const switchVerification = "# Verification\n\n:::check{#gate ci_check=\"" + revisionRunName +
	"\" negative_control=\"Break one test and watch go-checks fail.\"}\nThe go-checks run passes at the head.\n:::\n"

// checkEvidencePath matches GitHub's paths of a commit's CI evidence: its check runs, its check
// suites and its statuses.
var checkEvidencePath = regexp.MustCompile(`^/repos/[^/]+/[^/]+/commits/[^/]+/(check-runs|check-suites|statuses|status)$`)

// rateReadingPath matches the paths of the GitHub requests the rate reading sends at the start
// (runRateReading): the App's installation list and, where that names no App, the App itself. Its
// next pass comes ten minutes later (githubrate.Interval), past the test's whole run.
var rateReadingPath = regexp.MustCompile(`^/app(/installations)?$`)

// sweepPath matches the paths of the GitHub requests the webhook redelivery sweep sends: the
// listing of the App webhook's deliveries, at the process's start and every two minutes after
// (redeliver.Interval), and the redelivery request of one of them.
var sweepPath = regexp.MustCompile(`^/app/hook/deliveries(/[0-9]+/attempts)?$`)

// deletedLoopLines are the lines a CI reconcile pass logs, by the start of the message each is
// matched by: each pass's lines (`ci reconcile pass`, `... bound no CI record writer`, `...
// recorded no start`), and the boot's line where the loop cannot run (`dispatch: CI reconcile
// off: ...`). A server that answers CI from the copy runs no CI reconcile, so it logs none of them.
var deletedLoopLines = []string{
	`msg="ci reconcile pass`,
	`msg="dispatch: CI reconcile off:`,
}

// TestTheBuiltServerAnswersCIFromTheCopyWithNoGitHubRequest starts the server with NATS, a
// throwaway App key and DISPATCH_GITHUB_API_BASE at a GitHub stand-in that records every request,
// on the running-server rig of ci_revisions_rig_e2e_test.go (revisionsRig, startRevisionsRig). The
// issue's Verification document holds gate and go, two checks CI proves (recordedVerification);
// its open pull request, #8044 of cybermonklabs/legion at recordedHead, is stored attributed to it
// by the writer every intake stores a head with (delivery.UpsertPullRequestHead). The test then
// publishes every message of the recording of intake's revisions publisher (recordedRevisionsFile),
// in the file's order, each payload byte for byte on the subject it was recorded on, as intake
// published it: revisions of three heads of cybermonklabs/legion. Once the process's consumer holds
// each head at its newest recorded revision (awaitHeadAt), and the gated head as that revision
// holds it (wantRecordedRevision), `dispatch results --issue <key>` shows gate failed at that head
// and go passed there, by ci. The stand-in took no request but the webhook redelivery sweep's
// (sweepPath) while the command ran, and none ever of a commit's check runs, check suites or
// statuses. It answers a commit's check runs and statuses at each of the three heads with GitHub's
// own recorded answers (recordedGitHubAnswers), which show the same two conclusions at the gated
// head, so a server that reads the checks from GitHub answers the same and fails on the count
// alone. The process logged no line of a CI reconcile pass.
//
// The delivery reconcile runs every second here, before, during and after the read, and its pass
// sends GitHub nothing in this setup: the head is stored as read now (checked_at) under this
// build's attribution rule, so the head pass refreshes no row; no failed read owes a CI-results
// run, so the repair of CI-results runs reads nothing; and with no delivery settings the pass ends
// there. The commit status recovery pass, which reads the open head's commit statuses, makes its
// first pass one interval after the start (ciStatusesInterval, 5 minutes), past the test's whole
// run, as the rate reading's next pass is. The checks name no repository (`ci_repo`), so the
// results read takes the issue's heads of every repository, and the pull request's own row names
// cybermonklabs/legion. So every request the stand-in took over the whole run is one the rate
// reading sends at the start (rateReadingPath) or one of the webhook redelivery sweep's
// (sweepPath), and the test holds that, rather than trusting a pass to fall outside the read.
func TestTheBuiltServerAnswersCIFromTheCopyWithNoGitHubRequest(t *testing.T) {
	t.Parallel()
	recorded := readRecordedRevisions(t)
	var heads []cievidence.Head
	newest := map[cievidence.Head]cievidence.Revision{}
	for _, message := range recorded {
		head := message.revision.Head()
		held, seen := newest[head]
		if !seen {
			heads = append(heads, head)
		}
		if !seen || message.revision.Seq > held.Seq {
			newest[head] = message.revision
		}
	}
	gated, carried := newest[recordedHead]
	if !carried {
		t.Fatalf("%s carries no revision of %s, the head the issue is gated on: its heads are %v", recordedRevisionsFile, recordedHead, heads)
	}
	answers := recordedGitHubAnswers(t, heads)

	server := startSwitchServer(t, func(w http.ResponseWriter, r *http.Request) bool {
		body, recordedAnswer := answers[r.URL.Path]
		if r.Method != http.MethodGet || !recordedAnswer {
			return false
		}
		_, _ = w.Write(body)
		return true
	}, nil)
	rig, process, requests := server.rig, server.process, server.requests
	key := server.storeGatedIssue(t, recordedHead, recordedPullRequest, recordedVerification)
	passesStored := awaitReconcilePassAfter(t, process, len(process.logLines(deliveryReconcileRan...)))

	for _, message := range recorded {
		rig.publishRecorded(t, message)
	}
	for _, head := range heads {
		rig.awaitHeadAt(t, head, int64(newest[head].Seq))
	}
	t.Logf("the copy holds %d heads at their newest of the %d recorded revisions", len(heads), len(recorded))
	wantRecordedRevision(t, rig, recorded, gated, []string{recordedGateRun, recordedGoRun})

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
	shown := strings.Split(read.stdout, "\n")
	for _, want := range []string{
		fmt.Sprintf("- gate (before_merge): fail at %s by ci (CI run %s, %s), that commit is the head of pull request #%d. %s",
			recordedHead.SHA, recordedGateRun, cievidence.ConclusionFailure, recordedPullRequest, recordedGateText),
		fmt.Sprintf("- go (before_merge): pass at %s by ci (CI run %s, %s), that commit is the head of pull request #%d. %s",
			recordedHead.SHA, recordedGoRun, cievidence.ConclusionSuccess, recordedPullRequest, recordedGoText),
	} {
		if slices.Contains(shown, want) {
			t.Logf("the answer shows: %s", want)
		} else {
			t.Errorf("dispatch results --issue %s shows no line %q, at the head of cybermonklabs/legion#%d:\n%s", key, want, recordedPullRequest, read.stdout)
		}
	}

	t.Logf("the GitHub stand-in took %d requests before the read: %v", len(requests.within(time.Time{}, started)), requests.within(time.Time{}, started))
	if during := slices.DeleteFunc(requests.within(started, finished), func(call gitHubCall) bool { return sweepPath.MatchString(call.path) }); len(during) > 0 {
		t.Errorf("the GitHub stand-in took %d requests other than the redelivery sweep's while dispatch results ran, want none: %v", len(during), during)
	}
	after := requests.within(finished, time.Time{})
	t.Logf("the GitHub stand-in took %d requests after the read: %v", len(after), after)
	for _, call := range requests.within(time.Time{}, time.Time{}) {
		switch {
		case checkEvidencePath.MatchString(call.path):
			t.Errorf("the server asked GitHub for a commit's CI evidence: %s at %s", call, call.at.Format(time.RFC3339Nano))
		case !rateReadingPath.MatchString(call.path) && !sweepPath.MatchString(call.path):
			t.Errorf("the server sent GitHub %s at %s, which is no request of the rate reading's start or of the webhook redelivery sweep", call, call.at.Format(time.RFC3339Nano))
		}
	}
	for _, line := range deletedLoopLines {
		if logged := process.logLines(line); len(logged) > 0 {
			t.Errorf("the server logged %d lines holding %s, of a loop that reads CI evidence from GitHub: %v", len(logged), line, logged)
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
//   - A writer-authorized read enrolls the head on a run detached from the request (the API's
//     enrollCIHeads), so its answer can precede the enrollment or an ask beside it. The test
//     stops the server and requires a successful normal exit. Shutdown waits for every run the
//     reads handed its background work. Only after that barrier does the test read ci_heads
//     and the CI store: an enrollment or an ask the read path made must be there by then.
func TestTheBuiltServerSendsNoReadRequestFromTheResultsRead(t *testing.T) {
	t.Parallel()
	head := revisionHead(switchPullRequest)
	copyKey := delivery.CIHeadOf(refs.Renames{}, head.Owner+"/"+head.Repo, head.SHA)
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
	key := server.storeGatedIssue(t, head, switchPullRequest, switchVerification)

	const unread = "- gate (before_merge): no result: "
	for read := range switchReads {
		answer := runDispatchCLI(t, process, 90*time.Second, "results", "--issue", key)
		if answer.code != 0 || !strings.Contains(answer.stdout, unread) {
			t.Fatalf("read %d of dispatch results --issue %s shows no line %q, gate unread at a head the copy holds no revision of: %s", read+1, key, unread, answer)
		}
		t.Logf("read %d of dispatch results --issue %s: exit 0 in %s, %d bytes", read+1, key, answer.took.Round(time.Millisecond), len(answer.stdout))
		server.readUnknownHead(t, "/api/v1/issues/"+key+"/results", head, asUser(dispatchTestLogin))
	}
	process.stopCleanly(t)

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
	requireBackfillNeverRan(t, process)
}

// TestTheBuiltServerDoesNotEnrollAHeadForReadOnlyResults gives each results route a fresh
// server, database, NATS server and unknown head. A real personal token holding only read gets
// unread/read_failed without a GitHub request. After successful normal shutdown drains the
// server's detached work, neither ci_heads nor the CI store holds an enrollment or an ask.
func TestTheBuiltServerDoesNotEnrollAHeadForReadOnlyResults(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"/api/v1/issues/%s/results", "/api/v2/issues/%s/checks"} {
		t.Run(route, func(t *testing.T) {
			head := revisionHead(switchPullRequest)
			copyKey := delivery.CIHeadOf(refs.Renames{}, head.Owner+"/"+head.Repo, head.SHA)
			server := startSwitchServer(t, func(http.ResponseWriter, *http.Request) bool { return false }, func(rig *revisionsRig) {
				makeCIStore(t, rig)
				holdLease(t, rig.database, ciHeadBackfillLease)
			})
			rig, process := server.rig, server.process
			testwait.Until(t, "the CI head backfill to find its lease held before the read", func() (withOutput[[]string], bool) {
				lines := backfillLeaseRefusals(process)
				return readWith(lines, process.Output), len(lines) > 0
			})
			key := server.storeGatedIssue(t, head, switchPullRequest, switchVerification)
			// call authenticates as dispatchTestLogin through asUser's X-Dispatch-User header.
			// startDispatchProcessWith enables this identity and explicitly trusts that header.
			body := process.call(t, http.MethodPost, "/api/v1/me/agent-tokens",
				`{"name":"read-only results proof","scopes":["read"]}`, http.StatusCreated)
			var minted struct {
				Token  string   `json:"token"`
				Scopes []string `json:"scopes"`
			}
			if err := json.Unmarshal(body, &minted); err != nil {
				t.Fatalf("decode the personal token mint: %v", err)
			}
			if minted.Token == "" || !slices.Equal(minted.Scopes, []string{"read"}) {
				t.Fatalf("the personal token mint returned an empty token or scopes %v, want a token holding only read", minted.Scopes)
			}
			awaitReconcilePassAfter(t, process, len(process.logLines(deliveryReconcileRan...)))
			server.readUnknownHead(t, fmt.Sprintf(route, key), head, http.Header{"Authorization": {"Bearer " + minted.Token}})

			process.stopCleanly(t)
			var heads, matching int
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select count(*), count(*) filter (where repo = $1 and head_sha = $2) from ci_heads
			`, copyKey.Repo, copyKey.HeadSHA).Scan(&heads, &matching); err != nil {
				t.Fatalf("count the copy's heads after shutdown: %v", err)
			}
			if heads != 0 || matching != 0 {
				t.Errorf("after successful shutdown, ci_heads holds %d rows, %d for %s@%s; want 0 and 0",
					heads, matching, copyKey.Repo, copyKey.HeadSHA)
			}
			if asks := readRequestKeys(t, rig); len(asks) > 0 {
				t.Errorf("the read-only results read left CI read requests %q, want none", asks)
			}
			requireBackfillNeverRan(t, process)
		})
	}
}

// stopCleanly waits for SIGTERM shutdown to drain the process's work and requires a successful exit.
func (p *dispatchProcess) stopCleanly(t *testing.T) {
	t.Helper()
	p.Terminate(t)
	p.WaitExit(t, "SIGTERM")
	if code := p.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("Dispatch exited %d after SIGTERM, want 0:\n%s", code, p.Output.String())
	}
}

// requireBackfillNeverRan checks both the backfill's pass log and its lease holder's run log.
func requireBackfillNeverRan(t *testing.T, process *dispatchProcess) {
	t.Helper()
	if passes := process.logLines(ciHeadBackfillPassLine); len(passes) > 0 {
		t.Errorf("the server logged %d CI head backfill passes while the test held their lease: %v", len(passes), passes)
	}
	if ran := process.logLines(`msg="dispatch duty: leased pass ran"`, "lease="+ciHeadBackfillLease+" "); len(ran) > 0 {
		t.Errorf("the CI head backfill ran under its lease while the test held it: %v", ran)
	}
	t.Logf("the CI head backfill found its lease held %d times and made no pass", len(backfillLeaseRefusals(process)))
}

// readUnknownHead requires the route to answer gate unread/read_failed at head, with no result
// and no GitHub request. Only header authenticates the request, so a personal bearer read
// cannot inherit the fixture's trusted person header.
func (s *switchServer) readUnknownHead(t *testing.T, path string, head cievidence.Head, header http.Header) {
	t.Helper()
	started := time.Now()
	answer := s.process.send(t, http.MethodGet, path, "", header)
	finished := time.Now()
	if answer.status != http.StatusOK {
		t.Fatalf("GET %s: status %d, want 200: %s", path, answer.status, answer.body)
	}
	if calls := s.requests.within(started, finished); len(calls) > 0 {
		t.Errorf("GET %s sent GitHub %d requests, want none: %v", path, len(calls), calls)
	}
	var read struct {
		Checks []displaymodel.CheckBlock `json:"checks"`
		Items  []displaymodel.CheckBlock `json:"items"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil {
		t.Fatalf("decode GET %s: %v", path, err)
	}
	checks := read.Checks
	if strings.HasPrefix(path, "/api/v2/") {
		checks = read.Items
	}
	if len(checks) != 1 || checks[0].BlockID != "gate" {
		t.Fatalf("GET %s answered checks %+v, want gate alone", path, checks)
	}
	check := checks[0]
	if ci := check.CI; ci == nil || ci.State != "unread" || ci.Case != "read_failed" ||
		ci.Commit != head.SHA || ci.Repo != head.Owner+"/"+head.Repo || ci.Run != revisionRunName {
		t.Fatalf("GET %s answered gate's CI %+v, want %s unread/read_failed at %s", path, ci, revisionRunName, head)
	}
	if len(check.Results) != 0 {
		t.Errorf("GET %s derived results %+v at an unknown head, want none", path, check.Results)
	}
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
// server's database. It returns a release function that closes that connection; cleanup also
// releases it, so callers may hold it until the test ends. duty.LeaseHeld must read the lease held,
// so the lock the test holds is that lease and no other.
func holdLease(t *testing.T, database *store.Store, name string) func() {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("connect to hold the lease %s: %v", name, err)
	}
	release := func() {
		t.Helper()
		if err := conn.Close(context.Background()); err != nil {
			t.Errorf("close the connection holding the lease %s: %v", name, err)
		}
	}
	t.Cleanup(release)
	var taken bool
	if err := conn.QueryRow(t.Context(), `select pg_try_advisory_lock($1, hashtext($2))`, dutyLeaseNamespace, name).Scan(&taken); err != nil || !taken {
		t.Fatalf("take the lease %s: taken %t, %v", name, taken, err)
	}
	if held, err := duty.LeaseHeld(t.Context(), database.Pool, name); err != nil || !held {
		t.Fatalf("the duty package reads the lease %s held %t (%v) once the test took it: the lock the test holds is not that lease", name, held, err)
	}
	return release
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
// running-server rig of ci_revisions_rig_e2e_test.go (revisionsRig) with its process, and the
// GitHub stand-in's record of every request (recordedGitHub).
type switchServer struct {
	rig      *revisionsRig
	process  *dispatchProcess
	requests *recordedGitHub
}

// startSwitchServer starts the server of this file's tests: a GitHub stand-in that answers the
// App's installation and token and, for every other request, answer (startRecordedGitHub); the
// running-server rig of ci_revisions_rig_e2e_test.go with Dispatch's durable on the revisions
// stream; and the server built from this checkout on it, as the Dispatch NATS user under
// Dispatch's grant, with a throwaway App key, DISPATCH_GITHUB_API_BASE at the stand-in and the
// delivery reconcile every second. before, where not nil, runs once the rig's NATS server and
// database exist and before the server starts. It returns once the server's revisions reader has
// bound its durable.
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
// project GATE whose Verification document is verification, made through the server's API, and
// its open pull request number at head, stored attributed to it by the writer every intake stores
// a head with (delivery.UpsertPullRequestHead), in head's repository, as read now (checked_at)
// under this build's attribution rule, so no delivery reconcile pass reads it again from GitHub.
func (s *switchServer) storeGatedIssue(t *testing.T, head cievidence.Head, number int, verification string) string {
	t.Helper()
	repo := head.Owner + "/" + head.Repo
	s.process.createProject(t, "GATE", "Gated by CI")
	key, _ := s.process.createIssueIn(t, "GATE", "A change CI gates", "Ship the change once its CI passes.")
	upload, err := json.Marshal(map[string]string{"name": "verification.md", "content": verification})
	if err != nil {
		t.Fatal(err)
	}
	s.process.call(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", string(upload), http.StatusCreated)
	attributed, checked := key, time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), s.rig.database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: head.SHA, HeadRef: "gate-change", BaseRef: "main", State: "open",
		IssueKey: &attributed, AttributionSource: "title", AttributionComplete: true, Title: key + ": A change CI gates",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), CheckedAt: &checked,
	}); err != nil {
		t.Fatalf("store the head of %s#%d: %v", repo, number, err)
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

// recordedRevision is one line of the recorded revisions (recordedRevisionsFile): the subject and
// the payload intake's publisher sent on it, and the revision the contract reads the payload as
// (cievidence.DecodeRevision).
type recordedRevision struct {
	subject  string
	data     []byte
	revision cievidence.Revision
}

// readRecordedRevisions reads every line of recordedRevisionsFile, in the file's order, each ended
// by a newline. A line readRecordedLine refuses, an empty one among them, fails the test at once,
// naming the file and the line.
func readRecordedRevisions(t *testing.T) []recordedRevision {
	t.Helper()
	var recorded []recordedRevision
	for number, line := range bytes.Split(bytes.TrimSuffix(readRecordedFile(t, recordedRevisionsFile), []byte("\n")), []byte("\n")) {
		message, err := readRecordedLine(line)
		if err != nil {
			t.Fatalf("%s:%d: %v", recordedRevisionsFile, number+1, err)
		}
		recorded = append(recorded, message)
	}
	return recorded
}

// readRecordedLine reads one line of the recorded revisions, the JSON object {"subject":…,"data":…}
// the recorder writes: strictly, with both members, no other and nothing after the object, data the
// standard base64 of the payload. It takes the payload as the bytes intake published and reads it
// as a revision of the head the line's subject names (cievidence.DecodeRevision), which refuses a
// payload that is no revision of that head, so the test publishes no message intake could not have
// sent.
func readRecordedLine(line []byte) (recordedRevision, error) {
	var given struct {
		Subject *string `json:"subject"`
		Data    *[]byte `json:"data"`
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&given); err != nil {
		return recordedRevision{}, fmt.Errorf("is no line {subject, data}: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return recordedRevision{}, errors.New("holds more than the one object {subject, data}")
	}
	switch {
	case given.Subject == nil:
		return recordedRevision{}, errors.New("holds no member subject")
	case given.Data == nil:
		return recordedRevision{}, errors.New("holds no member data")
	}
	revision, err := cievidence.DecodeRevision(*given.Subject, *given.Data)
	if err != nil {
		return recordedRevision{}, err
	}
	return recordedRevision{subject: *given.Subject, data: *given.Data, revision: revision}, nil
}

// readRecordedFile reads the recorded file path.
func readRecordedFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the recorded file %s: %v", path, err)
	}
	return data
}

// publishRecorded publishes message as intake's publisher sent it: its payload, unchanged, on its
// subject of intake's stream, through the rig's admin connection.
func (rig *revisionsRig) publishRecorded(t *testing.T, message recordedRevision) {
	t.Helper()
	if _, err := rig.admin.Publish(message.subject, message.data); err != nil {
		t.Fatalf("publish revision %d of %s on %s: %v", message.revision.Seq, message.revision.Head(), message.subject, err)
	}
}

// recordedGitHubAnswers is GitHub's own recorded answers at each of heads (recordedGitHubDir), by
// the path of the request each answers: a commit's check runs, <sha>.json, and its statuses,
// <sha>-statuses.json, each file's bytes as they are. A check-runs file must list every run GitHub
// counts there (total_count): it is the one page GitHub answered the recording's read of a hundred
// runs a page, and the stand-in serves it whole, whatever page a request names.
func recordedGitHubAnswers(t *testing.T, heads []cievidence.Head) map[string][]byte {
	t.Helper()
	answers := map[string][]byte{}
	for _, head := range heads {
		commit := "/repos/" + head.Owner + "/" + head.Repo + "/commits/" + head.SHA
		path := filepath.Join(recordedGitHubDir, head.SHA+".json")
		runs := readRecordedFile(t, path)
		var listed struct {
			TotalCount int               `json:"total_count"`
			CheckRuns  []json.RawMessage `json:"check_runs"`
		}
		if err := json.Unmarshal(runs, &listed); err != nil {
			t.Fatalf("read GitHub's check runs %s: %v", path, err)
		}
		if listed.TotalCount != len(listed.CheckRuns) {
			t.Fatalf("%s lists %d of the %d check runs GitHub holds at %s, so it is no whole answer", path, len(listed.CheckRuns), listed.TotalCount, head)
		}
		answers[commit+"/check-runs"] = runs
		answers[commit+"/statuses"] = readRecordedFile(t, filepath.Join(recordedGitHubDir, head.SHA+"-statuses.json"))
	}
	return answers
}

// wantRecordedRevision fails the test for each fact of rev, the newest of recorded's revisions of
// its head, that the copy does not hold as rev holds it: the head's number and flags; each of rev's
// check runs named in names, field by field (copiedRunFields), and no other run of those names; and
// the newest status of each context rev holds (cievidence.CompareStatus), field by field
// (copiedStatusFields), and no other context. The copy writes a run or a status only where the
// contract's order takes a revision's observation of it (delivery's ciCheckByContract and
// ciStatusByContract), so a row that rev observes as an earlier revision did keeps the revision
// that wrote it: each row's revision must be one of recorded's revisions of the head, no later
// than rev.
func wantRecordedRevision(t *testing.T, rig *revisionsRig, recorded []recordedRevision, rev cievidence.Revision, names []string) {
	t.Helper()
	head := rev.Head()
	key := delivery.CIHeadOf(refs.Renames{}, head.Owner+"/"+head.Repo, head.SHA)
	copies, err := delivery.ReadCIHeadCopies(t.Context(), rig.database.Pool, []delivery.CIHead{key}, names)
	if err != nil {
		t.Fatalf("read the copy of %s: %v", head, err)
	}
	copied, revision := copies[key], int64(rev.Seq)
	if !copied.Held || copied.Revision != revision || copied.Settled != rev.Settled || copied.Complete != rev.Complete {
		t.Errorf("the copy holds %s at revision %d (held %t), settled %t, complete %t; want revision %d, settled %t, complete %t",
			head, copied.Revision, copied.Held, copied.Settled, copied.Complete, revision, rev.Settled, rev.Complete)
	}
	written := map[int64]bool{}
	for _, message := range recorded {
		if message.revision.Head() == head && message.revision.Seq <= rev.Seq {
			written[int64(message.revision.Seq)] = true
		}
	}
	type runKey struct{ app, id int64 }
	checks := map[runKey]delivery.CopiedCheck{}
	for _, check := range copied.Checks {
		checks[runKey{check.AppID, check.ID}] = check
	}
	runs := 0
	for _, run := range rev.Record.CheckRuns {
		if !slices.Contains(names, run.Name) {
			continue
		}
		runs++
		check, held := checks[runKey{run.AppID, run.ID}]
		if !held {
			t.Errorf("the copy holds no check run %d (%s) of App %d at %s, which revision %d holds", run.ID, run.Name, run.AppID, head, revision)
			continue
		}
		for _, field := range copiedRunFields(check, run) {
			if field.got != field.want {
				t.Errorf("the copy's check run %d (%s) holds %s %v, want revision %d's %v", run.ID, run.Name, field.name, field.got, revision, field.want)
			}
		}
		if !written[check.Revision] {
			t.Errorf("the copy's check run %d (%s) was written by revision %d, no recorded revision of %s at or before %d", run.ID, run.Name, check.Revision, head, revision)
		}
	}
	if len(copied.Checks) != runs {
		t.Errorf("the copy holds %d check runs named %q at %s, want revision %d's %d: %+v", len(copied.Checks), names, head, revision, runs, copied.Checks)
	}
	newest := map[string]cievidence.Status{}
	for _, status := range rev.Record.Statuses {
		if held, seen := newest[status.Context]; !seen || cievidence.CompareStatus(held, status) == cievidence.Newer {
			newest[status.Context] = status
		}
	}
	statuses := rig.statuses(t, key)
	if len(statuses) != len(newest) {
		t.Errorf("the copy holds the statuses %+v at %s, want revision %d's newest of each context: %+v", statuses, head, revision, newest)
	}
	for _, status := range newest {
		got, held := statuses[status.Context]
		if !held {
			t.Errorf("the copy holds no status of %s at %s, which revision %d holds", status.Context, head, revision)
			continue
		}
		for _, field := range copiedStatusFields(got, status) {
			if field.got != field.want {
				t.Errorf("the copy's status of %s holds %s %v, want revision %d's %v", status.Context, field.name, field.got, revision, field.want)
			}
		}
		if !written[got.Revision] {
			t.Errorf("the copy's status of %s was written by revision %d, no recorded revision of %s at or before %d", status.Context, got.Revision, head, revision)
		}
	}
}
