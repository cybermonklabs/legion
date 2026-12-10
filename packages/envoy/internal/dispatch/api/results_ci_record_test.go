// results_ci_record_test.go holds R3 of the results read: a check CI proves is answered from
// Dispatch's copy of intake's CI record alone, and GitHub is sent no request for it. A run the
// copy holds decides the check, with the App slug, the completion time, the URL and the output the
// copy holds of it; a head the copy holds no revision of is unread for the case read_failed, and
// the read enrolls it for the copy's backfill and sends no read request of its own; a check with
// no run at a head is absent only where the copy's record of that head is complete; a run intake
// holds unresolved derives no result; and a merged head of any age is answered from the copy. The
// copy is seeded as intake's consumer writes it (delivery.ApplyCIHeadRevision, writeCIRevision).
package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// ciRecordRepo is the repository every pull request of these tests is in, and ciRecordProject the
// project of every issue of a rig, which resolves to it.
const (
	ciRecordRepo    = "acme/widgets"
	ciRecordProject = "RREC"
)

// ciActionsAppID is the id of the App every run the copy holds in these tests is of: GitHub
// Actions'.
const ciActionsAppID = 15368

// ciRecordOf is a revision of sha in repo as intake publishes a head it has read whole: settled
// and complete, made now, holding checks. writeCIRevision numbers it.
func ciRecordOf(repo, sha string, checks ...delivery.CopiedCheck) delivery.CIHeadRevision {
	return delivery.CIHeadRevision{
		Head: delivery.CIHeadOf(repo, sha), Settled: true, Complete: true, RevisionAt: time.Now().UTC(), Checks: checks,
	}
}

// writeCIRevision applies rev to the copy as its head's next revision, in a transaction of its own,
// through the writer intake's consumer writes with (delivery.ApplyCIHeadRevision): its number is
// one past the newest the copy holds of the head, whatever rev.Revision says. Of two observations
// of one check, or of one status context, the later revision's is the newer, and a check an earlier
// revision holds that rev leaves out stays.
func writeCIRevision(t *testing.T, database *store.Store, rev delivery.CIHeadRevision) {
	t.Helper()
	ctx := context.Background()
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(revision), 0) + 1 from ci_heads where repo = $1 and head_sha = $2`,
		rev.Head.Repo, rev.Head.HeadSHA).Scan(&rev.Revision); err != nil {
		t.Fatalf("read the newest revision of %s@%s: %v", rev.Head.Repo, rev.Head.HeadSHA, err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin revision %d of %s@%s: %v", rev.Revision, rev.Head.Repo, rev.Head.HeadSHA, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	applied, err := delivery.ApplyCIHeadRevision(ctx, tx, rev,
		func(stored, incoming delivery.CopiedCheck) (delivery.CopiedCheck, bool) {
			return incoming, incoming.Revision > stored.Revision
		},
		func(stored, incoming delivery.CopiedStatus) (delivery.CopiedStatus, bool) {
			return incoming, incoming.Revision > stored.Revision
		})
	if err != nil || !applied.Applied {
		t.Fatalf("apply revision %d of %s@%s = %+v, %v; want it applied", rev.Revision, rev.Head.Repo, rev.Head.HeadSHA, applied, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit revision %d of %s@%s: %v", rev.Revision, rev.Head.Repo, rev.Head.HeadSHA, err)
	}
}

// writeCIRecord is writeCIRevision of ciRecordOf(repo, sha, checks...): the copy's next revision
// of sha in repo, settled and complete, holding checks.
func writeCIRecord(t *testing.T, database *store.Store, repo, sha string, checks ...delivery.CopiedCheck) {
	t.Helper()
	writeCIRevision(t, database, ciRecordOf(repo, sha, checks...))
}

// ciRecordGitHub is GitHub to these tests: it grants the App every repository and mints its
// token, answers every other request 404, and records each request it is sent, by method and path.
type ciRecordGitHub struct {
	mu    sync.Mutex
	asked []string
}

func (g *ciRecordGitHub) record(r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, r.Method+" "+r.URL.Path)
}

func (g *ciRecordGitHub) handle(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/installation"):
		_, _ = fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
	}
}

// requests is every request GitHub has been sent so far.
func (g *ciRecordGitHub) requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.asked)
}

// ciRecordRig is a Dispatch holding an App key whose GitHub is a ciRecordGitHub, with a project
// ciRecordProject resolving to ciRecordRepo.
type ciRecordRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	github   *ciRecordGitHub
}

// newCIRecordRig is a ciRecordRig on the options configure leaves.
func newCIRecordRig(t *testing.T, configure func(*testServerOptions)) ciRecordRig {
	t.Helper()
	github := &ciRecordGitHub{}
	options := testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Record: github.record, Handle: github.handle}),
	}
	configure(&options)
	handler, database, _, served := newRegisteredTestServer(t, options)
	issueInRepository(t, handler, ciRecordProject, ciRecordRepo, "The record rig's project")
	return ciRecordRig{handler: handler, database: database, served: served, github: github}
}

// issue is a new issue of the rig's project whose Verification document holds c1, a check CI
// proves whose ci_check names ciCheckRun.
func (r ciRecordRig) issue(t *testing.T, title string) string {
	t.Helper()
	return issueOfProject(t, r.handler, ciRecordProject, title, ciCheckBlock("c1", ciCheckKept))
}

// read is c1 as the results read of issue answers it, which must send GitHub no request.
func (r ciRecordRig) read(t *testing.T, issue string) model.CheckBlock {
	t.Helper()
	before := len(r.github.requests())
	check := checkOf(t, readResults(t, r.handler, issue), "c1")
	if sent := r.github.requests()[before:]; len(sent) != 0 {
		t.Fatalf("the results read of %s sent GitHub %d requests %v, want none", issue, len(sent), sent)
	}
	return check
}

// settle waits for the server's background work (awaitBackgroundWrites), which holds each read's
// enrollment of a head the copy lacks.
func (r ciRecordRig) settle(t *testing.T) {
	t.Helper()
	awaitBackgroundWrites(t, r.served)
}

// TestACICheckResultIsReadFromIntakesRecord: R3. The copy holds two runs of c1's ci_check at the
// issue's open head: a failure, and a success of a higher check-run id by another App, completed at
// a moment of its own, at a URL of its own, with an output title and a summary of 2,500 runes. The
// results read answers c1 pass from the success, the run of the highest id, and derives its one
// result from it: the App's slug as its actor, the run's completion as its time, and its observed
// text the conclusion, the title and summary together cut to 2,000 runes, and the URL. GitHub is
// sent no request.
func TestACICheckResultIsReadFromIntakesRecord(t *testing.T) {
	t.Parallel()
	rig := newCIRecordRig(t, func(*testServerOptions) {})
	issue := rig.issue(t, "A check CI proves read from intake's record")
	writeHead(t, rig.database, ciRecordRepo, 7, headCommit, "open", issue)
	completed := time.Date(2026, time.December, 3, 4, 5, 6, 0, time.UTC)
	summary := strings.Repeat("é", 2500)
	passed := completedRun(42, ciCheckRun, "success")
	passed.AppID, passed.AppSlug, passed.CompletedAt = 4242, "other-ci", completed
	passed.URL, passed.OutputTitle, passed.OutputSummary = "https://ci.example/runs/42", "Tests", summary
	writeCIRecord(t, rig.database, ciRecordRepo, headCommit, completedRun(41, ciCheckRun, "failure"), passed)

	check := rig.read(t, issue)
	assertCI(t, check, ciCheckRun, model.CIStatePass, "success", ciVerdictLineOf("c1", ciCheckRun, "pass", headCommit))
	if check.CI.Result != "ci-run:42" || check.CI.Commit != headCommit || check.CI.Repo != ciRecordRepo {
		t.Fatalf("c1's ci = %+v, want the result ci-run:42 at %s@%s", *check.CI, ciRecordRepo, headCommit)
	}
	if len(check.Results) != 1 {
		t.Fatalf("c1 holds %+v, want the one result derived from run 42", check.Results)
	}
	result := check.Results[0]
	observed := "conclusion: success\n" + string([]rune("Tests\n" + summary)[:2000]) + "\nhttps://ci.example/runs/42"
	if result.ID != "ci-run:42" || result.Role != "ci" || result.Verdict != "pass" || result.CommitSHA != headCommit ||
		result.Actor.Kind != "github_app" || result.Actor.ID != "other-ci" || !result.CreatedAt.Equal(completed) ||
		result.Observed != observed {
		t.Fatalf("c1's derived result = %+v, want run 42's pass at %s by other-ci, completed %s, observed %d runes",
			result, headCommit, completed, len([]rune(observed)))
	}
	if check.PassStands.Answer != model.PassStandsYes || !slices.Equal(check.PassStands.Roles, []string{"ci"}) {
		t.Fatalf("c1 pass_stands = %+v, want yes from ci", check.PassStands)
	}
}

// TestAFailingRunInIntakesRecordShowsAsFailed: R3. The copy holds c1's run at the issue's open head
// failed. The results read answers c1 fail from it, derives the failed result, and c1's pass does
// not stand. GitHub is sent no request.
func TestAFailingRunInIntakesRecordShowsAsFailed(t *testing.T) {
	t.Parallel()
	rig := newCIRecordRig(t, func(*testServerOptions) {})
	issue := rig.issue(t, "A failing run in intake's record")
	writeHead(t, rig.database, ciRecordRepo, 7, headCommit, "open", issue)
	writeCIRecord(t, rig.database, ciRecordRepo, headCommit, completedRun(51, ciCheckRun, "failure"))

	check := rig.read(t, issue)
	assertCI(t, check, ciCheckRun, model.CIStateFail, "failure", ciVerdictLineOf("c1", ciCheckRun, "fail", headCommit))
	assertDerived(t, check, 51, ciCheckRun, "failure", "fail", headCommit)
	if check.PassStands.Answer != model.PassStandsNo {
		t.Fatalf("c1 pass_stands = %+v, want no", check.PassStands)
	}
}

// newCIStore is the CI store a test makes as the listener makes it (the server makes none), on a
// NATS server of the test's own: the bucket a read request of intake's contract would go to
// (cievidence.Ask).
func newCIStore(t *testing.T) jetstream.KeyValue {
	t.Helper()
	_, url := testnats.Start(t)
	intake := testnats.Connect(t, url)
	t.Cleanup(intake.Close)
	js, err := jetstream.New(intake, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	bucket, err := js.CreateKeyValue(testnats.Context(t), jetstream.KeyValueConfig{Bucket: cievidence.BucketName, History: 1, Storage: jetstream.FileStorage})
	if err != nil {
		t.Fatalf("make the CI store %s: %v", cievidence.BucketName, err)
	}
	return bucket
}

// readRequestsIn is the keys of the CI store under ci.ask., one for each read request it holds.
func readRequestsIn(t *testing.T, bucket jetstream.KeyValue) []string {
	t.Helper()
	keys, err := bucket.ListKeysFiltered(testnats.Context(t), "ci.ask.>")
	if err != nil {
		t.Fatalf("list the keys of the CI store: %v", err)
	}
	var asked []string
	for key := range keys.Keys() {
		asked = append(asked, key)
	}
	return asked
}

// enrolledHeads is the rows of ci_heads naming repo@sha, and how many of them hold a revision.
func enrolledHeads(t *testing.T, database *store.Store, repo, sha string) (rows, revised int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*), count(revision) from ci_heads where repo = $1 and head_sha = $2`, repo, sha).Scan(&rows, &revised); err != nil {
		t.Fatalf("read the rows of ci_heads naming %s@%s: %v", repo, sha, err)
	}
	return rows, revised
}

// wantUnreadForTheCopy fails unless check, c1, is unread for the case read_failed at headCommit in
// ciRecordRepo, holds no result, and does not stand.
func wantUnreadForTheCopy(t *testing.T, what string, check model.CheckBlock) {
	t.Helper()
	assertCI(t, check, ciCheckRun, model.CIStateUnread, model.ReasonReadFailed, ciUnconcludedLineOf("c1", ciCheckRun, model.ReasonReadFailed))
	if check.CI.Commit != headCommit || check.CI.Repo != ciRecordRepo {
		t.Fatalf("%s: c1's ci = %+v, want it at %s@%s", what, *check.CI, ciRecordRepo, headCommit)
	}
	if len(check.Results) != 0 || check.PassStands.Answer != model.PassStandsUnknown {
		t.Fatalf("%s: c1 holds %+v and pass_stands %+v, want no result and pass_stands unknown", what, check.Results, check.PassStands)
	}
}

// TestAHeadIntakeDoesNotHoldIsUnreadAndEnrolledForTheBackfill: R3. The copy holds no revision of
// the issue's open head. Each of three results reads answers c1 unread for the case read_failed,
// with no result, and sends GitHub no request; once each read's background work is done, the copy
// holds that head's row with no revision, one row however often the head is read, so the copy's
// backfill asks intake for it.
func TestAHeadIntakeDoesNotHoldIsUnreadAndEnrolledForTheBackfill(t *testing.T) {
	t.Parallel()
	rig := newCIRecordRig(t, func(*testServerOptions) {})
	issue := rig.issue(t, "A head intake does not hold")
	writeHead(t, rig.database, ciRecordRepo, 7, headCommit, "open", issue)

	for read := 1; read <= 3; read++ {
		what := fmt.Sprintf("read %d of a head the copy holds no revision of", read)
		wantUnreadForTheCopy(t, what, rig.read(t, issue))
		rig.settle(t)
		if rows, revised := enrolledHeads(t, rig.database, ciRecordRepo, headCommit); rows != 1 || revised != 0 {
			t.Fatalf("after %s, ci_heads holds %d rows naming %s@%s, %d with a revision; want one row with no revision",
				what, rows, ciRecordRepo, headCommit, revised)
		}
	}
}

// TestAResultsReadSendsNoReadRequestOfItsOwn: R3. Beside a CI store made as the listener makes it,
// three issues each have an open head the copy holds no revision of, and each issue's results are
// read four times. Every read answers c1 unread for the case read_failed and enrolls its head for
// the copy's backfill, and the CI store holds no read request: the backfill alone asks intake, so
// the results read puts no key under ci.ask.
func TestAResultsReadSendsNoReadRequestOfItsOwn(t *testing.T) {
	t.Parallel()
	bucket := newCIStore(t)
	rig := newCIRecordRig(t, func(*testServerOptions) {})
	heads := map[string]string{}
	for n, sha := range []string{headCommit, strings.Repeat("b", 40), strings.Repeat("c", 40)} {
		issue := rig.issue(t, fmt.Sprintf("Unread head %d", n+1))
		writeHead(t, rig.database, ciRecordRepo, 7+n, sha, "open", issue)
		heads[issue] = sha
	}

	for read := 1; read <= 4; read++ {
		for issue, sha := range heads {
			check := rig.read(t, issue)
			if check.CI == nil || check.CI.State != model.CIStateUnread || check.CI.Commit != sha {
				t.Fatalf("read %d of %s: c1's ci = %+v, want unread at %s", read, issue, check.CI, sha)
			}
		}
	}
	rig.settle(t)
	if asked := readRequestsIn(t, bucket); len(asked) != 0 {
		t.Fatalf("the CI store holds the read requests %q after the results reads, want none: the backfill alone asks intake", asked)
	}
	for _, sha := range heads {
		if rows, revised := enrolledHeads(t, rig.database, ciRecordRepo, sha); rows != 1 || revised != 0 {
			t.Fatalf("ci_heads holds %d rows naming %s@%s, %d with a revision; want one row with no revision", rows, ciRecordRepo, sha, revised)
		}
	}
}

// TestAnIncompleteRecordShowsNoAbsentRun: R3. The copy holds each issue's open head with a run of
// lint alone, no run of c1's ci_check. Where the head's newest revision is not complete, the
// results read answers c1 unread for the case read_failed, since an incomplete record is no proof
// that no run exists; where it is complete, c1 is no_result for the case absent. Neither read sends
// GitHub a request.
func TestAnIncompleteRecordShowsNoAbsentRun(t *testing.T) {
	t.Parallel()
	rig := newCIRecordRig(t, func(*testServerOptions) {})
	incomplete := rig.issue(t, "An incomplete record")
	writeHead(t, rig.database, ciRecordRepo, 7, headCommit, "open", incomplete)
	rev := ciRecordOf(ciRecordRepo, headCommit, completedRun(61, "lint", "success"))
	rev.Settled, rev.Complete = false, false
	writeCIRevision(t, rig.database, rev)
	wantUnreadForTheCopy(t, "an incomplete record with no run of the name", rig.read(t, incomplete))

	complete := rig.issue(t, "A complete record")
	writeHead(t, rig.database, ciRecordRepo, 8, newHeadCommit, "open", complete)
	writeCIRecord(t, rig.database, ciRecordRepo, newHeadCommit, completedRun(62, "lint", "success"))
	check := rig.read(t, complete)
	assertCI(t, check, ciCheckRun, model.CIStateNoResult, "absent", ciUnconcludedLineOf("c1", ciCheckRun, "absent"))
	if len(check.Results) != 0 || check.PassStands.Answer != model.PassStandsNo {
		t.Fatalf("c1 at a complete record with no run of the name holds %+v and pass_stands %+v, want no result and no pass",
			check.Results, check.PassStands)
	}
}

// TestAnUnresolvedRunInIntakesRecordDerivesNoResult: two completed observations of c1's run at the
// issue's open head differ, and no read of intake's has settled them, so the copy holds the run
// unresolved (cievidence.CheckRun's Unresolved). The results read answers c1 unread for the case
// read_failed and derives no result from that run, though the observation the copy kept passed.
// Once a later revision holds the run resolved, the read answers its pass.
func TestAnUnresolvedRunInIntakesRecordDerivesNoResult(t *testing.T) {
	t.Parallel()
	rig := newCIRecordRig(t, func(*testServerOptions) {})
	issue := rig.issue(t, "An unresolved run in intake's record")
	writeHead(t, rig.database, ciRecordRepo, 7, headCommit, "open", issue)
	unresolved := completedRun(81, ciCheckRun, "success")
	unresolved.Unresolved = true
	writeCIRecord(t, rig.database, ciRecordRepo, headCommit, unresolved)
	wantUnreadForTheCopy(t, "a run intake holds unresolved", rig.read(t, issue))

	writeCIRecord(t, rig.database, ciRecordRepo, headCommit, completedRun(81, ciCheckRun, "success"))
	check := rig.read(t, issue)
	assertCI(t, check, ciCheckRun, model.CIStatePass, "success", ciVerdictLineOf("c1", ciCheckRun, "pass", headCommit))
	assertDerived(t, check, 81, ciCheckRun, "success", "pass", headCommit)
}

// TestAMergedHeadOlderThanSevenDaysIsAnsweredFromTheCopy: R3. The issue's one pull request merged
// 30 days ago, and the copy holds a revision of its final head as old, with c1's run there passed.
// The results read answers c1 pass from that run at the merged head, and its pass stands. GitHub is
// sent no request.
func TestAMergedHeadOlderThanSevenDaysIsAnsweredFromTheCopy(t *testing.T) {
	t.Parallel()
	rig := newCIRecordRig(t, func(*testServerOptions) {})
	issue := rig.issue(t, "A merged head 30 days old")
	month := time.Now().UTC().Add(-30 * 24 * time.Hour)
	writeHead(t, rig.database, ciRecordRepo, 9, headCommit, "merged", issue)
	if _, err := rig.database.Pool.Exec(context.Background(),
		`update pull_request_heads set merged_at = $3 where repo = $1 and number = $2`, ciRecordRepo, 9, month); err != nil {
		t.Fatalf("date the merge of %s#9: %v", ciRecordRepo, err)
	}
	rev := ciRecordOf(ciRecordRepo, headCommit, completedRun(71, ciCheckRun, "success"))
	rev.RevisionAt = month
	writeCIRevision(t, rig.database, rev)

	check := rig.read(t, issue)
	assertCI(t, check, ciCheckRun, model.CIStatePass, "success", ciVerdictLineOf("c1", ciCheckRun, "pass", headCommit))
	assertDerived(t, check, 71, ciCheckRun, "success", "pass", headCommit)
	if check.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("c1 pass_stands = %+v at a merged head 30 days old, want yes", check.PassStands)
	}
}
