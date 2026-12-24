package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// results_diagnostics_test.go holds what a results read writes of each read of its own that
// failed and left a check not known: for each producer of a not-known answer, a line at Info or
// above whose log_id is the request line's, naming the dependency that failed by the key table's
// names (results_dependency_keys_test.go), the repository and the commit, number or branch it was
// read for, and its error. Each row plants its failure on a Dispatch of its own whose lines go to a
// JSON logger of its own (testServerOptions.logger), and reads the lines' fields, never their
// wording. Two reads of two issues at once each name their own cause under their own log_id alone.
// A recorded result's read-through that GitHub never answers ends at the same GitHub deadline as a
// results read (TestARecordedResultsReadThroughEndsAtItsGitHubDeadline).
//
// A not-known answer that rests on an earlier read's failure names that read too: its log_id
// (earlier_log_id), when it was made (earlier_at) and its error (earlier_error). The rows of a
// cached refused read of a repository, an earlier request's unseen hold of a branch, a stored row
// an earlier read left incomplete, another request's failed claim, a claim another request's
// history read behind unattributedPast failed, the recheck after another request's completion and
// a merge time the current rule already offered make that earlier read first, and assert that the
// later read's line names it; TestAStoredIncompleteRowNamesTheReadThatLeftIt makes it on another
// Dispatch of the same database.

// causeWant is the line of a cause a row wants: its dependency, the fields that name the read it
// failed, by their JSON values, and a part of its error.
type causeWant struct {
	dependency string
	fields     map[string]any
	errorPart  string
}

// earlierWant is the earlier read a row wants its cause line to name: the read's log_id, the
// window its moment falls in, and a part of its error.
type earlierWant struct {
	id        string
	from, to  time.Time
	errorPart string
}

// earlierAt is the earlier read id made at at, whose error holds errorPart.
func earlierAt(id string, at time.Time, errorPart string) earlierWant {
	return earlierWant{id: id, from: at, to: at, errorPart: errorPart}
}

// wantEarlier asserts that lines hold a line at Info or above whose log_id is logID, naming want and
// the earlier read earlier: its earlier_log_id, an earlier_at in earlier's window, which a stored
// moment's microseconds cut no later than its start, and an earlier_error holding its part.
func wantEarlier(t *testing.T, lines []map[string]any, logID string, want causeWant, earlier earlierWant) {
	t.Helper()
	for _, line := range causeLines(lines, logID, want) {
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["earlier_at"]))
		text, _ := line["earlier_error"].(string)
		if line["earlier_log_id"] == earlier.id && err == nil && !at.Before(earlier.from.Truncate(time.Microsecond)) &&
			!at.After(earlier.to) && strings.Contains(text, earlier.errorPart) {
			return
		}
	}
	var written []string
	for _, line := range lines {
		written = append(written, fmt.Sprint(line))
	}
	t.Errorf("no line at Info or above names log_id %s, the dependency %q, %v and an error holding %q, and the earlier read %s "+
		"made from %v to %v whose error holds %q; the read wrote:\n%s",
		logID, want.dependency, want.fields, want.errorPart, earlier.id, earlier.from, earlier.to, earlier.errorPart, strings.Join(written, "\n"))
}

// diagnosticsRig is a discoveryRig whose server writes its lines, the request lines among them, as
// JSON to a log of its own.
type diagnosticsRig struct {
	*discoveryRig
	logged *logtest.Buffer
}

// newDiagnosticsRig is a diagnosticsRig of project, whose server configure sets more of the
// options of, where configure is not nil.
func newDiagnosticsRig(t *testing.T, appKey, project string, configure func(*testServerOptions)) *diagnosticsRig {
	t.Helper()
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewJSONHandler(logged, nil))
	rig := newDiscoveryRigWith(t, appKey, project, func(options *testServerOptions) {
		options.logger = logger
		if configure != nil {
			configure(options)
		}
	})
	return &diagnosticsRig{discoveryRig: rig, logged: logged}
}

// legacyServing runs the server in legacy serving, where a results read lists a head's check runs
// at GitHub, with configure's options too.
func legacyServing(configure func(*testServerOptions)) func(*testServerOptions) {
	return func(options *testServerOptions) {
		options.stagedCI = true
		if configure != nil {
			configure(options)
		}
	}
}

// another is a rig of a second issue of parityRepo on the same Dispatch, whose Verification
// document is verification.
func (r *diagnosticsRig) another(t *testing.T, project, verification string) *diagnosticsRig {
	t.Helper()
	other := *r.discoveryRig
	other.issue = issueInRepository(t, r.stack.rig.handler, project, parityRepo, "Other work whose commits GitHub is asked about").Key
	other.upload(t, verification)
	return &diagnosticsRig{discoveryRig: &other, logged: r.logged}
}

// readLogged is one read of the rig's issue's results by caller, its request line's log_id, and
// every line the server wrote from the read's start.
func (r *diagnosticsRig) readLogged(t *testing.T, caller discoveryCaller, what string) (issueResults, string, []map[string]any) {
	t.Helper()
	mark := r.logged.Len()
	read, _ := r.read(t, caller, what)
	lines := logtest.JSONLines(t, r.logged.String()[mark:])
	return read, r.logID(t, lines), lines
}

// readEarlier is one read of the rig's issue's results by caller, made as the earlier read a later
// read names: its request line's log_id and the moment of the results clock it read at.
func (r *diagnosticsRig) readEarlier(t *testing.T, caller discoveryCaller, what string) (string, time.Time) {
	t.Helper()
	at := r.clock.now()
	_, id, _ := r.readLogged(t, caller, what)
	return id, at
}

// beside is a second Dispatch on the rig's database, of the rig's identity and on its clock,
// reading the rig's issue: a stand-in of its own, and its server's lines as JSON in a log of its
// own.
func (r *diagnosticsRig) beside(t *testing.T) *diagnosticsRig {
	t.Helper()
	logged := &logtest.Buffer{}
	stack := r.identity.stackWith(t, "the second Dispatch", parityWriterToken, func(options *testServerOptions) {
		options.store, options.logger = r.stack.rig.database, slog.New(slog.NewJSONHandler(logged, nil))
	})
	github := &discoveryGitHub{asked: map[string]int{}, answers: map[string]discoveryAnswer{}}
	stack.github.intercepts(github.intercept)
	return &diagnosticsRig{
		discoveryRig: &discoveryRig{
			identity: r.identity, stack: stack, served: stack.rig.served, caller: r.caller, clock: r.clock,
			github: github, issue: r.issue, ids: r.ids, names: r.names,
		},
		logged: logged,
	}
}

// logID is the log_id the request line of the last read of the rig's issue's results among lines
// names.
func (r *diagnosticsRig) logID(t *testing.T, lines []map[string]any) string {
	t.Helper()
	path := "/api/v1/issues/" + r.issue + "/results"
	for _, line := range slices.Backward(lines) {
		if line["msg"] != accesslog.Message || line["path"] != path {
			continue
		}
		id, _ := line["log_id"].(string)
		if id == "" {
			t.Fatalf("the request line of the read of %s names no log_id: %v", r.issue, line)
		}
		return id
	}
	t.Fatalf("the log holds no request line of a read of %s", r.issue)
	return ""
}

// causeLines is each line of lines at Info or above that names the dependency and logID, and
// whose fields are want's.
func causeLines(lines []map[string]any, logID string, want causeWant) []map[string]any {
	var found []map[string]any
	for _, line := range lines {
		if line["log_id"] != logID || line["dependency"] != want.dependency || line["level"] == slog.LevelDebug.String() {
			continue
		}
		matches := true
		for name, value := range want.fields {
			matches = matches && line[name] == value
		}
		text, _ := line["error"].(string)
		if matches && strings.Contains(text, want.errorPart) {
			found = append(found, line)
		}
	}
	return found
}

// wantCause asserts that lines hold a line at Info or above whose log_id is logID, naming want.
func wantCause(t *testing.T, lines []map[string]any, logID string, want causeWant) {
	t.Helper()
	if len(causeLines(lines, logID, want)) > 0 {
		return
	}
	var written []string
	for _, line := range lines {
		written = append(written, fmt.Sprint(line))
	}
	t.Errorf("no line at Info or above names log_id %s, the dependency %q, %v and an error holding %q; the read wrote:\n%s",
		logID, want.dependency, want.fields, want.errorPart, strings.Join(written, "\n"))
}

// wantNotKnown asserts that check reads not known: its pass, a result, or its CI.
func wantNotKnown(t *testing.T, read issueResults, check string) {
	t.Helper()
	answered := checkOf(t, read, check)
	if answered.PassStands.Answer == model.PassStandsUnknown || answered.CI != nil && answered.CI.State == model.CIStateUnread {
		return
	}
	for _, result := range answered.Results {
		if result.CommitStands != nil && result.CommitStands.Answer == model.CommitUnknown {
			return
		}
	}
	t.Errorf("%s reads known (pass %s), want it not known for the planted failure", check, passText(answered.PassStands))
}

// wantReadFailed asserts that check reads unknown for read_failed: its pass, one of its subjects,
// or a result's commit.
func wantReadFailed(t *testing.T, read issueResults, check string) {
	t.Helper()
	answered := checkOf(t, read, check)
	stands := answered.PassStands
	if stands.Answer == model.PassStandsUnknown && stands.Reason == model.PassStandsReasonReadFailed {
		return
	}
	for _, subject := range stands.Subjects {
		if subject.Answer == model.PassStandsUnknown && subject.Reason == model.PassSubjectReasonReadFailed {
			return
		}
	}
	for _, result := range answered.Results {
		if result.CommitStands != nil && result.CommitStands.Answer == model.CommitUnknown && result.CommitStands.Reason == model.ReasonReadFailed {
			return
		}
	}
	t.Errorf("%s reads pass %s at %v, want it unknown for %s", check, passText(stands), subjectTexts(stands), model.ReasonReadFailed)
}

// holdUntilGivenUp makes GitHub hold each request of key until the client gives it up, as a
// request GitHub never answers is, or until t ends: a request no read waits on any longer, as an
// installation lookup or a grant read the client shares between its callers is, ends there, so
// the stand-in's close does not wait out the client's own bound.
func holdUntilGivenUp(t *testing.T, rig *diagnosticsRig, matches func(r *http.Request, key string) bool) {
	ended := make(chan struct{})
	testcleanup.Add(t, func() { close(ended) })
	rig.github.holds(func(_ http.ResponseWriter, r *http.Request, key string) bool {
		if !matches(r, key) {
			return false
		}
		select {
		case <-r.Context().Done():
		case <-ended:
		}
		return true
	})
}

// answerWith makes GitHub answer each request matches picks with answer.
func answerWith(rig *diagnosticsRig, answer discoveryAnswer, matches func(r *http.Request, key string) bool) {
	rig.github.holds(func(w http.ResponseWriter, r *http.Request, key string) bool {
		if !matches(r, key) {
			return false
		}
		answer.write(w)
		return true
	})
}

// answersCappedHistory makes GitHub answer pull request 62 of parityRepo, open at head, as a pull
// request whose branch is longer than GitHub counts: its read and its comparison count 10,000, the
// cap GitHub's counts stop at, its commit list is the newest 250 of those 10,000, and its
// comparison lists the 10,000, oldest first, 250 a page, none naming an issue. A read that took the
// counts as whole would read every page and credit the pull request to nobody.
func answersCappedHistory(rig *discoveryRig, head string) {
	const capped, perPage = 10_000, 250
	commits := make([]map[string]any, capped)
	for i := range commits {
		sha := fmt.Sprintf("c7%038x", i)
		if i == capped-1 {
			sha = head
		}
		commits[i] = map[string]any{"sha": sha, "commit": map[string]any{"message": fmt.Sprintf("step %d", i)}}
	}
	rig.github.answer(messagesKey(parityRepo, 62), discoveryAnsweredJSON(commits[capped-250:]))
	rig.github.answer(parityPull+" of "+parityRepo, discoveryAnsweredJSON(map[string]any{
		"number": 62, "title": "Tidy the build", "body": "", "html_url": "https://github.com/" + parityRepo + "/pull/62",
		"state": "open", "merged": false, "updated_at": "2026-11-05T07:15:08Z", "commits": capped,
		"head": map[string]any{"ref": "legion/x", "sha": head, "repo": map[string]any{"full_name": parityRepo}},
		"base": map[string]any{"ref": "main", "sha": longHistoryBase, "repo": map[string]any{"full_name": parityRepo}},
	}))
	rig.github.holds(func(w http.ResponseWriter, r *http.Request, key string) bool {
		if key != parityCompare+" of "+parityRepo {
			return false
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		page = max(page, 1)
		discoveryAnsweredJSON(map[string]any{
			"status": "ahead", "total_commits": capped,
			"commits": commits[min((page-1)*perPage, capped):min(page*perPage, capped)],
		}).write(w)
		return true
	})
}

// failRead makes the server's read of dependency fail, as a database read that does not answer
// fails (server.resultsReadContext).
func failRead(rig *diagnosticsRig, dependency string) {
	rig.served.resultsReadContext = func(ctx context.Context, read string) context.Context {
		if read != dependency {
			return ctx
		}
		failing, cancel := context.WithCancel(ctx)
		cancel()
		return failing
	}
}

// loopParentChain makes the resolve of rig's issue's repository fail where a results read makes
// it, in the Verification document's own query (verificationDocumentOfRead): the issue and a second
// issue of its project, neither naming a repository, are each other's parent, so the walk up the
// chain reaches the depth cap with no repository (refs.IssueRepoTerms' too_deep).
func loopParentChain(t *testing.T, rig *diagnosticsRig) {
	t.Helper()
	ctx := context.Background()
	pool := rig.stack.rig.database.Pool
	var project string
	if err := pool.QueryRow(ctx, `select project_key from issues where key = $1`, rig.issue).Scan(&project); err != nil {
		t.Fatalf("read the project of %s: %v", rig.issue, err)
	}
	response := dispatchRequest(t, rig.stack.rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": "Its parent"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the parent of %s: status=%d body=%s", rig.issue, response.Code, response.Body.String())
	}
	other := decodeBody[model.Issue](t, response).Key
	for _, link := range [][2]string{{rig.issue, other}, {other, rig.issue}} {
		if _, err := pool.Exec(ctx, `update issues set repo = null, parent_key = $2 where key = $1`, link[0], link[1]); err != nil {
			t.Fatalf("make %s the parent of %s: %v", link[1], link[0], err)
		}
	}
	if _, err := refs.IssueRepository(ctx, pool, rig.issue); err == nil {
		t.Fatalf("setup: the repository of %s resolved through a loop, want the resolve refused", rig.issue)
	}
}

// clearRepository leaves rig's issue resolving to no repository: neither the issue nor its project
// names one.
func clearRepository(t *testing.T, rig *diagnosticsRig) {
	t.Helper()
	ctx := context.Background()
	pool := rig.stack.rig.database.Pool
	for _, statement := range []string{
		`update projects set default_repo = null where key = (select project_key from issues where key = $1)`,
		`update issues set repo = null where key = $1`,
	} {
		if _, err := pool.Exec(ctx, statement, rig.issue); err != nil {
			t.Fatalf("clear the repository of %s: %v", rig.issue, err)
		}
	}
	if repo, err := refs.IssueRepository(ctx, pool, rig.issue); err != nil || repo != nil {
		t.Fatalf("setup: %s resolves to %v (%v), want no repository", rig.issue, repo, err)
	}
}

// discoveryTooMany is GitHub's secondary rate limit: 429 with a Retry-After.
var discoveryTooMany = discoveryAnswer{
	status: http.StatusTooManyRequests,
	header: map[string]string{"Retry-After": "60"},
	body:   `{"message":"You have exceeded a secondary rate limit."}`,
}

// diagnosticsTimeout is how long a row's GitHub client waits for an answer before it gives the
// request up, where the row plants a timeout: long past any answer the stand-in gives under load,
// and short enough that a read's three tries of a page end within seconds.
const diagnosticsTimeout = 2 * time.Second

// githubDeadlineCause is the cause of every GitHub call of a results read its GitHub deadline cut.
var githubDeadlineCause = errResultsGitHubDeadline.Error()

// stoppedDeadline is the results read's GitHub deadline (testServerOptions.resultsGitHubDeadline)
// of the rows in which GitHub never answers one route, whose GitHub client keeps production's bound
// of one call (githubapp.RequestTimeout): below that bound, so the deadline rather than the client
// ends even a route a read asks once, and so far below a page's three tries, as production's 40 s
// is below its 20 s three times.
const stoppedDeadline = 4 * time.Second

// storeTimelessMerge stores #52 of parityRepo merged into main and credited to the rig's issue with
// no time of its merge: a row an incomplete write left credited by its branch, which no history can
// change, judged by the rule before this build's, so a read orders it after asking GitHub for its
// time once (fillMergeTimes).
func storeTimelessMerge(t *testing.T, rig *diagnosticsRig) {
	t.Helper()
	if _, err := rig.stack.rig.database.Pool.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
			attribution_source, title, url, event_at, checked_at, attribution_rule, merge_commit_sha, attribution_complete)
		values ($1, 52, $2, 'legion/work', 'main', 'merged', $3, 'branch', 'An earlier change', $4, now(), now(), $5, $6, false)`,
		parityRepo, strings.Repeat("c7", 20), rig.issue, "https://github.com/"+parityRepo+"/pull/52",
		delivery.AttributionRuleVersion-1, strings.Repeat("c8", 20)); err != nil {
		t.Fatalf("store the merge of #52 with no time: %v", err)
	}
}

// briefToken is GitHub minting an installation token that expires inside the client's slack of its
// expiry, which the client never hands out from its cache, so each read mints a token of its own.
func briefToken() discoveryAnswer {
	return discoveryAnswer{status: http.StatusCreated,
		body: fmt.Sprintf(`{"token":"ghs_brief","expires_at":%q}`, time.Now().Add(time.Minute).Format(time.RFC3339))}
}

// mints picks GitHub's mint of an installation token.
func mints(_ *http.Request, key string) bool { return strings.HasPrefix(key, parityToken) }

// The commits of the branch rows: a commit main carries, at which d1 holds a pass.
const diagnosticsOnMain = "cacacacacacacacacacacacacacacacacacacaca"

// TestEachNotKnownAnswerNamesItsCause plants, for each producer of a not-known answer, its failure,
// and asserts that the read answers not known and writes the cause's line at Info or above under its
// request line's log_id, naming the dependency, the repository and the commit, number or branch it
// was read for, and the error. For each dependency of GitHub, a row holds its route unanswered past
// the results read's GitHub deadline: the read answers before the dependency's own bound, the check
// reads unknown for read_failed, and the cause's error names the deadline. A read GitHub answers
// before the deadline meets no stop.
func TestEachNotKnownAnswerNamesItsCause(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	// unheaded is an issue whose k1 and k3 hold a pass and a fail at the head of pull request 41,
	// open, and k1 passes at two commits no head names.
	unheaded := func(t *testing.T, project string, configure func(*testServerOptions)) *diagnosticsRig {
		t.Helper()
		rig := newDiagnosticsRig(t, appKey, project, configure)
		rig.upload(t, siblingChecks)
		storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
		rig.record(t, passAtHead, "k1", "pass", headCommit)
		rig.record(t, failAtHead, "k3", "fail", headCommit)
		rig.recordUnheaded(t)
		return rig
	}
	// onMain is an issue whose d1 holds a pass at diagnosticsOnMain, which main carries.
	onMain := func(t *testing.T, project string, configure func(*testServerOptions)) *diagnosticsRig {
		t.Helper()
		rig := newDiagnosticsRig(t, appKey, project, configure)
		rig.upload(t, parityDefaultBranchCheck)
		rig.stack.github.answersCompare(func(string, string) (int, string) { return http.StatusOK, "behind" })
		rig.record(t, "d1's pass on main", "d1", "pass", diagnosticsOnMain)
		return rig
	}
	withTimeout := func(options *testServerOptions) { options.githubRequestTimeout = diagnosticsTimeout }
	stopped := func(options *testServerOptions) {
		options.githubRequestTimeout, options.resultsGitHubDeadline = githubapp.RequestTimeout, stoppedDeadline
	}
	compares := func(base string) func(*http.Request, string) bool {
		return func(r *http.Request, key string) bool {
			side, _ := compareSides(r)
			return key == parityCompare+" of "+parityRepo && side == base
		}
	}
	keyed := func(want string) func(*http.Request, string) bool {
		return func(_ *http.Request, key string) bool { return key == want }
	}
	commitPulls := func(sha, errorPart string) causeWant {
		return causeWant{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": sha}, errorPart}
	}
	history := func(number int, errorPart string) causeWant {
		return causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(number)}, errorPart}
	}

	for _, row := range []struct {
		name   string
		caller discoveryCaller
		// plant builds the row's Dispatch with its failure in place, and answers it and the check
		// its failure leaves not known. plantEarlier, where a row sets it in plant's place, also
		// makes the earlier read the failure rests on, and answers that read as the row's line
		// must name it.
		plant        func(t *testing.T) (*diagnosticsRig, string)
		plantEarlier func(t *testing.T) (*diagnosticsRig, string, earlierWant)
		want         causeWant
		// bound, where a row sets it, is how long the row's dependency takes to fail without the
		// results read's GitHub deadline: the client's bound of one call, which a page's tries pass,
		// or the check runs' ciReadDeadline. The read must answer before it, and its check read
		// unknown for read_failed.
		bound time.Duration
	}{
		{name: "the discovery's read of the repository answers 500",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CDA", nil)
				rig.github.answer(parityRepository+" of "+parityRepo, discoveryServerError)
				return rig, "k1"
			},
			want: causeWant{dependencyDefaultBranch, map[string]any{"repo": parityRepo}, "500"}},
		{name: "the discovery's read of the repository answers a rate limit",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CDB", nil)
				rig.github.answer(parityRepository+" of "+parityRepo, discoveryRateLimited)
				return rig, "k1"
			},
			want: causeWant{dependencyDefaultBranch, map[string]any{"repo": parityRepo}, "rate-limited"}},
		{name: "the read of the heads stored at the commit fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CDC", nil)
				rig.served.storedHeadsReadContext = func(ctx context.Context, _, sha string) context.Context {
					if sha != unheadedCommit {
						return ctx
					}
					failing, cancel := context.WithCancel(ctx)
					cancel()
					return failing
				}
				return rig, "k1"
			},
			want: causeWant{dependencyStoredHeads, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "canceled"}},
		{name: "a stored row at the commit an earlier read left incomplete",
			plantEarlier: func(t *testing.T) (*diagnosticsRig, string, earlierWant) {
				rig := newDiagnosticsRig(t, appKey, "CDD", nil)
				rig.upload(t, siblingChecks)
				storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
				rig.record(t, passAtHead, "k1", "pass", headCommit)
				rig.namesUnattributedPull()
				rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
				// The record's read-through stores the row without its attribution, stamped with
				// the record's request and its moment, a moment of the wall clock.
				mark, from := rig.logged.Len(), time.Now()
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				earlier := earlierWant{id: rig.logID(t, logtest.JSONLines(t, rig.logged.String()[mark:])), from: from, to: time.Now(), errorPart: "PR #62"}
				// GitHub now names no pull request for the commit, so this read's own ask fails
				// nothing: the stored row alone leaves the result not known.
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("[]"))
				rig.clock.advance(time.Minute)
				return rig, "k1", earlier
			},
			want: causeWant{dependencyStoredHeads, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "incomplete"}},
		{name: "a read inside another request's failed claim",
			plantEarlier: func(t *testing.T) (*diagnosticsRig, string, earlierWant) {
				rig := unheaded(t, "CDE", nil)
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
				id, at := rig.readEarlier(t, discoveryWriter, "the writer's read whose discovery fails the claim")
				rig.clock.advance(time.Minute)
				return rig, "k1", earlierAt(id, at, "502")
			},
			want: commitPulls(unheadedCommit, "claim")},
		{name: "the commit's pull requests answer 502 at every try",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CDF", nil)
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
				return rig, "k1"
			},
			want: commitPulls(unheadedCommit, "502")},
		{name: "the commit's pull requests answer a rate limit",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CDG", nil)
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryTooMany)
				return rig, "k1"
			},
			want: commitPulls(unheadedCommit, "rate-limited")},
		{name: "the commit's pull requests time out",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CDH", withTimeout)
				holdUntilGivenUp(t, rig, keyed(pullsKey(parityRepo, unheadedCommit)))
				return rig, "k1"
			},
			want: commitPulls(unheadedCommit, "deadline exceeded")},
		{name: "a pull request's history answers 502 at every try",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CDI", nil)
				rig.namesUnattributedPull()
				rig.answersLongHistory(func(i int) string { return fmt.Sprintf("step %d", i) }, &discoveryBadGateway)
				return rig, "k1"
			},
			want: history(62, "502")},
		{name: "a pull request's history times out",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CDJ", withTimeout)
				rig.namesUnattributedPull()
				rig.answersLongHistory(func(i int) string { return fmt.Sprintf("step %d", i) }, nil)
				holdUntilGivenUp(t, rig, func(_ *http.Request, key string) bool { return key == parityCompare+" of "+parityRepo })
				return rig, "k1"
			},
			want: history(62, "deadline exceeded")},
		{name: "a pull request headed past the commit whose commit list answers 500",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CDK", nil)
				rig.namesPullPast()
				rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
				return rig, "k1"
			},
			want: history(62, "500")},
		{name: "a pull request headed past the commit whose history GitHub counts at its cap",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CEM", nil)
				rig.namesPullPast()
				answersCappedHistory(rig.discoveryRig, pastHeadCommit)
				return rig, "k1"
			},
			want: history(62, "cap of 10000")},
		{name: "a read inside the claim another request's history read behind a head past the commit failed",
			plantEarlier: func(t *testing.T) (*diagnosticsRig, string, earlierWant) {
				rig := unheaded(t, "CEJ", nil)
				rig.namesPullPast()
				rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
				id, at := rig.readEarlier(t, discoveryWriter, "the writer's read whose history read behind the head past the commit fails the claim")
				rig.clock.advance(time.Minute)
				return rig, "k1", earlierAt(id, at, "PR #62")
			},
			want: commitPulls(unheadedCommit, "claim")},
		{name: "a read-only caller's own ask of the commit's pull requests answers 502",
			caller: discoveryReadOnly,
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CDL", nil)
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
				return rig, "k1"
			},
			want: commitPulls(unheadedCommit, "502")},
		{name: "the store of the commit's pull requests fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CDM", nil)
				rig.namesPullPast()
				rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
				refuseHeadWrites(t, rig.stack.rig.database, 62)
				return rig, "k1"
			},
			want: causeWant{dependencyStore, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "refuses the write"}},
		{name: "the read of the issue's pull request heads fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CDN", nil)
				failRead(rig, dependencyIssueHeads)
				return rig, "k1"
			},
			want: causeWant{dependencyIssueHeads, map[string]any{}, "canceled"}},
		{name: "an unproven head whose history read again answers 502",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "CDO", nil)
				rig.upload(t, parityBeforeMergeCheck)
				seedCutListHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				rig.answersLongHistory(func(i int) string { return fmt.Sprintf("step %d", i) }, &discoveryBadGateway)
				return rig, "k1"
			},
			want: history(62, "502")},
		{name: "an unproven head whose pull request read again answers 500",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "CDP", nil)
				rig.upload(t, parityBeforeMergeCheck)
				seedCutListHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				rig.github.answer(parityPull+" of "+parityRepo, discoveryServerError)
				return rig, "k1"
			},
			want: causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(62)}, "500"}},
		{name: "the resolve of the issue's repository fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CDQ", nil)
				loopParentChain(t, rig)
				return rig, "k1"
			},
			want: causeWant{dependencyIssueRepository, map[string]any{}, "deeper than"}},
		{name: "a check that names no basis, whose repository's read answers 500",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "CDR", nil)
				rig.upload(t, parityBeforeMergeCheck)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				rig.github.answer(parityRepository+" of "+parityRepo, discoveryServerError)
				return rig, "k1"
			},
			want: causeWant{dependencyDefaultBranch, map[string]any{"repo": parityRepo}, "500"}},
		{name: "the read of the issue's merges fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CDS", nil)
				failRead(rig, dependencyIssueMerges)
				return rig, "d1"
			},
			want: causeWant{dependencyIssueMerges, map[string]any{"repo": parityRepo}, "canceled"}},
		{name: "the read of the repositories the issue links fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CDT", nil)
				failRead(rig, dependencyLinkedRepositories)
				return rig, "d1"
			},
			want: causeWant{dependencyLinkedRepositories, map[string]any{}, "canceled"}},
		{name: "the issue's merge names no base branch",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CDU", nil)
				writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "", mergeCommit)
				return rig, "d1"
			},
			want: causeWant{dependencyMergedPull, map[string]any{"repo": parityRepo, "number": float64(51)}, "base branch"}},
		{name: "the read of the landing of the branch the issue merged into fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CDV", nil)
				writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "release", mergeCommit)
				failRead(rig, dependencyLanding)
				return rig, "d1"
			},
			want: causeWant{dependencyLanding, map[string]any{"repo": parityRepo, "branch": "release"}, "canceled"}},
		{name: "whether the commit holds the issue's merge answers 502",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CDW", nil)
				writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
				answerWith(rig, discoveryBadGateway, compares(diagnosticsOnMain))
				return rig, "d1"
			},
			want: causeWant{dependencyHolds, map[string]any{"repo": parityRepo, "commit": diagnosticsOnMain, "merge": mergeCommit}, "502"}},
		{name: "a merge time the current rule already offered, after an earlier read GitHub answered 404",
			plantEarlier: func(t *testing.T) (*diagnosticsRig, string, earlierWant) {
				rig := onMain(t, "CEK", nil)
				writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
				storeTimelessMerge(t, rig)
				rig.github.answer(parityPull+" of "+parityRepo, discoveryAnswer{status: http.StatusNotFound, body: `{"message":"Not Found"}`})
				id, at := rig.readEarlier(t, discoveryWriter, "the writer's read whose refresh of #52 GitHub answers 404")
				rig.clock.advance(time.Minute)
				return rig, "d1", earlierAt(id, at, "not found")
			},
			want: causeWant{dependencyMergedPull, map[string]any{"repo": parityRepo, "number": float64(52)}, "current rule"}},
		{name: "the branch answer read on a context that ended",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CDX", nil)
				failRead(rig, dependencyOnBranch)
				return rig, "d1"
			},
			want: causeWant{dependencyOnBranch, map[string]any{"repo": parityRepo, "branch": "main", "commit": diagnosticsOnMain}, "canceled"}},
		{name: "the repository's default branch an earlier read found the App cannot read",
			plantEarlier: func(t *testing.T) (*diagnosticsRig, string, earlierWant) {
				// The earlier read is refused, the App's lasting answer, which this process holds
				// for every later read (delivery.Branches.branchOf). A 5xx cannot be met from the
				// hold by another request: a read whose newest read of the repository failed asks
				// GitHub again (DefaultBranchOf), so only a refusal is a cached read another
				// request believes.
				rig := unheaded(t, "CEH", nil)
				rig.github.answer(parityRepository+" of "+parityRepo, discoveryRefused)
				id, at := rig.readEarlier(t, discoveryWriter, "the writer's read the App is refused the repository in")
				rig.clock.advance(time.Minute)
				return rig, "k1", earlierAt(id, at, "cannot read")
			},
			want: causeWant{dependencyDefaultBranch, map[string]any{"repo": parityRepo}, "earlier read"}},
		{name: "the branch compare is refused",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CEI", nil)
				answerWith(rig, discoveryRefused, compares("main"))
				return rig, "d1"
			},
			want: causeWant{dependencyOnBranch, map[string]any{"repo": parityRepo, "branch": "main", "commit": diagnosticsOnMain}, "cannot read the repository"}},
		{name: "the branch compare answers 502",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CDY", nil)
				answerWith(rig, discoveryBadGateway, compares("main"))
				return rig, "d1"
			},
			want: causeWant{dependencyOnBranch, map[string]any{"repo": parityRepo, "branch": "main", "commit": diagnosticsOnMain}, "502"}},
		{name: "the branch compare answers a rate limit",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CDZ", nil)
				answerWith(rig, discoveryTooMany, compares("main"))
				return rig, "d1"
			},
			want: causeWant{dependencyOnBranch, map[string]any{"repo": parityRepo, "branch": "main", "commit": diagnosticsOnMain}, "rate-limited"}},
		{name: "the branch compare times out",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "CEA", withTimeout)
				holdUntilGivenUp(t, rig, compares("main"))
				return rig, "d1"
			},
			want: causeWant{dependencyOnBranch, map[string]any{"repo": parityRepo, "branch": "main", "commit": diagnosticsOnMain}, "deadline exceeded"}},
		{name: "the head's check runs answer 500",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "CEB", legacyServing(nil))
				rig.upload(t, ciCheckBlock("c1", ciCheckKept))
				storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
				rig.github.answer(parityCheckRuns+" of "+parityRepo, discoveryServerError)
				return rig, "c1"
			},
			want: causeWant{dependencyCheckRuns, map[string]any{"repo": parityRepo, "commit": headCommit}, "500"}},
		{name: "the head's check runs time out",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "CEC", legacyServing(withTimeout))
				rig.upload(t, ciCheckBlock("c1", ciCheckKept))
				storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
				holdUntilGivenUp(t, rig, keyed(parityCheckRuns+" of "+parityRepo))
				return rig, "c1"
			},
			want: causeWant{dependencyCheckRuns, map[string]any{"repo": parityRepo, "commit": headCommit}, "deadline exceeded"}},
		{name: "the read of the repository's current deploys fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "CED", nil)
				rig.upload(t, ":::check{#live when=\"default_branch\" subject=\"production\" program=\"worker\"}\nThe worker answers.\n:::\n")
				failRead(rig, dependencyDeploys)
				return rig, "live"
			},
			want: causeWant{dependencyDeploys, map[string]any{"repo": parityRepo}, "canceled"}},
		{name: "a history whose comparison pages never answer past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "CEE", stopped)
				rig.namesUnattributedPull()
				rig.answersLongHistory(func(i int) string { return fmt.Sprintf("step %d", i) }, nil)
				holdUntilGivenUp(t, rig, func(_ *http.Request, key string) bool { return key == parityCompare+" of "+parityRepo })
				return rig, "k1"
			},
			bound: githubapp.RequestTimeout, want: history(62, githubDeadlineCause)},
		{name: "a history whose commit list never answers past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "GDA", stopped)
				rig.namesPullPast()
				holdUntilGivenUp(t, rig, keyed(messagesKey(parityRepo, 62)))
				return rig, "k1"
			},
			bound: githubapp.RequestTimeout, want: history(62, githubDeadlineCause)},
		{name: "the commit's pull requests never answer past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "GDB", stopped)
				holdUntilGivenUp(t, rig, keyed(pullsKey(parityRepo, unheadedCommit)))
				return rig, "k1"
			},
			bound: githubapp.RequestTimeout, want: commitPulls(unheadedCommit, githubDeadlineCause)},
		{name: "an unproven head's pull request read again never answers past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "GDC", stopped)
				rig.upload(t, parityBeforeMergeCheck)
				seedCutListHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				holdUntilGivenUp(t, rig, keyed(parityPull+" of "+parityRepo))
				return rig, "k1"
			},
			bound: githubapp.RequestTimeout, want: causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(62)}, githubDeadlineCause}},
		{name: "a read-only caller's read again of an unproven head's pull request never answers past the results read's GitHub deadline",
			caller: discoveryReadOnly,
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "GDD", stopped)
				rig.upload(t, parityBeforeMergeCheck)
				seedCutListHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				holdUntilGivenUp(t, rig, keyed(parityPull+" of "+parityRepo))
				return rig, "k1"
			},
			bound: githubapp.RequestTimeout, want: causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(62)}, githubDeadlineCause}},
		{name: "a merged pull request the merge refresh reads never answers past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "GDE", stopped)
				writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
				storeTimelessMerge(t, rig)
				holdUntilGivenUp(t, rig, keyed(parityPull+" of "+parityRepo))
				return rig, "d1"
			},
			bound: githubapp.RequestTimeout, want: causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(52)}, githubDeadlineCause}},
		{name: "the repository's default branch never answers past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := unheaded(t, "GDF", stopped)
				holdUntilGivenUp(t, rig, keyed(parityRepository+" of "+parityRepo))
				return rig, "k1"
			},
			bound: githubapp.RequestTimeout, want: causeWant{dependencyDefaultBranch, map[string]any{"repo": parityRepo}, githubDeadlineCause}},
		{name: "the branch compare never answers past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "GDG", stopped)
				holdUntilGivenUp(t, rig, compares("main"))
				return rig, "d1"
			},
			bound: githubapp.RequestTimeout,
			want:  causeWant{dependencyOnBranch, map[string]any{"repo": parityRepo, "branch": "main", "commit": diagnosticsOnMain}, githubDeadlineCause}},
		{name: "whether the commit holds the issue's merge never answers past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := onMain(t, "GDH", stopped)
				writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
				holdUntilGivenUp(t, rig, compares(diagnosticsOnMain))
				return rig, "d1"
			},
			bound: githubapp.RequestTimeout,
			want:  causeWant{dependencyHolds, map[string]any{"repo": parityRepo, "commit": diagnosticsOnMain, "merge": mergeCommit}, githubDeadlineCause}},
		{name: "the head's check runs never answer past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "GDI", legacyServing(stopped))
				rig.upload(t, ciCheckBlock("c1", ciCheckKept))
				storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
				holdUntilGivenUp(t, rig, keyed(parityCheckRuns+" of "+parityRepo))
				return rig, "c1"
			},
			bound: ciReadDeadline, want: causeWant{dependencyCheckRuns, map[string]any{"repo": parityRepo, "commit": headCommit}, githubDeadlineCause}},
		{name: "the installation token the check runs' read waits on is never minted past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "GDJ", legacyServing(stopped))
				rig.upload(t, ciCheckBlock("c1", ciCheckKept))
				storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
				holdUntilGivenUp(t, rig, mints)
				return rig, "c1"
			},
			bound: ciReadDeadline, want: causeWant{dependencyCheckRuns, map[string]any{"repo": parityRepo, "commit": headCommit}, githubDeadlineCause}},
		{name: "the installation token the repository's read waits on is never minted past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "GDL", stopped)
				answerWith(rig, briefToken(), mints)
				rig.upload(t, parityBeforeMergeCheck)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				holdUntilGivenUp(t, rig, mints)
				return rig, "k1"
			},
			bound: githubapp.RequestTimeout, want: causeWant{dependencyDefaultBranch, map[string]any{"repo": parityRepo}, githubDeadlineCause}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			caller := row.caller
			if caller.token == "" {
				caller = discoveryWriter
			}
			var rig *diagnosticsRig
			var check string
			var earlier *earlierWant
			if row.plantEarlier != nil {
				var named earlierWant
				rig, check, named = row.plantEarlier(t)
				earlier = &named
			} else {
				rig, check = row.plant(t)
			}
			began := time.Now()
			read, logID, lines := rig.readLogged(t, caller, "the read of "+row.name)
			if row.bound > 0 {
				if took := time.Since(began); took >= row.bound {
					t.Errorf("the read answered %s after it began, not before %s, the bound its dependency fails at without the results read's GitHub deadline (%s)",
						took.Round(time.Millisecond), row.bound, stoppedDeadline)
				}
				wantReadFailed(t, read, check)
			} else {
				wantNotKnown(t, read, check)
			}
			want := row.want
			if want.dependency == dependencyIssueHeads || want.dependency == dependencyIssueRepository ||
				want.dependency == dependencyIssueMerges || want.dependency == dependencyLinkedRepositories {
				want.fields["issue"] = rig.issue
			}
			if earlier == nil {
				wantCause(t, lines, logID, want)
				return
			}
			if logID == earlier.id {
				t.Fatalf("the read and the earlier read it rests on name one log_id %s, want one each", logID)
			}
			wantEarlier(t, lines, logID, want, *earlier)
		})
	}
	t.Run("two reads at once of two issues each name their own cause under their own log_id", func(t *testing.T) {
		t.Parallel()
		twoReadsAtOnce(t, appKey)
	})
	t.Run("a read GitHub answers before the results read's GitHub deadline meets no stop", func(t *testing.T) {
		t.Parallel()
		rig := onMain(t, "GDK", stopped)
		read, logID, lines := rig.readLogged(t, discoveryWriter, "the read GitHub answers in time")
		if stands := checkOf(t, read, "d1").PassStands; stands.Answer != model.PassStandsYes {
			t.Errorf("d1's pass stands %s, want yes: GitHub answered each read of it before the deadline", passText(stands))
		}
		for _, line := range lines {
			if text, _ := line["error"].(string); line["log_id"] == logID && strings.Contains(text, githubDeadlineCause) {
				t.Errorf("the read wrote a line naming the deadline's cause: %v", line)
			}
		}
	})
	t.Run("the recheck after another request's completion names each read's own history read", func(t *testing.T) {
		t.Parallel()
		recheckAfterAnotherCompletion(t, appKey)
	})
}

// TestARecordedResultsReadThroughEndsAtItsGitHubDeadline: a result recorded at a commit that heads
// no pull request Dispatch holds reads GitHub through for that commit's pull requests
// (readThroughPullRequests), and GitHub never answers that read, on a server whose GitHub client
// keeps production's bound of one call and whose GitHub deadline is stoppedDeadline, as the rows of
// TestEachNotKnownAnswerNamesItsCause in which GitHub never answers one route. The deadline cuts
// the one try in flight and no other starts, so the record answers before that bound, where three
// tries would hold it past the client's.
func TestARecordedResultsReadThroughEndsAtItsGitHubDeadline(t *testing.T) {
	t.Parallel()
	rig := newDiagnosticsRig(t, fixtureAppPEM(t), "GDM", func(options *testServerOptions) {
		options.githubRequestTimeout, options.resultsGitHubDeadline = githubapp.RequestTimeout, stoppedDeadline
	})
	rig.upload(t, parityBeforeMergeCheck)
	pulls := pullsKey(parityRepo, unheadedCommit)
	holdUntilGivenUp(t, rig, func(_ *http.Request, key string) bool { return key == pulls })
	began := time.Now()
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	if took := time.Since(began); took >= githubapp.RequestTimeout {
		t.Errorf("the record answered %s after it began, not before %s, one try's bound of the commit's pull requests, "+
			"which the read-through's GitHub deadline (%s) comes before", took.Round(time.Millisecond), githubapp.RequestTimeout, stoppedDeadline)
	}
	if asked := rig.github.snapshot()[pulls]; asked != 1 {
		t.Errorf("the read-through asked GitHub for the commit's pull requests %d times, want 1: no try starts past its deadline", asked)
	}
}

// recheckAfterAnotherCompletion: read B, a writer's, has fetched the pull requests GitHub names for
// its result commit, pull request 62 with its history read failing, and waits before the stored
// heads when read A, a writer's, joins B's fetch (commitPullFlights), stores B's answer with its
// attribution incomplete and completes its claim. A asks GitHub nothing, and its line names B's
// read, B's log_id, the moment B's fetch landed and B's history error. B, refused the claim, reads
// the stored heads again for that completion and finds the row incomplete under its own stamp: its
// line names its own history read of 62, not itself as an earlier read.
func recheckAfterAnotherCompletion(t *testing.T, appKey string) {
	rig := newDiagnosticsRig(t, appKey, "CEL", nil)
	rig.upload(t, siblingChecks)
	storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
	rig.record(t, passAtHead, "k1", "pass", headCommit)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.namesUnattributedPull()
	rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
	gates := newRaceGates(t)
	bReading := gates.hold(raceReadingThrough, raceB)
	gates.install(rig.served)
	asked := make(chan struct{}, 4)
	rig.github.holds(func(_ http.ResponseWriter, _ *http.Request, key string) bool {
		if key == pullsKey(parityRepo, unheadedCommit) {
			asked <- struct{}{}
		}
		return false
	})
	fetched := make(chan struct{}, 4)
	rig.served.resultsFetched = func(string, string) { fetched <- struct{}{} }
	mark, bAt := rig.logged.Len(), rig.clock.now()
	bAnswer := rig.start(t, raceRead(t.Context(), raceB), discoveryWriter)
	testwait.Receive(t, "B's ask of the commit's pull requests", asked)
	testwait.Receive(t, "B to reach the stored-heads check of the commit", bReading.arrived)
	testwait.Receive(t, "B's fetch of the commit's pull requests to return", fetched)
	aMark, before := rig.logged.Len(), rig.github.snapshot()
	rig.finish(t, testwait.Receive(t, "A's answer", rig.start(t, raceRead(t.Context(), raceA), discoveryWriter)), discoveryWriter, "A's read")
	aAsked := rig.github.since(before)
	aLines := logtest.JSONLines(t, rig.logged.String()[aMark:])
	aID := rig.logID(t, aLines)
	bReading.open()
	read := rig.finish(t, testwait.Receive(t, "B's answer", bAnswer), discoveryWriter, "B's read")
	awaitBackgroundWrites(t, rig.served)
	lines := logtest.JSONLines(t, rig.logged.String()[mark:])
	bID := rig.logID(t, lines)
	if bID == aID {
		t.Fatalf("A and B name one log_id %s, want one each", aID)
	}
	wantAsked(t, aAsked, pullsKey(parityRepo, unheadedCommit), 0)
	wantAsked(t, aAsked, messagesKey(parityRepo, 62), 0)
	history := causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(62)}, ""}
	wantEarlier(t, aLines, aID, history, earlierAt(bID, bAt, "500"))
	wantNotKnown(t, read, "k1")
	wantCause(t, lines, bID, causeWant{history.dependency, history.fields, "500"})
	for _, line := range causeLines(lines, bID, history) {
		if line["earlier_log_id"] == bID {
			t.Errorf("B's line names B's own read as an earlier read's: %v", line)
		}
	}
}

// TestAStoredIncompleteRowNamesTheReadThatLeftIt runs two Dispatches on one database. The first's
// read, a writer's, stores the pull request GitHub names for a result commit with its attribution
// incomplete, its history read failing, and records its answer for every process. The second's
// read, held off GitHub by that record, finds the stored row incomplete and reads the result not
// known: its line names the first's read, by its log_id, the moment it read at and its history
// error, which the first's own line names under that log_id.
func TestAStoredIncompleteRowNamesTheReadThatLeftIt(t *testing.T) {
	t.Parallel()
	first := newDiagnosticsRig(t, fixtureAppPEM(t), "CEM", nil)
	first.upload(t, siblingChecks)
	storeParityHead(t, first.stack.rig.database, 41, headCommit, first.issue, first.clock.now().Add(-time.Hour))
	first.record(t, passAtHead, "k1", "pass", headCommit)
	first.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	first.namesUnattributedPull()
	first.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
	aAt := first.clock.now()
	_, aID, aLines := first.readLogged(t, discoveryWriter, "the first Dispatch's read")
	wantCause(t, aLines, aID, causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(62)}, "500"})
	awaitBackgroundWrites(t, first.served)

	second := first.beside(t)
	first.clock.advance(time.Minute)
	read, bID, bLines := second.readLogged(t, discoveryWriter, "the second Dispatch's read")
	wantNotKnown(t, read, "k1")
	wantEarlier(t, bLines, bID, causeWant{dependencyStoredHeads, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "incomplete"},
		earlierAt(aID, aAt, "PR #62"))
	if asked := second.github.snapshot()[pullsKey(parityRepo, unheadedCommit)]; asked != 0 {
		t.Errorf("the second Dispatch asked GitHub for the pull requests of the commit %d times, want none: the first's record holds it off", asked)
	}
}

// unreadRunsCommit is the head of the subject whose check runs GitHub fails to answer
// (TestANotKnownSubjectsCheckRunFailureWritesItsCause).
const unreadRunsCommit = "cbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcb"

// TestANotKnownSubjectsCheckRunFailureWritesItsCause: a check compares with two open heads of the
// issue, and its pass reads no from pull request 42 at headCommit while the other subject reads not
// known. The read writes the cause of that subject all the same. c1, a check CI proves, reads no
// from 42's failed run, and GitHub answers the check runs of pull request 41, at unreadRunsCommit,
// 500, so 41 reads unknown with its CI unread: the line names 41's check runs. k1, a check no CI
// proves, reads no from its fail at 42, and pull request 62, open at unheadedCommit, where k1 holds
// no result, is credited by a commit trailer no whole read proved and its read again answers 500, so
// 62 reads unknown for read_failed: the line names the read again of 62. The control is a subject
// that reads unknown for pass_and_fail, which rests on no read that failed: where k1 holds a pass
// and a fail at 62's head beside its fail at 42 and the issue's resolve fails, a cause k1 meets, k1
// reads no and the read writes no cause line.
func TestANotKnownSubjectsCheckRunFailureWritesItsCause(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	failed := fmt.Sprintf("pull request 42 at %.7s", headCommit)
	t.Run("a subject whose check runs answer 500", func(t *testing.T) {
		t.Parallel()
		rig := newDiagnosticsRig(t, appKey, "NSA", legacyServing(nil))
		rig.upload(t, ciCheckBlock("c1", ciCheckKept))
		storeParityHead(t, rig.stack.rig.database, 42, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
		storeParityHead(t, rig.stack.rig.database, 41, unreadRunsCommit, rig.issue, rig.clock.now().Add(-time.Hour))
		rig.stack.github.listsRuns(headCommit, completedRun(1, ciCheckRun, "failure"))
		rig.github.holds(func(w http.ResponseWriter, r *http.Request, key string) bool {
			if key != parityCheckRuns+" of "+parityRepo || r.PathValue("sha") != unreadRunsCommit {
				return false
			}
			discoveryServerError.write(w)
			return true
		})
		read, logID, lines := rig.readLogged(t, discoveryWriter, "the read whose second subject's check runs answer 500")
		wantPass(t, read, "c1", model.PassStandsNo, failed+": no (fail)",
			fmt.Sprintf("pull request 41 at %.7s: unknown (read_failed)", unreadRunsCommit))
		wantCause(t, lines, logID, causeWant{dependencyCheckRuns, map[string]any{"repo": parityRepo, "commit": unreadRunsCommit}, "500"})
	})
	t.Run("an unproven subject with no result at its head", func(t *testing.T) {
		t.Parallel()
		rig := newDiagnosticsRig(t, appKey, "NSB", nil)
		rig.upload(t, parityBeforeMergeCheck)
		storeParityHead(t, rig.stack.rig.database, 42, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
		rig.record(t, "k1's fail at 42's head", "k1", "fail", headCommit)
		storeUnprovenHead(t, rig.stack.rig.database, parityRepo, 62, "open", unheadedCommit, rig.issue)
		rig.github.answer(parityPull+" of "+parityRepo, discoveryServerError)
		read, logID, lines := rig.readLogged(t, discoveryWriter, "the read whose second subject stays unproven")
		wantPass(t, read, "k1", model.PassStandsNo, failed+": no (fail)",
			fmt.Sprintf("pull request 62 at %.7s: unknown (read_failed)", unheadedCommit))
		wantCause(t, lines, logID, causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(62)}, "500"})
	})
	t.Run("control: a subject unknown for pass_and_fail", func(t *testing.T) {
		t.Parallel()
		rig := newDiagnosticsRig(t, appKey, "NSC", nil)
		rig.upload(t, parityBeforeMergeCheck)
		storeParityHead(t, rig.stack.rig.database, 42, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
		storeParityHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue, rig.clock.now().Add(-time.Hour))
		rig.record(t, "k1's fail at 42's head", "k1", "fail", headCommit)
		rig.record(t, "k1's pass at 62's head", "k1", "pass", unheadedCommit)
		rig.record(t, "k1's fail at 62's head", "k1", "fail", unheadedCommit)
		loopParentChain(t, rig)
		read, logID, lines := rig.readLogged(t, discoveryWriter, "the read whose second subject holds a pass and a fail")
		wantPass(t, read, "k1", model.PassStandsNo, failed+": no (fail)",
			fmt.Sprintf("pull request 62 at %.7s: unknown (%s)", unheadedCommit, model.PassStandsReasonPassAndFail))
		for _, line := range lines {
			if line["msg"] == resultsCauseMessage && line["log_id"] == logID {
				t.Errorf("the read writes a cause line though no answer of k1 rests on a read that failed: %v", line)
			}
		}
		body, reader, err := rig.served.readIssueChecks(t.Context(), rig.issue, noCommitNamed, nil, nil, nil)
		if err != nil || len(body.Checks) != 1 {
			t.Fatalf("read the issue's checks again: %+v, %v", body.Checks, err)
		}
		met := reader.capture(func() { reader.answer(t.Context(), &body.Checks[0]) })
		resolve := causeKey{dependency: dependencyIssueRepository, issue: rig.issue}
		if !slices.ContainsFunc(met, func(cause readCause) bool { return cause.key == resolve }) {
			t.Errorf("setup: k1's answer met %+v, want the failed resolve of %s among them", met, rig.issue)
		}
	})
}

// twoReadsAtOnce: two reads of two issues of one Dispatch, under way at once, each with a failed
// discovery of its own commit, get two log_ids, and each read's cause is named under its own
// log_id and under no other.
func twoReadsAtOnce(t *testing.T, appKey string) {
	first := newDiagnosticsRig(t, appKey, "CEF", nil)
	first.upload(t, parityBeforeMergeCheck)
	first.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	second := first.another(t, "CEG", parityBeforeMergeCheck)
	second.record(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
	// Each discovery waits at GitHub until the other has arrived, so the two reads are under way
	// at once, and then fails: 502 for the first issue's commit, 500 for the second's.
	arrived := map[string]chan struct{}{unheadedCommit: make(chan struct{}), secondUnheadedCommit: make(chan struct{})}
	failures := map[string]discoveryAnswer{unheadedCommit: discoveryBadGateway, secondUnheadedCommit: discoveryServerError}
	other := map[string]string{unheadedCommit: secondUnheadedCommit, secondUnheadedCommit: unheadedCommit}
	var once [2]bool
	first.github.holds(func(w http.ResponseWriter, r *http.Request, key string) bool {
		sha := r.PathValue("sha")
		if key != pullsKey(parityRepo, sha) || arrived[sha] == nil {
			return false
		}
		index := slices.Index([]string{unheadedCommit, secondUnheadedCommit}, sha)
		first.github.mu.Lock()
		if !once[index] {
			once[index] = true
			close(arrived[sha])
		}
		first.github.mu.Unlock()
		select {
		case <-arrived[other[sha]]:
		case <-r.Context().Done():
			return true
		}
		failures[sha].write(w)
		return true
	})
	mark := first.logged.Len()
	reads := []<-chan *httptest.ResponseRecorder{first.start(t, t.Context(), discoveryWriter), second.start(t, t.Context(), discoveryWriter)}
	for index, rig := range []*diagnosticsRig{first, second} {
		rig.finish(t, testwait.Receive(t, "a read of the two", reads[index]), discoveryWriter, "a read of the two")
	}
	awaitBackgroundWrites(t, first.served)
	lines := logtest.JSONLines(t, first.logged.String()[mark:])
	firstID, secondID := first.logID(t, lines), second.logID(t, lines)
	if firstID == secondID {
		t.Fatalf("the two reads name one log_id %s, want one each", firstID)
	}
	firstCause := causeWant{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "502"}
	secondCause := causeWant{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": secondUnheadedCommit}, "500"}
	wantCause(t, lines, firstID, firstCause)
	wantCause(t, lines, secondID, secondCause)
	if crossed := causeLines(lines, secondID, firstCause); len(crossed) > 0 {
		t.Errorf("the second read's log_id %s names the first read's cause: %v", secondID, crossed)
	}
	if crossed := causeLines(lines, firstID, secondCause); len(crossed) > 0 {
		t.Errorf("the first read's log_id %s names the second read's cause: %v", firstID, crossed)
	}
}
