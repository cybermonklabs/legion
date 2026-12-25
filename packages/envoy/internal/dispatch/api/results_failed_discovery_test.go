package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	unheadedCommit       = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	secondUnheadedCommit = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	linkedUnheadedCommit = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
)

const standInInstallation = 77

const (
	passAtHead     = "k1's pass at the head"
	failAtHead     = "k3's fail at the head"
	passAtUnheaded = "k1's pass at a commit no head names"
	passAtSecond   = "k1's pass at a second commit no head names"
	passAtLinked   = "k1's pass at a commit of the linked repository no head names"
	trunkAtLinked  = "k5's pass at a commit of the linked repository no head names"
)

var (
	notKnownResult = model.CommitUnknown + " (" + model.ReasonReadFailed + ")"
	notKnownPass   = model.PassStandsUnknown + " (" + model.PassStandsReasonReadFailed + ")"
)

func TestAnUnreadDefaultBranchDoesNotHideAFailedLinkedMergeDiscovery(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiscoveryRig(t, appKey, "FDAU")
		rig.upload(t, parityBeforeMergeCheck+"\n"+parityAfterMergeCheck)
		storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
		rig.linksTools(t)
		rig.github.answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)
		rig.recordLinked(t)
		writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "slice/one", mergeCommit)
		if err := delivery.RecordRepositoryRefused(t.Context(), rig.stack.rig.database.Pool, parityRepo,
			"GitHub answered 404 for the repository", "repository_read"); err != nil {
			t.Fatal(err)
		}

		read, asked := rig.read(t, caller, "the default branch is unread and discovery failed in a linked repository")
		if len(asked) != 0 {
			t.Errorf("the stored failures required GitHub calls %v, want none", asked)
		}
		comparedNothing(t, read, "m1", model.ReasonReadFailed, model.PassStandsUnknown)
		wantPass(t, read, "m1", notKnownPass)
	})
}

func TestAFailedDiscoveryReadsTheChecksThatNameTheirCIRepo(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)

	t.Run("a check CI proves whose heads the failed discovery could add to reads unknown for read_failed, its subject keeping its runs' answer, and a check whose ci_repo names another repository keeps its answer", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDC")
			rig.upload(t, ciCheckBlock("c1", ciCheckKept)+"\n"+
				ciCheckBlock("c2", ciCheckOrdinary+` ci_check="go-vet" ci_repo="`+parityRepo+`"`)+"\n"+parityBeforeMergeCheck)
			storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
			head := fmt.Sprintf("pull request 41 at %.7s", headCommit)
			rig.stack.deliversRuns(headCommit, completedRun(11, ciCheckRun, "success"), completedRun(12, "go-vet", "success"))
			rig.linksTools(t)
			rig.github.answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryServerError)
			rig.recordLinked(t)

			read, asked := rig.read(t, caller, "the read whose discovery of the linked commit fails")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 0)
			rig.wantStands(t, read, "k1", passAtLinked, notKnownResult+" of "+parityLinkedRepo)
			wantPass(t, read, "k1", notKnownPass, head+": no (no_result)")
			wantPass(t, read, "c1", notKnownPass, head+": yes")
			wantPass(t, read, "c2", model.PassStandsYes, head+": yes")
		})
	})

	t.Run("a branch check scoped by ci_repo with no known merge reads unknown for read_failed when commit-pulls exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, check, scope string
			recorded           bool
			bases              []string
			nothing            string
		}{
			{"default_branch scoped to the issue's own repository", "d1", `when="default_branch" ci_repo="` + parityRepo + `"`, true, []string{"branch main"}, ""},
			{"after_merge scoped to the issue's own repository", "m1", `when="after_merge" ci_repo="` + parityRepo + `"`, true, nil, model.ReasonReadFailed},
			{"after_merge scoped to a linked repository", "m1", `when="after_merge" ci_repo="` + parityLinkedRepo + `"`, false, nil, model.ReasonNotMerged},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig := newDiscoveryRig(t, appKey, "FDS")
					rig.linksTools(t)
					rig.upload(t, parityBeforeMergeCheck+"\n"+ciCheckBlock(row.check, ciCheckOrdinary+" "+row.scope))
					const branchPass = "the scoped branch check's pass before the missed merge"
					if row.recorded {
						if row.check == "d1" {
							storeParityBranch(t, rig.stack.rig.database, parityRepo, secondUnheadedCommit, true, rig.clock.now())
						}
						rig.record(t, branchPass, row.check, "pass", secondUnheadedCommit)
					}
					rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
					rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)

					read, asked := rig.read(t, caller, "the read whose failed discovery hides the issue's merge from a scoped check")
					wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
					wantComparedWith(t, read, row.check, row.bases...)
					if nothing := checkOf(t, read, row.check).ComparedNothing; nothing != row.nothing {
						t.Errorf("%s compares with nothing for %q, want %q", row.check, nothing, row.nothing)
					}
					if row.recorded {
						rig.wantStands(t, read, row.check, branchPass, notKnownResult)
					}
					if row.nothing == model.ReasonNotMerged {
						wantPass(t, read, row.check, "no (no_result)")
					} else {
						wantPass(t, read, row.check, notKnownPass)
					}
				})
			})
		}
	})

	t.Run("default_branch scoped to a linked repository with no known merge reads its result there unknown for read_failed naming that repository when that repository's discovery exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDLB")
			rig.upload(t, parityBeforeMergeCheck+"\n"+ciCheckBlock("d1", ciCheckOrdinary+` when="default_branch" ci_repo="`+parityLinkedRepo+`"`))
			rig.linksTools(t)
			storeParityBranch(t, rig.stack.rig.database, parityLinkedRepo, linkedUnheadedCommit, true, rig.clock.now())
			rig.github.answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)
			rig.recordOfLinked(t, linkedTrunkPass, "d1", linkedUnheadedCommit)
			rig.recordLinked(t)

			read, asked := rig.read(t, caller, "the read whose failed linked discovery may hide the issue's first merge from a check scoped to that repository")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 0)
			wantComparedWith(t, read, "d1", "branch main of "+parityLinkedRepo)
			rig.wantStands(t, read, "d1", linkedTrunkPass, notKnownResult+" of "+parityLinkedRepo)
			wantPass(t, read, "d1", notKnownPass)
		})
	})

	t.Run("default_branch scoped to the issue's own repository keeps its answer when only a linked discovery exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDO")
			rig.upload(t, parityBeforeMergeCheck+"\n"+ciCheckBlock("d1", ciCheckOrdinary+` when="default_branch" ci_repo="`+parityRepo+`"`))
			rig.linksTools(t)
			storeParityBranch(t, rig.stack.rig.database, parityRepo, secondUnheadedCommit, true, rig.clock.now())
			rig.record(t, trunkPass, "d1", "pass", secondUnheadedCommit)
			rig.github.answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)
			rig.recordLinked(t)

			read, asked := rig.read(t, caller, "the read whose only failed discovery is of the linked repository")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 0)
			wantComparedWith(t, read, "d1", "branch main")
			rig.wantStands(t, read, "d1", trunkPass, model.CommitAtBasis+" branch main")
			wantPass(t, read, "d1", model.PassStandsYes)
		})
	})

	t.Run("default_branch scoped to a linked repository keeps the check's basis spelling when the result row uses another case", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDSPELL")
			rig.upload(t, ciCheckBlock("d1", ciCheckOrdinary+` when="default_branch" ci_repo="`+parityLinkedRepo+`"`))
			rig.linksTools(t)
			const branchPass = "the scoped linked branch's pass"
			storeParityBranch(t, rig.stack.rig.database, parityLinkedRepo, linkedUnheadedCommit, true, rig.clock.now())
			rig.recordOfLinked(t, branchPass, "d1", linkedUnheadedCommit)
			rig.spellCommitRepo(t, branchPass, "Acme/Tools")

			read, _ := rig.read(t, caller, "the scoped linked branch read with a differently cased result repository")
			compared := checkOf(t, read, "d1").ComparedWith
			if len(compared) != 1 || compared[0].Repo != parityLinkedRepo {
				t.Fatalf("the scoped check's basis is %+v, want repository %s", compared, parityLinkedRepo)
			}
			rig.wantStands(t, read, "d1", branchPass, model.CommitAtBasis+" branch main of "+parityLinkedRepo)
			wantPass(t, read, "d1", model.PassStandsYes)
		})
	})
}

const (
	trunkPass       = "d1's pass at a commit of the own default branch"
	linkedTrunkPass = "d1's pass at a commit of the linked repository"
)

type discoveryCaller struct {
	who, token string
}

var (
	discoveryWriter   = discoveryCaller{who: "a writer", token: parityWriterToken}
	discoveryReadOnly = discoveryCaller{who: "a read-only caller", token: parityReadOnlyToken}
	discoveryCallers  = []discoveryCaller{discoveryWriter, discoveryReadOnly}
)

func forEachCaller(t *testing.T, row func(t *testing.T, caller discoveryCaller)) {
	t.Helper()
	for _, caller := range discoveryCallers {
		t.Run(caller.who, func(t *testing.T) {
			t.Parallel()
			row(t, caller)
		})
	}
}

type discoveryAnswer struct {
	status int
	header map[string]string
	body   string
}

func (a discoveryAnswer) write(w http.ResponseWriter) {
	for name, value := range a.header {
		w.Header().Set(name, value)
	}
	w.WriteHeader(a.status)
	fmt.Fprint(w, a.body)
}

var (
	discoveryBadGateway  = discoveryAnswer{status: http.StatusBadGateway, body: `{"message":"Bad Gateway"}`}
	discoveryServerError = discoveryAnswer{status: http.StatusInternalServerError, body: `{"message":"Internal Server Error"}`}
	discoveryRefused     = discoveryAnswer{status: http.StatusForbidden, body: `{"message":"Resource not accessible by integration"}`}
	discoveryRateLimited = discoveryAnswer{
		status: http.StatusForbidden,
		header: map[string]string{"X-RateLimit-Remaining": "0", "Retry-After": "60"},
		body:   fmt.Sprintf(`{"message":"API rate limit exceeded for installation ID %d."}`, standInInstallation),
	}
)

func discoveryAnswered(body string) discoveryAnswer {
	return discoveryAnswer{status: http.StatusOK, body: body}
}

func discoveryAnsweredJSON(body any) discoveryAnswer {
	text, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return discoveryAnswered(string(text))
}

type discoveryGitHub struct {
	mu      sync.Mutex
	asked   map[string]int
	answers map[string]discoveryAnswer
	hold    func(w http.ResponseWriter, r *http.Request, key string) bool
}

func pullsKey(repo, sha string) string {
	return "the pull requests of " + repo + " at " + sha
}

func messagesKey(repo string, number int) string {
	return fmt.Sprintf("the commit messages of %s#%d", repo, number)
}

func discoveryKey(r *http.Request, route string) string {
	repo := standInRepo(r)
	switch route {
	case parityPulls:
		return pullsKey(repo, r.PathValue("sha"))
	case parityPullCommits:
		number, _ := strconv.Atoi(r.PathValue("number"))
		return messagesKey(repo, number)
	}
	return route + " of " + repo
}

func (g *discoveryGitHub) intercept(w http.ResponseWriter, r *http.Request, route string) bool {
	for _, name := range []string{"owner", "repo"} {
		if value := r.PathValue(name); value != "" {
			r.SetPathValue(name, strings.ToLower(value))
		}
	}
	key := discoveryKey(r, route)
	g.mu.Lock()
	g.asked[key]++
	hold := g.hold
	g.mu.Unlock()
	if hold != nil && hold(w, r, key) {
		return true
	}
	g.mu.Lock()
	answer, given := g.answers[key]
	g.mu.Unlock()
	if !given {
		return false
	}
	answer.write(w)
	return true
}

func (g *discoveryGitHub) answer(key string, answer discoveryAnswer) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answers[key] = answer
}

func (g *discoveryGitHub) holds(hold func(w http.ResponseWriter, r *http.Request, key string) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold = hold
}

func (g *discoveryGitHub) snapshot() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.asked)
}

func (g *discoveryGitHub) since(before map[string]int) map[string]int {
	made := map[string]int{}
	for key, count := range g.snapshot() {
		if count > before[key] {
			made[key] = count - before[key]
		}
	}
	return made
}

type discoveryRig struct {
	identity *parityPair
	stack    *parityStack
	served   *server
	caller   *brokerCaller
	clock    *parityClock
	github   *discoveryGitHub
	issue    string
	ids      map[string]string
	names    map[string]string
}

func newDiscoveryRig(t *testing.T, appKey, project string) *discoveryRig {
	t.Helper()
	return newDiscoveryRigWith(t, appKey, project, nil)
}

func newDiscoveryRigWith(t *testing.T, appKey, project string, configure func(*testServerOptions)) *discoveryRig {
	t.Helper()
	identity := newParityIdentity(t, appKey)
	stack := identity.stackWith(t, "the row's Dispatch", parityWriterToken, configure)
	github := &discoveryGitHub{asked: map[string]int{}, answers: map[string]discoveryAnswer{}}
	stack.github.intercepts(github.intercept)
	issue := issueInRepository(t, stack.rig.handler, project, parityRepo, "Work whose commits GitHub is asked about")
	return &discoveryRig{
		identity: identity, stack: stack, served: stack.rig.served, caller: identity.caller, clock: identity.clock,
		github: github, issue: issue.Key, ids: map[string]string{}, names: map[string]string{},
	}
}

func newDiscoveryIssue(t *testing.T, appKey string, merged bool) (*discoveryRig, string) {
	t.Helper()
	rig := newDiscoveryRig(t, appKey, "FDQ")
	rig.upload(t, siblingChecks)
	head := fmt.Sprintf("pull request 41 at %.7s", headCommit)
	if merged {
		writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
		head = fmt.Sprintf("pull request 51 at %.7s", headCommit)
	} else {
		storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
	}
	rig.record(t, passAtHead, "k1", "pass", headCommit)
	rig.record(t, failAtHead, "k3", "fail", headCommit)
	return rig, head
}

func (r *discoveryRig) upload(t *testing.T, verification string) {
	t.Helper()
	uploadDocument(t, r.stack.rig.handler, "/api/v1/issues/"+r.issue, "verification.md", verification)
}

func (r *discoveryRig) record(t *testing.T, name, check, verdict, commit string) {
	t.Helper()
	var fields map[string]any
	if verdict == "fail" {
		fields = map[string]any{"failed": 1}
	}
	response := recordResult(t, r.stack.rig.handler, r.issue, resultBody(check, verdict, commit, fields))
	if response.Code != http.StatusCreated {
		t.Fatalf("record %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	id := decodeBody[recordedResult](t, response).Result.ID
	r.ids[name], r.names[id] = id, name
}

func (r *discoveryRig) recordUnheaded(t *testing.T) {
	t.Helper()
	r.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	r.record(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
}

func (r *discoveryRig) linksTools(t *testing.T) {
	t.Helper()
	r.stack.github.linksTo(parityLinked{held: []string{linkedUnheadedCommit}, states: map[int]string{7: "open"}})
	linkPullRequests(t, r.stack.rig.handler, r.issue, "https://github.com/"+parityLinkedRepo+"/pull/7")
}

func (r *discoveryRig) recordLinked(t *testing.T) {
	t.Helper()
	r.recordOfLinked(t, passAtLinked, "k1", linkedUnheadedCommit)
}

func (r *discoveryRig) recordOfLinked(t *testing.T, name, check, commit string) {
	t.Helper()
	r.record(t, name, check, "pass", commit)
	if repo := storedCommitRepo(t, r.stack.rig.database, displaymodel.CheckResult{ID: r.ids[name]}); repo == nil || *repo != parityLinkedRepo {
		t.Fatalf("%s is stored as of %v, want %s", name, repo, parityLinkedRepo)
	}
}

func (r *discoveryRig) spellCommitRepo(t *testing.T, name, repo string) {
	t.Helper()
	if _, err := r.stack.rig.database.Pool.Exec(context.Background(),
		`update check_results set commit_repo = $2 where id = $1::uuid`, r.ids[name], repo); err != nil {
		t.Fatalf("store %s as the repository of %s: %v", repo, name, err)
	}
}

func (r *discoveryRig) namesUnattributedPull() {
	r.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+parityOpenPullTitled(62, unheadedCommit, "Tidy the build")+"]"))
}

const pastHeadCommit = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"

func (r *discoveryRig) namesPullPast() {
	r.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+parityOpenPullTitled(62, pastHeadCommit, "Tidy the build")+"]"))
}

const longHistoryBase = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"

func (r *discoveryRig) answersLongHistory(message func(i int) string, compared *discoveryAnswer) {
	answersHistoryAt(r, unheadedCommit, "", message, compared)
}

func (r *discoveryRig) answersOneCommit(message string, updated time.Time) {
	r.github.answer(messagesKey(parityRepo, 62), discoveryAnsweredJSON([]map[string]any{{"sha": unheadedCommit, "commit": map[string]any{"message": message}}}))
	r.github.answer(parityPull+" of "+parityRepo, discoveryAnsweredJSON(map[string]any{
		"number": 62, "title": "Tidy the build", "body": "", "html_url": "https://github.com/" + parityRepo + "/pull/62",
		"state": "open", "merged": false, "updated_at": updated.UTC().Format(time.RFC3339), "commits": 1,
		"head": map[string]any{"ref": "legion/x", "sha": unheadedCommit, "repo": map[string]any{"full_name": parityRepo}},
		"base": map[string]any{"ref": "main", "sha": longHistoryBase, "repo": map[string]any{"full_name": parityRepo}},
	}))
}

func (r *discoveryRig) read(t *testing.T, caller discoveryCaller, what string) (issueResults, map[string]int) {
	t.Helper()
	return r.readAt(t, caller, noCommitNamed, what)
}

func (r *discoveryRig) readAt(t *testing.T, caller discoveryCaller, at, what string) (issueResults, map[string]int) {
	t.Helper()
	before := r.github.snapshot()
	response := testwait.Receive(t, what, r.startAt(t, t.Context(), caller, at))
	read := r.finish(t, response, caller, what)
	asked := r.github.since(before)
	t.Logf("%s, by %s, asked GitHub %v", what, caller.who, asked)
	return read, asked
}

func (r *discoveryRig) start(t *testing.T, ctx context.Context, caller discoveryCaller) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return r.startAt(t, ctx, caller, noCommitNamed)
}

func (r *discoveryRig) startAt(t *testing.T, ctx context.Context, caller discoveryCaller, at string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	settleAndQuiesce(t, r.stack.rig, r.stack.documentClock)
	path := "/api/v1/issues/" + r.issue + "/results"
	if at != noCommitNamed {
		path += "?at=" + at
	}
	request := r.caller.presenting(t, http.MethodGet, path, caller.token, nil).WithContext(ctx)
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		r.stack.rig.handler.ServeHTTP(answer, request)
		response <- answer
	}()
	return response
}

func (r *discoveryRig) finish(t *testing.T, response *httptest.ResponseRecorder, caller discoveryCaller, what string) issueResults {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s, by %s: status=%d body=%s", what, caller.who, response.Code, response.Body.String())
	}
	read := decodeBody[issueResults](t, response)
	t.Logf("%s, by %s, answered %s", what, caller.who, r.summary(read))
	return read
}

func (r *discoveryRig) summary(read issueResults) string {
	var checks []string
	for _, check := range read.Checks {
		bases := parityBases(check)
		slices.Sort(bases)
		results := make([]string, 0, len(check.Results))
		for _, result := range check.Results {
			name := r.names[result.ID]
			if name == "" {
				name = "a result Dispatch derived"
			}
			results = append(results, name+" "+standsText(result.CommitStands))
		}
		compared := fmt.Sprint(bases)
		if check.ComparedNothing != "" {
			compared = "nothing (" + check.ComparedNothing + ")"
		}
		checks = append(checks, fmt.Sprintf("%s compared with %s, pass_stands %s at %v: %s",
			check.BlockID, compared, passText(check.PassStands), subjectTexts(check.PassStands), strings.Join(results, "; ")))
	}
	return strings.Join(checks, " | ")
}

func (r *discoveryRig) wantStands(t *testing.T, read issueResults, check, result, want string) {
	t.Helper()
	if got := standsText(resultRead(t, read, check, r.ids[result]).CommitStands); got != want {
		t.Errorf("%s stands %q, want %q", result, got, want)
	}
}

func wantPass(t *testing.T, read issueResults, check, want string, subjects ...string) {
	t.Helper()
	stands := checkOf(t, read, check).PassStands
	if got := passText(stands); got != want {
		t.Errorf("%s answers pass_stands %q, want %q", check, got, want)
	}
	slices.Sort(subjects)
	if got := subjectTexts(stands); !slices.Equal(got, subjects) {
		t.Errorf("%s names the subjects %q, want %q", check, got, subjects)
	}
}

func wantComparedWith(t *testing.T, read issueResults, check string, want ...string) {
	t.Helper()
	if got := parityBases(checkOf(t, read, check)); !slices.Equal(got, want) {
		t.Errorf("%s compares with %q, want %q", check, got, want)
	}
}

func wantAsked(t *testing.T, asked map[string]int, key string, count int) {
	t.Helper()
	if asked[key] != count {
		t.Errorf("the read asked GitHub for %s %d times, want %d (all it asked: %v)", key, asked[key], count, asked)
	}
}

func standsText(stands *model.ResultCommitStands) string {
	if stands == nil {
		return "no answer"
	}
	text := stands.Answer
	if stands.Basis != nil {
		text += " " + parityBasisName(stands.Basis)
	}
	if stands.Reason != "" {
		text += " (" + stands.Reason + ")"
	}
	if stands.Repo != "" {
		text += " of " + stands.Repo
	}
	return text
}

func passText(stands displaymodel.CheckPassStands) string {
	if stands.Reason == "" {
		return stands.Answer
	}
	return stands.Answer + " (" + stands.Reason + ")"
}

func subjectTexts(stands displaymodel.CheckPassStands) []string {
	each := make([]string, 0, len(stands.Subjects))
	for _, subject := range stands.Subjects {
		text := parityBasisName(&subject.Basis) + ": " + subject.Answer
		if subject.Reason != "" {
			text += " (" + subject.Reason + ")"
		}
		each = append(each, text)
	}
	slices.Sort(each)
	return each
}

func (r *discoveryRig) storeHead(t *testing.T, repo string, number int, issue string, complete bool) {
	t.Helper()
	eventAt := r.clock.now()
	head := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: unheadedCommit, HeadRef: "legion/x", BaseRef: "main",
		State: "open", AttributionSource: "none", AttributionComplete: complete, Title: "Tidy the build",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &eventAt,
	}
	if issue != "" {
		head.IssueKey, head.AttributionSource = &issue, "commit_message"
	}
	if err := delivery.UpsertPullRequestHead(context.Background(), r.stack.rig.database.Pool, nil, head); err != nil {
		t.Fatalf("write the head of %s#%d: %v", repo, number, err)
	}
}

func TestARecheckFailureLeavesTheSecondCheckNotKnown(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	const failAtUnheaded = "k3's fail at a commit no head names"
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "RCK", nil)
		rig.upload(t, siblingChecks)
		recordDiagnosticKeyless(t, rig, passAtUnheaded, "k1", unheadedCommit)
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: rig.stack.rig.database})
		response := recordResult(t, handler, rig.issue, resultBody("k3", "fail", unheadedCommit, map[string]any{"failed": 1}))
		if response.Code != http.StatusCreated {
			t.Fatalf("record k3's fail: status=%d body=%s", response.Code, response.Body)
		}
		rig.ids[failAtUnheaded] = decodeBody[recordedResult](t, response).Result.ID
		rig.namesUnattributedPull()
		rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
		const writer = "the-commit-discovery-writer"
		at := rig.clock.now()
		if _, _, err := rig.served.deps.Attributor.ReadThroughCommitPulls(delivery.WithReadID(t.Context(), writer),
			rig.stack.rig.database.Pool, rig.served.deps.resultsGitHub(), rig.served.deps.Events,
			parityRepo, unheadedCommit, at); err != nil {
			t.Fatalf("store the incomplete attribution: %v", err)
		}
		read, logID, lines := rig.readLogged(t, caller, "the read of the attribution the writer left incomplete")
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
		rig.wantStands(t, read, "k3", failAtUnheaded, notKnownResult)
		history := causeWant{dependencyStoredHeads, map[string]any{"repo": parityRepo, "number": float64(62), "commit": unheadedCommit}, "incomplete"}
		wantEarlier(t, lines, logID, history, earlierAt(writer, at, "500"))
		for _, line := range causeLines(lines, logID, history) {
			if checks, _ := line["checks"].([]any); !slices.Contains(checks, any("k1")) || !slices.Contains(checks, any("k3")) {
				t.Errorf("the line of 62's history read serves the checks %v, want k1 and k3", line["checks"])
			}
		}
	})
}
