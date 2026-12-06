// check_states_route_test.go holds the settler's states to the results route's subjects
// (GET /api/v1/issues/{key}/results, pass_stands.subjects): at each open head, in each case where
// the two rules agree, the state, the reason, the roles and the CI case the settler publishes are
// the route's subject there, and where they differ, each says what it says. The route reads
// GitHub; the settler never does. So the route runs on a server of its own on the rig's database,
// whose GitHub stand-in (routeGitHub) answers what the listener's record of each head holds, while
// the settler's stand-in answers every request 500 and logs it (gitHubTrap). The rig is
// check_states_test.go's.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// routeGitHub is the GitHub the results route of these tests reads: it holds every repository
// and every commit, answers no pull request for a commit, says every comparison diverged, answers
// a pull request's state from the rig's stored row, and lists at each commit of each repository
// the check runs the test gave it, a commit it holds none of being one GitHub knows no runs of.
type routeGitHub struct {
	mu       sync.Mutex
	runs     map[string][]map[string]any
	database *store.Store
}

// set makes the check runs of sha in repo exactly runs.
func (g *routeGitHub) set(repo, sha string, runs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[strings.ToLower(repo)+"@"+sha] = runs
}

// newRouteServer is a server of the results route on the rig's database, with the rig's rename
// pairs, whose GitHub is a routeGitHub.
func newRouteServer(t *testing.T, rig *checkStatesRig) (http.Handler, *routeGitHub) {
	t.Helper()
	github := &routeGitHub{runs: map[string][]map[string]any{}, database: rig.database}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"status":"diverged"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		number, _ := strconv.Atoi(r.PathValue("number"))
		var state, head string
		err := github.database.Pool.QueryRow(r.Context(),
			`select state, head_sha from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1`, repo, number).Scan(&state, &head)
		if errors.Is(err, pgx.ErrNoRows) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		payload := map[string]any{"number": number, "state": "open", "merged": state == "merged", "head": map[string]any{"sha": head, "ref": "legion/work"},
			"base": map[string]any{"ref": "main"}}
		if state != "open" {
			payload["state"] = "closed"
		}
		body, _ := json.Marshal(payload)
		_, _ = w.Write(body)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		key := strings.ToLower(r.PathValue("owner")+"/"+r.PathValue("repo")) + "@" + r.PathValue("sha")
		github.mu.Lock()
		runs := github.runs[key]
		github.mu.Unlock()
		if page := r.URL.Query().Get("page"); page != "" && page != "1" {
			runs = nil
		}
		body, _ := json.Marshal(map[string]any{"total_count": len(runs), "check_runs": runs})
		_, _ = w.Write(body)
	})
	upstream := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	handler, _, _ := newTestServer(t, testServerOptions{
		store: rig.database, renames: rig.served.deps.Renames,
		app: &auth.AppConfig{ClientID: "Iv1.route", PEM: fixtureAppPEM(t)}, githubAPIBase: upstream,
	})
	return handler, github
}

// routeSubject is one subject of a check as the results route answers it: its repository, ""
// for the issue's own, its commit, its state and reason, its roles and its CI case.
type routeSubject struct {
	repo, head, state, reason, ciCase string
	roles                             []string
}

// routeSubjects is each subject of check in the results route's read of issue, by repository and
// commit, the issue's own repository named ownRepo.
func routeSubjects(t *testing.T, handler http.Handler, issue, check, ownRepo string) map[string]routeSubject {
	t.Helper()
	read := eachHeadRead(t, handler, issue, check, "")
	subjects := map[string]routeSubject{}
	for _, subject := range read.PassStands.Subjects {
		repo := strings.ToLower(subject.Basis.Repo)
		if repo == "" {
			repo = ownRepo
		}
		got := routeSubject{repo: repo, head: subject.Basis.Commit, state: subject.Answer, reason: subject.Reason, roles: subject.Roles}
		if len(subject.CI) > 0 && string(subject.CI) != "null" {
			var ci struct {
				Case string `json:"case"`
			}
			if err := json.Unmarshal(subject.CI, &ci); err != nil {
				t.Fatalf("decode the ci of %s at %s: %v", check, subject.Basis.Commit, err)
			}
			got.ciCase = ci.Case
		}
		subjects[repo+"@"+subject.Basis.Commit] = got
	}
	return subjects
}

// stateAt is the state, the reason, the roles and the CI case of one check at one head, as a want
// of these tests names them.
type stateAt struct {
	state, reason, ciCase string
	roles                 []string
}

func (s stateAt) String() string {
	return fmt.Sprintf("%s/%s ci_case %q roles %v", s.state, s.reason, s.ciCase, s.roles)
}

// same reports whether a and b are one state, the roles in any order.
func (s stateAt) same(other stateAt) bool {
	return s.state == other.state && s.reason == other.reason && s.ciCase == other.ciCase && sameStringSet(s.roles, other.roles)
}

// wantBoth fails the test unless the results route's subject of check at head of repo and the
// state the settler published there are both want.
func wantBoth(t *testing.T, what string, rig *checkStatesRig, route http.Handler, check, repo, head, ownRepo string, want stateAt) {
	t.Helper()
	subject, held := routeSubjects(t, route, rig.issue, check, ownRepo)[repo+"@"+head]
	if !held {
		t.Fatalf("%s: the results route names no subject of %s at %s@%.7s", what, check, repo, head)
	}
	if got := (stateAt{subject.state, subject.reason, subject.ciCase, subject.roles}); !got.same(want) {
		t.Fatalf("%s: the results route answers %s at %s@%.7s %s, want %s", what, check, repo, head, got, want)
	}
	wantPublished(t, what, rig, check, repo, head, want)
}

// wantPublished fails the test unless the state the settler published of check at head of repo
// is want.
func wantPublished(t *testing.T, what string, rig *checkStatesRig, check, repo, head string, want stateAt) {
	t.Helper()
	row, held := publishedRow(t, rig.database, rig.issue, repo, head, check)
	if !held {
		t.Fatalf("%s: the settler publishes no state of %s at %s@%.7s", what, check, repo, head)
	}
	if got := (stateAt{row.state, row.reason, row.ciCase, row.roles}); !got.same(want) {
		t.Fatalf("%s: the settler published %s at %s@%.7s %s, want %s", what, check, repo, head, got, want)
	}
}

var (
	routeYes      = stateAt{state: "yes", roles: []string{"tester"}}
	routeNoResult = stateAt{state: "no", reason: "no_result"}
)

// TestTheSettlersStateAtEachOpenHeadIsTheResultsRoutesSubjectState: at each open head the state
// the settler publishes is the results route's subject there, wherever the two rules agree, with
// the settler's stand-in for GitHub asked nothing and the route reading its own:
//
//   - checks no CI job runs, with a pass, a fail and a pass beside a fail;
//   - a pass in the issue's own repository at a commit a linked pull request of another repository
//     shares counts at both while the own pull request is open there; once it closes unmerged,
//     or pushes away from the commit, the linked head reads no for no_result (a former head is no
//     basis of an open one's result), and a fail left at the commit beside the linked repository's
//     pass is unknown for pass_and_fail there; once it merges there, its merged head stays a basis
//     and the linked head keeps yes, with nothing published at the merged head;
//   - a project whose default repository is stored under the old name of a renamed repository
//     places a pass naming no repository at the head under the new name;
//   - an issue whose parent chain loops resolves to no repository, and a pass at a head of another
//     repository counts there by its commit alone;
//   - of two blocks naming one job, the one holding a recorded fail is decided by it and the other
//     by CI;
//   - every conclusion the event's cases list, at one repository's head;
//   - two repositories at one commit, a success in one beside a failure in the other: unknown for
//     pass_and_fail at both.
//
// Where the two differ, each answers its own: a conclusion the event's cases do not list fails at
// both, the route keeping GitHub's word as its case and the settler naming it failure; and a head
// whose own run has not concluded beside another repository's result at the commit is
// TestARepositorysPassNeverCountsAtAnotherRepositorysPendingHead's. It fails at main, which has no
// settler.
func TestTheSettlersStateAtEachOpenHeadIsTheResultsRoutesSubjectState(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/gadgets"
	link := func(t *testing.T, rig *checkStatesRig, repo string, number int) {
		t.Helper()
		rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			rig.issue, "https://github.com/"+repo+"/pull/"+strconv.Itoa(number))
	}
	ownRig := func(t *testing.T, verification string) *checkStatesRig {
		t.Helper()
		rig := newCheckStatesRig(t, verification)
		rig.exec(t, `update projects set default_repo = $1 where key = $2`, own, ciJobProject)
		return rig
	}

	t.Run("checks no CI job runs", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, checkStatesTwoChecks)
		route, _ := newRouteServer(t, rig)
		writeHead(t, rig.database, own, 70, eachHeadH1, "open", rig.issue)
		writeHead(t, rig.database, own, 71, eachHeadH3, "open", rig.issue)
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
		eachHeadResult(t, rig.handler, rig.issue, "k2", "tester", "fail", eachHeadH1)
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH3)
		eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "fail", eachHeadH3)
		settleOwed(t, rig)
		wantBoth(t, "a pass", rig, route, "k1", own, eachHeadH1, own, routeYes)
		wantBoth(t, "a fail", rig, route, "k2", own, eachHeadH1, own, stateAt{state: "no", reason: "fail"})
		wantBoth(t, "a pass beside a fail", rig, route, "k1", own, eachHeadH3, own, stateAt{state: "unknown", reason: "pass_and_fail"})
		wantBoth(t, "nothing", rig, route, "k2", own, eachHeadH3, own, routeNoResult)
	})

	twoRepositories := func(t *testing.T) (*checkStatesRig, http.Handler) {
		t.Helper()
		rig := ownRig(t, checkStatesTwoChecks)
		route, _ := newRouteServer(t, rig)
		pushHead(t, rig.database, own, 70, "", eachHeadH1, rig.issue, formerSecond(0))
		link(t, rig, linked, 71)
		pushHead(t, rig.database, linked, 71, "", eachHeadH1, "", formerSecond(0))
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
		settleOwed(t, rig)
		wantBoth(t, "a pass in the own repository while both are open", rig, route, "k1", own, eachHeadH1, own, routeYes)
		wantBoth(t, "a pass in the own repository while both are open", rig, route, "k1", linked, eachHeadH1, own, routeYes)
		return rig, route
	}
	t.Run("a pass at a commit two repositories share, once the own pull request closes unmerged", func(t *testing.T) {
		t.Parallel()
		rig, route := twoRepositories(t)
		writeHeadOf(t, rig.database, own, 70, rig.issue, prEventOf("closed", eachHeadH1, 10))
		settleOwed(t, rig)
		wantBoth(t, "#70 closed unmerged", rig, route, "k1", linked, eachHeadH1, own, routeNoResult)
	})
	t.Run("a pass at a commit two repositories share, once the own pull request pushes away", func(t *testing.T) {
		t.Parallel()
		rig, route := twoRepositories(t)
		pushHead(t, rig.database, own, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
		settleOwed(t, rig)
		wantBoth(t, "#70 pushed to H2", rig, route, "k1", linked, eachHeadH1, own, routeNoResult)
		wantPublished(t, "#70 pushed to H2", rig, "k1", own, eachHeadH1, routeYes)
		storedResult(t, rig, "k1", "tester", "fail", eachHeadH1, "")
		storedResult(t, rig, "k2", "tester", "pass", eachHeadH1, linked)
		storedResult(t, rig, "k2", "tester", "fail", eachHeadH1, "")
		settleOwed(t, rig)
		wantBoth(t, "a fail left in the own repository beside the linked repository's pass", rig, route, "k2", linked, eachHeadH1, own,
			stateAt{state: "unknown", reason: "pass_and_fail"})
	})
	t.Run("a pass at a commit two repositories share, once the own pull request merges there", func(t *testing.T) {
		t.Parallel()
		rig, route := twoRepositories(t)
		writeHeadOf(t, rig.database, own, 70, rig.issue, prEventOf("merged", eachHeadH1, 10))
		events := settleOwed(t, rig)
		wantBoth(t, "#70 merged at H1", rig, route, "k1", linked, eachHeadH1, own, routeYes)
		if at := eventsAt(events, own, eachHeadH1); len(at) != 0 {
			t.Fatalf("the merge published %v at the merged head, want nothing", eventLines(at))
		}
	})

	t.Run("a default repository stored under a renamed repository's old name", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, checkStatesTwoChecks, checkStatesRigOptions{pairs: []store.RepoRename{{From: own, To: "acme/tools"}}})
		rig.exec(t, `update projects set default_repo = $1 where key = $2`, own, ciJobProject)
		route, _ := newRouteServer(t, rig)
		writeHead(t, rig.database, "acme/tools", 70, eachHeadH1, "open", rig.issue)
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
		settleOwed(t, rig)
		wantBoth(t, "a pass naming no repository", rig, route, "k1", "acme/tools", eachHeadH1, "acme/tools", routeYes)
	})

	t.Run("an issue whose parent chain loops", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, checkStatesTwoChecks)
		route, _ := newRouteServer(t, rig)
		other := rig.fileIssue(t, "Its parent")
		writeHead(t, rig.database, linked, 70, eachHeadH1, "open", rig.issue)
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
		rig.exec(t, `update issues set parent_key = $2 where key = $1`, rig.issue, other)
		rig.exec(t, `update issues set parent_key = $2 where key = $1`, other, rig.issue)
		if _, err := refs.IssueRepository(context.Background(), rig.database.Pool, rig.issue); err == nil {
			t.Fatalf("the repository of %s resolved through a loop, want the lookup refused", rig.issue)
		}
		settleOwed(t, rig)
		// The route names the repository of no head of an issue that resolves to none (headBasis).
		wantBoth(t, "a pass at a head of another repository", rig, route, "k1", linked, eachHeadH1, linked, routeYes)
	})

	t.Run("two blocks that name one job", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, checkStatesBlock("k-recorded", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "The unit tests pass.")+"\n"+
			checkStatesBlock("k-sibling", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "The unit tests pass, again."))
		route, github := newRouteServer(t, rig)
		writeHead(t, rig.database, own, 70, eachHeadH1, "open", rig.issue)
		storedResult(t, rig, "k-recorded", "tester", "fail", eachHeadH1, "")
		rig.ci.webhook("acme", "widgets", 70, eachHeadH1, checkStatesJob, 900, "completed", "success", ciRunCompletedAt)
		github.set(own, eachHeadH1, completedRun(900, checkStatesJob, "success"))
		settleOwed(t, rig)
		wantBoth(t, "the block holding a recorded fail", rig, route, "k-recorded", own, eachHeadH1, own, stateAt{state: "no", reason: "fail"})
		wantBoth(t, "its sibling", rig, route, "k-sibling", own, eachHeadH1, own, stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}})
	})

	conclusions := []struct {
		status, conclusion string
		want               stateAt
	}{
		{"queued", "", stateAt{state: "no", reason: "no_result", ciCase: ciCaseNotCompleted}},
		{"in_progress", "", stateAt{state: "no", reason: "no_result", ciCase: ciCaseNotCompleted}},
		{"completed", "success", stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}}},
		{"completed", "neutral", stateAt{state: "no", reason: "no_result", ciCase: "neutral"}},
		{"completed", "skipped", stateAt{state: "no", reason: "no_result", ciCase: "skipped"}},
		{"completed", "cancelled", stateAt{state: "no", reason: "no_result", ciCase: "cancelled"}},
		{"completed", "failure", stateAt{state: "no", reason: "fail", ciCase: "failure"}},
		{"completed", "timed_out", stateAt{state: "no", reason: "fail", ciCase: "timed_out"}},
		{"completed", "action_required", stateAt{state: "no", reason: "fail", ciCase: "action_required"}},
		{"completed", "startup_failure", stateAt{state: "no", reason: "fail", ciCase: "startup_failure"}},
		{"completed", "stale", stateAt{state: "no", reason: "fail", ciCase: "stale"}},
	}
	t.Run("every conclusion the event's cases list, at one repository's head", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, checkStatesWithCI)
		route, github := newRouteServer(t, rig)
		for index, run := range conclusions {
			sha := fmt.Sprintf("%040d", 800+index)
			number := 80 + index
			writeHead(t, rig.database, own, number, sha, "open", rig.issue)
			observed := ""
			object := pendingRun(int64(8000+index), checkStatesJob, run.status)
			if run.status == "completed" {
				observed = ciRunCompletedAt
				object = completedRun(int64(8000+index), checkStatesJob, run.conclusion)
			}
			rig.ci.webhook("acme", "widgets", number, sha, checkStatesJob, uint64(8000+index), run.status, run.conclusion, observed)
			github.set(own, sha, object)
		}
		settleOwed(t, rig)
		for index, run := range conclusions {
			wantBoth(t, "a run "+run.status+" "+run.conclusion, rig, route, "k3", own, fmt.Sprintf("%040d", 800+index), own, run.want)
		}
	})

	t.Run("two repositories at one commit, a success beside a failure", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, checkStatesWithCI)
		route, github := newRouteServer(t, rig)
		writeHead(t, rig.database, own, 70, eachHeadH1, "open", rig.issue)
		writeHead(t, rig.database, linked, 70, eachHeadH1, "open", rig.issue)
		rig.ci.webhook("acme", "widgets", 70, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
		rig.ci.webhook("acme", "gadgets", 70, eachHeadH1, checkStatesJob, 902, "completed", "failure", ciRunCompletedAt)
		github.set(own, eachHeadH1, completedRun(901, checkStatesJob, "success"))
		github.set(linked, eachHeadH1, completedRun(902, checkStatesJob, "failure"))
		settleOwed(t, rig)
		for _, repo := range []string{own, linked} {
			subject := routeSubjects(t, route, rig.issue, "k3", own)[repo+"@"+eachHeadH1]
			if subject.state != "unknown" || subject.reason != "pass_and_fail" {
				t.Fatalf("the results route answers k3 at %s %s/%s, want unknown/pass_and_fail", repo, subject.state, subject.reason)
			}
			row, held := publishedRow(t, rig.database, rig.issue, repo, eachHeadH1, "k3")
			if !held || row.state != "unknown" || row.reason != "pass_and_fail" {
				t.Fatalf("the settler published k3 at %s %s/%s (held %v), want unknown/pass_and_fail", repo, row.state, row.reason, held)
			}
		}
	})

	t.Run("a conclusion the event's cases do not list", func(t *testing.T) {
		t.Parallel()
		rig := ownRig(t, checkStatesWithCI)
		route, github := newRouteServer(t, rig)
		writeHead(t, rig.database, own, 70, eachHeadH1, "open", rig.issue)
		rig.ci.webhook("acme", "widgets", 70, eachHeadH1, checkStatesJob, 903, "completed", "a_conclusion_github_adds_later", ciRunCompletedAt)
		github.set(own, eachHeadH1, completedRun(903, checkStatesJob, "a_conclusion_github_adds_later"))
		settleOwed(t, rig)
		subject := routeSubjects(t, route, rig.issue, "k3", own)[own+"@"+eachHeadH1]
		if subject.state != "no" || subject.reason != "fail" || subject.ciCase != "a_conclusion_github_adds_later" {
			t.Fatalf("the results route answers k3 %s/%s ci_case %q, want no/fail with GitHub's own word", subject.state, subject.reason, subject.ciCase)
		}
		wantPublished(t, "a conclusion the event's cases do not list", rig, "k3", own, eachHeadH1, stateAt{state: "no", reason: "fail", ciCase: "failure"})
	})
}

// TestASettleMakesNoGitHubRequestWhereTheResultsReadReadsThrough: each path where the results
// read asks GitHub, settled with the settler's stand-in answering 500 and logging every request
// (the rig's cleanup fails on any): a result at a commit no stored head names, which the read
// reads through for its pull requests; a merged pull request, whose merge order the read reads; a
// linked pull request, whose state the read reads; an issue whose repository's default branch no
// read stored, with an after_merge check beside; and checks of both kinds, a check CI proves whose
// runs the read lists at each head. Each publishes from stored data alone. It fails at main, which
// has no settler.
func TestASettleMakesNoGitHubRequestWhereTheResultsReadReadsThrough(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI+"\n"+
		":::check{#k8 when=\"after_merge\" "+ciCheckOrdinary+"}\nProduction answers at the merged commit.\n:::\n")
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 60, eachHeadMerged, "merged", rig.issue)
	rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, 'https://github.com/acme/gadgets/pull/71', 'url')`, rig.issue)
	writeHead(t, rig.database, "acme/gadgets", 71, eachHeadH3, "open", "")
	storedResult(t, rig, "k1", "tester", "pass", eachHeadH4, "")
	storedResult(t, rig, "k2", "tester", "pass", eachHeadMerged, "")
	events := settleOwed(t, rig)
	if len(eventsAt(events, ciJobRepository, eachHeadH1)) != 3 || len(eventsAt(events, "acme/gadgets", eachHeadH3)) != 3 {
		t.Fatalf("the settle published %v, want the three checks at each open head", eventLines(events))
	}
	if logged := rig.github.logged(); len(logged) != 0 {
		t.Fatalf("the settle asked GitHub %v, want nothing", logged)
	}
}
