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

type causeWant struct {
	dependency string
	fields     map[string]any
	errorPart  string
}

type earlierWant struct {
	id        string
	from, to  time.Time
	errorPart string
}

func earlierAt(id string, at time.Time, errorPart string) earlierWant {
	return earlierWant{id: id, from: at, to: at, errorPart: errorPart}
}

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

type diagnosticsRig struct {
	*discoveryRig
	logged *logtest.Buffer
}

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

func legacyServing(configure func(*testServerOptions)) func(*testServerOptions) {
	return func(options *testServerOptions) {
		options.stagedCI = true
		if configure != nil {
			configure(options)
		}
	}
}

func (r *diagnosticsRig) another(t *testing.T, project, verification string) *diagnosticsRig {
	t.Helper()
	other := *r.discoveryRig
	other.issue = issueInRepository(t, r.stack.rig.handler, project, parityRepo, "Other work whose commits GitHub is asked about").Key
	other.upload(t, verification)
	return &diagnosticsRig{discoveryRig: &other, logged: r.logged}
}

func (r *diagnosticsRig) readLogged(t *testing.T, caller discoveryCaller, what string) (issueResults, string, []map[string]any) {
	t.Helper()
	mark := r.logged.Len()
	read, _ := r.read(t, caller, what)
	lines := logtest.JSONLines(t, r.logged.String()[mark:])
	return read, r.logID(t, lines), lines
}

func (r *diagnosticsRig) readEarlier(t *testing.T, caller discoveryCaller, what string) (string, time.Time) {
	t.Helper()
	at := r.clock.now()
	_, id, _ := r.readLogged(t, caller, what)
	return id, at
}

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

func wantCauseOnceFor(t *testing.T, lines []map[string]any, logID string, want causeWant, checks ...string) {
	t.Helper()
	found := causeLines(lines, logID, want)
	if len(found) != 1 {
		t.Errorf("%d lines at Info or above name log_id %s, the dependency %q, %v and an error holding %q, want one; they are:\n%v",
			len(found), logID, want.dependency, want.fields, want.errorPart, found)
		return
	}
	listed, _ := found[0]["checks"].([]any)
	named := make([]string, len(listed))
	for index, check := range listed {
		named[index] = fmt.Sprint(check)
	}
	slices.Sort(named)
	slices.Sort(checks)
	if !slices.Equal(named, checks) {
		t.Errorf("the line of the dependency %q whose error holds %q names the checks %q, want %q", want.dependency, want.errorPart, named, checks)
	}
}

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

func answerWith(rig *diagnosticsRig, answer discoveryAnswer, matches func(r *http.Request, key string) bool) {
	rig.github.holds(func(w http.ResponseWriter, r *http.Request, key string) bool {
		if !matches(r, key) {
			return false
		}
		answer.write(w)
		return true
	})
}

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

var discoveryTooMany = discoveryAnswer{
	status: http.StatusTooManyRequests,
	header: map[string]string{"Retry-After": "60"},
	body:   `{"message":"You have exceeded a secondary rate limit."}`,
}

const diagnosticsTimeout = 2 * time.Second

var githubDeadlineCause = errResultsGitHubDeadline.Error()

const stoppedDeadline = 4 * time.Second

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

func briefToken() discoveryAnswer {
	return discoveryAnswer{status: http.StatusCreated,
		body: fmt.Sprintf(`{"token":"ghs_brief","expires_at":%q}`, time.Now().Add(time.Minute).Format(time.RFC3339))}
}

func mints(_ *http.Request, key string) bool { return strings.HasPrefix(key, parityToken) }

const diagnosticsOnMain = "cacacacacacacacacacacacacacacacacacacaca"

type notKnownRow struct {
	name         string
	caller       discoveryCaller
	plant        func(t *testing.T) (*diagnosticsRig, string)
	plantEarlier func(t *testing.T) (*diagnosticsRig, string, earlierWant)
	want         causeWant
	bound        time.Duration
}

func readNotKnownRows(t *testing.T, rows []notKnownRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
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
}

func newUnheadedRig(t *testing.T, appKey, project string, configure func(*testServerOptions)) *diagnosticsRig {
	t.Helper()
	rig := newDiagnosticsRig(t, appKey, project, configure)
	rig.upload(t, siblingChecks)
	storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
	rig.record(t, passAtHead, "k1", "pass", headCommit)
	rig.record(t, failAtHead, "k3", "fail", headCommit)
	rig.recordUnheaded(t)
	return rig
}

func newOnMainRig(t *testing.T, appKey, project string, configure func(*testServerOptions)) *diagnosticsRig {
	t.Helper()
	rig := newDiagnosticsRig(t, appKey, project, configure)
	rig.upload(t, parityDefaultBranchCheck)
	rig.stack.github.answersCompare(func(string, string) (int, string) { return http.StatusOK, "behind" })
	rig.record(t, "d1's pass on main", "d1", "pass", diagnosticsOnMain)
	return rig
}

func withDiagnosticsTimeout(options *testServerOptions) {
	options.githubRequestTimeout = diagnosticsTimeout
}

func withStoppedDeadline(options *testServerOptions) {
	options.githubRequestTimeout, options.resultsGitHubDeadline = githubapp.RequestTimeout, stoppedDeadline
}

func comparesBase(base string) func(*http.Request, string) bool {
	return func(r *http.Request, key string) bool {
		side, _ := compareSides(r)
		return key == parityCompare+" of "+parityRepo && side == base
	}
}

func keyIs(want string) func(*http.Request, string) bool {
	return func(_ *http.Request, key string) bool { return key == want }
}

func commitPullsCause(sha, errorPart string) causeWant {
	return causeWant{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": sha}, errorPart}
}

func historyCause(number int, errorPart string) causeWant {
	return causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(number)}, errorPart}
}

// TestANotKnownAnswerNamesTheFailedReadOfItsRepository plants, for each producer of a not-known
// answer in the read of the repository's default branch, its failure, and asserts that the read
// answers not known and writes the cause's line at Info or above under its request line's log_id,
// naming the dependency, the repository and the commit, number or branch it was read for, and the
// error.
func TestANotKnownAnswerNamesTheFailedReadOfItsRepository(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "the discovery's read of the repository answers 500",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "CDA", nil)
				rig.github.answer(parityRepository+" of "+parityRepo, discoveryServerError)
				return rig, "k1"
			},
			want: causeWant{dependencyDefaultBranch, map[string]any{"repo": parityRepo}, "500"}},
		{name: "the discovery's read of the repository answers a rate limit",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "CDB", nil)
				rig.github.answer(parityRepository+" of "+parityRepo, discoveryRateLimited)
				return rig, "k1"
			},
			want: causeWant{dependencyDefaultBranch, map[string]any{"repo": parityRepo}, "rate-limited"}},
		{name: "a check that names no basis, whose repository's read answers 500",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "CDR", nil)
				rig.upload(t, parityBeforeMergeCheck)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				rig.github.answer(parityRepository+" of "+parityRepo, discoveryServerError)
				return rig, "k1"
			},
			want: causeWant{dependencyDefaultBranch, map[string]any{"repo": parityRepo}, "500"}},
		{name: "the repository's default branch an earlier read found the App cannot read",
			plantEarlier: func(t *testing.T) (*diagnosticsRig, string, earlierWant) {
				rig := newUnheadedRig(t, appKey, "CEH", nil)
				rig.github.answer(parityRepository+" of "+parityRepo, discoveryRefused)
				id, at := rig.readEarlier(t, discoveryWriter, "the writer's read the App is refused the repository in")
				rig.clock.advance(time.Minute)
				return rig, "k1", earlierAt(id, at, "cannot read")
			},
			want: causeWant{dependencyDefaultBranch, map[string]any{"repo": parityRepo}, "earlier read"}},
	})
}

func TestANotKnownAnswerNamesTheFailedReadOfItsIssue(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "the read of the issue's pull request heads fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "CDN", nil)
				failRead(rig, dependencyIssueHeads)
				return rig, "k1"
			},
			want: causeWant{dependencyIssueHeads, map[string]any{}, "canceled"}},
		{name: "the resolve of the issue's repository fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "CDQ", nil)
				loopParentChain(t, rig)
				return rig, "k1"
			},
			want: causeWant{dependencyIssueRepository, map[string]any{}, "deeper than"}},
		{name: "the read of the issue's merges fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newOnMainRig(t, appKey, "CDS", nil)
				failRead(rig, dependencyIssueMerges)
				return rig, "d1"
			},
			want: causeWant{dependencyIssueMerges, map[string]any{"repo": parityRepo}, "canceled"}},
		{name: "the read of the repositories the issue links fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newOnMainRig(t, appKey, "CDT", nil)
				failRead(rig, dependencyLinkedRepositories)
				return rig, "d1"
			},
			want: causeWant{dependencyLinkedRepositories, map[string]any{}, "canceled"}},
	})
}

func TestANotKnownAnswerNamesTheFailedReadOrStoreOfItsCommitsHeads(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "the read of the heads stored at the commit fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "CDC", nil)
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
				mark, from := rig.logged.Len(), time.Now()
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				earlier := earlierWant{id: rig.logID(t, logtest.JSONLines(t, rig.logged.String()[mark:])), from: from, to: time.Now(), errorPart: "PR #62"}
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("[]"))
				rig.clock.advance(time.Minute)
				return rig, "k1", earlier
			},
			want: causeWant{dependencyStoredHeads, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "incomplete"}},
		{name: "the store of the commit's pull requests fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "CDM", nil)
				rig.namesPullPast()
				rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
				refuseHeadWrites(t, rig.stack.rig.database, 62)
				return rig, "k1"
			},
			want: causeWant{dependencyStore, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "refuses the write"}},
	})
}

func TestANotKnownAnswerNamesTheFailedAskOfItsCommitsPullRequests(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "the commit's pull requests answer 502 at every try",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "CDF", nil)
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
				return rig, "k1"
			},
			want: commitPullsCause(unheadedCommit, "502")},
		{name: "the commit's pull requests answer a rate limit",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "CDG", nil)
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryTooMany)
				return rig, "k1"
			},
			want: commitPullsCause(unheadedCommit, "rate-limited")},
		{name: "a read-only caller's own ask of the commit's pull requests answers 502",
			caller: discoveryReadOnly,
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "CDL", nil)
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
				return rig, "k1"
			},
			want: commitPullsCause(unheadedCommit, "502")},
	})
}

func TestANotKnownAnswerNamesTheReadThatMetItsCause(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "a read inside another request's failed claim",
			plantEarlier: func(t *testing.T) (*diagnosticsRig, string, earlierWant) {
				rig := newUnheadedRig(t, appKey, "CDE", nil)
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
				id, at := rig.readEarlier(t, discoveryWriter, "the writer's read whose discovery fails the claim")
				rig.clock.advance(time.Minute)
				return rig, "k1", earlierAt(id, at, "502")
			},
			want: commitPullsCause(unheadedCommit, "claim")},
		{name: "a read inside the claim another request's history read behind a head past the commit failed",
			plantEarlier: func(t *testing.T) (*diagnosticsRig, string, earlierWant) {
				rig := newUnheadedRig(t, appKey, "CEJ", nil)
				rig.namesPullPast()
				rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
				id, at := rig.readEarlier(t, discoveryWriter, "the writer's read whose history read behind the head past the commit fails the claim")
				rig.clock.advance(time.Minute)
				return rig, "k1", earlierAt(id, at, "PR #62")
			},
			want: commitPullsCause(unheadedCommit, "claim")},
	})
	t.Run("two reads at once of two issues each name their own cause under their own log_id", func(t *testing.T) {
		twoReadsAtOnce(t, appKey)
	})
	t.Run("the recheck after another request's completion names each read's own history read", func(t *testing.T) {
		recheckAfterAnotherCompletion(t, appKey)
	})
}

func TestANotKnownAnswerNamesTheFailedHistoryReadOfAPullRequest(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "a pull request's history answers 502 at every try",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "CDI", nil)
				rig.namesUnattributedPull()
				rig.answersLongHistory(func(i int) string { return fmt.Sprintf("step %d", i) }, &discoveryBadGateway)
				return rig, "k1"
			},
			want: historyCause(62, "502")},
		{name: "a pull request headed past the commit whose commit list answers 500",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "CDK", nil)
				rig.namesPullPast()
				rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
				return rig, "k1"
			},
			want: historyCause(62, "500")},
		{name: "a pull request headed past the commit whose history GitHub counts at its cap",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "CEM", nil)
				rig.namesPullPast()
				answersCappedHistory(rig.discoveryRig, pastHeadCommit)
				return rig, "k1"
			},
			want: historyCause(62, "cap of 10000")},
		{name: "an unproven head whose history read again answers 502",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "CDO", nil)
				rig.upload(t, parityBeforeMergeCheck)
				seedCutListHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				rig.answersLongHistory(func(i int) string { return fmt.Sprintf("step %d", i) }, &discoveryBadGateway)
				return rig, "k1"
			},
			want: historyCause(62, "502")},
	})
}

func TestANotKnownAnswerNamesThePullRequestReadThatTimedOut(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "the commit's pull requests time out",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "CDH", withDiagnosticsTimeout)
				holdUntilGivenUp(t, rig, keyIs(pullsKey(parityRepo, unheadedCommit)))
				return rig, "k1"
			},
			want: commitPullsCause(unheadedCommit, "deadline exceeded")},
		{name: "a pull request's history times out",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "CDJ", withDiagnosticsTimeout)
				rig.namesUnattributedPull()
				rig.answersLongHistory(func(i int) string { return fmt.Sprintf("step %d", i) }, nil)
				holdUntilGivenUp(t, rig, func(_ *http.Request, key string) bool { return key == parityCompare+" of "+parityRepo })
				return rig, "k1"
			},
			want: historyCause(62, "deadline exceeded")},
	})
}

func TestANotKnownAnswerNamesTheBranchOrCheckRunsReadThatTimedOut(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "the branch compare times out",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newOnMainRig(t, appKey, "CEA", withDiagnosticsTimeout)
				holdUntilGivenUp(t, rig, comparesBase("main"))
				return rig, "d1"
			},
			want: causeWant{dependencyOnBranch, map[string]any{"repo": parityRepo, "branch": "main", "commit": diagnosticsOnMain}, "deadline exceeded"}},
		{name: "the head's check runs time out",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "CEC", legacyServing(withDiagnosticsTimeout))
				rig.upload(t, ciCheckBlock("c1", ciCheckKept))
				storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
				holdUntilGivenUp(t, rig, keyIs(parityCheckRuns+" of "+parityRepo))
				return rig, "c1"
			},
			want: causeWant{dependencyCheckRuns, map[string]any{"repo": parityRepo, "commit": headCommit}, "deadline exceeded"}},
	})
}

func TestANotKnownAnswerNamesTheFailedReadOfItsMerge(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "the issue's merge names no base branch",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newOnMainRig(t, appKey, "CDU", nil)
				writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "", mergeCommit)
				return rig, "d1"
			},
			want: causeWant{dependencyMergedPull, map[string]any{"repo": parityRepo, "number": float64(51)}, "base branch"}},
		{name: "the read of the landing of the branch the issue merged into fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newOnMainRig(t, appKey, "CDV", nil)
				writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "release", mergeCommit)
				failRead(rig, dependencyLanding)
				return rig, "d1"
			},
			want: causeWant{dependencyLanding, map[string]any{"repo": parityRepo, "branch": "release"}, "canceled"}},
		{name: "whether the commit holds the issue's merge answers 502",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newOnMainRig(t, appKey, "CDW", nil)
				writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
				answerWith(rig, discoveryBadGateway, comparesBase(diagnosticsOnMain))
				return rig, "d1"
			},
			want: causeWant{dependencyHolds, map[string]any{"repo": parityRepo, "commit": diagnosticsOnMain, "merge": mergeCommit}, "502"}},
		{name: "a merge time the current rule already offered, after an earlier read GitHub answered 404",
			plantEarlier: func(t *testing.T) (*diagnosticsRig, string, earlierWant) {
				rig := newOnMainRig(t, appKey, "CEK", nil)
				writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
				storeTimelessMerge(t, rig)
				rig.github.answer(parityPull+" of "+parityRepo, discoveryAnswer{status: http.StatusNotFound, body: `{"message":"Not Found"}`})
				id, at := rig.readEarlier(t, discoveryWriter, "the writer's read whose refresh of #52 GitHub answers 404")
				rig.clock.advance(time.Minute)
				return rig, "d1", earlierAt(id, at, "not found")
			},
			want: causeWant{dependencyMergedPull, map[string]any{"repo": parityRepo, "number": float64(52)}, "current rule"}},
	})
}

func TestANotKnownAnswerNamesTheFailedReadOfItsBranch(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "the branch answer read on a context that ended",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newOnMainRig(t, appKey, "CDX", nil)
				failRead(rig, dependencyOnBranch)
				return rig, "d1"
			},
			want: causeWant{dependencyOnBranch, map[string]any{"repo": parityRepo, "branch": "main", "commit": diagnosticsOnMain}, "canceled"}},
		{name: "the branch compare is refused",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newOnMainRig(t, appKey, "CEI", nil)
				answerWith(rig, discoveryRefused, comparesBase("main"))
				return rig, "d1"
			},
			want: causeWant{dependencyOnBranch, map[string]any{"repo": parityRepo, "branch": "main", "commit": diagnosticsOnMain}, "cannot read the repository"}},
		{name: "the branch compare answers 502",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newOnMainRig(t, appKey, "CDY", nil)
				answerWith(rig, discoveryBadGateway, comparesBase("main"))
				return rig, "d1"
			},
			want: causeWant{dependencyOnBranch, map[string]any{"repo": parityRepo, "branch": "main", "commit": diagnosticsOnMain}, "502"}},
		{name: "the branch compare answers a rate limit",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newOnMainRig(t, appKey, "CDZ", nil)
				answerWith(rig, discoveryTooMany, comparesBase("main"))
				return rig, "d1"
			},
			want: causeWant{dependencyOnBranch, map[string]any{"repo": parityRepo, "branch": "main", "commit": diagnosticsOnMain}, "rate-limited"}},
	})
}

func TestANotKnownAnswerNamesTheFailedReadOfAPullRequestCheckRunsOrDeploys(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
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
		{name: "the head's check runs answer 500",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "CEB", legacyServing(nil))
				rig.upload(t, ciCheckBlock("c1", ciCheckKept))
				storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
				rig.github.answer(parityCheckRuns+" of "+parityRepo, discoveryServerError)
				return rig, "c1"
			},
			want: causeWant{dependencyCheckRuns, map[string]any{"repo": parityRepo, "commit": headCommit}, "500"}},
		{name: "the read of the repository's current deploys fails",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "CED", nil)
				rig.upload(t, ":::check{#live when=\"default_branch\" subject=\"production\" program=\"worker\"}\nThe worker answers.\n:::\n")
				failRead(rig, dependencyDeploys)
				return rig, "live"
			},
			want: causeWant{dependencyDeploys, map[string]any{"repo": parityRepo}, "canceled"}},
	})
}

func TestAnUnansweredReadOfAPullRequestsHistoryEndsAtTheGitHubDeadline(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "a history whose comparison pages never answer past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "CEE", withStoppedDeadline)
				rig.namesUnattributedPull()
				rig.answersLongHistory(func(i int) string { return fmt.Sprintf("step %d", i) }, nil)
				holdUntilGivenUp(t, rig, func(_ *http.Request, key string) bool { return key == parityCompare+" of "+parityRepo })
				return rig, "k1"
			},
			bound: githubapp.RequestTimeout, want: historyCause(62, githubDeadlineCause)},
		{name: "a history whose commit list never answers past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "GDA", withStoppedDeadline)
				rig.namesPullPast()
				holdUntilGivenUp(t, rig, keyIs(messagesKey(parityRepo, 62)))
				return rig, "k1"
			},
			bound: githubapp.RequestTimeout, want: historyCause(62, githubDeadlineCause)},
	})
}

func TestAnUnansweredReadOfACommitsPullRequestsOrAMergedPullRequestEndsAtTheGitHubDeadline(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "the commit's pull requests never answer past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "GDB", withStoppedDeadline)
				holdUntilGivenUp(t, rig, keyIs(pullsKey(parityRepo, unheadedCommit)))
				return rig, "k1"
			},
			bound: githubapp.RequestTimeout, want: commitPullsCause(unheadedCommit, githubDeadlineCause)},
		{name: "a merged pull request the merge refresh reads never answers past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newOnMainRig(t, appKey, "GDE", withStoppedDeadline)
				writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
				storeTimelessMerge(t, rig)
				holdUntilGivenUp(t, rig, keyIs(parityPull+" of "+parityRepo))
				return rig, "d1"
			},
			bound: githubapp.RequestTimeout, want: causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(52)}, githubDeadlineCause}},
	})
}

func TestAnUnansweredReadOfAnUnprovenHeadsPullRequestEndsAtTheGitHubDeadline(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "an unproven head's pull request read again never answers past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "GDC", withStoppedDeadline)
				rig.upload(t, parityBeforeMergeCheck)
				seedCutListHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				holdUntilGivenUp(t, rig, keyIs(parityPull+" of "+parityRepo))
				return rig, "k1"
			},
			bound: githubapp.RequestTimeout, want: causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(62)}, githubDeadlineCause}},
		{name: "a read-only caller's read again of an unproven head's pull request never answers past the results read's GitHub deadline",
			caller: discoveryReadOnly,
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "GDD", withStoppedDeadline)
				rig.upload(t, parityBeforeMergeCheck)
				seedCutListHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				holdUntilGivenUp(t, rig, keyIs(parityPull+" of "+parityRepo))
				return rig, "k1"
			},
			bound: githubapp.RequestTimeout, want: causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(62)}, githubDeadlineCause}},
	})
}

func TestAnUnansweredReadOfTheRepositoryEndsAtTheGitHubDeadline(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "the repository's default branch never answers past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newUnheadedRig(t, appKey, "GDF", withStoppedDeadline)
				holdUntilGivenUp(t, rig, keyIs(parityRepository+" of "+parityRepo))
				return rig, "k1"
			},
			bound: githubapp.RequestTimeout, want: causeWant{dependencyDefaultBranch, map[string]any{"repo": parityRepo}, githubDeadlineCause}},
		{name: "the installation token the repository's read waits on is never minted past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "GDL", withStoppedDeadline)
				answerWith(rig, briefToken(), mints)
				rig.upload(t, parityBeforeMergeCheck)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				holdUntilGivenUp(t, rig, mints)
				return rig, "k1"
			},
			bound: githubapp.RequestTimeout, want: causeWant{dependencyDefaultBranch, map[string]any{"repo": parityRepo}, githubDeadlineCause}},
	})
}

func TestAnUnansweredReadOfTheBranchEndsAtTheGitHubDeadline(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "the branch compare never answers past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newOnMainRig(t, appKey, "GDG", withStoppedDeadline)
				holdUntilGivenUp(t, rig, comparesBase("main"))
				return rig, "d1"
			},
			bound: githubapp.RequestTimeout,
			want:  causeWant{dependencyOnBranch, map[string]any{"repo": parityRepo, "branch": "main", "commit": diagnosticsOnMain}, githubDeadlineCause}},
		{name: "whether the commit holds the issue's merge never answers past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newOnMainRig(t, appKey, "GDH", withStoppedDeadline)
				writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
				holdUntilGivenUp(t, rig, comparesBase(diagnosticsOnMain))
				return rig, "d1"
			},
			bound: githubapp.RequestTimeout,
			want:  causeWant{dependencyHolds, map[string]any{"repo": parityRepo, "commit": diagnosticsOnMain, "merge": mergeCommit}, githubDeadlineCause}},
	})
	t.Run("a read GitHub answers before the results read's GitHub deadline meets no stop", func(t *testing.T) {
		rig := newOnMainRig(t, appKey, "GDK", withStoppedDeadline)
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
}

func TestAnUnansweredReadOfTheHeadsCheckRunsEndsAtTheGitHubDeadline(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	readNotKnownRows(t, []notKnownRow{
		{name: "the head's check runs never answer past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "GDI", legacyServing(withStoppedDeadline))
				rig.upload(t, ciCheckBlock("c1", ciCheckKept))
				storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
				holdUntilGivenUp(t, rig, keyIs(parityCheckRuns+" of "+parityRepo))
				return rig, "c1"
			},
			bound: ciReadDeadline, want: causeWant{dependencyCheckRuns, map[string]any{"repo": parityRepo, "commit": headCommit}, githubDeadlineCause}},
		{name: "the installation token the check runs' read waits on is never minted past the results read's GitHub deadline",
			plant: func(t *testing.T) (*diagnosticsRig, string) {
				rig := newDiagnosticsRig(t, appKey, "GDJ", legacyServing(withStoppedDeadline))
				rig.upload(t, ciCheckBlock("c1", ciCheckKept))
				storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
				holdUntilGivenUp(t, rig, mints)
				return rig, "c1"
			},
			bound: ciReadDeadline, want: causeWant{dependencyCheckRuns, map[string]any{"repo": parityRepo, "commit": headCommit}, githubDeadlineCause}},
	})
}

// TestARecordedResultsReadThroughEndsAtItsGitHubDeadline: a result recorded at a commit that heads
// no pull request Dispatch holds reads GitHub through for that commit's pull requests
// (readThroughPullRequests), and GitHub never answers that read, on a server whose GitHub client
// keeps production's bound of one call and whose GitHub deadline is stoppedDeadline, as the rows of
// the TestAnUnansweredReadOf tests, in which GitHub never answers one route. The deadline cuts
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
		records := newListenerCIRig(t)
		rig := newDiagnosticsRig(t, appKey, "NSA", legacyServing(func(options *testServerOptions) {
			options.ciRecords = records.reader
		}))
		rig.upload(t, ciCheckBlock("c1", ciCheckKept))
		storeParityHead(t, rig.stack.rig.database, 42, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
		storeParityHead(t, rig.stack.rig.database, 41, unreadRunsCommit, rig.issue, rig.clock.now().Add(-time.Hour))
		run := completedRun(1, ciCheckRun, "failure")
		rig.stack.github.listsRuns(headCommit, run)
		deliverListenerCIRuns(t, records, parityRepo, 42, headCommit, []map[string]any{run})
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
		body, reader, err := rig.served.readIssueChecks(t.Context(), rig.issue, noCommitNamed, nil, nil)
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

func twoReadsAtOnce(t *testing.T, appKey string) {
	first := newDiagnosticsRig(t, appKey, "CEF", nil)
	first.upload(t, parityBeforeMergeCheck)
	first.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	second := first.another(t, "CEG", parityBeforeMergeCheck)
	second.record(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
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
