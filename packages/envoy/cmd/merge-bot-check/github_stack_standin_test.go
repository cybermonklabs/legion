package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type standProtection struct {
	status int
	body   any
}

type stackStandIn struct {
	t  *testing.T
	mu sync.Mutex

	target        githubStackTarget
	productionID  int64
	fullName      string
	repoID        int64
	defaultBranch string
	enforcement   string
	redirectWrite bool
	legionHits    int
	rules         any
	noStack       int
	fault         string

	takeNoMethod  bool
	takeUnchecked bool
	takeMovedHead bool

	ignoreReviews       bool
	lagHead             int
	moveMainAfterPlain  bool
	refusePlain         bool
	failGroupCall       bool
	conflictMovedHead   bool
	wrongTree           bool
	reviewToken         string
	authorToken         string
	codeOwners          map[string]string
	codeOwnersStatus    int
	codeOwnersNoContent bool
	bypass              map[int64]string
	bypassStatus        int
	protection          *standProtection

	// requiredLag is the number of reads of a head's check runs that show neither ci nor the
	// window's check there, as when GitHub's CI and the window post them some time after the
	// head; with a lag, GitHub refuses to merge a head until a read has shown them. lagOnly, when
	// set, holds the lag to that pull request's head alone. ciMissing keeps ci off every head,
	// and windowApp names the App whose window's check shows (the target's window App when 0).
	// wait bounds the run's waits (30 seconds when 0).
	requiredLag int
	lagOnly     int
	ciMissing   bool
	windowApp   int64
	wait        time.Duration
	checkReads  map[string]int

	// suiteCount is the check-suite count GitHub answers for each head (2 when 0). statusChecks
	// answers the read of main's required status checks (404 "Required status checks not
	// enabled" when nil), as GitHub does when classic protection requires none.
	suiteCount   int
	statusChecks *standProtection
	// ciCheck is ci's name in the rules and in GitHub's runs, and the run's --ci-check (ci, and no
	// flag, when empty).
	ciCheck string

	// cancelOn, when set, picks the first request at which the test cancels the run's context.
	// The stand-in holds that request unanswered until the client gives it up; a check-run post
	// it makes first, as GitHub can make a check whose answer the client never reads.
	cancelOn  func(request string) bool
	cancel    context.CancelFunc
	cancelled bool
	// holdFailure, when set, picks a head whose first failure post the stand-in holds unanswered,
	// and makes no check for, until the client gives it up.
	holdFailure func(head string) bool
	held        bool
	// callStatus answers a merge-async call on pull request n with that HTTP status alone.
	callStatus map[int]int

	commits   map[string]standCommit
	trees     map[string][]string
	branches  map[string]string
	prs       map[int]*standPR
	stacks    map[int][]int
	checks    map[string][]standCheck
	reviews   map[int][]standReview
	checkApps map[int]int64
	asyncs    map[string]*standAsync
	main      string

	requests   []string
	asyncCalls []map[string]any
	written    []string
	record     string
}

type standCommit struct {
	tree    string
	parents []string
}

type standPR struct {
	branch, base, head string
	heads              []string
	author             string
	pending            string
	lag                int
	merged             *time.Time
	mergeCommit        string
}

type standCheck struct {
	app        int64
	conclusion string
	at         int
}

type standReview struct {
	login, commit, state string
	at                   int
}

type standAsync struct {
	layers          []int
	squash          bool
	stale           bool
	status, message string
	reads           int
}

func newStackStandIn(t *testing.T) *stackStandIn {
	return &stackStandIn{
		t: t, commits: map[string]standCommit{"base": {tree: "tree()"}}, trees: map[string][]string{"tree()": nil},
		branches: map[string]string{}, prs: map[int]*standPR{}, stacks: map[int][]int{}, checks: map[string][]standCheck{},
		checkApps: map[int]int64{}, asyncs: map[string]*standAsync{}, reviews: map[int][]standReview{}, main: "base",
		reviewToken: standReviewToken, authorToken: standAuthorToken, target: standTarget, productionID: standProductionID, checkReads: map[string]int{},
	}
}

func (s *stackStandIn) treeOf(paths []string) string {
	paths = slices.Compact(slices.Sorted(slices.Values(paths)))
	id := "tree(" + strings.Join(paths, ",") + ")"
	s.trees[id] = paths
	return id
}

func (s *stackStandIn) commit(tree string, parents ...string) string {
	sha := fmt.Sprintf("c%d", len(s.commits))
	s.commits[sha] = standCommit{tree: tree, parents: parents}
	return sha
}

func (s *stackStandIn) land(n int, squash bool) {
	pr := s.prs[n]
	paths := append(slices.Clone(s.trees[s.commits[s.main].tree]), s.trees[s.commits[pr.head].tree]...)
	if s.wrongTree && n == 4 {
		paths = append(paths, "elsewhere/stray.txt")
	}
	tree := s.treeOf(paths)
	parents := []string{s.main}
	if !squash {
		parents = append(parents, pr.head)
	}
	s.main = s.commit(tree, parents...)
	at := time.Now().UTC()
	pr.merged, pr.mergeCommit = &at, s.main
}

func (s *stackStandIn) appPassed(head string) bool {
	last := ""
	for _, check := range s.checks[head] {
		if check.app == s.target.AppID {
			last = check.conclusion
		}
	}
	return last == "success"
}

// besideShown reports whether GitHub shows ci and the window's check at head yet.
func (s *stackStandIn) besideShown(head string) bool {
	if pr, ok := s.prs[s.lagOnly]; s.lagOnly != 0 && (!ok || pr.head != head) {
		return true
	}
	return s.requiredLag == 0 || s.checkReads[head] > s.requiredLag
}

// besideRuns are the runs of ci and the window's check that GitHub shows at head.
func (s *stackStandIn) besideRuns(head string) []any {
	if !s.besideShown(head) {
		return nil
	}
	run := func(id int, name string, app int64) map[string]any {
		return map[string]any{"id": id, "name": name, "head_sha": head, "status": "completed", "conclusion": "success", "completed_at": time.Now().UTC().Truncate(time.Second), "app": map[string]any{"id": app}}
	}
	var runs []any
	if !s.ciMissing {
		runs = append(runs, run(800000+2*len(s.checkReads), cmp.Or(s.ciCheck, stackCICheck), s.target.CIAppID))
	}
	return append(runs, run(800001+2*len(s.checkReads), s.target.WindowCheck, cmp.Or(s.windowApp, s.target.WindowAppID)))
}

// besideRefusal is GitHub's refusal to merge head while ci or the window's check has not passed
// there from its App, or "".
func (s *stackStandIn) besideRefusal(head string) string {
	switch {
	case !s.besideShown(head) || s.ciMissing:
		return `Required status check "` + cmp.Or(s.ciCheck, stackCICheck) + `" is expected.`
	case cmp.Or(s.windowApp, s.target.WindowAppID) != s.target.WindowAppID:
		return `Required status check "` + s.target.WindowCheck + `" was not set by the expected GitHub app.`
	}
	return ""
}

func (s *stackStandIn) approved(n int) bool {
	return !s.ignoreReviews && slices.ContainsFunc(s.reviews[n], func(r standReview) bool {
		return r.state == "APPROVED" && r.login != s.prs[n].author
	})
}

func (s *stackStandIn) stackOf(number int) (int, []int, int) {
	for id, layers := range s.stacks {
		if i := slices.Index(layers, number); i >= 0 {
			return id, layers, i
		}
	}
	return 0, nil, -1
}

func (s *stackStandIn) resolve(a *standAsync) {
	switch {
	case a.stale && !s.takeMovedHead:
		a.status, a.message = "failed", headModified
		return
	case s.failGroupCall && slices.Contains(a.layers, 2):
		a.status, a.message = "failed", "The stand-in failed the group's request."
		return
	case !a.squash && !s.takeNoMethod:
		a.status, a.message = "failed", mergeCommitRefusal
		return
	}
	for _, n := range a.layers {
		if !s.appPassed(s.prs[n].head) && !s.takeUnchecked {
			a.status, a.message = "failed", s.probeRefusal()
			return
		}
		if !s.approved(n) {
			a.status, a.message = "failed", approvalRefusal
			return
		}
		if refusal := s.besideRefusal(s.prs[n].head); refusal != "" {
			a.status, a.message = "failed", refusal
			return
		}
	}
	for _, n := range a.layers {
		s.land(n, a.squash)
	}
	a.status, a.message = "merged", "Pull request was merged."
}

// standTarget is the operator the stand-in serves unless a test names another: legion's own
// settings, which the recorded fixtures under testdata/github-stack were read under.
var standTarget = githubStackTarget{AppID: 5341240, CheckName: "merge-bot", CIAppID: 15368, WindowAppID: 5341305, WindowCheck: "merge-window", MainRef: "main", ProductionRepo: "cybermonklabs/legion"}

// standProductionID is the GitHub id the stand-in gives the production repository.
const standProductionID = 1146927990

func (t githubStackTarget) flags() []string {
	return []string{"--merge-bot-app-id", strconv.FormatInt(t.AppID, 10), "--merge-bot-check", t.CheckName,
		"--ci-app-id", strconv.FormatInt(t.CIAppID, 10), "--window-app-id", strconv.FormatInt(t.WindowAppID, 10), "--window-check", t.WindowCheck,
		"--main-ref", t.MainRef, "--production-repo", t.ProductionRepo}
}

// probeRefusal is GitHub's refusal of a merge whose required check the configured App has not
// posted, as the probe read it, under the stand-in's check name.
func (s *stackStandIn) probeRefusal() string {
	return strings.Replace(probeRefusal, `"merge-bot"`, strconv.Quote(s.target.CheckName), 1)
}

// renamed rewrites legion's recorded rules for the stand-in's operator: its checks, their Apps and
// its branch.
func (s *stackStandIn) renamed(rules any) any {
	b, err := json.Marshal(rules)
	if err != nil {
		s.t.Fatal(err)
	}
	text := strings.NewReplacer(`"merge-bot"`, strconv.Quote(s.target.CheckName), "5341240", strconv.FormatInt(s.target.AppID, 10),
		`"merge-window"`, strconv.Quote(s.target.WindowCheck), "5341305", strconv.FormatInt(s.target.WindowAppID, 10),
		"15368", strconv.FormatInt(s.target.CIAppID, 10), `"ci"`, strconv.Quote(cmp.Or(s.ciCheck, stackCICheck))).Replace(string(b))
	var out any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		s.t.Fatal(err)
	}
	return out
}

func (s *stackStandIn) handler() http.HandlerFunc {
	t := s.t
	rules := s.rules
	if rules == nil {
		rules = s.renamed(readFixture[map[string]any](t, "github-stack", "pass")["main_rules"])
	}
	main := s.target.MainRef
	return func(w http.ResponseWriter, r *http.Request) {
		request := r.Method + " " + r.URL.Path
		s.mu.Lock()
		cancelHere := s.cancelOn != nil && !s.cancelled && s.cancelOn(request)
		if cancelHere && request == "POST /repos/acme/spike/check-runs" {
			s.cancelled, cancelHere = true, false
			defer func() {
				_, _ = io.Copy(io.Discard, r.Body)
				select {
				case <-r.Context().Done():
				case <-time.After(10 * time.Second):
				}
			}()
			defer s.cancel()
			w = httptest.NewRecorder()
		}
		if cancelHere {
			s.cancelled = true
			s.requests = append(s.requests, request)
			cancel := s.cancel
			s.mu.Unlock()
			cancel()
			// The server notices that the client closed the connection only once it has read the
			// request body, so read it before waiting.
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
			return
		}
		defer s.mu.Unlock()
		s.requests = append(s.requests, request)
		if production := "/repos/" + s.target.ProductionRepo; strings.HasPrefix(r.URL.Path, production) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == production && s.productionID == 0:
				http.NotFound(w, r)
				return
			case r.Method == http.MethodGet && r.URL.Path == production:
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"id": s.productionID, "full_name": s.target.ProductionRepo, "default_branch": main})
				return
			}
			s.legionHits++
			http.NotFound(w, r)
			return
		}
		if s.redirectWrite && r.Method != http.MethodGet {
			w.Header().Set("Location", "/repos/"+s.target.ProductionRepo+strings.TrimPrefix(r.URL.Path, "/repos/acme/spike"))
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		auth := r.Header.Get("Authorization")
		review := r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reviews")
		if auth == "Bearer "+standReviewToken && !review {
			t.Errorf("the reviewer token reached %s %s", r.Method, r.URL.Path)
		}
		if bot := strings.HasSuffix(r.URL.Path, "/check-runs") || strings.HasSuffix(r.URL.Path, "/merge") || strings.HasSuffix(r.URL.Path, "/merge-async"); auth == "Bearer "+standAuthorToken && bot && r.Method != http.MethodGet {
			t.Errorf("the author token reached the bot's write %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		path := strings.TrimPrefix(r.URL.Path, "/repos/acme/spike")
		parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
		answer := func(status int, v any) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		number := func() int {
			n, _ := strconv.Atoi(parts[1])
			return n
		}
		switch {
		case path == "":
			answer(http.StatusOK, map[string]any{"id": cmp.Or(s.repoID, 4242), "full_name": cmp.Or(s.fullName, "acme/spike"), "default_branch": cmp.Or(s.defaultBranch, main)})
		case path == "/rules/branches/"+main && s.enforcement != "":
			answer(http.StatusOK, []any{})
		case path == "/rules/branches/"+main:
			answer(http.StatusOK, rules)
		case path == "/branches/"+main+"/protection" && s.protection != nil:
			answer(s.protection.status, s.protection.body)
		case path == "/branches/"+main+"/protection":
			answer(http.StatusNotFound, map[string]string{"message": "Branch not protected", "status": "404"})
		case path == "/branches/"+main+"/protection/required_status_checks" && s.statusChecks != nil:
			answer(s.statusChecks.status, s.statusChecks.body)
		case path == "/branches/"+main+"/protection/required_status_checks":
			answer(http.StatusNotFound, map[string]string{"message": "Required status checks not enabled", "status": "404"})
		case strings.HasPrefix(path, "/rulesets/") && r.Method == http.MethodGet:
			id, _ := strconv.ParseInt(parts[1], 10, 64)
			if auth != "Bearer "+standToken {
				t.Errorf("ruleset %d read with another token than GH_TOKEN, so its current_user_can_bypass is not the bot's", id)
			}
			if s.bypassStatus != 0 {
				answer(s.bypassStatus, map[string]string{"message": "Resource not accessible by integration"})
				return
			}
			answer(http.StatusOK, map[string]any{"id": id, "enforcement": "active", "current_user_can_bypass": cmp.Or(s.bypass[id], "never")})
		case path == "/git/ref/heads/"+main:
			answer(http.StatusOK, map[string]any{"ref": "refs/heads/" + main, "object": map[string]string{"sha": s.main, "type": "commit"}})
		case path == "/git/trees":
			paths := slices.Clone(s.trees[body["base_tree"].(string)])
			for _, entry := range body["tree"].([]any) {
				paths = append(paths, entry.(map[string]any)["path"].(string))
				s.written = append(s.written, entry.(map[string]any)["path"].(string))
			}
			answer(http.StatusCreated, map[string]string{"sha": s.treeOf(paths)})
		case strings.HasPrefix(path, "/contents/") && r.Method == http.MethodGet:
			place := strings.TrimPrefix(path, "/contents/")
			if ref := r.URL.Query().Get("ref"); ref != s.main {
				t.Errorf("%s read at %q, not at main's head %s", place, ref, s.main)
			}
			text, found := s.codeOwners[place]
			switch {
			case s.codeOwnersStatus != 0:
				answer(s.codeOwnersStatus, map[string]string{"message": "Resource not accessible by integration"})
			case !found:
				answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
			case s.codeOwnersNoContent:
				answer(http.StatusOK, map[string]any{"type": "file", "encoding": "none", "path": place, "content": ""})
			default:
				encoded, content := base64.StdEncoding.EncodeToString([]byte(text)), ""
				for len(encoded) > 60 {
					content, encoded = content+encoded[:60]+"\n", encoded[60:]
				}
				answer(http.StatusOK, map[string]any{"type": "file", "encoding": "base64", "path": place, "content": content + encoded + "\n"})
			}
		case path == "/git/commits":
			var parents []string
			for _, p := range body["parents"].([]any) {
				parents = append(parents, p.(string))
			}
			answer(http.StatusCreated, map[string]string{"sha": s.commit(body["tree"].(string), parents...)})
		case strings.HasPrefix(path, "/git/commits/"):
			sha := strings.TrimPrefix(path, "/git/commits/")
			commit, ok := s.commits[sha]
			if !ok {
				answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
			parents := []map[string]string{}
			for _, p := range commit.parents {
				parents = append(parents, map[string]string{"sha": p})
			}
			answer(http.StatusOK, map[string]any{"sha": sha, "tree": map[string]string{"sha": commit.tree}, "parents": parents})
		case path == "/git/refs":
			s.branches[strings.TrimPrefix(body["ref"].(string), "refs/heads/")] = body["sha"].(string)
			answer(http.StatusCreated, map[string]any{"ref": body["ref"], "object": map[string]any{"sha": body["sha"]}})
		case strings.HasPrefix(path, "/git/refs/heads/") && r.Method == http.MethodPatch:
			branch := strings.TrimPrefix(path, "/git/refs/heads/")
			sha := body["sha"].(string)
			s.branches[branch] = sha
			for _, pr := range s.prs {
				if pr.branch != branch {
					continue
				}
				pr.heads = append(pr.heads, sha)
				if s.lagHead > 0 {
					pr.pending, pr.lag = sha, s.lagHead
				} else {
					pr.head = sha
				}
			}
			answer(http.StatusOK, map[string]any{"ref": "refs/heads/" + branch, "object": map[string]any{"sha": sha}})
		case path == "/pulls" && r.Method == http.MethodPost:
			n := len(s.prs) + 1
			head := body["head"].(string)
			s.prs[n] = &standPR{branch: head, base: body["base"].(string), head: s.branches[head], heads: []string{s.branches[head]}, author: standLogin(auth)}
			answer(http.StatusCreated, map[string]any{"number": n, "user": map[string]string{"login": standLogin(auth)}})
		case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "reviews" && r.Method == http.MethodPost:
			n := number()
			login := standLogin(auth)
			if login == "" || login == s.prs[n].author {
				answer(http.StatusUnprocessableEntity, map[string]any{"message": "Unprocessable Entity", "errors": []string{"Review " + ownApproval}, "status": "422"})
				return
			}
			if auth != "Bearer "+standReviewToken {
				t.Errorf("an approval of #%d was sent without the reviewer token", n)
			}
			commit, _ := body["commit_id"].(string)
			state := map[any]string{"APPROVE": "APPROVED"}[body["event"]]
			s.reviews[n] = append(s.reviews[n], standReview{login: login, commit: commit, state: state, at: len(s.requests)})
			answer(http.StatusOK, map[string]any{"id": 7000 + len(s.requests), "user": map[string]any{"login": login, "type": "Bot"}, "state": state, "commit_id": commit, "submitted_at": time.Now().UTC().Truncate(time.Second)})
		case path == "/stacks" && r.Method == http.MethodPost:
			var layers []int
			for _, n := range body["pull_requests"].([]any) {
				layers = append(layers, int(n.(float64)))
			}
			for i, n := range layers {
				want := main
				if i > 0 {
					want = s.prs[layers[i-1]].branch
				}
				if s.prs[n].base != want {
					answer(http.StatusUnprocessableEntity, map[string]string{"message": "Validation Failed"})
					return
				}
			}
			id := 42 + len(s.stacks)
			s.stacks[id] = layers
			answer(http.StatusCreated, map[string]any{"number": id, "base": map[string]string{"ref": main}, "open": true})
		case len(parts) == 2 && parts[0] == "stacks" && r.Method == http.MethodGet:
			layers := s.stacks[number()]
			open := slices.ContainsFunc(layers, func(n int) bool { return s.prs[n].merged == nil })
			answer(http.StatusOK, map[string]any{"number": number(), "base": map[string]string{"ref": main}, "open": open})
		case len(parts) == 2 && parts[0] == "pulls" && r.Method == http.MethodGet:
			n := number()
			pr := s.prs[n]
			if pr.pending != "" {
				if pr.lag > 0 {
					pr.lag--
				} else {
					pr.head, pr.pending = pr.pending, ""
				}
			}
			read := map[string]any{"number": n, "node_id": fmt.Sprintf("PR_%d", n), "user": map[string]string{"login": pr.author}, "state": "open", "head": map[string]string{"sha": pr.head}, "base": map[string]string{"ref": pr.base}, "created_at": time.Now().UTC(), "merged_at": pr.merged, "merge_commit_sha": fmt.Sprintf("test-merge-%d", n), "merged_by": nil}
			if pr.merged != nil {
				read["state"], read["merge_commit_sha"], read["merged_by"] = "closed", pr.mergeCommit, map[string]string{"login": standBot}
			}
			if version := r.Header.Get("X-GitHub-Api-Version"); version != "2022-11-28" {
				t.Errorf("a read of #%d asked API version %q, not 2022-11-28, so GitHub answers it with no merge_commit_sha", n, version)
				delete(read, "merge_commit_sha")
			}
			if id, layers, i := s.stackOf(n); i >= 0 && n != s.noStack {
				read["stack"] = map[string]any{"id": 5414000 + id, "number": id, "position": i + 1, "size": len(layers), "base": map[string]string{"ref": main}}
			}
			answer(http.StatusOK, read)
		case path == "/check-runs" && r.Method == http.MethodPost:
			sha := body["head_sha"].(string)
			if s.holdFailure != nil && !s.held && body["conclusion"] == "failure" && s.holdFailure(sha) {
				s.held = true
				s.mu.Unlock()
				_, _ = io.Copy(io.Discard, r.Body)
				select {
				case <-r.Context().Done():
				case <-time.After(10 * time.Second):
				}
				s.mu.Lock()
				return
			}
			id := len(s.checkApps) + 1
			s.checkApps[id] = s.target.AppID
			if body["name"] == s.target.CheckName {
				s.checks[sha] = append(s.checks[sha], standCheck{app: s.target.AppID, conclusion: body["conclusion"].(string), at: len(s.requests)})
			}
			at, _ := time.Parse(time.RFC3339Nano, body["completed_at"].(string))
			answer(http.StatusCreated, map[string]any{"id": id, "name": body["name"], "head_sha": sha, "status": "completed", "conclusion": body["conclusion"], "completed_at": at.Truncate(time.Second), "app": map[string]any{"id": s.target.AppID, "slug": "legion-implementer"}})
		case len(parts) == 2 && parts[0] == "check-runs" && r.Method == http.MethodGet:
			app, ok := s.checkApps[number()]
			if !ok {
				answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
			answer(http.StatusOK, map[string]any{"id": number(), "name": s.target.CheckName, "app": map[string]any{"id": app, "slug": "legion-implementer"}})
		case len(parts) == 3 && parts[0] == "commits" && parts[2] == "check-runs" && r.Method == http.MethodGet:
			head := parts[1]
			s.checkReads[head]++
			runs := s.besideRuns(head)
			for i, check := range s.checks[head] {
				runs = append(runs, map[string]any{"id": 700000 + i, "name": s.target.CheckName, "head_sha": head, "status": "completed", "conclusion": check.conclusion, "app": map[string]any{"id": check.app, "slug": "legion-implementer"}})
			}
			answer(http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": append([]any{}, runs...)})
		case len(parts) == 3 && parts[0] == "commits" && parts[2] == "check-suites" && r.Method == http.MethodGet:
			answer(http.StatusOK, map[string]any{"total_count": cmp.Or(s.suiteCount, 2), "check_suites": []any{}})
		case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "merge-async" && r.Method == http.MethodPut:
			n := number()
			body["number"] = n
			s.asyncCalls = append(s.asyncCalls, body)
			if status := s.callStatus[n]; status != 0 {
				answer(status, map[string]string{"message": http.StatusText(status)})
				return
			}
			_, layers, i := s.stackOf(n)
			if i < 0 {
				answer(http.StatusUnprocessableEntity, map[string]string{"message": "Validation Failed"})
				return
			}
			stale := body["sha"] != s.prs[n].head
			if stale && s.conflictMovedHead {
				answer(http.StatusConflict, map[string]string{"message": headModified})
				return
			}
			method, _ := body["merge_method"].(string)
			action, _ := body["merge_action"].(string)
			uuid := fmt.Sprintf("uuid-%d", len(s.asyncs))
			s.asyncs[uuid] = &standAsync{layers: slices.Clone(layers[:i+1]), squash: method == "squash", stale: stale, status: "pending", message: "Merge request enqueued."}
			answer(http.StatusAccepted, map[string]any{"status": "pending", "details": map[string]any{"message": "Merge request enqueued.", "uuid": uuid, "merge_method": cmp.Or(method, "default"), "merge_action": cmp.Or(action, "default"), "expected_head_sha": body["sha"], "bypass_rules": false}})
		case len(parts) == 4 && parts[0] == "pulls" && parts[2] == "merge-async":
			a, ok := s.asyncs[parts[3]]
			if !ok {
				answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
			if a.status == "pending" {
				if a.reads++; a.reads >= 2 {
					s.resolve(a)
				}
			}
			details := map[string]any{"message": a.message}
			if a.status == "merged" {
				details["sha"] = s.main
			}
			answer(http.StatusOK, map[string]any{"status": a.status, "details": details})
		case len(parts) == 3 && parts[0] == "pulls" && parts[2] == "merge" && r.Method == http.MethodPut:
			n := number()
			pr := s.prs[n]
			switch {
			case n == 1 && s.refusePlain:
				answer(http.StatusMethodNotAllowed, map[string]string{"message": "Repository rule violations found\n\n" + s.probeRefusal() + "\n\n", "status": "405"})
			case body["sha"] != pr.head:
				answer(http.StatusConflict, map[string]string{"message": headModified})
			case body["merge_method"] != "squash":
				answer(http.StatusMethodNotAllowed, map[string]string{"message": mergeCommitRefusal})
			case !s.appPassed(pr.head):
				answer(http.StatusMethodNotAllowed, map[string]string{"message": "Repository rule violations found\n\n" + s.probeRefusal() + "\n\n", "status": "405"})
			case !s.approved(n):
				answer(http.StatusMethodNotAllowed, map[string]string{"message": "Repository rule violations found\n\n" + approvalRefusal + "\n\n", "status": "405"})
			case s.besideRefusal(pr.head) != "":
				answer(http.StatusMethodNotAllowed, map[string]string{"message": "Repository rule violations found\n\n" + s.besideRefusal(pr.head) + "\n\n", "status": "405"})
			default:
				s.land(n, true)
				answer(http.StatusOK, map[string]any{"sha": s.main, "merged": true, "message": "Pull Request successfully merged"})
				if n == 1 && s.moveMainAfterPlain {
					s.main = s.commit(s.treeOf(append(slices.Clone(s.trees[s.commits[s.main].tree]), "elsewhere/landed.txt")), s.main)
				}
			}
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			answer(http.StatusNotFound, map[string]string{"message": "Not Found"})
		}
	}
}

func fastStackBounds(t *testing.T, wait time.Duration) {
	t.Helper()
	poll, checks := githubStackPoll, requiredChecksWait
	githubStackPoll, requiredChecksWait = 5*time.Millisecond, wait
	t.Cleanup(func() { githubStackPoll, requiredChecksWait = poll, checks })
}

func runStackAgainst(t *testing.T, s *stackStandIn) (int, string, int) {
	t.Helper()
	live, replay := runStackAndReplay(t, s)
	return live.code, live.stdout + live.stderr, replay.code
}

type stackRunOutput struct {
	code           int
	stdout, stderr string
}

func runStackAndReplay(t *testing.T, s *stackStandIn) (stackRunOutput, stackRunOutput) {
	t.Helper()
	fastStackBounds(t, cmp.Or(s.wait, 30*time.Second))
	server := httptest.NewServer(s.handler())
	defer server.Close()
	t.Setenv("GH_TOKEN", standToken)
	t.Setenv("GH_REVIEWER_TOKEN", s.reviewToken)
	t.Setenv("GH_AUTHOR_TOKEN", s.authorToken)
	record := filepath.Join(t.TempDir(), "stack.json")
	s.record = record
	args := append([]string{"github-stack", "--repo", "acme/spike", "--profile", "cutover", "--github-api", server.URL, "--record", record}, s.target.flags()...)
	if s.fault != "" {
		args = append(args, "--"+s.fault)
	}
	if s.ciCheck != "" {
		args = append(args, "--ci-check", s.ciCheck)
	}
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()
	code := run(ctx, args, &stdout, &stderr)
	live := stackRunOutput{code: code, stdout: stdout.String(), stderr: stderr.String()}
	b, err := os.ReadFile(record)
	if err != nil {
		t.Errorf("the run wrote no record: %v", err)
	}
	for _, token := range []string{standToken, standReviewToken, standAuthorToken} {
		if bytes.Contains(b, []byte(token)) {
			t.Errorf("the record holds the token %q", token)
		}
	}
	stdout.Reset()
	stderr.Reset()
	replay := run(t.Context(), []string{"github-stack", "--from-file", record, "--profile", "cutover"}, &stdout, &stderr)
	return live, stackRunOutput{code: replay, stdout: stdout.String(), stderr: stderr.String()}
}

func (s *stackStandIn) merged() []int {
	var out []int
	for n := 1; n <= len(s.prs); n++ {
		if s.prs[n].merged != nil {
			out = append(out, n)
		}
	}
	return out
}

func TestGithubStackStandInClassicProtection(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		code          int
		want          string
	}{
		{"known absence", "Branch not protected", 0, `release's classic branch protection: GitHub returned HTTP 404 "Branch not protected"`},
		{"generic not found", "Not Found", 3, `UNKNOWN: the rules on release are not the route's: release's classic branch protection is unreadable: HTTP 404 "Not Found"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStackStandIn(t)
			s.target.MainRef = "release"
			s.protection = &standProtection{http.StatusNotFound, map[string]string{"message": tc.message, "status": "404"}}
			live, replay := runStackAndReplay(t, s)
			for _, result := range []struct {
				name string
				stackRunOutput
			}{{"live", live}, {"replay", replay}} {
				t.Logf("%s exit = %d\n%s%s", result.name, result.code, result.stdout, result.stderr)
				found := slices.Contains(strings.Split(result.stdout, "\n"), tc.want)
				if tc.code == 3 {
					found = strings.Contains(result.stderr, tc.want)
				}
				if result.code != tc.code || !found {
					t.Errorf("%s exit = %d, want exit %d with %q", result.name, result.code, tc.code, tc.want)
				}
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestGithubStackStandIn(t *testing.T) {
	t.Run("the group lands, and GitHub refuses each negative case", func(t *testing.T) {
		s := newStackStandIn(t)
		s.lagHead = 2
		code, out, replay := runStackAgainst(t, s)
		if code != 0 || replay != 0 || len(s.prs) != 10 {
			t.Fatalf("live exit %d, replay exit %d, %d pull requests, want 10: %s", code, replay, len(s.prs), out)
		}
		if reads, early := s.readsOf("rulesets/"); !early || !slices.Equal(reads, []string{"28951581"}) {
			t.Errorf("read rulesets %v (before the first write: %v), want 28951581, the one ruleset of main's rules, before it", reads, early)
		}
		parent := "base"
		for n := 1; n <= 4; n++ {
			pr := s.prs[n]
			if pr.merged == nil || !slices.Equal(s.commits[pr.mergeCommit].parents, []string{parent}) {
				t.Fatalf("#%d merged %v as %s with parents %v, want one parent %s", n, pr.merged, pr.mergeCommit, s.commits[pr.mergeCommit].parents, parent)
			}
			parent = pr.mergeCommit
		}
		if !slices.Equal(s.merged(), []int{1, 2, 3, 4}) {
			t.Errorf("merged %v; want only the group", s.merged())
		}
		var calls []string
		for _, call := range s.asyncCalls {
			calls = append(calls, fmt.Sprintf("#%v %v %v", call["number"], call["merge_method"], call["merge_action"]))
		}
		if want := []string{"#4 squash <nil>", "#6 <nil> <nil>", "#8 squash <nil>", "#10 squash <nil>"}; !slices.Equal(calls, want) {
			t.Fatalf("merge-async calls %v, want %v", calls, want)
		}
		if s.asyncCalls[3]["sha"] == s.prs[10].head {
			t.Errorf("moved-head called at the moved head %v", s.prs[10].head)
		}
		for _, request := range s.requests {
			if strings.HasSuffix(request, "/unstack") {
				t.Errorf("the run unstacked: %s", request)
			}
		}
		for n := 5; n <= 10; n++ {
			if s.appPassed(s.prs[n].head) {
				t.Errorf("#%d's head %s still holds the App's merge-bot success", n, s.prs[n].head)
			}
		}
		if !slices.ContainsFunc(s.checks[s.prs[10].head], func(c standCheck) bool { return c.conclusion == "success" }) {
			t.Errorf("moved-head posted no success on its moved head %s", s.prs[10].head)
		}
		for n := 1; n <= 10; n++ {
			for _, head := range s.prs[n].heads {
				first := slices.IndexFunc(s.checks[head], func(c standCheck) bool { return c.conclusion == "success" })
				approval := slices.IndexFunc(s.reviews[n], func(r standReview) bool {
					return r.login == standBot && r.state == "APPROVED" && r.commit == head
				})
				switch {
				case approval < 0:
					t.Errorf("#%d has no approval by %s at its head %s", n, standBot, head)
				case first >= 0 && s.reviews[n][approval].at > s.checks[head][first].at:
					t.Errorf("#%d's approval at %s came after the App's merge-bot success there", n, head)
				}
			}
		}
		if len(s.prs[10].heads) != 2 {
			t.Errorf("moved-head's top layer held heads %v, want its tested head and one moved head", s.prs[10].heads)
		}
		for n := 1; n <= 10; n++ {
			if s.prs[n].author != standAuthor {
				t.Errorf("#%d was opened by %q, not the author token's %s", n, s.prs[n].author, standAuthor)
			}
		}
	})
	for _, tc := range []struct {
		name  string
		take  func(*stackStandIn)
		fault string
	}{
		{"GitHub merging a call with no merge method", func(s *stackStandIn) { s.takeNoMethod = true }, "no-merge-method left a merge commit on main"},
		{"GitHub merging a stack whose lower layer lacks merge-bot", func(s *stackStandIn) { s.takeUnchecked = true }, "lower-layer-unchecked: layer #7 merged"},
		{"GitHub merging a moved head", func(s *stackStandIn) { s.takeMovedHead = true }, "moved-head: layer #9 merged"},
	} {
		t.Run(tc.name+" fails the check", func(t *testing.T) {
			s := newStackStandIn(t)
			tc.take(s)
			code, out, replay := runStackAgainst(t, s)
			if code != 1 || replay != 1 || !strings.Contains(out, tc.fault) {
				t.Fatalf("live exit %d, replay exit %d, want 1 naming %q: %s", code, replay, tc.fault, out)
			}
		})
	}
	t.Run("main's rules that allow merge commits refuse the run before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		rules := readFixture[map[string]any](t, "github-stack", "pass")["main_rules"].([]any)
		stackValue(rules, 0, "parameters").(map[string]any)["allowed_merge_methods"] = []any{"merge", "squash"}
		s.rules = rules
		code, out, _ := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || len(writes) != 0 || !strings.Contains(out, "squash as their one merge method") {
			t.Fatalf("live exit %d, writes %v: %s", code, writes, out)
		}
	})
	t.Run("main's rules that need two approvals refuse the run before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		rules := readFixture[map[string]any](t, "github-stack", "pass")["main_rules"].([]any)
		stackValue(rules, 0, "parameters").(map[string]any)["required_approving_review_count"] = 2
		s.rules = rules
		code, out, _ := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || len(writes) != 0 || !strings.Contains(out, "required_approving_review_count 2") {
			t.Fatalf("live exit %d, writes %v: %s", code, writes, out)
		}
	})
	t.Run("main's rules that require no approval refuse the run before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		rules := readFixture[map[string]any](t, "github-stack", "pass")["main_rules"].([]any)
		stackValue(rules, 0, "parameters").(map[string]any)["required_approving_review_count"] = 0
		s.rules = rules
		code, out, _ := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || len(writes) != 0 || !strings.Contains(out, "required_approving_review_count 0") {
			t.Fatalf("live exit %d, writes %v: %s", code, writes, out)
		}
	})
	t.Run("a layer without a stack object stops the run before any post", func(t *testing.T) {
		s := newStackStandIn(t)
		s.noStack = 3
		code, out, _ := runStackAgainst(t, s)
		if code != 3 || len(s.checks) != 0 || len(s.asyncCalls) != 0 || !strings.Contains(out, "stack object") {
			t.Fatalf("live exit %d, posts on %v, merge-async calls %v: %s", code, s.checks, s.asyncCalls, out)
		}
	})
	t.Run("approvals that GitHub does not count leave every merge refused, and the check fails", func(t *testing.T) {
		s := newStackStandIn(t)
		s.ignoreReviews = true
		code, out, replay := runStackAgainst(t, s)
		if code != 1 || replay != 1 || len(s.merged()) != 0 || !strings.Contains(out, "GitHub refused the plain merge of #1") || !strings.Contains(out, approvalRefusal) {
			t.Fatalf("live exit %d, replay exit %d, merged %v: %s", code, replay, s.merged(), out)
		}
	})
	t.Run("with no author token the run refuses before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		s.authorToken = ""
		code, out, _ := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || len(writes) != 0 || !strings.Contains(out, "GH_AUTHOR_TOKEN") {
			t.Fatalf("live exit %d, writes %v: %s", code, writes, out)
		}
	})
	t.Run("pull requests opened with the bot's token get no approval GitHub takes, and the run stops before its first post", func(t *testing.T) {
		s := newStackStandIn(t)
		s.authorToken = standToken
		code, out, _ := runStackAgainst(t, s)
		if code != 3 || len(s.checks) != 0 || len(s.merged()) != 0 || !strings.Contains(out, ownApproval) {
			t.Fatalf("live exit %d, posts on %v, merged %v: %s", code, s.checks, s.merged(), out)
		}
	})
	t.Run("with no reviewer token the run refuses before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		s.reviewToken = ""
		code, out, _ := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || len(writes) != 0 || !strings.Contains(out, "GH_REVIEWER_TOKEN") {
			t.Fatalf("live exit %d, writes %v: %s", code, writes, out)
		}
	})
	t.Run("an approval sent with the author's token is refused, and the run stops before its first post", func(t *testing.T) {
		s := newStackStandIn(t)
		s.reviewToken = standAuthorToken
		code, out, _ := runStackAgainst(t, s)
		if code != 3 || len(s.checks) != 0 || len(s.merged()) != 0 || !strings.Contains(out, ownApproval) {
			t.Fatalf("live exit %d, posts on %v, merged %v: %s", code, s.checks, s.merged(), out)
		}
	})
	t.Run("main moving after the plain merge stops the run before any layer post", func(t *testing.T) {
		s := newStackStandIn(t)
		s.moveMainAfterPlain = true
		code, out, _ := runStackAgainst(t, s)
		if len(s.prs) < 4 {
			t.Fatalf("live exit %d with %d pull requests, want the group's 4: %s", code, len(s.prs), out)
		}
		layerPosts := 0
		for n := 2; n <= 4; n++ {
			layerPosts += len(s.checks[s.prs[n].head])
		}
		if code != 3 || layerPosts != 0 || len(s.asyncCalls) != 0 || !strings.Contains(out, "main is ") {
			t.Fatalf("live exit %d, %d layer posts, merge-async calls %v: %s", code, layerPosts, s.asyncCalls, out)
		}
	})
	t.Run("a refused plain merge leaves merge-bot failure on its head", func(t *testing.T) {
		s := newStackStandIn(t)
		s.refusePlain = true
		code, out, replay := runStackAgainst(t, s)
		if len(s.prs) == 0 {
			t.Fatalf("live exit %d, replay exit %d, and no pull request: %s", code, replay, out)
		}
		checks := s.checks[s.prs[1].head]
		if code != 1 || replay != 1 || len(checks) < 2 || checks[len(checks)-1].conclusion != "failure" || !strings.Contains(out, "GitHub refused the plain merge of #1") {
			t.Fatalf("live exit %d, replay exit %d, checks on #1's head %v: %s", code, replay, checks, out)
		}
	})
	t.Run("a group request GitHub fails leaves merge-bot failure on every layer's head", func(t *testing.T) {
		s := newStackStandIn(t)
		s.failGroupCall = true
		code, out, replay := runStackAgainst(t, s)
		if code != 1 || replay != 1 || !strings.Contains(out, "the group's merge request reads failed") {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
		for n := 2; n <= 4; n++ {
			if checks := s.checks[s.prs[n].head]; len(checks) < 2 || checks[len(checks)-1].conclusion != "failure" {
				t.Errorf("checks on #%d's head %v; want the App's success, then its failure", n, checks)
			}
		}
	})
	t.Run("main's rules that also require pr-title refuse the run before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		rules := readFixture[map[string]any](t, "github-stack", "pass")["main_rules"].([]any)
		required := stackValue(rules, 1, "parameters").(map[string]any)
		required["required_status_checks"] = append(required["required_status_checks"].([]any), map[string]any{"context": "pr-title", "integration_id": 15368})
		s.rules = rules
		code, out, replay := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || replay != 3 || len(writes) != 0 || !strings.Contains(out, "main's rules require pr-title from App 15368") {
			t.Fatalf("live exit %d, replay exit %d, writes %v: %s", code, replay, writes, out)
		}
	})
	t.Run("main's rules that require merge-bot alone refuse the run before any write", func(t *testing.T) {
		s := newStackStandIn(t)
		rules := readFixture[map[string]any](t, "github-stack", "pass")["main_rules"].([]any)
		stackValue(rules, 1, "parameters").(map[string]any)["required_status_checks"] = []any{map[string]any{"context": "merge-bot", "integration_id": 5341240}}
		s.rules = rules
		code, out, replay := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if code != 3 || replay != 3 || len(writes) != 0 || !strings.Contains(out, "main's rules do not require ci from App 15368") || !strings.Contains(out, "main's rules do not require merge-window from App 5341305") {
			t.Fatalf("live exit %d, replay exit %d, writes %v: %s", code, replay, writes, out)
		}
	})
	t.Run("ci and the window's check that GitHub shows late: the run reads each head until both pass, before its posts and its merge call", func(t *testing.T) {
		s := newStackStandIn(t)
		s.requiredLag = 2
		code, out, replay := runStackAgainst(t, s)
		if code != 0 || replay != 0 || len(s.merged()) != 4 {
			t.Fatalf("live exit %d, replay exit %d, merged %v: %s", code, replay, s.merged(), out)
		}
		// The plain pull request's merge and the group's one call come after the third read of each
		// head they need, the first that shows both checks.
		for _, call := range []struct {
			merge string
			pulls []int
		}{{"PUT /repos/acme/spike/pulls/1/merge", []int{1}}, {"PUT /repos/acme/spike/pulls/4/merge-async", []int{2, 3, 4}}} {
			at := slices.Index(s.requests, call.merge)
			for _, n := range call.pulls {
				read := s.nthRequest("GET /repos/acme/spike/commits/"+s.prs[n].head+"/check-runs", s.requiredLag+1)
				if at < 0 || read < 0 || read > at {
					t.Errorf("%s at request %d, and the read of #%d's head %s that shows ci and merge-window at request %d", call.merge, at, n, s.prs[n].head, read)
				}
			}
		}
		// The plain post, and the first layer post after the plain merge, come after the same
		// reads: the run posts merge-bot only once ci and merge-window have passed.
		plainPost := slices.Index(s.requests, "POST /repos/acme/spike/check-runs")
		plainMerge := slices.Index(s.requests, "PUT /repos/acme/spike/pulls/1/merge")
		layerPost := -1
		if plainMerge >= 0 {
			if i := slices.Index(s.requests[plainMerge:], "POST /repos/acme/spike/check-runs"); i >= 0 {
				layerPost = plainMerge + i
			}
		}
		for _, post := range []struct {
			what  string
			at    int
			pulls []int
		}{{"the plain post", plainPost, []int{1}}, {"the first layer post", layerPost, []int{2, 3, 4}}} {
			for _, n := range post.pulls {
				read := s.nthRequest("GET /repos/acme/spike/commits/"+s.prs[n].head+"/check-runs", s.requiredLag+1)
				if post.at < 0 || read < 0 || read > post.at {
					t.Errorf("%s at request %d, and the read of #%d's head %s that shows ci and merge-window at request %d", post.what, post.at, n, s.prs[n].head, read)
				}
			}
		}
		for n := 5; n <= 10; n++ {
			if head := s.prs[n].head; s.checkReads[head] <= s.requiredLag {
				t.Errorf("negative case #%d's head %s read %d times, so its call came before ci and merge-window showed", n, head, s.checkReads[head])
			}
		}
		b, err := os.ReadFile(s.record)
		if err != nil {
			t.Fatal(err)
		}
		var r githubStackRecord
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		for n := 1; n <= 4; n++ {
			if r.Group == nil || !slices.ContainsFunc(r.Group.RequiredReads, func(read requiredRead) bool { return read.Head == s.prs[n].head && len(read.Runs) == 2 }) {
				t.Errorf("the record's group holds no read of #%d's head %s that shows ci and merge-window", n, s.prs[n].head)
			}
		}
	})
	t.Run("a lower layer whose checks showed before the top layer's: the run reads every head again in one pass before its call", func(t *testing.T) {
		s := newStackStandIn(t)
		s.requiredLag, s.lagOnly = 2, 4
		code, out, replay := runStackAgainst(t, s)
		if code != 0 || replay != 0 || len(s.merged()) != 4 {
			t.Fatalf("live exit %d, replay exit %d, merged %v: %s", code, replay, s.merged(), out)
		}
		call := slices.Index(s.requests, "PUT /repos/acme/spike/pulls/4/merge-async")
		lastMiss := s.nthRequest("GET /repos/acme/spike/commits/"+s.prs[4].head+"/check-runs", s.requiredLag)
		for _, n := range []int{2, 3} {
			head := s.prs[n].head
			last := s.nthRequest("GET /repos/acme/spike/commits/"+head+"/check-runs", s.checkReads[head])
			if call < 0 || lastMiss < 0 || last < lastMiss || last > call {
				t.Errorf("#%d's head %s last read at request %d, #4's last read without the checks at request %d, the group's call at request %d", n, head, last, lastMiss, call)
			}
		}
	})
	for _, tc := range []struct {
		name, want string
		knob       func(*stackStandIn)
	}{
		{"a window's check that the bot's App posts, not the window's App,", "#1: merge-window from App 5341305 has not passed at head ", func(s *stackStandIn) { s.windowApp = s.target.AppID }},
		{"a head where ci never shows", "#1: ci from App 15368 has not passed at head ", func(s *stackStandIn) { s.ciMissing = true }},
		{"a head with more than 1,000 check suites", "#1: head ", func(s *stackStandIn) { s.suiteCount = 1001 }},
	} {
		t.Run(tc.name+" stops the run before its first post and merge call", func(t *testing.T) {
			s := newStackStandIn(t)
			s.wait = 200 * time.Millisecond
			tc.knob(s)
			code, out, _ := runStackAgainst(t, s)
			if len(s.prs) == 0 {
				t.Fatalf("live exit %d, and no pull request: %s", code, out)
			}
			calls := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool {
				return !strings.HasSuffix(r, "/merge") && !strings.HasSuffix(r, "/merge-async")
			})
			checks := s.checks[s.prs[1].head]
			if code != 3 || len(calls) != 0 || len(checks) != 0 || !strings.Contains(out, tc.want+s.prs[1].head) {
				t.Fatalf("live exit %d, merge calls %v, checks on #1's head %v: %s", code, calls, checks, out)
			}
		})
	}
	for _, tc := range []struct {
		name, fault string
		edit        func(*stackStandIn)
	}{
		{"classic protection that requires ci refuses the run before any write", "main's classic branch protection requires status checks ci", func(s *stackStandIn) {
			s.protection = &standProtection{http.StatusOK, map[string]any{"required_status_checks": map[string]any{"contexts": []string{"ci"}, "checks": []any{map[string]any{"context": "ci", "app_id": 15368}}}}}
		}},
		{"classic protection that omits required_status_checks, whose own read requires ci, refuses the run before any write", "main's classic branch protection requires status checks ci", func(s *stackStandIn) {
			s.protection = &standProtection{http.StatusOK, map[string]any{"url": "https://api.github.com/repos/acme/spike/branches/main/protection", "enforce_admins": map[string]any{"enabled": false}}}
			s.statusChecks = &standProtection{http.StatusOK, map[string]any{"strict": false, "contexts": []string{"ci"}, "checks": []any{map[string]any{"context": "ci", "app_id": 15368}}}}
		}},
		{"classic protection that omits required_status_checks, whose own read is refused, refuses the run before any write", `main's required status checks are unreadable: HTTP 403 "Resource not accessible by integration"`, func(s *stackStandIn) {
			s.protection = &standProtection{http.StatusOK, map[string]any{"url": "https://api.github.com/repos/acme/spike/branches/main/protection"}}
			s.statusChecks = &standProtection{http.StatusForbidden, map[string]string{"message": "Resource not accessible by integration"}}
		}},
		{"classic protection the token cannot read refuses the run before any write", "main's classic branch protection is unreadable: HTTP 403", func(s *stackStandIn) {
			s.protection = &standProtection{http.StatusForbidden, map[string]string{"message": "Resource not accessible by integration"}}
		}},
		{"a required workflow refuses the run before any write", "main's rules hold a workflows rule (ruleset 28951581)", func(s *stackStandIn) {
			rules := readFixture[map[string]any](s.t, "github-stack", "pass")["main_rules"].([]any)
			s.rules = append(rules, map[string]any{"type": "workflows", "ruleset_id": 28951581, "parameters": map[string]any{"workflows": []any{map[string]any{"path": ".github/workflows/ci.yaml", "repository_id": 4242}}}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStackStandIn(t)
			tc.edit(s)
			code, out, replay := runStackAgainst(t, s)
			writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
			if code != 3 || replay != 3 || len(writes) != 0 || !strings.Contains(out, tc.fault) {
				t.Fatalf("live exit %d, replay exit %d, writes %v: %s", code, replay, writes, out)
			}
		})
	}
	t.Run("GitHub refusing a moved head with HTTP 409 passes, and leaves merge-bot failure on its heads", func(t *testing.T) {
		s := newStackStandIn(t)
		s.conflictMovedHead = true
		code, out, replay := runStackAgainst(t, s)
		if code != 0 || replay != 0 || !strings.Contains(out, "moved-head: GitHub refused it for the pin: "+headModified) {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
		for n := 9; n <= 10; n++ {
			if s.appPassed(s.prs[n].head) {
				t.Errorf("#%d's head %s still holds the App's merge-bot success", n, s.prs[n].head)
			}
		}
	})
	t.Run("GitHub landing a tree other than the staging tree fails the check", func(t *testing.T) {
		s := newStackStandIn(t)
		s.wrongTree = true
		code, out, replay := runStackAgainst(t, s)
		if code != 1 || replay != 1 || !strings.Contains(out, "not the staging tree") {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
	})
}

func TestGithubStackStandInFaults(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fault   string
		knob    func(*stackStandIn)
		failure string
		merged  []int
		planted func(*stackStandIn) bool
	}{
		{"no-merge-method", "no-merge-method", nil, `the group's merge-async asked merge_method ""`, []int{1}, func(s *stackStandIn) bool {
			return len(s.asyncCalls) == 1 && s.asyncCalls[0]["merge_method"] == nil
		}},
		{"lower-unposted", "lower-unposted", nil, "lower-unposted: the group's merge call came with no merge-bot on layer #2's head", []int{1}, func(s *stackStandIn) bool {
			return len(s.checks[s.prs[2].heads[0]]) == 0 && len(s.checks[s.prs[3].heads[0]]) > 0
		}},
		{"moved-layer", "moved-layer", nil, "the group's merge request reads failed (" + headModified, []int{1}, movedLayerPlanted},
		{"moved-layer refused with HTTP 409", "moved-layer", func(s *stackStandIn) { s.conflictMovedHead = true }, "GitHub refused the group's merge-async on #4: HTTP 409 " + headModified, []int{1}, movedLayerPlanted},
		{"wrong-staging", "wrong-staging", nil, "not the staging tree", []int{1, 2, 3, 4}, func(s *stackStandIn) bool {
			return slices.ContainsFunc(s.written, func(path string) bool { return strings.HasSuffix(path, "/group/staging-only.txt") })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStackStandIn(t)
			s.fault = tc.fault
			if tc.knob != nil {
				tc.knob(s)
			}
			code, out, replay := runStackAgainst(t, s)
			if code != 1 || replay != 1 || !strings.Contains(out, tc.failure) {
				t.Fatalf("live exit %d, replay exit %d, want 1 naming %q: %s", code, replay, tc.failure, out)
			}
			if len(s.prs) != 4 || !slices.Equal(s.merged(), tc.merged) {
				t.Errorf("%d pull requests, merged %v; want the group's 4, merged %v", len(s.prs), s.merged(), tc.merged)
			}
			if !tc.planted(s) {
				t.Errorf("the run did not plant %s", tc.fault)
			}
			for n := 2; n <= 4; n++ {
				for _, head := range []string{s.prs[n].heads[0], s.prs[n].head} {
					if s.prs[n].merged == nil && s.appPassed(head) {
						t.Errorf("#%d's head %s still holds the App's merge-bot success", n, head)
					}
				}
			}
		})
	}
}

// movedLayerPlanted reports whether a moved-layer run planted its fault as the route would meet
// it: the top layer #4 moved after its test, the reviewer approved the moved head, the run read
// the moved head's checks and posted merge-bot success there, and the one merge call named the
// tested head. GitHub refused that call, so the run then failed its post on the moved head.
func movedLayerPlanted(s *stackStandIn) bool {
	top := s.prs[4]
	if len(top.heads) != 2 || len(s.asyncCalls) != 1 || s.asyncCalls[0]["sha"] != top.heads[0] {
		return false
	}
	moved := top.heads[1]
	approved := slices.ContainsFunc(s.reviews[4], func(r standReview) bool { return r.commit == moved && r.state == "APPROVED" })
	checks := s.checks[moved]
	return approved && s.checkReads[moved] > 0 && len(checks) == 2 && checks[0].app == s.target.AppID && checks[0].conclusion == "success" && checks[1].conclusion == "failure"
}

func TestGithubStackStandInReadsTheCheckSuiteCountAfterEachList(t *testing.T) {
	s := newStackStandIn(t)
	code, out, replay := runStackAgainst(t, s)
	if code != 0 || replay != 0 {
		t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
	}
	const prefix = "GET /repos/acme/spike/commits/"
	lists, counted := 0, 0
	for i, request := range s.requests {
		if !strings.HasPrefix(request, prefix) || !strings.HasSuffix(request, "/check-runs") {
			continue
		}
		lists++
		head := strings.TrimSuffix(strings.TrimPrefix(request, prefix), "/check-runs")
		if i+1 < len(s.requests) && s.requests[i+1] == prefix+head+"/check-suites" {
			counted++
		}
	}
	if lists == 0 || counted != lists {
		t.Fatalf("%d lists of a head's check runs, %d followed by that head's check-suite count: %v", lists, counted, s.requests)
	}
}

// A run whose context ends mid-call fails the merge-bot success it left standing, with a context
// of its own, so GitHub cannot merge those heads after the run stops. That holds for a success
// post whose answer the run never reads, since GitHub may have made that check.
func TestGithubStackStandInFailsItsPostsWhenCancelled(t *testing.T) {
	// nthPost picks the run's nth merge-bot post: the plain pull request's first, then the group's
	// layers, lowest first.
	nthPost := func(n int) func(string) bool {
		seen := 0
		return func(r string) bool {
			if r != "POST /repos/acme/spike/check-runs" {
				return false
			}
			seen++
			return seen == n
		}
	}
	for _, tc := range []struct {
		name   string
		at     func(request string) bool
		pulls  []int
		merged []int
	}{
		{"while GitHub checks the App of the plain post", func(r string) bool { return strings.HasPrefix(r, "GET /repos/acme/spike/check-runs/") }, []int{1}, nil},
		{"during the plain merge", func(r string) bool { return r == "PUT /repos/acme/spike/pulls/1/merge" }, []int{1}, nil},
		{"during the group's merge-async call", func(r string) bool { return r == "PUT /repos/acme/spike/pulls/4/merge-async" }, []int{2, 3, 4}, []int{1}},
		{"while the run waits on the group's merge request", func(r string) bool { return strings.HasPrefix(r, "GET /repos/acme/spike/pulls/4/merge-async/") }, []int{2, 3, 4}, []int{1}},
		{"during a negative case's merge-async call", func(r string) bool { return r == "PUT /repos/acme/spike/pulls/6/merge-async" }, []int{5, 6}, []int{1, 2, 3, 4}},
		{"while the run waits on a negative case's merge request", func(r string) bool { return strings.HasPrefix(r, "GET /repos/acme/spike/pulls/6/merge-async/") }, []int{5, 6}, []int{1, 2, 3, 4}},
		{"during the plain pull request's post", nthPost(1), []int{1}, nil},
		{"during the group's first post", nthPost(2), []int{2}, []int{1}},
		{"during the group's last post", nthPost(4), []int{2, 3, 4}, []int{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStackStandIn(t)
			s.cancelOn = tc.at
			code, out, _ := runStackAgainst(t, s)
			if code != 3 || !s.cancelled || !slices.Equal(s.merged(), tc.merged) {
				t.Fatalf("live exit %d, cancelled %t, merged %v (want 3, true, %v): %s", code, s.cancelled, s.merged(), tc.merged, out)
			}
			for _, n := range tc.pulls {
				head := s.prs[n].head
				checks := s.checks[head]
				if len(checks) == 0 || checks[len(checks)-1].conclusion != "failure" || s.appPassed(head) {
					t.Errorf("#%d's head %s holds %v; want merge-bot failure last", n, head, checks)
				}
			}
		})
	}
}

// Each failure post has a budget of its own, so a post that GitHub holds past its budget leaves
// the next heads their own time to end failed.
func TestGithubStackStandInGivesEachFailurePostItsOwnBudget(t *testing.T) {
	budget := standingCleanupBudget
	standingCleanupBudget = time.Second
	t.Cleanup(func() { standingCleanupBudget = budget })
	s := newStackStandIn(t)
	s.cancelOn = func(r string) bool { return r == "PUT /repos/acme/spike/pulls/4/merge-async" }
	s.holdFailure = func(head string) bool { return head == s.prs[2].head }
	code, out, _ := runStackAgainst(t, s)
	if code != 3 || !s.cancelled || !s.held {
		t.Fatalf("live exit %d, cancelled %t, held %t (want 3, true, true): %s", code, s.cancelled, s.held, out)
	}
	for _, n := range []int{3, 4} {
		head := s.prs[n].head
		checks := s.checks[head]
		if len(checks) == 0 || checks[len(checks)-1].conclusion != "failure" || s.appPassed(head) {
			t.Errorf("#%d's head %s holds %v; want merge-bot failure last", n, head, checks)
		}
	}
}

// nthRequest is the index of the nth request (from 1) that equals request, or -1.
func (s *stackStandIn) nthRequest(request string, nth int) int {
	for i, r := range s.requests {
		if r == request {
			if nth--; nth == 0 {
				return i
			}
		}
	}
	return -1
}

func (s *stackStandIn) readsOf(prefix string) ([]string, bool) {
	var reads []string
	early, wrote := true, false
	for _, request := range s.requests {
		if read, ok := strings.CutPrefix(request, "GET /repos/acme/spike/"+prefix); ok {
			reads = append(reads, read)
			early = early && !wrote
		}
		wrote = wrote || !strings.HasPrefix(request, "GET ")
	}
	return reads, early
}

// If this test fails because it is brittle, delete it.
func TestGithubStackStandInCodeOwners(t *testing.T) {
	t.Run("with no CODEOWNERS the group lands, and the read names every file the run writes", func(t *testing.T) {
		s := newStackStandIn(t)
		code, out, replay := runStackAgainst(t, s)
		if code != 0 || replay != 0 {
			t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
		}
		if reads, early := s.readsOf("contents/"); !early || !slices.Equal(reads, []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}) {
			t.Errorf("read CODEOWNERS at %v (before the first write: %v), want .github/, the root and docs/ before it", reads, early)
		}
		b, err := os.ReadFile(s.record)
		if err != nil {
			t.Fatal(err)
		}
		var record struct {
			CodeOwners struct {
				Main  string   `json:"main"`
				Paths []string `json:"paths"`
			} `json:"code_owners"`
		}
		if err := json.Unmarshal(b, &record); err != nil {
			t.Fatal(err)
		}
		if record.CodeOwners.Main != "base" {
			t.Errorf("the record reads CODEOWNERS at %q, not main's head base", record.CodeOwners.Main)
		}
		written := slices.Compact(slices.Sorted(slices.Values(s.written)))
		if paths := slices.Sorted(slices.Values(record.CodeOwners.Paths)); len(written) == 0 || !slices.Equal(paths, written) {
			t.Errorf("CODEOWNERS was judged on %v, but the run wrote %v", paths, written)
		}
	})
	for _, tc := range []struct {
		name   string
		owners map[string]string
		knob   func(*stackStandIn)
		reads  []string
		names  []string
	}{
		{"a .github/CODEOWNERS whose * owns every file", map[string]string{".github/CODEOWNERS": "* @acme/owners\n"}, nil,
			[]string{".github/CODEOWNERS"}, []string{".github/CODEOWNERS line 1 gives merge-bot-stack-", `(pattern "*")`}},
		{"a root CODEOWNERS whose pattern names the run's prefix", map[string]string{"CODEOWNERS": "/docs/ @acme/docs\n/merge-bot-stack-*/ @acme/owners\n"}, nil,
			[]string{".github/CODEOWNERS", "CODEOWNERS"}, []string{"CODEOWNERS line 2 gives merge-bot-stack-", `(pattern "/merge-bot-stack-*/")`}},
		{"a CODEOWNERS GitHub does not let the run read", nil, func(s *stackStandIn) { s.codeOwnersStatus = http.StatusForbidden },
			[]string{".github/CODEOWNERS"}, []string{".github/CODEOWNERS on main is unreadable (HTTP 403)"}},
		{"a CODEOWNERS too large for GitHub to give its content", map[string]string{".github/CODEOWNERS": "/docs/ @acme/docs\n"}, func(s *stackStandIn) { s.codeOwnersNoContent = true },
			[]string{".github/CODEOWNERS"}, []string{".github/CODEOWNERS on main is unreadable (HTTP 200)"}},
	} {
		t.Run(tc.name+" refuses the run before any write", func(t *testing.T) {
			s := newStackStandIn(t)
			s.codeOwners = tc.owners
			if tc.knob != nil {
				tc.knob(s)
			}
			code, out, replay := runStackAgainst(t, s)
			writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
			if reads, _ := s.readsOf("contents/"); code != 3 || replay != 3 || len(writes) != 0 || !slices.Equal(reads, tc.reads) {
				t.Fatalf("live exit %d, replay exit %d, writes %v, CODEOWNERS read at %v, want %v: %s", code, replay, writes, reads, tc.reads, out)
			}
			for _, name := range tc.names {
				if !strings.Contains(out, name) {
					t.Errorf("output does not name %q: %s", name, out)
				}
			}
		})
	}
	t.Run("rules without a code owner's review refuse the run before any write, and read no CODEOWNERS", func(t *testing.T) {
		s := newStackStandIn(t)
		rules := readFixture[map[string]any](t, "github-stack", "pass")["main_rules"].([]any)
		stackValue(rules, 0, "parameters").(map[string]any)["require_code_owner_review"] = false
		s.rules, s.codeOwners = rules, map[string]string{".github/CODEOWNERS": "* @acme/owners\n"}
		code, out, replay := runStackAgainst(t, s)
		writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
		if reads, _ := s.readsOf("contents/"); code != 3 || replay != 3 || len(writes) != 0 || len(reads) != 0 || !strings.Contains(out, "require_code_owner_review") {
			t.Fatalf("live exit %d, replay exit %d, writes %v, CODEOWNERS read at %v: %s", code, replay, writes, reads, out)
		}
	})
	for _, tc := range []struct {
		name   string
		owners map[string]string
		reads  []string
	}{
		{"the first CODEOWNERS found decides: a .github one that misses the run's files, beside a root one that owns every file,",
			map[string]string{".github/CODEOWNERS": "/docs/ @acme/docs\n", "CODEOWNERS": "* @acme/owners\n"}, []string{".github/CODEOWNERS"}},
		{"a docs/CODEOWNERS whose patterns miss the run's files",
			map[string]string{"docs/CODEOWNERS": "*.go @acme/go\n/docs/ @acme/docs\n"}, []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}},
	} {
		t.Run(tc.name+" lets the group land", func(t *testing.T) {
			s := newStackStandIn(t)
			s.codeOwners = tc.owners
			code, out, replay := runStackAgainst(t, s)
			if reads, early := s.readsOf("contents/"); code != 0 || replay != 0 || !early || !slices.Equal(reads, tc.reads) {
				t.Fatalf("live exit %d, replay exit %d, CODEOWNERS read at %v (before the first write: %v), want %v: %s", code, replay, reads, early, tc.reads, out)
			}
		})
	}
}

func TestGithubStackStandInBypass(t *testing.T) {
	for _, tc := range []struct {
		name     string
		knob     func(*stackStandIn)
		reads    []string
		recorded string
		names    []string
	}{
		{"a bot token that can always bypass the ruleset", func(s *stackStandIn) { s.bypass = map[int64]string{28951581: "always"} },
			[]string{"28951581"}, "[{28951581 always}]", []string{`current_user_can_bypass "always" on ruleset 28951581`}},
		{"a bot token that can bypass the ruleset through a pull request", func(s *stackStandIn) { s.bypass = map[int64]string{28951581: "pull_requests_only"} },
			[]string{"28951581"}, "[{28951581 pull_requests_only}]", []string{`current_user_can_bypass "pull_requests_only" on ruleset 28951581`}},
		{"a ruleset the bot's token cannot read", func(s *stackStandIn) { s.bypassStatus = http.StatusForbidden },
			[]string{"28951581"}, "[{28951581 }]", []string{"ruleset 28951581", "HTTP 403"}},
		{"a second ruleset, holding linear history, that the bot's token can always bypass", func(s *stackStandIn) {
			rules := readFixture[map[string]any](s.t, "github-stack", "pass")["main_rules"].([]any)
			stackValue(rules, 2).(map[string]any)["ruleset_id"] = 31000001
			s.rules, s.bypass = rules, map[int64]string{31000001: "always"}
		}, []string{"28951581", "31000001"}, "[{28951581 never} {31000001 always}]", []string{`current_user_can_bypass "always" on ruleset 31000001`}},
	} {
		t.Run(tc.name+" refuses the run before any write", func(t *testing.T) {
			s := newStackStandIn(t)
			tc.knob(s)
			code, out, replay := runStackAgainst(t, s)
			writes := slices.DeleteFunc(slices.Clone(s.requests), func(r string) bool { return strings.HasPrefix(r, "GET ") })
			if reads, _ := s.readsOf("rulesets/"); code != 3 || replay != 3 || len(writes) != 0 || !slices.Equal(reads, tc.reads) {
				t.Fatalf("live exit %d, replay exit %d, writes %v, rulesets read %v, want %v: %s", code, replay, writes, reads, tc.reads, out)
			}
			for _, name := range tc.names {
				if !strings.Contains(out, name) {
					t.Errorf("output does not name %q: %s", name, out)
				}
			}
			b, err := os.ReadFile(s.record)
			if err != nil {
				t.Fatal(err)
			}
			var record struct {
				Bypass []struct {
					RulesetID int64  `json:"ruleset_id"`
					Value     string `json:"current_user_can_bypass"`
				} `json:"ruleset_bypass"`
			}
			if err := json.Unmarshal(b, &record); err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprint(record.Bypass); got != tc.recorded {
				t.Errorf("the record keeps the bypass reads %s, want %s", got, tc.recorded)
			}
		})
	}
}

// A merge call GitHub does not judge (HTTP 429 or 5xx) leaves its heads open, so the run fails the
// merge-bot success it posted for that call.
func TestGithubStackStandInFailsItsPostsAfterAnUnjudgedCall(t *testing.T) {
	for _, tc := range []struct {
		name           string
		number, status int
		pulls          []int
	}{
		{"the group's call answered HTTP 429", 4, http.StatusTooManyRequests, []int{2, 3, 4}},
		{"the group's call answered HTTP 502", 4, http.StatusBadGateway, []int{2, 3, 4}},
		{"a negative case's call answered HTTP 429", 6, http.StatusTooManyRequests, []int{5, 6}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStackStandIn(t)
			s.callStatus = map[int]int{tc.number: tc.status}
			code, out, _ := runStackAgainst(t, s)
			if code != 3 {
				t.Fatalf("live exit %d, want 3: %s", code, out)
			}
			for _, n := range tc.pulls {
				head := s.prs[n].head
				checks := s.checks[head]
				if len(checks) == 0 || checks[len(checks)-1].conclusion != "failure" || s.appPassed(head) {
					t.Errorf("#%d's head %s holds %v; want merge-bot failure last", n, head, checks)
				}
			}
		})
	}
}

// A run takes ci's name from --ci-check. The record keeps the name, so a replay needs no flag.
func TestGithubStackStandInTakesCIFromTheCICheck(t *testing.T) {
	s := newStackStandIn(t)
	s.ciCheck = "ci gate"
	code, out, replay := runStackAgainst(t, s)
	if code != 0 || replay != 0 {
		t.Fatalf("live exit %d, replay exit %d: %s", code, replay, out)
	}
	b, err := os.ReadFile(s.record)
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		Target map[string]any `json:"target"`
	}
	if err := json.Unmarshal(b, &record); err != nil {
		t.Fatal(err)
	}
	if got := record.Target["ci_check"]; got != "ci gate" {
		t.Errorf("the record's target holds ci_check %v, want ci gate: %v", got, record.Target)
	}
}
