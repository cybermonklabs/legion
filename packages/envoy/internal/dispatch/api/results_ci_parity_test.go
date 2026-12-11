// results_ci_parity_test.go holds the comparison of each results read's CI answer from GitHub with
// the answer from Dispatch's copy of intake's CI evidence (results_ci_parity.go): each field and
// each case of the parity list, the outcome of each comparison and its count, the record of each
// mismatch with both values and the one line of each new or changed one, the hour's line of counts,
// the head a read finds the copy lacks enrolled, and that the comparison changes no answer, fails
// no read and adds one statement and no GitHub call. The copy is seeded as intake's consumer writes
// it (delivery.ApplyCIHeadRevision), with an order of observations of the tests' own: of two
// observations of one check, the later revision's is the newer.
package api

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ciParityRepo is the repository every pull request of these tests is in, and ciParityProject the
// project of every issue of a rig, which resolves to it.
const (
	ciParityRepo    = "acme/widgets"
	ciParityProject = "RPAR"
)

// ciParityRunName is the run c1 of ciEachHeadVerification names in ci_check, the check CI proves of
// every issue of these tests.
const ciParityRunName = "go-checks"

// ciParityAppID is the id of the App every run of the copy is of: GitHub Actions'.
const ciParityAppID = 15368

// ciParityEveryOutcome is every outcome a comparison gives, the names the counter and the hour's
// line carry.
var ciParityEveryOutcome = []string{
	"match", "mismatch", "copy_behind", "head_absent", "incomplete", "unresolved", "copy_unreadable", "github_unreadable",
}

// ciParityCompletedAt is ciRunCompletedAt, when every run completedRun lists concluded.
var ciParityCompletedAt, _ = time.Parse(time.RFC3339, ciRunCompletedAt)

// ciParityGitHub is GitHub to the parity tests: the App installed on every repository, which holds
// every commit asked about; no commit names a pull request; a compare answers diverged; and a
// commit's check runs are what runs lists for it in its repository (ciEachHeadGitHub), 422 where it
// lists none, answered once the hold a test set, if any, lets their read go (holdRuns). It counts
// every request it is sent.
type ciParityGitHub struct {
	runs  *ciEachHeadGitHub
	asked atomic.Int64
	// held, where a test set it (holdRuns), holds each read of check runs before it is answered.
	held atomic.Pointer[ciHeldRead]
}

func (g *ciParityGitHub) handler() http.HandlerFunc {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"status":"diverged"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", g.checkRuns)
	return func(w http.ResponseWriter, r *http.Request) {
		g.asked.Add(1)
		mux.ServeHTTP(w, r)
	}
}

// checkRuns answers a read of check runs as runs lists them, once the hold a test set (holdRuns), if
// any, has let the read go.
func (g *ciParityGitHub) checkRuns(w http.ResponseWriter, r *http.Request) {
	if held := g.held.Load(); held != nil {
		held.wait(r)
	}
	g.runs.serve(w, r)
}

// holdRuns holds each read of check runs from now on until the hold it answers is let go
// (ciHeldRead.letGo), or until t ends, and then answers the read as runs lists.
func (g *ciParityGitHub) holdRuns(t *testing.T) *ciHeldRead {
	t.Helper()
	held := newCIHeldRead(t)
	g.held.Store(held)
	return held
}

// ciParityRig is a Dispatch holding an App key whose GitHub is a ciParityGitHub, with its metrics
// registry and the recorder its comparison logs to, and a project ciParityProject resolving to
// ciParityRepo.
type ciParityRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	github   *ciParityGitHub
	registry *metrics.Registry
	logs     *logtest.Recorder
}

func newCIParityRig(t *testing.T) ciParityRig {
	t.Helper()
	return newCIParityRigWith(t, func(*testServerOptions) {})
}

// newCIParityRigWith is newCIParityRig on the options configure leaves: a store of the test's own,
// traced, and the identity read on another.
func newCIParityRigWith(t *testing.T, configure func(*testServerOptions)) ciParityRig {
	t.Helper()
	github := &ciParityGitHub{runs: newCIEachHeadGitHub()}
	registry := metrics.New()
	options := testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.handler()}),
		metrics:       registry,
	}
	configure(&options)
	handler, database, _, served := newRegisteredTestServer(t, options)
	logs := &logtest.Recorder{}
	served.ciParity.logs = slog.New(logs)
	issueInRepository(t, handler, ciParityProject, ciParityRepo, "The parity rig's project")
	return ciParityRig{handler: handler, database: database, served: served, github: github, registry: registry, logs: logs}
}

// issue is a new issue of the rig's project whose Verification document holds c1, a check CI proves
// whose ci_check names go-checks (ciEachHeadVerification).
func (r ciParityRig) issue(t *testing.T, title string) string {
	t.Helper()
	return issueOfProject(t, r.handler, ciParityProject, title, ciEachHeadVerification)
}

// open stores pull request number of ciParityRepo, open at sha, attributed to issue.
func (r ciParityRig) open(t *testing.T, issue string, number int, sha string) {
	t.Helper()
	writeHead(t, r.database, ciParityRepo, number, sha, "open", issue)
}

// merged stores pull request number of ciParityRepo, merged at mergedAt with its final head sha,
// attributed to issue.
func (r ciParityRig) merged(t *testing.T, issue string, number int, sha string, mergedAt time.Time) {
	t.Helper()
	writeHead(t, r.database, ciParityRepo, number, sha, "merged", issue)
	if _, err := r.database.Pool.Exec(context.Background(),
		`update pull_request_heads set merged_at = $3 where repo = $1 and number = $2`, ciParityRepo, number, mergedAt); err != nil {
		t.Fatalf("date the merge of %s#%d: %v", ciParityRepo, number, err)
	}
}

// lists sets the check runs GitHub lists at sha in ciParityRepo.
func (r ciParityRig) lists(sha string, runs ...map[string]any) {
	r.github.runs.set(ciParityRepo, sha, runs...)
}

// ciParityHead is sha in ciParityRepo as the copy keys a head.
func ciParityHead(sha string) delivery.CIHead {
	return delivery.CIHeadOf(ciParityRepo, sha)
}

// ciCopiedRun is the run id of go-checks as the copy holds what completedRun lists of it: concluded
// conclusion at ciRunCompletedAt, by GitHub Actions, with no output.
func ciCopiedRun(id int64, conclusion string) delivery.CopiedCheck {
	return delivery.CopiedCheck{CheckRun: cievidence.CheckRun{
		AppID: ciParityAppID, ID: id, AppSlug: "github-actions", Name: ciParityRunName,
		Status: ciRunCompleted, Conclusion: cievidence.Conclusion(conclusion), CompletedAt: ciParityCompletedAt, URL: ciRunURL(id),
	}}
}

// ciCopiedPending is the run id of go-checks as the copy holds what pendingRun lists of it: not
// concluded, at status.
func ciCopiedPending(id int64, status string) delivery.CopiedCheck {
	return delivery.CopiedCheck{CheckRun: cievidence.CheckRun{
		AppID: ciParityAppID, ID: id, AppSlug: "github-actions", Name: ciParityRunName,
		Status: cievidence.RunStatus(status), URL: ciRunURL(id),
	}}
}

// ciParityRevision is revision number of sha with checks, of a head intake publishes settled and
// complete, made now.
func ciParityRevision(sha string, number int64, checks ...delivery.CopiedCheck) delivery.CIHeadRevision {
	return delivery.CIHeadRevision{
		Head: ciParityHead(sha), Revision: number, Settled: true, Complete: true, RevisionAt: time.Now().UTC(), Checks: checks,
	}
}

// revise applies rev to the copy in a transaction of its own (applyCIRevision), and answers what
// it did.
func (r ciParityRig) revise(t *testing.T, rev delivery.CIHeadRevision) delivery.CIHeadApplied {
	t.Helper()
	return applyCIRevision(t, r.database.Pool, rev)
}

// applyCIRevision applies rev to the copy on pool in a transaction of its own, through the writer
// intake's consumer writes with, and answers what it did. Of two observations of one check, or of
// one status context, the later revision's is the newer.
func applyCIRevision(t *testing.T, pool *store.Pool, rev delivery.CIHeadRevision) delivery.CIHeadApplied {
	t.Helper()
	ctx := context.Background()
	var applied delivery.CIHeadApplied
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		applied, err = delivery.ApplyCIHeadRevision(ctx, tx, rev,
			func(stored, incoming delivery.CopiedCheck) (delivery.CopiedCheck, bool) {
				return incoming, incoming.Revision > stored.Revision
			},
			func(stored, incoming delivery.CopiedStatus) (delivery.CopiedStatus, bool) {
				return incoming, incoming.Revision > stored.Revision
			})
		return err
	}); err != nil {
		t.Fatalf("apply revision %d of %s@%s in a transaction of its own: %v", rev.Revision, rev.Head.Repo, rev.Head.HeadSHA, err)
	}
	return applied
}

// ciParitySeries is one series of envoy_dispatch_ci_parity_total as /metrics serves it.
var ciParitySeries = regexp.MustCompile(`(?m)^envoy_dispatch_ci_parity_total\{outcome="([a-z_]+)"\} (\d+)$`)

// outcomes is what the rig's counter of comparisons holds, by outcome.
func (r ciParityRig) outcomes(t *testing.T) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	for _, series := range ciParitySeries.FindAllStringSubmatch(string(r.registry.Text("envoy_dispatch_ci_parity_total")), -1) {
		count, err := strconv.ParseInt(series[2], 10, 64)
		if err != nil {
			t.Fatalf("read the count of %s: %v", series[1], err)
		}
		counts[series[1]] = count
	}
	return counts
}

// settle waits for the server's background work, which holds the record of each read's comparison.
func (r ciParityRig) settle(t *testing.T) {
	t.Helper()
	waited := make(chan struct{})
	go func() {
		r.served.detached.wait()
		close(waited)
	}()
	testwait.Receive(t, "the record of the read's comparison, on the server's background work", waited)
}

// readAt sends GET target as alice, waits for the record of its comparison, and answers the
// response and what the read added to the counter, by outcome.
func (r ciParityRig) readAt(t *testing.T, target string) (*httptest.ResponseRecorder, map[string]int64) {
	t.Helper()
	before := r.outcomes(t)
	response := dispatchRequest(t, r.handler, http.MethodGet, target, nil, "alice")
	r.settle(t)
	counted := map[string]int64{}
	for outcome, count := range r.outcomes(t) {
		if added := count - before[outcome]; added != 0 {
			counted[outcome] = added
		}
	}
	return response, counted
}

// read is readAt of issue's results on GET /api/v1/issues/{key}/results, which must answer 200.
func (r ciParityRig) read(t *testing.T, issue string) map[string]int64 {
	t.Helper()
	response, counted := r.readAt(t, "/api/v1/issues/"+issue+"/results")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	return counted
}

// wantOutcome reads issue's results and fails unless the read counted one comparison, of outcome:
// issue's one check CI proves at its one head.
func (r ciParityRig) wantOutcome(t *testing.T, what, issue, outcome string) {
	t.Helper()
	if counted := r.read(t, issue); len(counted) != 1 || counted[outcome] != 1 {
		t.Fatalf("%s: the read of %s counted %v, want one comparison, %s", what, issue, counted, outcome)
	}
}

// ciParityMismatch is one row of ci_parity_mismatches.
type ciParityMismatch struct {
	block, repo, head, field, copy, github string
	firstSeen, lastSeen                    time.Time
	count                                  int64
}

// mismatches is every row of ci_parity_mismatches of issue, by repository, head and field.
func (r ciParityRig) mismatches(t *testing.T, issue string) []ciParityMismatch {
	t.Helper()
	rows, err := r.database.Pool.Query(context.Background(), `
		select check_block_id, repo, head_sha, field, copy_value, github_value, first_seen, last_seen, count
		from ci_parity_mismatches where issue_key = $1 order by repo, head_sha, field`, issue)
	if err != nil {
		t.Fatalf("read the mismatches of %s: %v", issue, err)
	}
	defer rows.Close()
	var read []ciParityMismatch
	for rows.Next() {
		var row ciParityMismatch
		if err := rows.Scan(&row.block, &row.repo, &row.head, &row.field, &row.copy, &row.github, &row.firstSeen, &row.lastSeen, &row.count); err != nil {
			t.Fatalf("read a mismatch of %s: %v", issue, err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the mismatches of %s: %v", issue, err)
	}
	return read
}

// ciParityFields is the values of each field rows name, the copy's then GitHub's.
func ciParityFields(rows []ciParityMismatch) map[string][2]string {
	fields := map[string][2]string{}
	for _, row := range rows {
		fields[row.field] = [2]string{row.copy, row.github}
	}
	return fields
}

// wantFields fails unless issue's rows of ci_parity_mismatches are exactly want, each field by the
// copy's value and GitHub's, every row of c1 at sha in ciParityRepo.
func (r ciParityRig) wantFields(t *testing.T, what, issue, sha string, want map[string][2]string) []ciParityMismatch {
	t.Helper()
	rows := r.mismatches(t, issue)
	for _, row := range rows {
		if row.block != "c1" || row.repo != ciParityRepo || row.head != sha {
			t.Errorf("%s: %s holds a mismatch %+v, want one of c1 at %s@%s", what, issue, row, ciParityRepo, sha)
		}
	}
	if got := ciParityFields(rows); !maps.Equal(got, want) {
		t.Fatalf("%s: %s recorded the fields (copy, GitHub) %q, want %q", what, issue, got, want)
	}
	return rows
}

// lines is each line the rig's comparison logged with message msg, each attribute's value by its key.
func (r ciParityRig) lines(msg string) []map[string]slog.Value {
	var lines []map[string]slog.Value
	for _, record := range r.logs.Records() {
		if record.Message != msg {
			continue
		}
		line := map[string]slog.Value{"level": slog.StringValue(record.Level.String())}
		record.Attrs(func(attr slog.Attr) bool {
			line[attr.Key] = attr.Value
			return true
		})
		lines = append(lines, line)
	}
	return lines
}

// ciParityObserved is what a derived result says was observed of a run that concluded conclusion,
// with output, at url (ciObserved), each part left out where it is "".
func ciParityObserved(conclusion, output, url string) string {
	observed := "conclusion: " + conclusion
	for _, part := range []string{output, url} {
		if part != "" {
			observed += "\n" + part
		}
	}
	return observed
}

// TestAHeadTheCopyLacksIsEnrolledByTheRead: R2. The issue's one pull request merged 30 days ago,
// and the copy holds no revision of its final head. A results read answers from GitHub, counts
// head_absent, records the outcome's row, and enrolls the head: a row of ci_heads names it, with the
// time of enrollment and no revision, so the backfill asks intake for it at any age.
func TestAHeadTheCopyLacksIsEnrolledByTheRead(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	issue := rig.issue(t, "A merged head the copy lacks")
	const sha = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	rig.merged(t, issue, 9, sha, time.Now().Add(-30*24*time.Hour))
	rig.lists(sha, completedRun(91, ciParityRunName, "success"))

	rig.wantOutcome(t, "a merged head 30 days old the copy lacks", issue, "head_absent")
	var enrolled, revised bool
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select enrolled_at is not null, revision is not null from ci_heads where repo = $1 and head_sha = $2`,
		ciParityRepo, sha).Scan(&enrolled, &revised); err != nil {
		t.Fatalf("read the row of ci_heads naming %s@%s: %v; want the read to have enrolled it", ciParityRepo, sha, err)
	}
	if !enrolled || revised {
		t.Fatalf("ci_heads names %s@%s enrolled %t with a revision %t, want enrolled and no revision", ciParityRepo, sha, enrolled, revised)
	}
	rig.wantFields(t, "the head the copy lacks", issue, sha, map[string][2]string{
		"head_absent": {"", "91 completed success"},
	})
}

// TestEachFieldOfTheParityListIsCompared: R4, one row for each field of P-dispatch-server-187's list:
// the ci member's state, case and result, and the derived result's verdict, observed text, actor,
// time and the run's URL. In each row GitHub lists one run of go-checks and the copy holds that run
// differing in the one fact the row's field is made of: the read counts one mismatch and records
// exactly the rows of the fields made of that fact, each with the copy's value and GitHub's. A
// conclusion makes the state, the verdict, the case and the observed text; the conclusion and the
// URL are each in the observed text too, so a missing passing-run URL is named in a row of its own.
func TestEachFieldOfTheParityListIsCompared(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	moved := ciParityCompletedAt.Add(time.Minute)
	for index, row := range []struct {
		name   string
		github map[string]any
		copied func(delivery.CopiedCheck) delivery.CopiedCheck
		want   map[string][2]string
	}{
		{"the state and the verdict", completedRun(11, ciParityRunName, "success"),
			func(c delivery.CopiedCheck) delivery.CopiedCheck { c.Conclusion = "failure"; return c },
			map[string][2]string{
				"ci.state": {"fail", "pass"}, "ci.case": {"failure", "success"}, "result.verdict": {"fail", "pass"},
				"result.observed": {ciParityObserved("failure", "", ciRunURL(11)), ciParityObserved("success", "", ciRunURL(11))},
			}},
		{"the case", completedRun(12, ciParityRunName, "failure"),
			func(c delivery.CopiedCheck) delivery.CopiedCheck { c.Conclusion = "timed_out"; return c },
			map[string][2]string{
				"ci.case":         {"timed_out", "failure"},
				"result.observed": {ciParityObserved("timed_out", "", ciRunURL(12)), ciParityObserved("failure", "", ciRunURL(12))},
			}},
		{"the result", completedRun(13, ciParityRunName, "success"),
			func(c delivery.CopiedCheck) delivery.CopiedCheck { c.ID = 14; return c },
			map[string][2]string{"ci.result": {"ci-run:14", "ci-run:13"}}},
		{"the observed text", completedRun(15, ciParityRunName, "success"),
			func(c delivery.CopiedCheck) delivery.CopiedCheck { c.Output.Summary = "3 tests failed"; return c },
			map[string][2]string{"result.observed": {
				ciParityObserved("success", "3 tests failed", ciRunURL(15)), ciParityObserved("success", "", ciRunURL(15)),
			}}},
		{"the actor", completedRun(16, ciParityRunName, "success"),
			func(c delivery.CopiedCheck) delivery.CopiedCheck { c.AppSlug = ""; return c },
			map[string][2]string{"result.actor_id": {"", "github-actions"}}},
		{"the time it completed", completedRun(17, ciParityRunName, "success"),
			func(c delivery.CopiedCheck) delivery.CopiedCheck { c.CompletedAt = moved; return c },
			map[string][2]string{"result.created_at": {moved.Format(time.RFC3339Nano), ciParityCompletedAt.Format(time.RFC3339Nano)}}},
		{"the run's URL", completedRun(18, ciParityRunName, "success"),
			func(c delivery.CopiedCheck) delivery.CopiedCheck { c.URL = ""; return c },
			map[string][2]string{
				"run.url":         {"", ciRunURL(18)},
				"result.observed": {ciParityObserved("success", "", ""), ciParityObserved("success", "", ciRunURL(18))},
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := rig.issue(t, "The field "+row.name)
			sha := fmt.Sprintf("%040x", 0xf1e1d000+index)
			rig.open(t, issue, 100+index, sha)
			rig.lists(sha, row.github)
			id := row.github["id"].(int64)
			rig.revise(t, ciParityRevision(sha, 1, row.copied(ciCopiedRun(id, row.github["conclusion"].(string)))))
			rig.wantOutcome(t, row.name, issue, "mismatch")
			rig.wantFields(t, row.name, issue, sha, row.want)
		})
	}
}

// TestEachCaseOfTheParityListIsCompared: R4, one row for each case of the parity list, each an issue
// of its own whose one head the copy holds as intake publishes it: an unsettled head, whose run is in
// progress in GitHub and in the copy, matches; a merged head older than seven days, its revision as
// old, matches; an unresolved pair is unresolved until a reread settles it, and then matches; and a
// newer fail stays a fail when an old pass of the name arrives after expiry, so it matches before
// and after.
func TestEachCaseOfTheParityListIsCompared(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	month := time.Now().UTC().Add(-30 * 24 * time.Hour)
	sha := func(index int) string { return fmt.Sprintf("%040x", 0xca5e0000+index) }
	// step is the revisions the copy is given before one read of a row, and the outcome of that read.
	type step struct {
		revise func(sha string) []delivery.CIHeadRevision
		want   string
	}
	for index, row := range []struct {
		name   string
		merged bool
		runs   []map[string]any
		steps  []step
	}{
		{"an unsettled head", false, []map[string]any{pendingRun(21, ciParityRunName, "in_progress")}, []step{
			{func(sha string) []delivery.CIHeadRevision {
				rev := ciParityRevision(sha, 1, ciCopiedPending(21, "in_progress"))
				rev.Settled = false
				return []delivery.CIHeadRevision{rev}
			}, "match"},
		}},
		{"a merged head older than seven days", true, []map[string]any{completedRun(22, ciParityRunName, "success")}, []step{
			{func(sha string) []delivery.CIHeadRevision {
				rev := ciParityRevision(sha, 1, ciCopiedRun(22, "success"))
				rev.RevisionAt = month
				return []delivery.CIHeadRevision{rev}
			}, "match"},
		}},
		{"an unresolved pair that a reread settles", false, []map[string]any{completedRun(23, ciParityRunName, "success")}, []step{
			{func(sha string) []delivery.CIHeadRevision {
				unresolved := ciCopiedRun(23, "success")
				unresolved.Unresolved = true
				return []delivery.CIHeadRevision{ciParityRevision(sha, 1, unresolved)}
			}, "unresolved"},
			{func(sha string) []delivery.CIHeadRevision {
				return []delivery.CIHeadRevision{ciParityRevision(sha, 2, ciCopiedRun(23, "success"))}
			}, "match"},
		}},
		{"a newer fail that stays a fail when an old pass arrives after expiry", false,
			[]map[string]any{completedRun(24, ciParityRunName, "success"), completedRun(25, ciParityRunName, "failure")}, []step{
				{func(sha string) []delivery.CIHeadRevision {
					return []delivery.CIHeadRevision{ciParityRevision(sha, 1, ciCopiedRun(25, "failure"))}
				}, "match"},
				{func(sha string) []delivery.CIHeadRevision {
					return []delivery.CIHeadRevision{ciParityRevision(sha, 2, ciCopiedRun(24, "success"))}
				}, "match"},
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := rig.issue(t, "The case "+row.name)
			head := sha(index)
			if row.merged {
				rig.merged(t, issue, 200+index, head, month)
			} else {
				rig.open(t, issue, 200+index, head)
			}
			rig.lists(head, row.runs...)
			for number, step := range row.steps {
				for _, rev := range step.revise(head) {
					rig.revise(t, rev)
				}
				rig.wantOutcome(t, fmt.Sprintf("%s, read %d", row.name, number+1), issue, step.want)
			}
			if rows := rig.mismatches(t, issue); slices.ContainsFunc(rows, func(row ciParityMismatch) bool { return row.field != "unresolved" }) {
				t.Fatalf("%s recorded %+v, want no mismatch of a field", issue, rows)
			}
		})
	}
}

// TestAMismatchIsRecordedWithBothValues: R4, R7. GitHub's run passed and the copy holds it failed. The
// read records one row for each field that differs, each holding the copy's value and GitHub's,
// first and last seen at once and counted once, and logs one line ci_parity_mismatch for each, at
// INFO, naming the issue, the check, the repository, the head, the field and both values. A second
// read of the same difference counts each row again, moves its last time, keeps its first and both
// values, and logs nothing more.
func TestAMismatchIsRecordedWithBothValues(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	issue := rig.issue(t, "A mismatch with both values")
	const sha = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	rig.open(t, issue, 7, sha)
	rig.lists(sha, completedRun(31, ciParityRunName, "success"))
	rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(31, "failure")))
	want := map[string][2]string{
		"ci.state": {"fail", "pass"}, "ci.case": {"failure", "success"}, "result.verdict": {"fail", "pass"},
		"result.observed": {ciParityObserved("failure", "", ciRunURL(31)), ciParityObserved("success", "", ciRunURL(31))},
	}

	rig.wantOutcome(t, "the first read", issue, "mismatch")
	first := rig.wantFields(t, "the first read", issue, sha, want)
	for _, row := range first {
		if row.count != 1 || !row.firstSeen.Equal(row.lastSeen) {
			t.Errorf("the first read's row %+v, want counted once, first seen when last seen", row)
		}
	}
	lines := rig.lines("ci_parity_mismatch")
	if len(lines) != len(want) {
		t.Fatalf("the first read logged %d lines ci_parity_mismatch, want one for each of the %d fields: %v", len(lines), len(want), lines)
	}
	for _, line := range lines {
		field := line["field"].String()
		values, named := want[field]
		if !named || line["level"].String() != "INFO" || line["issue"].String() != issue || line["check"].String() != "c1" ||
			line["repo"].String() != ciParityRepo || line["head"].String() != sha ||
			line["copy"].String() != values[0] || line["github"].String() != values[1] {
			t.Errorf("the line %v, want one at INFO naming %s, c1, %s@%s, a field of %v and both its values", line, issue, ciParityRepo, sha, want)
		}
	}

	rig.wantOutcome(t, "the second read", issue, "mismatch")
	second := rig.wantFields(t, "the second read", issue, sha, want)
	for index, row := range second {
		if row.count != 2 || !row.firstSeen.Equal(first[index].firstSeen) || row.lastSeen.Before(first[index].lastSeen) {
			t.Errorf("the second read's row %+v after %+v, want counted twice, first seen as before, last seen no earlier", row, first[index])
		}
	}
	if again := rig.lines("ci_parity_mismatch"); len(again) != len(want) {
		t.Fatalf("after the second read of the same difference the comparison logged %d lines, want the first read's %d", len(again), len(want))
	}
}

// TestBothResultsRoutesCompare: R4. GET /api/v1/issues/{key}/results and GET
// /api/v2/issues/{key}/checks each compare the CI answer they serve with the copy, and each records
// the difference: an issue read on each route alone records its own rows.
func TestBothResultsRoutesCompare(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	for index, route := range []string{"/api/v1/issues/%s/results", "/api/v2/issues/%s/checks"} {
		target := fmt.Sprintf(route, "{key}")
		t.Run(target, func(t *testing.T) {
			issue := rig.issue(t, "A difference read on "+target)
			sha := fmt.Sprintf("%040x", 0xb0e0000+index)
			rig.open(t, issue, 300+index, sha)
			rig.lists(sha, completedRun(int64(320+index), ciParityRunName, "success"))
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(int64(320+index), "failure")))
			response, counted := rig.readAt(t, fmt.Sprintf(route, issue))
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s answered %d %s", fmt.Sprintf(route, issue), response.Code, response.Body.String())
			}
			if len(counted) != 1 || counted["mismatch"] != 1 {
				t.Fatalf("GET %s counted %v, want one mismatch", target, counted)
			}
			if fields := ciParityFields(rig.mismatches(t, issue)); fields["ci.state"] != [2]string{"fail", "pass"} {
				t.Fatalf("GET %s recorded %q, want the state's row, fail in the copy and pass in GitHub", target, fields)
			}
		})
	}
}

// TestACopyBehindGitHubIsCountedApart: R4. Where GitHub's chosen run of the name is newer than the
// copy's, of a higher check-run id (newerCIRun) or the same run further on in the CI evidence
// contract's order (cievidence.CompareRun), the copy has not yet received the revision: the
// comparison counts copy_behind, not mismatch, and records the outcome's row alone, naming each
// side's run. A rerun GitHub holds and the copy lacks is one such case, a run of the name the copy's
// complete head holds none of is another, and a run the copy's complete head holds in progress that
// GitHub lists completed is a third.
func TestACopyBehindGitHubIsCountedApart(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	for index, row := range []struct {
		name   string
		runs   []map[string]any
		copied []delivery.CopiedCheck
		want   [2]string
	}{
		{"a rerun GitHub holds that the copy lacks",
			[]map[string]any{completedRun(41, ciParityRunName, "failure"), completedRun(42, ciParityRunName, "success")},
			[]delivery.CopiedCheck{ciCopiedRun(41, "failure")}, [2]string{"41 completed failure", "42 completed success"}},
		{"a run of the name the copy's complete head holds none of",
			[]map[string]any{completedRun(43, ciParityRunName, "success")}, nil, [2]string{"", "43 completed success"}},
		{"a run the copy holds in progress that GitHub lists completed",
			[]map[string]any{completedRun(44, ciParityRunName, "success")},
			[]delivery.CopiedCheck{ciCopiedPending(44, "in_progress")}, [2]string{"44 in_progress", "44 completed success"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := rig.issue(t, "Behind: "+row.name)
			sha := fmt.Sprintf("%040x", 0xbe41d000+index)
			rig.open(t, issue, 400+index, sha)
			rig.lists(sha, row.runs...)
			// Intake settles a head once each run it holds has completed.
			rev := ciParityRevision(sha, 1, row.copied...)
			rev.Settled = !slices.ContainsFunc(row.copied, func(c delivery.CopiedCheck) bool { return c.Status != ciRunCompleted })
			rig.revise(t, rev)
			rig.wantOutcome(t, row.name, issue, "copy_behind")
			rig.wantFields(t, row.name, issue, sha, map[string][2]string{"copy_behind": row.want})
		})
	}
}

// TestTheComparisonChangesNoAnswer: R5. The answer of a read whose copy differs from GitHub, and of
// one whose copy holds nothing of the head, is byte for byte the answer of the same read with the
// comparison left out: the read serves GitHub's answer and never the copy's.
func TestTheComparisonChangesNoAnswer(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	standingResultsClock(rig.served)
	issue := rig.issue(t, "The comparison changes no answer")
	const sha = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	rig.open(t, issue, 8, sha)
	rig.lists(sha, completedRun(51, ciParityRunName, "success"))
	target := "/api/v1/issues/" + issue + "/results"
	// answer is the body of a read of target, which must answer 200 and count outcome once, or
	// nothing where outcome is "".
	answer := func(what, outcome string) string {
		t.Helper()
		response, counted := rig.readAt(t, target)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		want := map[string]int64{}
		if outcome != "" {
			want[outcome] = 1
		}
		if !maps.Equal(counted, want) {
			t.Fatalf("%s counted %v, want %v", what, counted, want)
		}
		return response.Body.String()
	}

	rig.served.ciParity.off = true
	today := answer("the read with the comparison left out", "")
	rig.served.ciParity.off = false
	rig.revise(t, ciParityRevision(sha, 1, delivery.CopiedCheck{CheckRun: cievidence.CheckRun{
		AppID: ciParityAppID, ID: 51, AppSlug: "another-app", Name: ciParityRunName, Status: ciRunCompleted,
		Conclusion: "failure", CompletedAt: ciParityCompletedAt.Add(time.Hour), Output: cievidence.Output{Title: "Broken", Summary: "It broke."},
	}}))
	if differing := answer("the read of a copy that differs in every field", "mismatch"); differing != today {
		t.Fatalf("the read of a copy that differs answered\n%s\nwant the answer with the comparison left out\n%s", differing, today)
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `delete from ci_heads where repo = $1 and head_sha = $2`, ciParityRepo, sha); err != nil {
		t.Fatalf("take the head out of the copy: %v", err)
	}
	if absent := answer("the read of a copy that holds nothing of the head", "head_absent"); absent != today {
		t.Fatalf("the read of a copy that holds nothing of the head answered\n%s\nwant the answer with the comparison left out\n%s", absent, today)
	}
}

// TestAFailedCopyReadServesTodaysAnswer: R5. Once the copy's read fails - its table of checks gone
// from under it - the read answers 200 with the answer it gave while the copy could be read, and
// counts copy_unreadable: a failed read of the copy is an outcome of the comparison, never an error
// of the read.
func TestAFailedCopyReadServesTodaysAnswer(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	standingResultsClock(rig.served)
	issue := rig.issue(t, "A copy that cannot be read")
	const sha = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	rig.open(t, issue, 6, sha)
	rig.lists(sha, completedRun(61, ciParityRunName, "success"))
	rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(61, "success")))
	target := "/api/v1/issues/" + issue + "/results"
	read, counted := rig.readAt(t, target)
	if read.Code != http.StatusOK || len(counted) != 1 || counted["match"] != 1 {
		t.Fatalf("the read of a copy that can be read: status=%d counted %v, want 200 and one match: %s", read.Code, counted, read.Body.String())
	}

	if _, err := rig.database.Pool.Exec(context.Background(), `alter table ci_head_checks rename to ci_head_checks_gone`); err != nil {
		t.Fatalf("take the copy's table of checks away: %v", err)
	}
	failed, counted := rig.readAt(t, target)
	if failed.Code != http.StatusOK {
		t.Fatalf("the read of a copy that cannot be read answered %d %s, want 200 with the answer from GitHub", failed.Code, failed.Body.String())
	}
	if failed.Body.String() != read.Body.String() {
		t.Fatalf("the read of a copy that cannot be read answered\n%s\nwant the answer it gave before\n%s", failed.Body.String(), read.Body.String())
	}
	if len(counted) != 1 || counted["copy_unreadable"] != 1 {
		t.Fatalf("the read of a copy that cannot be read counted %v, want one copy_unreadable", counted)
	}
}

// TestTheComparisonAddsOneStatementAndNoGitHubCall: R5. With every cache of the read warm, the read of
// an issue whose check CI proves the copy holds, matching, makes exactly one statement more than the
// same read with the comparison left out - the copy's read - and asks GitHub nothing more. The
// statements counted are the request's own (countedRead), each batch one, and the read with the
// comparison left out makes the same count when read again.
func TestTheComparisonAddsOneStatementAndNoGitHubCall(t *testing.T) {
	t.Parallel()
	trips := &roundTrips{}
	raw := storetest.Open(t)
	rig := newCIParityRigWith(t, func(options *testServerOptions) {
		options.store = &store.Store{Pool: storetest.Traced(t, raw.Pool, trips, nil)}
		// The caller's identity is read on the untraced pool, so the count is the read's own.
		options.identity = headerIdentity(raw)
	})
	issue := rig.issue(t, "One statement more")
	const sha = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
	rig.open(t, issue, 5, sha)
	rig.lists(sha, completedRun(71, ciParityRunName, "success"))
	rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(71, "success")))
	awaitSettledDocuments(t, raw)
	target := "/api/v1/issues/" + issue + "/results"
	read := func(what string, off bool) ([]string, int64) {
		t.Helper()
		rig.served.ciParity.off = off
		trips.take()
		asked := rig.github.asked.Load()
		if response := countedGet(t, rig.handler, target); response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		rig.settle(t)
		return trips.take(), rig.github.asked.Load() - asked
	}

	read("the read that warms every cache", false)
	without, askedWithout := read("the read with the comparison left out", true)
	with, askedWith := read("the read with the comparison", false)
	again, askedAgain := read("the read with the comparison left out, again", true)
	if len(again) != len(without) || askedAgain != askedWithout {
		t.Fatalf("the read with the comparison left out made %d statements and %d GitHub calls, then %d and %d: the count is not the read's alone",
			len(without), askedWithout, len(again), askedAgain)
	}
	if askedWith != askedWithout {
		t.Errorf("the read asked GitHub %d times with the comparison and %d without, want no call more", askedWith, askedWithout)
	}
	if len(with) != len(without)+1 {
		t.Fatalf("the read made %d statements with the comparison and %d without, want exactly one more:\nwith: %q\nwithout: %q",
			len(with), len(without), with, without)
	}
	left := map[string]int{}
	for _, statement := range without {
		left[statement]++
	}
	var added []string
	for _, statement := range with {
		if left[statement] > 0 {
			left[statement]--
			continue
		}
		added = append(added, statement)
	}
	if len(added) != 1 || !regexp.MustCompile(`(?is)\bleft\s+join\s+ci_heads\b`).MatchString(added[0]) {
		t.Fatalf("the comparison added the statements %q, want the copy's one read", added)
	}
	if rows := rig.mismatches(t, issue); len(rows) != 0 {
		t.Fatalf("a read whose copy matches recorded %+v, want nothing", rows)
	}
}

// TestIntakesPlantedCasesAreCompared: R7, one row for each case intake plants in its parity run, and
// the outcome the comparison gives it: a crash after a publish, whose revision is applied twice,
// matches; a rerun on one SHA matches where the copy holds both runs and is copy_behind where it holds
// the older alone; one SHA on two pull requests is one head of the copy, which serves both and
// matches on both; a rollback with unsettled observations is incomplete where the copy's head is not
// complete and lacks the run, and unresolved where it holds the run unresolved; and the verdict App's
// empty suite, a complete head with no run of the name where GitHub lists none either, matches.
func TestIntakesPlantedCasesAreCompared(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	for index, row := range []struct {
		name string
		run  func(t *testing.T, sha string, number int)
	}{
		{"a crash after a publish", func(t *testing.T, sha string, number int) {
			issue := rig.issue(t, "A crash after a publish")
			rig.open(t, issue, number, sha)
			rig.lists(sha, completedRun(81, ciParityRunName, "success"))
			rev := ciParityRevision(sha, 1, ciCopiedRun(81, "success"))
			rig.revise(t, rev)
			if again := rig.revise(t, rev); again.Applied {
				t.Fatalf("the revision applied again after the crash wrote %+v, want nothing", again)
			}
			rig.wantOutcome(t, "a revision applied twice", issue, "match")
		}},
		{"a rerun on one SHA, the copy holding both runs", func(t *testing.T, sha string, number int) {
			issue := rig.issue(t, "A rerun the copy holds")
			rig.open(t, issue, number, sha)
			rig.lists(sha, completedRun(82, ciParityRunName, "failure"), completedRun(83, ciParityRunName, "success"))
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(82, "failure")))
			rig.revise(t, ciParityRevision(sha, 2, ciCopiedRun(83, "success")))
			rig.wantOutcome(t, "both runs of one name", issue, "match")
		}},
		{"a rerun on one SHA, the copy holding the older run alone", func(t *testing.T, sha string, number int) {
			issue := rig.issue(t, "A rerun the copy lacks")
			rig.open(t, issue, number, sha)
			rig.lists(sha, completedRun(84, ciParityRunName, "failure"), completedRun(85, ciParityRunName, "success"))
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(84, "failure")))
			rig.wantOutcome(t, "the older run of one name alone", issue, "copy_behind")
		}},
		{"one SHA on two pull requests", func(t *testing.T, sha string, number int) {
			first, second := rig.issue(t, "The first pull request at one SHA"), rig.issue(t, "The second pull request at one SHA")
			rig.open(t, first, number, sha)
			rig.open(t, second, number+1, sha)
			rig.lists(sha, completedRun(86, ciParityRunName, "success"))
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(86, "success")))
			rig.wantOutcome(t, "the first pull request", first, "match")
			rig.wantOutcome(t, "the second pull request", second, "match")
		}},
		{"a rollback with unsettled observations, the copy lacking the run", func(t *testing.T, sha string, number int) {
			issue := rig.issue(t, "A rollback the copy has not caught")
			rig.open(t, issue, number, sha)
			rig.lists(sha, completedRun(87, ciParityRunName, "success"))
			rev := ciParityRevision(sha, 1)
			rev.Settled, rev.Complete = false, false
			rig.revise(t, rev)
			rig.wantOutcome(t, "an incomplete head lacking the run", issue, "incomplete")
		}},
		{"a rollback with unsettled observations, the copy holding the run unresolved", func(t *testing.T, sha string, number int) {
			issue := rig.issue(t, "A rollback left unresolved")
			rig.open(t, issue, number, sha)
			rig.lists(sha, completedRun(88, ciParityRunName, "success"))
			unresolved := ciCopiedRun(88, "success")
			unresolved.Unresolved = true
			rev := ciParityRevision(sha, 1, unresolved)
			rev.Settled = false
			rig.revise(t, rev)
			rig.wantOutcome(t, "the run held unresolved", issue, "unresolved")
		}},
		{"the verdict App's empty suite", func(t *testing.T, sha string, number int) {
			issue := rig.issue(t, "An empty suite")
			rig.open(t, issue, number, sha)
			rig.lists(sha, completedRun(89, "lint", "success"))
			lint := ciCopiedRun(89, "success")
			lint.Name = "lint"
			rig.revise(t, ciParityRevision(sha, 1, lint))
			rig.wantOutcome(t, "a complete head with no run of the name", issue, "match")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.run(t, fmt.Sprintf("%040x", 0x91a07000+index), 500+2*index)
		})
	}
}

// TestEachComparisonIsCountedByOutcome: R7. Each comparison of one check at one head is counted once on
// envoy_dispatch_ci_parity_total by its outcome, one row for each outcome, the copy that cannot be
// read last, since its table is taken away; and at the end the counter holds each outcome once.
func TestEachComparisonIsCountedByOutcome(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	for index, row := range []struct {
		outcome string
		seed    func(t *testing.T, sha string)
	}{
		{"match", func(t *testing.T, sha string) {
			rig.lists(sha, completedRun(91, ciParityRunName, "success"))
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(91, "success")))
		}},
		{"mismatch", func(t *testing.T, sha string) {
			rig.lists(sha, completedRun(92, ciParityRunName, "success"))
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(92, "failure")))
		}},
		{"copy_behind", func(t *testing.T, sha string) {
			rig.lists(sha, completedRun(93, ciParityRunName, "failure"), completedRun(94, ciParityRunName, "success"))
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(93, "failure")))
		}},
		{"head_absent", func(t *testing.T, sha string) {
			rig.lists(sha, completedRun(95, ciParityRunName, "success"))
		}},
		{"incomplete", func(t *testing.T, sha string) {
			rig.lists(sha, completedRun(96, ciParityRunName, "success"))
			rev := ciParityRevision(sha, 1)
			rev.Complete = false
			rig.revise(t, rev)
		}},
		{"unresolved", func(t *testing.T, sha string) {
			rig.lists(sha, completedRun(97, ciParityRunName, "success"))
			unresolved := ciCopiedRun(97, "success")
			unresolved.Unresolved = true
			rig.revise(t, ciParityRevision(sha, 1, unresolved))
		}},
		{"github_unreadable", func(t *testing.T, sha string) {
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(98, "success")))
		}},
		{"copy_unreadable", func(t *testing.T, sha string) {
			rig.lists(sha, completedRun(99, ciParityRunName, "success"))
			if _, err := rig.database.Pool.Exec(context.Background(), `alter table ci_head_checks rename to ci_head_checks_gone`); err != nil {
				t.Fatalf("take the copy's table of checks away: %v", err)
			}
		}},
	} {
		t.Run(row.outcome, func(t *testing.T) {
			issue := rig.issue(t, "Counted "+row.outcome)
			sha := fmt.Sprintf("%040x", 0xc0de7000+index)
			rig.open(t, issue, 600+index, sha)
			row.seed(t, sha)
			rig.wantOutcome(t, row.outcome, issue, row.outcome)
		})
	}
	counted := rig.outcomes(t)
	for _, outcome := range ciParityEveryOutcome {
		if counted[outcome] != 1 {
			t.Errorf("envoy_dispatch_ci_parity_total counts %s %d times, want once: %v", outcome, counted[outcome], counted)
		}
	}
}

// TestANewOrChangedMismatchLogsOneLine: R7. The copy holds the run with a blank App slug, one field
// that differs. Two reads of that unchanged mismatch log one line ci_parity_mismatch between them,
// the first; a changed value - the copy's slug another App's - logs a second, naming the new value.
// Then two records of one difference with the same values run at once (delivery.RecordCIParity),
// a row for a key no read has recorded and one for a key a read recorded with those values: the
// first holds its write in an open transaction, the second waits on the first's row, and once the
// first commits the second answers no row, for which its caller logs no line. The first answers
// the new key alone, and the key's count holds every record of it.
func TestANewOrChangedMismatchLogsOneLine(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	issue := rig.issue(t, "One line for each new or changed mismatch")
	const sha = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
	rig.open(t, issue, 4, sha)
	rig.lists(sha, completedRun(101, ciParityRunName, "success"))
	blank := ciCopiedRun(101, "success")
	blank.AppSlug = ""
	rig.revise(t, ciParityRevision(sha, 1, blank))

	rig.wantOutcome(t, "the first read", issue, "mismatch")
	rig.wantOutcome(t, "the second read of the same mismatch", issue, "mismatch")
	if lines := rig.lines("ci_parity_mismatch"); len(lines) != 1 || lines[0]["field"].String() != "result.actor_id" || lines[0]["copy"].String() != "" {
		t.Fatalf("two reads of one unchanged mismatch logged %v, want one line, of result.actor_id, the copy's value blank", lines)
	}

	other := ciCopiedRun(101, "success")
	other.AppSlug = "another-app"
	rig.revise(t, ciParityRevision(sha, 2, other))
	rig.wantOutcome(t, "the read of the changed mismatch", issue, "mismatch")
	lines := rig.lines("ci_parity_mismatch")
	if len(lines) != 2 || lines[1]["field"].String() != "result.actor_id" || lines[1]["copy"].String() != "another-app" ||
		lines[1]["github"].String() != "github-actions" {
		t.Fatalf("after the mismatch changed the comparison logged %v, want a second line naming the copy's new value another-app", lines)
	}

	for _, row := range []struct {
		name string
		// recorded is whether a read recorded the difference, with the same values, before the two.
		recorded bool
		// firstAnswers is whether the first of the two answers the difference, and count the
		// key's count once both have recorded it.
		firstAnswers bool
		count        int64
	}{
		{name: "two records of a new key at once", recorded: false, firstAnswers: true, count: 2},
		{name: "two records of an unchanged key at once", recorded: true, firstAnswers: false, count: 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now()
			key := rig.issue(t, row.name)
			difference := []delivery.CIParityRow{{IssueKey: key, CheckBlockID: "c1", Head: ciParityHead(sha),
				Field: "result.actor_id", CopyValue: "", GitHubValue: "github-actions"}}
			if row.recorded {
				if _, err := delivery.RecordCIParity(ctx, rig.database.Pool, difference, nil, now); err != nil {
					t.Fatalf("record the difference before the two: %v", err)
				}
			}
			// The second's pool is opened before the first's transaction begins, so its close, which
			// waits for the second's connection, runs after that transaction's rollback lets the
			// second go.
			secondStore, secondPID := oneConnectionStore(t, rig.served.deps)
			first, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the first record's transaction: %v", err)
			}
			t.Cleanup(func() { _ = first.Rollback(context.Background()) })
			firstAnswered, err := delivery.RecordCIParity(ctx, first, difference, nil, now)
			if err != nil {
				t.Fatalf("the first record, in its open transaction: %v", err)
			}

			type recorded struct {
				answered []delivery.CIParityRow
				err      error
			}
			second := make(chan recorded, 1)
			go func() {
				answered, err := delivery.RecordCIParity(ctx, secondStore.Pool, difference, nil, now)
				second <- recorded{answered, err}
			}()
			if early, answered := storetest.WaitForQueuedBehind(t, first, secondPID, second); answered {
				t.Fatalf("the second record answered %v (error %v) before it waited on the first's row", early.answered, early.err)
			}
			if err := first.Commit(ctx); err != nil {
				t.Fatalf("commit the first record: %v", err)
			}
			got := testwait.Receive(t, "the second record's answer, once the first committed", second)
			if got.err != nil {
				t.Fatalf("the second record, after it waited on the first's row: %v", got.err)
			}

			var want []delivery.CIParityRow
			if row.firstAnswers {
				want = difference
			}
			if !slices.Equal(firstAnswered, want) {
				t.Errorf("the first record answered %v, want %v", firstAnswered, want)
			}
			if len(got.answered) != 0 {
				t.Errorf("the second record answered %v after it waited on the first's row of the same values, want none", got.answered)
			}
			if rows := rig.mismatches(t, key); len(rows) != 1 || rows[0].count != row.count {
				t.Errorf("the difference's rows are %+v, want one, counted %d times", rows, row.count)
			}
		})
	}
}

// TestEachHourLogsItsCountsByOutcome: R7. The server's hour line runs on a fake clock of the test's
// own. The first hour holds a match, a mismatch and a head the copy lacks: at its end the server logs
// one line ci_parity_hour at INFO, from the hour's start to its end, naming every outcome, each with
// its count, zeros included. The second hour holds no comparison, and its line counts zero of each.
// Half an hour into the third, a read whose ask of GitHub for its check runs is held is still in
// flight when the server's lifetime ends, and answers a match once let go: the line the server logs
// once its background wait has run, from the third hour's start to the stop, counts that match.
func TestEachHourLogsItsCountsByOutcome(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 9, 10, 0, 0, 0, time.UTC)
	hours := clocktest.New(start)
	lifetime, stop := context.WithCancel(t.Context())
	rig := newCIParityRigWith(t, func(options *testServerOptions) {
		options.ciParityHourClock = hours
		options.lifetime = lifetime
	})
	for index, outcome := range []string{"match", "mismatch", "head_absent"} {
		issue := rig.issue(t, "The hour's "+outcome)
		sha := fmt.Sprintf("%040x", 0x40e7000+index)
		rig.open(t, issue, 700+index, sha)
		rig.lists(sha, completedRun(int64(110+index), ciParityRunName, "success"))
		switch outcome {
		case "match":
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(int64(110+index), "success")))
		case "mismatch":
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(int64(110+index), "failure")))
		}
		rig.wantOutcome(t, "the hour's "+outcome, issue, outcome)
	}

	// wantLine fails unless the server has logged n lines ci_parity_hour, the last at INFO from from
	// to to, naming every outcome, each with its count in want, zeros included.
	wantLine := func(n int, from, to time.Time, want map[string]int64) {
		t.Helper()
		lines := rig.lines("ci_parity_hour")
		if len(lines) != n {
			t.Fatalf("the server logged %d lines ci_parity_hour, want %d: %v", len(lines), n, lines)
		}
		line := lines[n-1]
		if line["level"].String() != "INFO" || !line["from"].Time().Equal(from) || !line["to"].Time().Equal(to) {
			t.Errorf("line %d %v, want one at INFO from %s to %s", n, line, from, to)
		}
		for _, outcome := range ciParityEveryOutcome {
			count, named := line[outcome]
			if !named || count.Int64() != want[outcome] {
				t.Errorf("line %d counts %s %v (named %t), want %d: %v", n, outcome, count, named, want[outcome], line)
			}
		}
	}
	end := func(hour int, want map[string]int64) {
		t.Helper()
		from, to := start.Add(time.Duration(hour-1)*time.Hour), start.Add(time.Duration(hour)*time.Hour)
		hours.AwaitArmedAt(t, fmt.Sprintf("the end of hour %d", hour), to)
		hours.Set(to)
		hours.AwaitArmedAt(t, fmt.Sprintf("the end of hour %d, armed once hour %d's line is logged", hour+1, hour), to.Add(time.Hour))
		wantLine(hour, from, to, want)
	}
	end(1, map[string]int64{"match": 1, "mismatch": 1, "head_absent": 1})
	end(2, map[string]int64{})

	issue := rig.issue(t, "The read in flight at the stop")
	sha := fmt.Sprintf("%040x", 0x40e7003)
	rig.open(t, issue, 703, sha)
	rig.lists(sha, completedRun(113, ciParityRunName, "success"))
	rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(113, "success")))
	held := rig.github.holdRuns(t)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	}()
	ciAwait(t, "the read's ask of GitHub for its check runs", held.entered)
	stopped := start.Add(2*time.Hour + 30*time.Minute)
	hours.Set(stopped)
	stop()
	held.letGo()
	if response := ciAwait(t, "the read in flight at the stop to answer", answered); response.Code != http.StatusOK {
		t.Fatalf("the read in flight at the stop answered status=%d body=%s", response.Code, response.Body.String())
	}
	waitBackgroundOf(t, rig.served)
	wantLine(3, start.Add(2*time.Hour), stopped, map[string]int64{"match": 1})
}
