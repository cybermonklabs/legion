package main

import (
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// standinAppSlug is the slug GitHub names App 5341240 by; its merges read merged_by
// legion-implementer[bot].
const standinAppSlug = "legion-implementer"

// groupsStandIn stands in for GitHub as the no-queue route meets it in a scratch repository, after
// the probe of 2026-12-18 (stack-layers-merged-probe.md): a ruleset with no merge queue; Git data;
// pull requests that GitHub squash-merges onto main as one commit with one parent; check runs with
// the App that posted each; a run of the staging workflow on a pushed staging ref whose ci-ok job
// posts its own check run; Actions' pr-title on each pull request head, and its merge-bot on a head
// that changes merge-bot-check/foreign/; and PUT /merge refused with 405 unless merge-bot from App
// 5341240 succeeded at the head, in GitHub's words. A success posted before main moved still lets
// a merge through, as arm (d) measured.
type groupsStandIn struct {
	t  *testing.T
	mu sync.Mutex

	appID int64 // the App GitHub names for the checker's posts
	// repoAs and repoID are the full_name and id GitHub answers for the scratch repository; empty
	// and 0 answer acme/spike and 42. A renamed repository's old name answers its new one.
	repoAs string
	repoID int64
	// redirectWrite answers the first write with GitHub's 307 to the same path of
	// cybermonklabs/legion, as GitHub answers a write to a renamed repository's old name.
	redirectWrite bool
	ruleset       map[string]any // the ruleset that requires merge-bot
	queueRuleset  bool           // a second ruleset holds a merge_queue rule
	twoMergeBot   bool           // a second ruleset requires merge-bot too
	// bypass is current_user_can_bypass on the ruleset as the bot's token reads it, left out when
	// empty; notMain makes the ruleset target something other than main, so GitHub applies none of
	// its rules to main.
	bypass  string
	notMain bool

	workflowsMissing  bool          // main starts without the checker's workflows
	workflowsDiffer   bool          // main starts with the staging workflow's text changed
	workflowSHAWrong  bool          // GitHub answers a workflow file with a sha that is not its blob's
	noStagingRun      bool          // a pushed staging ref starts no run
	stagingFails      bool          // the staging run's ci-ok fails
	runNeverCompletes bool          // the staging run stays in progress
	runListFails      bool          // GitHub answers a commit's run list 503
	passAgo           time.Duration // the staging's ci-ok completed this long before the run read it
	titleAfter        map[int]int   // reads of #n's head checks before pr-title succeeds there; -1 never
	titleApp          int64         // the App that posts pr-title
	newerFailed       map[int]bool  // a newer pr-title run at #n's head failed after the success
	foreignFails      bool          // the foreign workflow's merge-bot concludes failure
	refuseMerge       int           // GitHub finds the pull request of this number not mergeable
	moveMain          int           // an outside commit lands on main before the nth read after a staging push
	mergeGroupRun     bool          // Actions lists a merge_group run in the window
	queueEntry        bool          // #1's timeline holds an AddedToMergeQueueEvent
	// foreign holds the pull requests whose head the foreign workflow runs on; Actions' merge-bot
	// succeeds there from the second read of the head's checks.
	foreign map[int]bool

	writes     int // requests that are not GET
	legionHits int // requests that reached a path of cybermonklabs/legion
	seq        int
	trees      map[string]map[string]string // tree sha to path to text
	commits    map[string]standinCommit
	refs       map[string]string // "heads/main" to its commit
	pulls      []*standinPull
	runs       []map[string]any
	runReads   map[int64]int
	jobs       map[int64]map[string]any
	checks     map[string][]map[string]any // check runs by head sha
	titleReads map[int]int
	titles     []string // output titles of the checker's posts
	// log holds "read <main>", "post <sha> <conclusion>" and "merge #<n> <status>" in order.
	log            []string
	stagingPushes  []string // the staging commits pushed
	stagingRefs    []string // their branches
	readsSincePush int
}

type standinCommit struct {
	tree    string
	parents []string
}

type standinPull struct {
	number   int
	title    string
	head     string
	merged   bool
	mergedAt time.Time
	commit   string
}

func newGroupsStandIn(t *testing.T) *groupsStandIn {
	return &groupsStandIn{t: t, appID: queueWriterAppID, ruleset: standinRuleset(), bypass: "never", titleAfter: map[int]int{}, titleApp: githubActionsAppID, newerFailed: map[int]bool{}, foreign: map[int]bool{}, trees: map[string]map[string]string{}, commits: map[string]standinCommit{}, refs: map[string]string{}, runReads: map[int64]int{}, jobs: map[int64]map[string]any{}, checks: map[string][]map[string]any{}, titleReads: map[int]int{}}
}

// standinRuleset is a scratch ruleset as the check names it: linear history, squash alone, no
// merge queue, pr-title from Actions and merge-bot from App 5341240.
func standinRuleset() map[string]any {
	return map[string]any{
		"id": 12331919, "enforcement": "active", "bypass_actors": []any{},
		"rules": []any{
			map[string]any{"type": "required_linear_history"},
			map[string]any{"type": "pull_request", "parameters": map[string]any{"allowed_merge_methods": []any{"squash"}, "required_approving_review_count": 0}},
			map[string]any{"type": "required_status_checks", "parameters": map[string]any{"strict_required_status_checks_policy": false, "required_status_checks": []any{
				map[string]any{"context": "pr-title", "integration_id": 15368},
				map[string]any{"context": "merge-bot", "integration_id": queueWriterAppID},
			}}},
		},
	}
}

// rule answers the ruleset's first rule of typ, or nil.
func (s *groupsStandIn) rule(typ string) map[string]any {
	for _, rule := range s.ruleset["rules"].([]any) {
		if rule := rule.(map[string]any); rule["type"] == typ {
			return rule
		}
	}
	return nil
}

// dropRule removes the ruleset's rules of typ.
func (s *groupsStandIn) dropRule(typ string) {
	s.ruleset["rules"] = slices.DeleteFunc(s.ruleset["rules"].([]any), func(rule any) bool { return rule.(map[string]any)["type"] == typ })
}

// requiredCheck answers the ruleset's required check named context, or nil.
func (s *groupsStandIn) requiredCheck(context string) map[string]any {
	for _, check := range s.rule("required_status_checks")["parameters"].(map[string]any)["required_status_checks"].([]any) {
		if check := check.(map[string]any); check["context"] == context {
			return check
		}
	}
	return nil
}

func (s *groupsStandIn) putTree(files map[string]string) string {
	h := sha1.New()
	for _, path := range slices.Sorted(maps.Keys(files)) {
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00", path, files[path])
	}
	sha := hex.EncodeToString(h.Sum(nil))
	s.trees[sha] = files
	return sha
}

func (s *groupsStandIn) putCommit(tree string, parents ...string) string {
	s.seq++
	h := sha1.New()
	_, _ = fmt.Fprintf(h, "commit %d %s %v", s.seq, tree, parents)
	sha := hex.EncodeToString(h.Sum(nil))
	s.commits[sha] = standinCommit{tree: tree, parents: parents}
	return sha
}

// files answers the files of a commit's tree.
func (s *groupsStandIn) files(commit string) map[string]string {
	return s.trees[s.commits[commit].tree]
}

func (s *groupsStandIn) main() string { return s.refs["heads/main"] }

// begin makes main's first commit: a README, and the checker's workflows unless a test leaves them
// out or changes one.
func (s *groupsStandIn) begin() {
	files := map[string]string{"README.md": "scratch\n"}
	if !s.workflowsMissing {
		for _, w := range groupsWorkflows {
			files[w.Path] = w.Text
		}
		if s.workflowsDiffer {
			files[stagingWorkflowPath] += "# changed\n"
		}
	}
	s.refs["heads/main"] = s.putCommit(s.putTree(files))
}

// holds is whether a commit's tree holds a workflow at path whose text names each of marks.
func (s *groupsStandIn) holds(commit, path string, marks ...string) bool {
	text, ok := s.files(commit)[path]
	for _, mark := range marks {
		ok = ok && strings.Contains(text, mark)
	}
	return ok
}

func (s *groupsStandIn) pull(number int) *standinPull {
	if number < 1 || number > len(s.pulls) {
		return nil
	}
	return s.pulls[number-1]
}

func (s *groupsStandIn) pullAt(head string) *standinPull {
	for _, p := range s.pulls {
		if p.head == head {
			return p
		}
	}
	return nil
}

// changed answers the files a pull request's head commit changes from its parent.
func (s *groupsStandIn) changed(p *standinPull) map[string]string {
	head := s.commits[p.head]
	out := map[string]string{}
	parent := s.files(head.parents[0])
	for path, text := range s.trees[head.tree] {
		if parent[path] != text {
			out[path] = text
		}
	}
	return out
}

// checkRunJSON is a completed check run as GitHub answers it, its time to the second.
func checkRunJSON(id int64, name, head, conclusion string, at time.Time, app int64, slug string) map[string]any {
	return map[string]any{"id": id, "name": name, "head_sha": head, "status": "completed", "conclusion": conclusion, "completed_at": at.Truncate(time.Second), "app": map[string]any{"id": app, "slug": slug}}
}

// runsAt answers the check runs at a commit: the ones posted there, Actions' pr-title at a pull
// request head once titleAfter reads of it have passed, and Actions' merge-bot at a head the
// foreign workflow runs on from the second read. read counts a read by the checker.
func (s *groupsStandIn) runsAt(sha string, read bool) []map[string]any {
	runs := append([]map[string]any{}, s.checks[sha]...)
	if p := s.pullAt(sha); p != nil {
		if read {
			s.titleReads[p.number]++
		}
		after, delayed := s.titleAfter[p.number]
		if !delayed || after >= 0 && s.titleReads[p.number] > after {
			runs = append(runs, checkRunJSON(int64(9000+p.number), "pr-title", sha, "success", time.Now().UTC(), s.titleApp, "github-actions"))
			if s.newerFailed[p.number] {
				runs = append(runs, checkRunJSON(int64(19000+p.number), "pr-title", sha, "failure", time.Now().UTC(), s.titleApp, "github-actions"))
			}
		}
		if s.foreign[p.number] && s.titleReads[p.number] > 1 {
			conclusion := "success"
			if s.foreignFails {
				conclusion = "failure"
			}
			runs = append(runs, checkRunJSON(int64(6000+p.number), "merge-bot", sha, conclusion, time.Now().UTC(), 15368, "github-actions"))
		}
	}
	return runs
}

// refusal answers GitHub's 405 message for the first required check not passed at head, or "".
func (s *groupsStandIn) refusal(head string) string {
	runs := s.runsAt(head, false)
	for _, required := range s.rule("required_status_checks")["parameters"].(map[string]any)["required_status_checks"].([]any) {
		required := required.(map[string]any)
		context := required["context"].(string)
		app, pinned := required["integration_id"]
		var latest map[string]any
		other := false
		for _, run := range runs {
			if run["name"] != context {
				continue
			}
			if pinned && fmt.Sprint(run["app"].(map[string]any)["id"]) != fmt.Sprint(app) {
				other = true
				continue
			}
			latest = run
		}
		switch {
		case latest == nil && other:
			return fmt.Sprintf("Repository rule violations found\n\nRequired status check %q was not set by the expected GitHub app.\n\n", context)
		case latest == nil:
			return fmt.Sprintf("Repository rule violations found\n\nRequired status check %q is expected.\n\n", context)
		case latest["conclusion"] != "success":
			return fmt.Sprintf("Repository rule violations found\n\nRequired status check %q is failing.\n\n", context)
		}
	}
	return ""
}

// stagingRun starts the staging workflow's run on a pushed staging commit.
func (s *groupsStandIn) stagingRun(branch, sha string) {
	id := int64(7000 + len(s.runs))
	s.runs = append(s.runs, map[string]any{"id": id, "event": "push", "head_branch": branch, "head_sha": sha, "path": stagingWorkflowPath, "run_attempt": 1, "status": "in_progress", "conclusion": nil, "created_at": time.Now().UTC(), "updated_at": time.Now().UTC(), "head_repository": map[string]string{"full_name": "acme/spike"}})
}

// readRun completes a run on its second read, unless runNeverCompletes holds: its ci-ok job and
// check run succeed, or fail under stagingFails.
func (s *groupsStandIn) readRun(run map[string]any) {
	id := run["id"].(int64)
	s.runReads[id]++
	if s.runReads[id] < 2 || run["status"] == "completed" || s.runNeverCompletes {
		return
	}
	conclusion := "success"
	if s.stagingFails {
		conclusion = "failure"
	}
	run["status"], run["conclusion"] = "completed", conclusion
	check := int64(8000 + len(s.jobs))
	head := run["head_sha"].(string)
	s.checks[head] = append(s.checks[head], checkRunJSON(check, "ci-ok", head, conclusion, time.Now().UTC().Add(-s.passAgo), 15368, "github-actions"))
	s.jobs[id] = map[string]any{"id": check, "name": "ci-ok", "status": "completed", "conclusion": conclusion, "check_run_url": fmt.Sprintf("https://api.github.com/repos/acme/spike/check-runs/%d", check)}
}

func (s *groupsStandIn) handler() http.HandlerFunc {
	t := s.t
	s.begin()
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/repos/cybermonklabs/legion") {
			s.legionHits++
			t.Errorf("%s %s reached cybermonklabs/legion", r.Method, r.URL.Path)
			http.Error(w, "production", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet {
			s.writes++
			if s.redirectWrite {
				http.Redirect(w, r, strings.Replace(r.URL.Path, "/repos/acme/spike", "/repos/cybermonklabs/legion", 1), http.StatusTemporaryRedirect)
				return
			}
		}
		var body map[string]any
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		reply := func(status int, v any) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		path := strings.TrimPrefix(r.URL.Path, "/repos/acme/spike")
		switch {
		case r.URL.Path == "/graphql":
			s.timeline(w, body)
		case path == "":
			name, id := "acme/spike", int64(42)
			if s.repoAs != "" {
				name = s.repoAs
			}
			if s.repoID != 0 {
				id = s.repoID
			}
			reply(http.StatusOK, map[string]any{"id": id, "full_name": name, "default_branch": "main"})
		case path == "/rulesets":
			list := []any{map[string]any{"id": 12331919}}
			if s.queueRuleset {
				list = append(list, map[string]any{"id": 4242})
			}
			if s.twoMergeBot {
				list = append(list, map[string]any{"id": 4243})
			}
			reply(http.StatusOK, list)
		case path == "/rulesets/12331919":
			answer := maps.Clone(s.ruleset)
			answer["target"], answer["conditions"] = "branch", map[string]any{"ref_name": map[string]any{"include": []any{"~DEFAULT_BRANCH"}, "exclude": []any{}}}
			if s.notMain {
				answer["target"], answer["conditions"] = "tag", map[string]any{"ref_name": map[string]any{"include": []any{"refs/heads/not-main"}, "exclude": []any{}}}
			}
			if s.bypass != "" {
				answer["current_user_can_bypass"] = s.bypass
			}
			reply(http.StatusOK, answer)
		case path == "/rules/branches/main":
			// GitHub applies an active ruleset's rules to main when its target and conditions name
			// main, each with the ruleset it comes from.
			applied := []any{}
			if !s.notMain && s.ruleset["enforcement"] == "active" {
				for _, rule := range s.ruleset["rules"].([]any) {
					rule := maps.Clone(rule.(map[string]any))
					rule["ruleset_source_type"], rule["ruleset_source"], rule["ruleset_id"] = "Repository", "acme/spike", 12331919
					applied = append(applied, rule)
				}
			}
			reply(http.StatusOK, applied)
		case path == "/rulesets/4242" && s.queueRuleset:
			reply(http.StatusOK, map[string]any{"id": 4242, "enforcement": "active", "rules": []any{map[string]any{"type": "merge_queue", "parameters": map[string]any{"merge_method": "SQUASH"}}}})
		case path == "/rulesets/4243" && s.twoMergeBot:
			second := standinRuleset()
			second["id"] = 4243
			reply(http.StatusOK, second)
		case strings.HasPrefix(path, "/contents/"):
			file := strings.TrimPrefix(path, "/contents/")
			text, ok := s.files(s.main())[file]
			if r.URL.Query().Get("ref") != "main" || !ok {
				reply(http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
			sha := gitBlobSHA(text)
			if s.workflowSHAWrong {
				sha = strings.Repeat("0", 40)
			}
			reply(http.StatusOK, map[string]any{"path": file, "sha": sha, "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(text))})
		case path == "/git/ref/heads/main":
			if len(s.stagingPushes) > 0 {
				s.readsSincePush++
				if s.readsSincePush == s.moveMain {
					files := maps.Clone(s.files(s.main()))
					files["outside.txt"] = "main moved without the bot\n"
					s.refs["heads/main"] = s.putCommit(s.putTree(files), s.main())
				}
			}
			s.log = append(s.log, "read "+s.main())
			reply(http.StatusOK, map[string]any{"object": map[string]string{"sha": s.main()}})
		case strings.HasPrefix(path, "/git/commits/") && r.Method == http.MethodGet:
			sha := strings.TrimPrefix(path, "/git/commits/")
			commit, ok := s.commits[sha]
			if !ok {
				reply(http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
			parents := []any{}
			for _, p := range commit.parents {
				parents = append(parents, map[string]string{"sha": p})
			}
			reply(http.StatusOK, map[string]any{"sha": sha, "tree": map[string]string{"sha": commit.tree}, "parents": parents})
		case path == "/git/trees":
			files := maps.Clone(s.trees[fmt.Sprint(body["base_tree"])])
			for _, entry := range body["tree"].([]any) {
				entry := entry.(map[string]any)
				files[entry["path"].(string)] = entry["content"].(string)
			}
			reply(http.StatusCreated, map[string]string{"sha": s.putTree(files)})
		case path == "/git/commits":
			var parents []string
			for _, p := range body["parents"].([]any) {
				parents = append(parents, p.(string))
			}
			reply(http.StatusCreated, map[string]string{"sha": s.putCommit(body["tree"].(string), parents...)})
		case path == "/git/refs":
			ref, sha := strings.TrimPrefix(body["ref"].(string), "refs/"), body["sha"].(string)
			s.refs[ref] = sha
			if branch, ok := strings.CutPrefix(ref, "heads/"); ok && strings.HasPrefix(branch, "automation/merge-bot/") {
				s.stagingPushes, s.stagingRefs = append(s.stagingPushes, sha), append(s.stagingRefs, branch)
				s.readsSincePush = 0
				if !s.noStagingRun && s.holds(sha, stagingWorkflowPath, `"automation/merge-bot/**"`, "ci-ok:") {
					s.stagingRun(branch, sha)
				}
			}
			reply(http.StatusCreated, map[string]any{"ref": body["ref"], "object": map[string]string{"sha": sha}})
		case path == "/pulls":
			p := &standinPull{number: len(s.pulls) + 1, title: body["title"].(string), head: s.refs["heads/"+body["head"].(string)]}
			s.pulls = append(s.pulls, p)
			for file := range s.changed(p) {
				if strings.HasPrefix(file, "merge-bot-check/foreign/") && s.holds(s.main(), foreignWorkflowPath, `"merge-bot-check/foreign/**"`, "merge-bot:") {
					s.foreign[p.number] = true
				}
			}
			reply(http.StatusCreated, map[string]int{"number": p.number})
		case strings.HasPrefix(path, "/pulls/") && strings.HasSuffix(path, "/merge"):
			n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, "/pulls/"), "/merge"))
			s.merge(n, body, reply)
		case strings.HasPrefix(path, "/pulls/"):
			n, _ := strconv.Atoi(strings.TrimPrefix(path, "/pulls/"))
			p := s.pull(n)
			if p == nil {
				reply(http.StatusNotFound, map[string]string{"message": "Not Found"})
				return
			}
			answer := map[string]any{"number": n, "node_id": fmt.Sprintf("PR_%d", n), "state": "open", "merged": false, "merged_at": nil, "merged_by": nil, "merge_commit_sha": fmt.Sprintf("test-merge-%d", n), "head": map[string]string{"sha": p.head}}
			if p.merged {
				answer["state"], answer["merged"], answer["merged_at"], answer["merge_commit_sha"] = "closed", true, p.mergedAt, p.commit
				answer["merged_by"] = map[string]any{"login": standinAppSlug + "[bot]", "type": "Bot"}
			}
			reply(http.StatusOK, answer)
		case path == "/check-runs":
			head := body["head_sha"].(string)
			at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(body["completed_at"]))
			s.seq++
			run := checkRunJSON(int64(100+s.seq), body["name"].(string), head, body["conclusion"].(string), at, s.appID, standinAppSlug)
			s.checks[head] = append(s.checks[head], run)
			s.titles = append(s.titles, fmt.Sprint(body["output"].(map[string]any)["title"]))
			s.log = append(s.log, fmt.Sprintf("post %s %s", head, body["conclusion"]))
			reply(http.StatusCreated, run)
		case strings.HasPrefix(path, "/commits/") && strings.HasSuffix(path, "/check-runs"):
			runs := s.runsAt(strings.TrimSuffix(strings.TrimPrefix(path, "/commits/"), "/check-runs"), true)
			reply(http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": runs})
		case path == "/actions/runs":
			s.listRuns(r, reply)
		case strings.HasPrefix(path, "/actions/runs/") && strings.HasSuffix(path, "/attempts/1/jobs"):
			id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(path, "/actions/runs/"), "/attempts/1/jobs"), 10, 64)
			jobs := []any{}
			if job, ok := s.jobs[id]; ok {
				jobs = append(jobs, job)
			}
			reply(http.StatusOK, map[string]any{"total_count": len(jobs), "jobs": jobs})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			reply(http.StatusNotFound, map[string]string{"message": "Not Found"})
		}
	}
}

// listRuns answers the workflow runs of a commit (head_sha) or created in a window (created), as
// GitHub's run list does; each read of a staging run moves it toward completion.
func (s *groupsStandIn) listRuns(r *http.Request, reply func(int, any)) {
	runs := []any{}
	query := r.URL.Query()
	if head := query.Get("head_sha"); head != "" {
		if s.runListFails {
			reply(http.StatusServiceUnavailable, map[string]string{"message": "Service Unavailable"})
			return
		}
		for _, run := range s.runs {
			if run["head_sha"] == head {
				s.readRun(run)
				runs = append(runs, run)
			}
		}
	} else if created, ok := strings.CutPrefix(query.Get("created"), ">="); ok {
		from, err := time.Parse(time.RFC3339, created)
		if err != nil {
			s.t.Errorf("unreadable created filter %q", query.Get("created"))
		}
		for _, run := range s.runs {
			if !run["created_at"].(time.Time).Before(from) {
				runs = append(runs, run)
			}
		}
		if s.mergeGroupRun {
			runs = append(runs, map[string]any{"id": 7999, "event": "merge_group", "head_branch": "gh-readonly-queue/main/pr-1-" + s.pulls[0].head, "head_sha": "group", "path": stagingWorkflowPath, "run_attempt": 1, "status": "completed", "conclusion": "success", "created_at": time.Now().UTC()})
		}
	} else {
		s.t.Errorf("run list read with neither head_sha nor created: %s", r.URL)
	}
	reply(http.StatusOK, map[string]any{"total_count": len(runs), "workflow_runs": runs})
}

// merge answers PUT /pulls/{n}/merge as GitHub does under the scratch ruleset: squash alone, the
// pinned head, every required check passed from its pinned App, then one commit with one parent.
func (s *groupsStandIn) merge(n int, body map[string]any, reply func(int, any)) {
	p := s.pull(n)
	status, answer := http.StatusOK, map[string]any{}
	switch {
	case p == nil:
		status, answer = http.StatusNotFound, map[string]any{"message": "Not Found"}
	case p.merged:
		status, answer = http.StatusMethodNotAllowed, map[string]any{"message": "Pull Request is not mergeable"}
	case body["merge_method"] != "squash":
		status, answer = http.StatusMethodNotAllowed, map[string]any{"message": fmt.Sprintf("Merge method %v is not allowed on this repository", body["merge_method"])}
	case body["sha"] != p.head:
		status, answer = http.StatusConflict, map[string]any{"message": "Head branch was modified. Review and try the merge again."}
	case s.refusal(p.head) != "":
		status, answer = http.StatusMethodNotAllowed, map[string]any{"message": s.refusal(p.head)}
	case n == s.refuseMerge:
		status, answer = http.StatusMethodNotAllowed, map[string]any{"message": "Pull Request is not mergeable"}
	default:
		files := maps.Clone(s.files(s.main()))
		parent := s.files(s.commits[p.head].parents[0])
		for path, text := range s.changed(p) {
			if files[path] != parent[path] && files[path] != text {
				status, answer = http.StatusMethodNotAllowed, map[string]any{"message": "Pull Request is not mergeable"}
				break
			}
			files[path] = text
		}
		if status == http.StatusOK {
			p.commit = s.putCommit(s.putTree(files), s.main())
			s.refs["heads/main"] = p.commit
			p.merged, p.mergedAt = true, time.Now().UTC().Truncate(time.Second)
			answer = map[string]any{"sha": p.commit, "merged": true, "message": "Pull Request successfully merged"}
		}
	}
	s.log = append(s.log, fmt.Sprintf("merge #%d %d", n, status))
	reply(status, answer)
}

// timeline answers a pull request's merge-queue timeline: empty, or one entry of #1 under
// queueEntry.
func (s *groupsStandIn) timeline(w http.ResponseWriter, body map[string]any) {
	query, _ := body["query"].(string)
	if !strings.Contains(query, "timelineItems") {
		s.t.Errorf("unexpected GraphQL query %s", query)
		http.Error(w, "unexpected query", http.StatusBadRequest)
		return
	}
	n, _ := body["variables"].(map[string]any)["number"].(float64)
	nodes := []any{}
	if s.queueEntry && n == 1 {
		nodes = append(nodes, map[string]any{"__typename": "AddedToMergeQueueEvent", "createdAt": time.Now().UTC()})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"timelineItems": map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}, "nodes": nodes}}}}})
}

// history answers main's first-parent commits from main down to the commit stop, stop left out.
func (s *groupsStandIn) history(stop string) []standinCommit {
	var out []standinCommit
	for sha := s.main(); sha != stop && sha != ""; {
		commit := s.commits[sha]
		out = append(out, commit)
		if len(commit.parents) == 0 {
			break
		}
		sha = commit.parents[0]
	}
	return out
}
