package stallrates

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The head-push method: a pushed head of pull request N is a commit that carries a check suite
// whose head_branch is N's head branch. Candidates are the pull request's commits plus the before
// and after commit of each HeadRefForcePushedEvent. GraphQL lists at most 250 commits of a pull
// request; a longer one's commits come from `git rev-list refs/pull/N/head --not <base>` in a
// treeless scratch clone (base: main, or the baseRefOid of a pull request stacked on another
// branch), checked against GitHub's totalCount. A suite's branch is read from REST (head_branch),
// because GraphQL's CheckSuite.branch is null once the branch is deleted, which it is for merged
// pull requests.
//
// Extra column, not the stated method: the `before` of each head-branch suite names the branch's
// previous tip. A `before` that is not a found head is a head the method missed; it is fetched and
// followed (the chain walk) until it is a found head, 0000..., or a commit with no head-branch suite.

const (
	owner, name = "cybermonklabs", "legion"
	zeroCommit  = "0000000000000000000000000000000000000000"
	// headPushWorkers leaves one of the four shared API slots to the other rate capture.
	headPushWorkers = 3
	// keepRate is the part of each hourly budget, REST and GraphQL, left to other sessions.
	keepRate = 5000
)

const commitsQuery = `query($n:Int!,$c:String){repository(owner:"cybermonklabs",name:"legion"){pullRequest(number:$n){
 number headRefName headRefOid baseRefName baseRefOid createdAt mergedAt state
 commits(first:100,after:$c){totalCount pageInfo{hasNextPage endCursor}
  nodes{commit{oid checkSuites(first:1){totalCount}}}}}}}`

const forcePushesQuery = `query($n:Int!,$c:String){repository(owner:"cybermonklabs",name:"legion"){pullRequest(number:$n){
 timelineItems(itemTypes:[HEAD_REF_FORCE_PUSHED_EVENT],first:100,after:$c){filteredCount pageInfo{hasNextPage endCursor}
  nodes{... on HeadRefForcePushedEvent{createdAt
   beforeCommit{oid checkSuites(first:1){totalCount}} afterCommit{oid checkSuites(first:1){totalCount}}}}}}}}`

// budgetStop is a read refused because a budget runs low or GitHub refused for its rate.
type budgetStop struct{ reason string }

func (b budgetStop) Error() string { return b.reason }

type rateLeft struct {
	remaining int
	reset     int64
}

// githubAPI is gh api under the budget the head-push read keeps: it counts its calls by GitHub's
// rate resource and refuses a call once a resource has less than keepRate left before its reset.
type githubAPI struct {
	bin       string
	mu        sync.Mutex
	left      map[string]rateLeft
	leftOrder []string
	calls     map[string]int
	callOrder []string
}

func newGitHubAPI(bin string) *githubAPI {
	return &githubAPI{bin: bin, left: map[string]rateLeft{},
		calls: map[string]int{"core": 0, "graphql": 0, "cache_hits": 0}, callOrder: []string{"core", "graphql", "cache_hits"}}
}

// count adds one call of resource, under g.mu.
func (g *githubAPI) count(resource string) {
	if _, ok := g.calls[resource]; !ok {
		g.callOrder = append(g.callOrder, resource)
	}
	g.calls[resource]++
}

func (g *githubAPI) budget() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, resource := range g.leftOrder {
		left := g.left[resource]
		if left.remaining < keepRate && time.Now().Before(time.Unix(left.reset, 0)) {
			return budgetStop{fmt.Sprintf("%s budget: %d left < %d until %s", resource, left.remaining, keepRate,
				time.Unix(left.reset, 0).UTC().Format("15:04:05Z"))}
		}
	}
	return nil
}

// get is `gh api -i ARGS`: its status and rate-limit headers are read, and any answer but a 200
// is an error, never data. A failed call is tried four times in all.
func (g *githubAPI) get(args ...string) (json.RawMessage, error) {
	last := ""
	for try := range 4 {
		if err := g.budget(); err != nil {
			return nil, err
		}
		var stdout, stderr bytes.Buffer
		cmd := exec.Command(g.bin, append([]string{"api", "-i"}, args...)...)
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			return nil, err
		}
		separator := "\n\n"
		if strings.Contains(stdout.String(), "\r\n\r\n") {
			separator = "\r\n\r\n"
		}
		head, body, _ := strings.Cut(stdout.String(), separator)
		lines := splitLines(head)
		status := "?"
		if len(lines) > 0 && strings.HasPrefix(lines[0], "HTTP/") {
			if fields := strings.Fields(lines[0]); len(fields) > 1 {
				status = fields[1]
			}
		}
		headers := map[string]string{}
		for _, line := range lines[min(1, len(lines)):] {
			key, value, _ := strings.Cut(line, ":")
			headers[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(value)
		}
		if remaining, ok := headers["x-ratelimit-remaining"]; ok {
			if err := g.recordRate(headers, remaining); err != nil {
				return nil, err
			}
		}
		if err == nil && status == "200" {
			var value json.RawMessage
			jsonErr := json.Unmarshal([]byte(body), &value)
			if jsonErr == nil {
				return value, nil
			}
			last = "HTTP 200, bad JSON: " + jsonErr.Error()
		} else {
			reason := "?"
			if errLines := splitLines(strings.TrimSpace(stderr.String())); len(errLines) > 0 {
				reason = errLines[len(errLines)-1]
			}
			last = "HTTP " + status + ": " + reason + " " + tail(body, 200)
			if status == "403" || status == "429" {
				return nil, budgetStop{last}
			}
		}
		time.Sleep(time.Duration(2*(try+1)) * time.Second)
	}
	return nil, fmt.Errorf("gh api %s: %s", truncate(strings.Join(args[:min(3, len(args))], " "), 120), last)
}

func (g *githubAPI) recordRate(headers map[string]string, remaining string) error {
	resource, ok := headers["x-ratelimit-resource"]
	if !ok {
		resource = "?"
	}
	left, err := strconv.Atoi(remaining)
	if err != nil {
		return err
	}
	reset, err := strconv.ParseInt(cmp.Or(headers["x-ratelimit-reset"], "0"), 10, 64)
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.left[resource]; !ok {
		g.leftOrder = append(g.leftOrder, resource)
	}
	g.left[resource] = rateLeft{remaining: left, reset: reset}
	g.count(resource)
	return nil
}

func (g *githubAPI) graphql(query string, vars ...variable) (json.RawMessage, error) {
	raw, err := g.get(append([]string{"graphql", "-f", "query=" + query}, variableArgs(vars)...)...)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Data   json.RawMessage `json:"data"`
		Errors json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, err
	}
	if truthy(answer.Errors) || !truthy(answer.Data) {
		errorsText := []byte("null")
		if len(answer.Errors) > 0 {
			if errorsText, err = capturedJSON(answer.Errors, ""); err != nil {
				return nil, err
			}
		}
		return nil, errors.New(truncate(string(errorsText), 500))
	}
	return answer.Data, nil
}

type commitRef struct {
	Oid         string `json:"oid"`
	CheckSuites struct {
		TotalCount int `json:"totalCount"`
	} `json:"checkSuites"`
}

type forcePush struct {
	CreatedAt    string     `json:"createdAt"`
	BeforeCommit *commitRef `json:"beforeCommit"`
	AfterCommit  *commitRef `json:"afterCommit"`
}

// commitSuites is a commit and how many check suites it carries.
type commitSuites struct {
	oid    string
	suites int
}

// pullRead is what GraphQL holds of one pull request: its metadata, every commit and every force
// push.
type pullRead struct {
	Number      int    `json:"number"`
	HeadRefName string `json:"headRefName"`
	HeadRefOid  string `json:"headRefOid"`
	BaseRefName string `json:"baseRefName"`
	BaseRefOid  string `json:"baseRefOid"`
	CreatedAt   string `json:"createdAt"`
	MergedAt    string `json:"mergedAt"`
	State       string `json:"state"`
	commits     []commitSuites
	forces      []forcePush
}

// checkSuite is the part of a REST check suite the method reads, as the cache keeps it.
type checkSuite struct {
	App     *string `json:"app"`
	Branch  *string `json:"branch"`
	Before  *string `json:"before"`
	Created *string `json:"created"`
}

func (s checkSuite) on(branch string) bool { return s.Branch != nil && *s.Branch == branch }

type suitesRead struct {
	suites []checkSuite
	err    error
}

// headPushes is one run of the head-push read into out. Its reads are fields so a test can answer
// them without GitHub.
type headPushes struct {
	out        string
	controls   []int
	log        io.Writer
	api        *githubAPI
	gitMu      sync.Mutex
	suites     map[string]suitesRead
	suiteOrder []string

	listMerged  func() ([]byte, error)
	readPR      func(n int) (*pullRead, error)
	fetchSuites func(shas []string)
	chain       func(pr *pullRead, heads map[string]string) (map[string]string, map[string]bool, error)
}

func newHeadPushes(out string, controls []int, gh string, log io.Writer) *headPushes {
	h := &headPushes{out: out, controls: controls, log: log, api: newGitHubAPI(gh), suites: map[string]suitesRead{}}
	h.listMerged, h.readPR, h.fetchSuites, h.chain = h.listMergedFromGitHub, h.readPullRequest, h.fetchSuitesFromGitHub, h.walkChain
	return h
}

// HeadPushes counts the pushed heads of each merged legion/* pull request of the fixed window into
// out: per_pr.tsv, heads.json, suites.json and a cache of each commit's check suites, which a
// rerun reads before it calls GitHub. Pushes after the merge are reported apart from the pushed-head
// count, which ends at the merge. controls are pull requests read beside the cohort and reported
// alone. gh is the gh command to call. ok is false when a pull request of the cohort is UNKNOWN;
// an empty or capped cohort is an error.
func HeadPushes(out string, controls []int, gh string, log io.Writer) (bool, error) {
	return newHeadPushes(out, controls, gh, log).run()
}

func (h *headPushes) listMergedFromGitHub() ([]byte, error) {
	// The 1000-item search sometimes answers 504.
	for try := range 5 {
		var stdout, stderr bytes.Buffer
		cmd := exec.Command(h.api.bin, "pr", "list", "-R", owner+"/"+name, "--state", "merged", "--search",
			"merged:"+startText+".."+endText, "--limit", "1000", "--json", "number,headRefName,mergedAt")
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		if err == nil {
			return stdout.Bytes(), nil
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, err
		}
		said := "[]"
		if lines := splitLines(strings.TrimSpace(stderr.String())); len(lines) > 0 {
			said = "['" + lines[len(lines)-1] + "']"
		}
		fmt.Fprintf(h.log, "PR list attempt %d: %s\n", try+1, said)
		time.Sleep(time.Duration(10*(try+1)) * time.Second)
	}
	return nil, errors.New("UNKNOWN: could not read the PR list")
}

func (h *headPushes) readPullRequest(n int) (*pullRead, error) {
	var pr *pullRead
	var commits []commitSuites
	var cursor any
	total := 0
	for {
		data, err := h.api.graphql(commitsQuery, variable{"n", n}, variable{"c", cursor})
		if err != nil {
			return nil, err
		}
		var page struct {
			Repository struct {
				PullRequest *struct {
					pullRead
					Commits struct {
						TotalCount int      `json:"totalCount"`
						PageInfo   pageInfo `json:"pageInfo"`
						Nodes      []struct {
							Commit commitRef `json:"commit"`
						} `json:"nodes"`
					} `json:"commits"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := json.Unmarshal(data, &page); err != nil {
			return nil, err
		}
		read := page.Repository.PullRequest
		if read == nil {
			return nil, fmt.Errorf("#%d: GitHub has no such pull request", n)
		}
		if pr == nil {
			meta := read.pullRead
			pr = &meta
		}
		total = read.Commits.TotalCount
		for _, node := range read.Commits.Nodes {
			commits = append(commits, commitSuites{oid: node.Commit.Oid, suites: node.Commit.CheckSuites.TotalCount})
		}
		if !read.Commits.PageInfo.HasNextPage {
			break
		}
		cursor = read.Commits.PageInfo.EndCursor
	}
	if len(commits) != total {
		if len(commits) != 250 || total <= 250 {
			return nil, fmt.Errorf("#%d: read %d of %d commits", n, len(commits), total)
		}
		// GraphQL lists at most 250 commits of a pull request.
		base := pr.BaseRefOid
		if pr.BaseRefName == "main" {
			base = "main"
		}
		var err error
		if commits, err = h.commitsByGit(n, total, base); err != nil {
			return nil, err
		}
	}
	var forces []forcePush
	cursor = nil
	for {
		data, err := h.api.graphql(forcePushesQuery, variable{"n", n}, variable{"c", cursor})
		if err != nil {
			return nil, err
		}
		var page struct {
			Repository struct {
				PullRequest struct {
					TimelineItems struct {
						FilteredCount int         `json:"filteredCount"`
						PageInfo      pageInfo    `json:"pageInfo"`
						Nodes         []forcePush `json:"nodes"`
					} `json:"timelineItems"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := json.Unmarshal(data, &page); err != nil {
			return nil, err
		}
		items := page.Repository.PullRequest.TimelineItems
		forces = append(forces, items.Nodes...)
		if !items.PageInfo.HasNextPage {
			// filteredCount counts the force pushes the filter keeps; totalCount counts every
			// timeline item.
			if len(forces) != items.FilteredCount {
				return nil, fmt.Errorf("#%d: read %d of %d force pushes", n, len(forces), items.FilteredCount)
			}
			break
		}
		cursor = items.PageInfo.EndCursor
	}
	pr.commits, pr.forces = commits, forces
	return pr, nil
}

// commitsByGit is every commit of pull request n, refs/pull/n/head --not base in a treeless scratch
// clone, with the count of its check suites.
func (h *headPushes) commitsByGit(n, total int, base string) ([]commitSuites, error) {
	clone := filepath.Join(h.out, "git", "legion.git")
	git := func(args ...string) (string, error) {
		var stdout, stderr bytes.Buffer
		cmd := exec.Command("git", append([]string{"-C", clone}, args...)...)
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("git %s: %s", truncate(strings.Join(args, " "), 80), tail(strings.TrimSpace(stderr.String()), 200))
		}
		return stdout.String(), nil
	}
	oids, err := func() ([]string, error) {
		h.gitMu.Lock()
		defer h.gitMu.Unlock()
		if info, err := os.Stat(clone); err != nil || !info.IsDir() {
			if err := os.MkdirAll(filepath.Dir(clone), 0o777); err != nil {
				return nil, err
			}
			var stderr bytes.Buffer
			cmd := exec.Command("git", "clone", "-q", "--bare", "--filter=tree:0", "--no-tags", "https://github.com/"+owner+"/"+name+".git", clone)
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				return nil, fmt.Errorf("git clone: %s", tail(strings.TrimSpace(stderr.String()), 200))
			}
		}
		if _, err := git("fetch", "-q", "origin", fmt.Sprintf("+refs/pull/%d/head:refs/pull/%d/head", n, n), "+refs/heads/main:refs/heads/main"); err != nil {
			return nil, err
		}
		if base != "main" {
			if _, err := git("fetch", "-q", "origin", base); err != nil {
				return nil, err
			}
		}
		listed, err := git("rev-list", fmt.Sprintf("refs/pull/%d/head", n), "--not", base)
		return strings.Fields(listed), err
	}()
	if err != nil {
		return nil, err
	}
	if len(oids) != total {
		return nil, fmt.Errorf("#%d: git lists %d commits, GitHub %d", n, len(oids), total)
	}
	out := make([]commitSuites, 0, len(oids))
	for from := 0; from < len(oids); from += 100 {
		part := oids[from:min(from+100, len(oids))]
		aliases := make([]string, len(part))
		for j, oid := range part {
			aliases[j] = fmt.Sprintf(`c%d:object(oid:"%s"){... on Commit{checkSuites(first:1){totalCount}}}`, j, oid)
		}
		data, err := h.api.graphql(`query{repository(owner:"` + owner + `",name:"` + name + `"){` + strings.Join(aliases, " ") + `}}`)
		if err != nil {
			return nil, err
		}
		var answer struct {
			Repository map[string]*commitRef `json:"repository"`
		}
		if err := json.Unmarshal(data, &answer); err != nil {
			return nil, err
		}
		for j, oid := range part {
			commit := answer.Repository[fmt.Sprintf("c%d", j)]
			if commit == nil {
				return nil, fmt.Errorf("#%d: GitHub has no commit %s", n, oid)
			}
			out = append(out, commitSuites{oid: oid, suites: commit.CheckSuites.TotalCount})
		}
	}
	return out, nil
}

// suitesOf is every check suite of a commit, read from REST once and then from the cache.
func (h *headPushes) suitesOf(sha string) ([]checkSuite, error) {
	path := filepath.Join(h.out, "cache", sha+".json")
	if cached, err := os.ReadFile(path); err == nil {
		h.api.mu.Lock()
		h.api.count("cache_hits")
		h.api.mu.Unlock()
		var suites []checkSuite
		if err := json.Unmarshal(cached, &suites); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		return suites, nil
	}
	suites := []checkSuite{}
	total := 0
	for page := 1; ; page++ {
		raw, err := h.api.get(fmt.Sprintf("repos/%s/%s/commits/%s/check-suites?per_page=100&page=%d", owner, name, sha, page))
		if err != nil {
			return nil, err
		}
		var answer struct {
			TotalCount  int `json:"total_count"`
			CheckSuites []struct {
				App *struct {
					Slug *string `json:"slug"`
				} `json:"app"`
				HeadBranch *string `json:"head_branch"`
				Before     *string `json:"before"`
				CreatedAt  *string `json:"created_at"`
			} `json:"check_suites"`
		}
		if err := json.Unmarshal(raw, &answer); err != nil {
			return nil, err
		}
		for _, s := range answer.CheckSuites {
			suite := checkSuite{Branch: s.HeadBranch, Before: s.Before, Created: s.CreatedAt}
			if s.App != nil {
				suite.App = s.App.Slug
			}
			suites = append(suites, suite)
		}
		total = answer.TotalCount
		if len(suites) >= total || len(answer.CheckSuites) == 0 {
			break
		}
	}
	if len(suites) != total {
		return nil, fmt.Errorf("%s: read %d of %d suites", sha, len(suites), total)
	}
	encoded, err := capturedJSON(suites, "")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(path+".tmp", encoded, 0o666); err != nil {
		return nil, err
	}
	return suites, os.Rename(path+".tmp", path)
}

func (h *headPushes) setSuites(sha string, read suitesRead) {
	if _, ok := h.suites[sha]; !ok {
		h.suiteOrder = append(h.suiteOrder, sha)
	}
	h.suites[sha] = read
}

// eachAtOnce runs do for 0..n-1, headPushWorkers at a time.
func eachAtOnce(n int, do func(i int)) {
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(headPushWorkers, n) {
		wg.Go(func() {
			for i := range next {
				do(i)
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}

func (h *headPushes) fetchSuitesFromGitHub(shas []string) {
	var todo []string
	for _, sha := range shas {
		if _, ok := h.suites[sha]; !ok {
			todo = append(todo, sha)
		}
	}
	slices.Sort(todo)
	todo = slices.Compact(todo)
	reads := make([]suitesRead, len(todo))
	eachAtOnce(len(todo), func(i int) {
		suites, err := h.suitesOf(todo[i])
		reads[i] = suitesRead{suites: suites, err: err}
	})
	for i, sha := range todo {
		h.setSuites(sha, reads[i])
	}
}

// earliest is when a suite of the branch was first made on the commit, if one was.
func earliest(suites []checkSuite, branch string) (string, bool) {
	first, found := "", false
	for _, s := range suites {
		if !s.on(branch) {
			continue
		}
		created := ""
		if s.Created != nil {
			created = *s.Created
		}
		if !found || created < first {
			first, found = created, true
		}
	}
	return first, found
}

// analysis is the pushed heads of one pull request, from the suites read.
type analysis struct {
	status, note     string
	candidates       []string
	heads            map[string]string
	unreadableBefore int
}

func (h *headPushes) analyse(pr *pullRead) analysis {
	candidates := map[string]bool{}
	for _, c := range pr.commits {
		if c.suites > 0 {
			candidates[c.oid] = true
		}
	}
	unreadableBefore := 0
	for _, f := range pr.forces {
		for i, c := range []*commitRef{f.BeforeCommit, f.AfterCommit} {
			switch {
			case c == nil:
				if i == 0 {
					unreadableBefore++
				}
			case c.CheckSuites.TotalCount > 0:
				candidates[c.Oid] = true
			}
		}
	}
	sorted := slices.Sorted(maps.Keys(candidates))
	for _, sha := range sorted {
		if read, ok := h.suites[sha]; ok && read.err != nil {
			return analysis{status: "UNKNOWN", note: truncate(read.err.Error(), 200)}
		}
	}
	heads := map[string]string{}
	for _, sha := range sorted {
		read, ok := h.suites[sha]
		if !ok {
			return analysis{status: "UNKNOWN", note: sha + ": check suites unread"}
		}
		if created, found := earliest(read.suites, pr.HeadRefName); found {
			heads[sha] = created
		}
	}
	return analysis{status: "OK", candidates: sorted, heads: heads, unreadableBefore: unreadableBefore}
}

// walkChain follows each head-branch suite's `before` to heads the method missed, answering the
// heads it added and the commits it stopped at with no head-branch suite.
func (h *headPushes) walkChain(pr *pullRead, heads map[string]string) (map[string]string, map[string]bool, error) {
	known, added, gaps := maps.Clone(heads), map[string]string{}, map[string]bool{}
	frontier := slices.Sorted(maps.Keys(heads))
	for len(frontier) > 0 {
		befores := map[string]bool{}
		for _, sha := range frontier {
			for _, s := range h.suites[sha].suites {
				if s.on(pr.HeadRefName) && s.Before != nil && *s.Before != "" && *s.Before != zeroCommit {
					if _, ok := known[*s.Before]; !ok && !gaps[*s.Before] {
						befores[*s.Before] = true
					}
				}
			}
		}
		if len(befores) == 0 {
			break
		}
		next := slices.Sorted(maps.Keys(befores))
		h.fetchSuites(next)
		frontier = nil
		for _, sha := range next {
			read := h.suites[sha]
			if read.err != nil {
				return added, gaps, read.err
			}
			if created, found := earliest(read.suites, pr.HeadRefName); found {
				known[sha], added[sha] = created, created
				frontier = append(frontier, sha)
			} else {
				gaps[sha] = true
			}
		}
	}
	return added, gaps, nil
}

// byTime is heads as [sha, time] pairs, earliest first.
func byTime(heads map[string]string) [][2]string {
	pairs := make([][2]string, 0, len(heads))
	for sha, at := range heads {
		pairs = append(pairs, [2]string{sha, at})
	}
	slices.SortFunc(pairs, func(a, b [2]string) int { return strings.Compare(a[1]+a[0], b[1]+b[0]) })
	return pairs
}

var headPushColumns = []string{"number", "branch", "status", "created", "merged", "commits", "force_pushes", "candidates",
	"pushes", "pushes_while_open", "pushes_after_merge", "final_head_found", "unreadable_force_before", "chain_added",
	"chain_gaps", "pushes_with_chain", "note"}

// cell is a row value as per_pr.tsv prints it.
func cell(value any) string {
	switch value := value.(type) {
	case nil:
		return ""
	case bool:
		if value {
			return "True"
		}
		return "False"
	}
	return fmt.Sprint(value)
}

func (h *headPushes) run() (bool, error) {
	started := time.Now()
	if err := os.MkdirAll(filepath.Join(h.out, "cache"), 0o777); err != nil {
		return false, err
	}
	listed, err := h.listMerged()
	if err != nil {
		return false, err
	}
	var all []struct {
		Number      int    `json:"number"`
		HeadRefName string `json:"headRefName"`
		MergedAt    string `json:"mergedAt"`
	}
	if err := json.Unmarshal(listed, &all); err != nil {
		return false, err
	}
	// Search holds both ends of the window; the cohort is the half-open one Summarize reads.
	cohort, prs := 0, []int{}
	for _, pr := range all {
		if startText <= pr.MergedAt && pr.MergedAt < endText {
			cohort++
			if strings.HasPrefix(pr.HeadRefName, "legion/") {
				prs = append(prs, pr.Number)
			}
		}
	}
	slices.Sort(prs)
	fmt.Fprintf(h.log, "merged legion/* PRs in window: %d (of %d merged)\n", len(prs), cohort)
	if len(all) >= 1000 {
		return false, errors.New("UNKNOWN: the PR list hit --limit 1000; the window may hold more")
	}
	if len(prs) == 0 {
		return false, errors.New("UNKNOWN: empty Legion PR cohort in the fixed window")
	}
	every := slices.Clone(prs)
	for _, c := range h.controls {
		if !slices.Contains(prs, c) {
			every = append(every, c)
		}
	}

	type read struct {
		pr  *pullRead
		err error
	}
	reads := make([]read, len(every))
	eachAtOnce(len(every), func(i int) {
		pr, err := h.readPR(every[i])
		reads[i] = read{pr: pr, err: err}
	})
	var candidates []string
	readOK := 0
	for _, r := range reads {
		if r.err != nil {
			continue
		}
		readOK++
		for _, c := range r.pr.commits {
			if c.suites > 0 {
				candidates = append(candidates, c.oid)
			}
		}
		for _, f := range r.pr.forces {
			for _, c := range []*commitRef{f.BeforeCommit, f.AfterCommit} {
				if c != nil && c.CheckSuites.TotalCount > 0 {
					candidates = append(candidates, c.Oid)
				}
			}
		}
	}
	slices.Sort(candidates)
	candidates = slices.Compact(candidates)
	fmt.Fprintf(h.log, "GraphQL done in %.0fs: %d PRs read, %d candidate commits\n", time.Since(started).Seconds(), readOK, len(candidates))
	h.fetchSuites(candidates)
	fmt.Fprintf(h.log, "REST suites done in %.0fs: %d commits\n", time.Since(started).Seconds(), len(h.suites))

	rows := map[int]map[string]any{}
	for i, n := range every {
		if reads[i].err != nil {
			rows[n] = map[string]any{"number": n, "status": "UNKNOWN", "note": truncate(reads[i].err.Error(), 200)}
			continue
		}
		rows[n] = h.row(n, reads[i].pr)
	}
	if err := h.write(prs, every, rows); err != nil {
		return false, err
	}
	return h.report(prs, rows, started)
}

// row is the per_pr.tsv row of pull request n, as GraphQL read it into pr.
func (h *headPushes) row(n int, pr *pullRead) map[string]any {
	a := h.analyse(pr)
	row := map[string]any{"number": n, "branch": pr.HeadRefName, "created": pr.CreatedAt, "merged": pr.MergedAt,
		"commits": len(pr.commits), "force_pushes": len(pr.forces), "status": a.status, "note": a.note}
	if a.status != "OK" {
		return row
	}
	end := cmp.Or(pr.MergedAt, endText)
	heads := map[string]string{}
	for sha, at := range a.heads {
		if at <= end {
			heads[sha] = at
		}
	}
	added, gaps, chainErr := h.chain(pr, heads)
	maps.DeleteFunc(added, func(_, at string) bool { return at > end })
	whileOpen, afterMerge := 0, 0
	for _, at := range heads {
		if pr.CreatedAt <= at && at <= end {
			whileOpen++
		}
	}
	if pr.MergedAt != "" {
		for _, at := range a.heads {
			if at > end {
				afterMerge++
			}
		}
	}
	_, finalFound := heads[pr.HeadRefOid]
	row["candidates"], row["pushes"], row["pushes_while_open"], row["pushes_after_merge"] = len(a.candidates), len(heads), whileOpen, afterMerge
	row["final_head_found"], row["unreadable_force_before"] = finalFound, a.unreadableBefore
	if chainErr != nil {
		row["chain_added"], row["chain_gaps"], row["pushes_with_chain"] = "UNKNOWN", "UNKNOWN", "UNKNOWN"
	} else {
		row["chain_added"], row["chain_gaps"], row["pushes_with_chain"] = len(added), len(gaps), len(heads)+len(added)
	}
	row["heads"], row["chain_heads"] = byTime(heads), byTime(added)
	if len(heads) == 0 {
		row["status"], row["note"] = "UNKNOWN", "no pushed head found (enumerated nothing)"
	}
	return row
}

// write writes per_pr.tsv, the cohort's rows; heads.json, each read pull request's heads; and
// suites.json, every suite read.
func (h *headPushes) write(prs, every []int, rows map[int]map[string]any) error {
	var table strings.Builder
	table.WriteString(strings.Join(headPushColumns, "\t") + "\n")
	for _, n := range prs {
		cells := make([]string, len(headPushColumns))
		for i, column := range headPushColumns {
			cells[i] = cell(rows[n][column])
		}
		table.WriteString(strings.Join(cells, "\t") + "\n")
	}
	if err := os.WriteFile(filepath.Join(h.out, "per_pr.tsv"), []byte(table.String()), 0o666); err != nil {
		return err
	}
	heads := object{}
	for _, n := range every {
		heads = append(heads, field{key: strconv.Itoa(n), value: object{{key: "heads", value: rows[n]["heads"]}, {key: "chain_heads", value: rows[n]["chain_heads"]}}})
	}
	suites := object{}
	for _, sha := range h.suiteOrder {
		var value any = h.suites[sha].suites
		if err := h.suites[sha].err; err != nil {
			value = err.Error()
		}
		suites = append(suites, field{key: sha, value: value})
	}
	for _, file := range []struct {
		name   string
		value  any
		indent string
	}{{"heads.json", heads, " "}, {"suites.json", suites, ""}} {
		encoded, err := capturedJSON(file.value, file.indent)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(h.out, file.name), encoded, 0o666); err != nil {
			return err
		}
	}
	return nil
}

// report prints the cohort's distributions, each control's row and the calls made, and answers
// whether every pull request of the cohort was read.
func (h *headPushes) report(prs []int, rows map[int]map[string]any, started time.Time) (bool, error) {
	var good []map[string]any
	unknown := []string{}
	for _, n := range prs {
		if rows[n]["status"] == "OK" {
			good = append(good, rows[n])
		} else {
			unknown = append(unknown, strconv.Itoa(n))
		}
	}
	fmt.Fprintf(h.log, "\nPRs: %d; read OK: %d; UNKNOWN: %d [%s]\n", len(prs), len(good), len(unknown), strings.Join(unknown, ", "))
	for _, column := range []string{"pushes", "pushes_while_open", "pushes_with_chain"} {
		var xs []int
		for _, row := range good {
			if x, ok := row[column].(int); ok {
				xs = append(xs, x)
			}
		}
		if len(xs) == 0 {
			fmt.Fprintf(h.log, "%s: UNKNOWN (no PR read)\n", column)
			continue
		}
		slices.Sort(xs)
		sum := 0
		for _, x := range xs {
			sum += x
		}
		median := number{value: float64(xs[len(xs)/2]), integer: true}
		if len(xs)%2 == 0 {
			median = number{value: float64(xs[len(xs)/2-1]+xs[len(xs)/2]) / 2}
		}
		fmt.Fprintf(h.log, "%s (n=%d): median %s  p90 %d  p99 %d  max %d  mean %.2f  sum %d\n", column, len(xs), median,
			nearestRank(xs, .9), nearestRank(xs, .99), xs[len(xs)-1], float64(sum)/float64(len(xs)), sum)
	}
	for _, column := range []string{"final_head_found", "pushes_after_merge", "unreadable_force_before", "chain_added", "chain_gaps"} {
		if column == "final_head_found" {
			missed := 0
			for _, row := range good {
				if found, _ := row[column].(bool); !found {
					missed++
				}
			}
			fmt.Fprintf(h.log, "%s: %d PRs False\n", column, missed)
			continue
		}
		total, positive, unread := 0, 0, 0
		for _, row := range good {
			if x, ok := row[column].(int); ok {
				total += x
				if x > 0 {
					positive++
				}
			} else {
				unread++
			}
		}
		fmt.Fprintf(h.log, "%s: total %d, PRs >0: %d, UNKNOWN: %d\n", column, total, positive, unread)
	}
	for _, c := range h.controls {
		reported := object{}
		for _, column := range headPushColumns {
			reported = append(reported, field{key: column, value: rows[c][column]})
		}
		encoded, err := capturedJSON(reported, "")
		if err != nil {
			return false, err
		}
		fmt.Fprintf(h.log, "\ncontrol #%d: %s\n", c, encoded)
	}
	calls := make([]string, len(h.api.callOrder))
	for i, resource := range h.api.callOrder {
		calls[i] = fmt.Sprintf("'%s': %d", resource, h.api.calls[resource])
	}
	left := object{}
	for _, resource := range h.api.leftOrder {
		l := h.api.left[resource]
		left = append(left, field{key: resource, value: []any{l.remaining, time.Unix(l.reset, 0).UTC().Format("15:04:05Z")}})
	}
	leftText, err := capturedJSON(left, "")
	if err != nil {
		return false, err
	}
	fmt.Fprintf(h.log, "\ncalls: {%s}; rate left (ours, from response headers): %s\n", strings.Join(calls, ", "), leftText)
	fmt.Fprintf(h.log, "run time %.0fs\n", time.Since(started).Seconds())
	return len(unknown) == 0, nil
}

// nearestRank is the nearest-rank p-th percentile of xs, which is sorted.
func nearestRank(xs []int, p float64) int {
	return xs[max(0, int(math.Ceil(p*float64(len(xs))))-1)]
}
