package api

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ciParityRepo is the rig's default canonical repository, and ciParityProject is its issues'
// project, which resolves to it. Rename tests may store pull requests under an old repository name.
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
// lists none. A hold (holdRuns) waits for release or request cancellation before answering.
// It counts every request it is sent.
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

// checkRuns answers a read of check runs as runs lists them, after any hold (holdRuns) is released
// or the request's context is cancelled.
func (g *ciParityGitHub) checkRuns(w http.ResponseWriter, r *http.Request) {
	if held := g.held.Load(); held != nil {
		held.wait(r)
	}
	g.runs.serve(w, r)
}

// holdRuns holds each subsequent check-run read until its request's context is cancelled or
// the returned hold is released (ciHeldRead.letGo), including at t's cleanup. checkRuns then
// serves the read as runs lists.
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
	broker   *ciphertokentest.StubBroker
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

// newCIParityRigWithReadTokens configures the existing rig's authentication through its options,
// so tests that need only writer reads do not start a broker.
func newCIParityRigWithReadTokens(t *testing.T, configure func(*testServerOptions)) ciParityRig {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	rig := newCIParityRigWith(t, func(options *testServerOptions) {
		configure(options)
		options.brokerTokens = stubBrokerTokens(t, broker)
	})
	rig.broker = broker
	return rig
}

// readOnlyCallers gives the rig both read-only token kinds, verified by the real authentication
// path: the broker's narrowed machine-login answer and a personal token minted holding read.
// Its last use is staged past the run, so repeated statement counts have identical identity work.
// Each request carries drivenRequest's counted-read marker and no Dispatch-Trees header, so it asks
// for the view readAt asks for and its answer compares with the writer's byte for byte.
func (r ciParityRig) readOnlyCallers(t *testing.T) []driveSend {
	t.Helper()
	caller := newBrokerCaller(t)
	const token = "the-parity-read-only-token"
	answer := ciphertokentest.NarrowedAnswers(t, caller.jkt, parityTestSession, time.Now().Add(pastTheRun).Unix())["machine-login"]
	seedPeople(t, r.database, answer.Person)
	r.broker.Says(token, answer)
	personal := mintPersonalToken(t, r.handler, "alice", "the parity reader", []string{model.ScopeRead, model.ScopePerson})
	if _, err := r.database.Pool.Exec(context.Background(),
		`update agent_read_tokens set last_used_at = now() + make_interval(secs => $2) where id = $1`,
		personal.ID, runLeft(t).Seconds()); err != nil {
		t.Fatalf("stage the personal read token's last use past the run: %v", err)
	}
	return []driveSend{
		{who: "the broker token narrowed to read", request: func(t *testing.T, target string) *http.Request {
			return countedReadRequest(caller.presenting(t, http.MethodGet, target, token, nil))
		}},
		{who: "the personal token holding read", personal: true, request: func(t *testing.T, target string) *http.Request {
			return countedReadRequest(brokerRequest(t, http.MethodGet, target, nil, "Bearer "+personal.Token, ""))
		}},
	}
}

// countedReadRequest marks request as the test's own read (countedRead), as drivenRequest does,
// and asks for no tree: the drive's rows show every text's tree, and these rows compare their
// answer with the one readAt reads, which asks for none.
func countedReadRequest(request *http.Request) *http.Request {
	return request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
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

func ciParityHead(sha string) delivery.CIHead {
	return delivery.CIHeadOf(refs.Renames{}, ciParityRepo, sha)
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
		r.served.detached.Wait()
		close(waited)
	}()
	testwait.Receive(t, "the record of the read's comparison, on the server's background work", waited)
}

// readAt sends GET target as alice, waits for the record of its comparison, and answers the
// response and what the read added to the counter, by outcome.
func (r ciParityRig) readAt(t *testing.T, target string) (*httptest.ResponseRecorder, map[string]int64) {
	t.Helper()
	return r.readRequest(t, newDispatchRequest(t, http.MethodGet, target, nil, "alice"))
}

// readRequest serves request and joins all detached work before reading its comparison counts.
func (r ciParityRig) readRequest(t *testing.T, request *http.Request) (*httptest.ResponseRecorder, map[string]int64) {
	t.Helper()
	before := r.outcomes(t)
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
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

// copyRows snapshots every column of all four CI-copy tables, in primary-key order.
func (r ciParityRig) copyRows(t *testing.T) [4]string {
	t.Helper()
	var tables [4]string
	if err := r.database.Pool.QueryRow(context.Background(), `
		select
			(select coalesce(jsonb_agg(to_jsonb(h) order by repo, head_sha), '[]'::jsonb)::text from ci_heads h),
			(select coalesce(jsonb_agg(to_jsonb(c) order by repo, head_sha, app_id, check_run_id), '[]'::jsonb)::text from ci_head_checks c),
			(select coalesce(jsonb_agg(to_jsonb(s) order by repo, head_sha, context), '[]'::jsonb)::text from ci_head_statuses s),
			(select coalesce(jsonb_agg(to_jsonb(m) order by issue_key, check_block_id, repo, head_sha, field), '[]'::jsonb)::text from ci_parity_mismatches m)
	`).Scan(&tables[0], &tables[1], &tables[2], &tables[3]); err != nil {
		t.Fatalf("snapshot the four CI-copy tables: %v", err)
	}
	return tables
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
