//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const AfterMergeProject = "ACME"

type AfterMergeGitHub struct {
	Mu                sync.Mutex
	Carries           map[string][]string
	Holds             map[string][]string
	Heads             map[string]string
	Tags              map[string]string
	failing           []string
	Pulls             map[int]map[string]any
	PullStatus        map[int]int
	Compares          map[string]int
	PullReads         map[int]int
	commitPulls       map[string][]map[string]any
	BeforeExactBranch func()
	BeforeCompare     func()
	replaced          map[string]afterMergeReplacement
	renamed           map[string]afterMergeRename
	asks              map[string]int
	// repositoryReads, credentialRequests and checkReads count what Answer counts, without the lock,
	// so a test that holds the lock while GitHub answers holds no request back.
	repositoryReads, credentialRequests, checkReads atomic.Int64
}

// afterMergeRename is the repository GitHub answers for under a name after a rename
// (AfterMergeGitHub.Rename): its full name now, and its id.
type afterMergeRename struct {
	fullName string
	id       int64
}

// Rename makes GitHub answer as it does after it renamed the repository old to now: the repository
// read under either name answers with now as the full name and old's id (TestRepositoryIDOf), and
// every other read under either name answers for that repository. A repository that later takes old
// is a Replace of old, which GitHub then answers for instead.
func (g *AfterMergeGitHub) Rename(old, now string) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	if g.renamed == nil {
		g.renamed = map[string]afterMergeRename{}
	}
	rename := afterMergeRename{fullName: now, id: TestRepositoryIDOf(old)}
	g.renamed[strings.ToLower(old)], g.renamed[strings.ToLower(now)] = rename, rename
}

// AsksUnder is how many compare, branch ref and pull request reads GitHub answered under repo. The
// repository read is not counted.
func (g *AfterMergeGitHub) AsksUnder(repo string) int {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	return g.asks[strings.ToLower(repo)]
}

// asked counts a read under the repository of r's path; it is called with the fixture lock held.
func (g *AfterMergeGitHub) asked(r *http.Request) {
	if g.asks == nil {
		g.asks = map[string]int{}
	}
	g.asks[strings.ToLower(r.PathValue("owner")+"/"+r.PathValue("repo"))]++
}

// AfterMergeRequests counts the requests that the fixture answered, by what they ask: a repository
// (GET /repos/{owner}/{repo}), a credential (the App's installation and its token), and every other
// read, which the checks of a result or a close make. The fixture answers none 304, so GitHub charges
// each one.
type AfterMergeRequests struct {
	Repository, Credential, Checks int64
}

// All is the number of the requests.
func (r AfterMergeRequests) All() int64 {
	return r.Repository + r.Credential + r.Checks
}

// Since is what r counted after before.
func (r AfterMergeRequests) Since(before AfterMergeRequests) AfterMergeRequests {
	return AfterMergeRequests{Repository: r.Repository - before.Repository, Credential: r.Credential - before.Credential, Checks: r.Checks - before.Checks}
}

var afterMergeRepositoryRead = regexp.MustCompile(`^/repos/[^/]+/[^/]+$`)

// Answer counts r; the rig's GitHub server calls it for each request before it answers.
func (g *AfterMergeGitHub) Answer(r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/installation") || strings.HasPrefix(r.URL.Path, "/app/"):
		g.credentialRequests.Add(1)
	case r.Method == http.MethodGet && afterMergeRepositoryRead.MatchString(r.URL.Path):
		g.repositoryReads.Add(1)
	default:
		g.checkReads.Add(1)
	}
}

// Requests is what the fixture has answered so far (Answer).
func (g *AfterMergeGitHub) Requests() AfterMergeRequests {
	return AfterMergeRequests{Repository: g.repositoryReads.Load(), Credential: g.credentialRequests.Load(), Checks: g.checkReads.Load()}
}

// afterMergeReplacement is a repository that took a name after GitHub renamed the repository the
// fixture's pull requests are in (AfterMergeGitHub.Replace).
type afterMergeReplacement struct {
	defaultBranch string
	id            int64
	// own is whether the repository answers from a history of its own (ReplaceWithHistory), which
	// ReplacementCarry and ReplacementHold give it; a replacement without one (Replace) answers every
	// compare diverged and every commit read as held.
	own     bool
	carries map[string][]string
	holds   map[string][]string
}

// Replace makes repo the name of a repository that took it after GitHub renamed the one the
// fixture's pull requests are in: GitHub answers for repo with id and defaultBranch, and no
// compare there finds a commit that holds another.
func (g *AfterMergeGitHub) Replace(repo, defaultBranch string, id int64) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	if g.replaced == nil {
		g.replaced = map[string]afterMergeReplacement{}
	}
	g.replaced[strings.ToLower(repo)] = afterMergeReplacement{defaultBranch: defaultBranch, id: id}
}

// ReplaceWithHistory is Replace for a repository with a history of its own, as GitHub answers for
// it: a commit read there finds only a commit that history holds (ReplacementCarry,
// ReplacementHold), a compare of a commit it does not hold answers 404 Not Found, and any other
// compare answers from that history alone, not from the renamed repository's (Carry, Hold). It holds
// nothing until ReplacementCarry or ReplacementHold give it commits, such as the renamed repository's
// history that it imported.
func (g *AfterMergeGitHub) ReplaceWithHistory(repo, defaultBranch string, id int64) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	if g.replaced == nil {
		g.replaced = map[string]afterMergeReplacement{}
	}
	g.replaced[strings.ToLower(repo)] = afterMergeReplacement{
		defaultBranch: defaultBranch, id: id, own: true, carries: map[string][]string{}, holds: map[string][]string{},
	}
}

// ReplacementCarry is Carry in the history of the repository that took repo (ReplaceWithHistory).
func (g *AfterMergeGitHub) ReplacementCarry(repo, branch string, commits ...string) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	replacement := g.replaced[strings.ToLower(repo)]
	replacement.carries[branch] = append(replacement.carries[branch], commits...)
}

// ReplacementHold is Hold in the history of the repository that took repo (ReplaceWithHistory).
func (g *AfterMergeGitHub) ReplacementHold(repo, merge string, commits ...string) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	replacement := g.replaced[strings.ToLower(repo)]
	for _, commit := range commits {
		replacement.holds[commit] = append(replacement.holds[commit], merge)
	}
}

// holdsCommit is whether a replacement with a history of its own holds commit.
func (r afterMergeReplacement) holdsCommit(commit string) bool {
	for _, commits := range r.carries {
		if slices.Contains(commits, commit) {
			return true
		}
	}
	for held, merges := range r.holds {
		if held == commit || slices.Contains(merges, commit) {
			return true
		}
	}
	return false
}

// head is the last commit a replacement's history carries on branch, "" where it carries none.
func (r afterMergeReplacement) head(branch string) string {
	if commits := r.carries[branch]; len(commits) > 0 {
		return commits[len(commits)-1]
	}
	return ""
}

// compare is the compare of base with head in a replacement's own history: found is false where the
// history holds no branch base and no commit base or head, and behind is whether base holds head.
func (r afterMergeReplacement) compare(base, head string) (found, behind bool) {
	if !r.holdsCommit(head) {
		return false, false
	}
	if carried, branch := r.carries[base]; branch {
		return true, slices.Contains(carried, head)
	}
	if !r.holdsCommit(base) {
		return false, false
	}
	behind = slices.Contains(r.holds[base], head)
	for branch, commits := range r.carries {
		if base == r.head(branch) {
			behind = behind || slices.Contains(commits, head)
		}
	}
	return true, behind
}

// Commit answers GET /repos/{owner}/{repo}/commits/{sha}: the commit, except under the name of a
// repository with a history of its own that does not hold it (ReplaceWithHistory), where GitHub
// answers 422 No commit found.
func (g *AfterMergeGitHub) Commit(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	g.Mu.Lock()
	replacement, replaced := g.replaced[strings.ToLower(r.PathValue("owner")+"/"+r.PathValue("repo"))]
	missing := replaced && replacement.own && !replacement.holdsCommit(sha)
	g.Mu.Unlock()
	if missing {
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, sha)
		return
	}
	fmt.Fprintf(w, `{"sha":%q}`, sha)
}

// Repository answers GET /repos/{owner}/{repo}: the repository's id (TestRepositoryIDOf), the asked
// name as its full name and the default branch main; a replacement's own id and branch (Replace); or,
// under a name of a renamed repository, its name now and its id (Rename).
func (g *AfterMergeGitHub) Repository(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("owner") + "/" + r.PathValue("repo")
	id, fullName, branch := TestRepositoryIDOf(name), name, "main"
	g.Mu.Lock()
	if replacement, replaced := g.replaced[strings.ToLower(name)]; replaced {
		id, branch = replacement.id, replacement.defaultBranch
	} else if rename, renamed := g.renamed[strings.ToLower(name)]; renamed {
		id, fullName = rename.id, rename.fullName
	}
	g.Mu.Unlock()
	fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":%q}`, id, fullName, branch)
}

func (g *AfterMergeGitHub) Carry(branch string, commits ...string) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	g.Carries[branch] = append(g.Carries[branch], commits...)
}

func (g *AfterMergeGitHub) ShadowBranchWithTag(name, branchHead, tagHead string) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	g.Heads[name], g.Tags[name] = branchHead, tagHead
}

func (g *AfterMergeGitHub) ExactBranch(w http.ResponseWriter, r *http.Request) {
	branch := r.PathValue("branch")
	g.Mu.Lock()
	g.asked(r)
	head := g.branchHead(branch)
	if replacement, replaced := g.replaced[strings.ToLower(r.PathValue("owner")+"/"+r.PathValue("repo"))]; replaced && replacement.own {
		head = replacement.head(branch)
	}
	before := g.BeforeExactBranch
	g.Mu.Unlock()
	if before != nil {
		before()
	}
	if head == "" {
		http.NotFound(w, r)
		return
	}
	fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q}}`, "refs/heads/"+branch, head)
}

// branchHead is called with the fixture lock held.
func (g *AfterMergeGitHub) branchHead(branch string) string {
	if head := g.Heads[branch]; head != "" {
		return head
	}
	if commits := g.Carries[branch]; len(commits) > 0 {
		return commits[len(commits)-1]
	}
	return ""
}

func (g *AfterMergeGitHub) Hold(merge string, commits ...string) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	for _, commit := range commits {
		g.Holds[commit] = append(g.Holds[commit], merge)
	}
}

func (g *AfterMergeGitHub) Fail(commit string) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	g.failing = append(g.failing, commit)
}

func (g *AfterMergeGitHub) SetPull(number int, pull map[string]any, status int) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	g.Pulls[number] = pull
	if status != 0 {
		g.PullStatus[number] = status
	}
}

func (g *AfterMergeGitHub) SetCommitPulls(commit string, pulls ...map[string]any) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	if g.commitPulls == nil {
		g.commitPulls = map[string][]map[string]any{}
	}
	g.commitPulls[commit] = pulls
}

func (g *AfterMergeGitHub) CommitPulls(w http.ResponseWriter, r *http.Request) {
	g.Mu.Lock()
	pulls := append([]map[string]any{}, g.commitPulls[r.PathValue("sha")]...)
	g.Mu.Unlock()
	if err := json.NewEncoder(w).Encode(pulls); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
	}
}

func (g *AfterMergeGitHub) ComparesOf(base, head string) int {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	return g.Compares[base+"..."+head]
}

func (g *AfterMergeGitHub) PullReadsOf(number int) int {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	return g.PullReads[number]
}

func (g *AfterMergeGitHub) Compare(w http.ResponseWriter, r *http.Request) {
	base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
	g.Mu.Lock()
	g.asked(r)
	g.Compares[base+"..."+head]++
	if tag := g.Tags[base]; tag != "" {
		base = tag
	}
	failing := slices.Contains(g.failing, base) || slices.Contains(g.failing, head)
	carried, branch := g.Carries[base]
	behind := slices.Contains(carried, head)
	if !branch {
		behind = slices.Contains(g.Holds[base], head)
		for branch := range g.Carries {
			if base == g.branchHead(branch) {
				behind = behind || slices.Contains(g.Carries[branch], head)
			}
		}
	}
	found := true
	if replacement, replaced := g.replaced[strings.ToLower(r.PathValue("owner")+"/"+r.PathValue("repo"))]; replaced {
		behind = false
		if replacement.own {
			found, behind = replacement.compare(base, head)
		}
	}
	before := g.BeforeCompare
	g.Mu.Unlock()
	if before != nil {
		before()
	}
	switch {
	case failing:
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, `{"message":"Bad Gateway"}`)
	case !found:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	case behind:
		fmt.Fprint(w, `{"status":"behind"}`)
	default:
		fmt.Fprint(w, `{"status":"diverged"}`)
	}
}

func (g *AfterMergeGitHub) Pull(w http.ResponseWriter, r *http.Request) {
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	g.Mu.Lock()
	g.asked(r)
	g.PullReads[number]++
	pull, held := g.Pulls[number]
	status := g.PullStatus[number]
	rename, renamed := g.renamed[strings.ToLower(r.PathValue("owner")+"/"+r.PathValue("repo"))]
	g.Mu.Unlock()
	switch {
	case status != 0:
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
		return
	case !held:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
		return
	}
	answer := map[string]any{"updated_at": time.Now().UTC().Format(time.RFC3339Nano)}
	for name, value := range pull {
		answer[name] = value
	}
	if renamed {
		// GitHub names a renamed repository's pull request's sides by the repository's name now.
		for _, side := range []string{"head", "base"} {
			sideOf, _ := answer[side].(map[string]any)
			repository, _ := sideOf["repo"].(map[string]any)
			if repository == nil || repository["id"] != rename.id {
				continue
			}
			named := map[string]any{}
			for name, value := range sideOf {
				named[name] = value
			}
			named["repo"] = map[string]any{"id": rename.id, "full_name": rename.fullName}
			answer[side] = named
		}
	}
	body, err := json.Marshal(answer)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

func AfterMergePull(issue string, number int, head, headRef, base, merge, mergedAt string) map[string]any {
	const repo = "acme/widgets"
	repositoryID, pullID := TestPullIDs(repo, number)
	repository := map[string]any{"id": repositoryID, "full_name": repo}
	var mergeCommit any
	if merge != "" {
		mergeCommit = merge
	}
	return map[string]any{
		"id": pullID, "number": number, "title": issue + ": the work", "body": "",
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
		"user":     map[string]any{"login": "alice"}, "labels": []any{},
		"state": "closed", "merged": true, "merged_at": mergedAt, "merge_commit_sha": mergeCommit,
		"created_at": "2026-11-20T09:00:00Z",
		"head":       map[string]any{"ref": headRef, "sha": head, "repo": repository},
		"base":       map[string]any{"ref": base, "repo": repository},
	}
}

const AfterMergeReadToken = "test-after-merge-installation"

type AfterMergeStands struct {
	Answer  string   `json:"answer"`
	Reason  string   `json:"reason"`
	Roles   []string `json:"roles"`
	Results []string `json:"results"`
	Commit  string   `json:"commit"`
}

type AfterMergeBasis struct {
	Kind        string `json:"kind"`
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	MergeCommit string `json:"merge_commit"`
}

type afterMergeResult struct {
	ID           string `json:"id"`
	CommitStands *struct {
		Answer string           `json:"answer"`
		Reason string           `json:"reason"`
		Repo   string           `json:"repo"`
		Basis  *AfterMergeBasis `json:"basis"`
	} `json:"commit_stands"`
}

type AfterMergeCheck struct {
	ComparedWith    []AfterMergeBasis  `json:"compared_with"`
	ComparedNothing string             `json:"compared_nothing"`
	PassStands      AfterMergeStands   `json:"pass_stands"`
	Results         []afterMergeResult `json:"results"`
}

func (c AfterMergeCheck) Result(t *testing.T, id string) afterMergeResult {
	t.Helper()
	for _, result := range c.Results {
		if result.ID == id {
			if result.CommitStands == nil {
				t.Fatalf("the result %s carries no commit_stands", id)
			}
			return result
		}
	}
	t.Fatalf("the check holds no result %s: %+v", id, c.Results)
	return afterMergeResult{}
}

func ReadAfterMerge(t *testing.T, handler http.Handler, issue string) map[string]AfterMergeCheck {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	var read struct {
		Checks []struct {
			BlockID string `json:"block_id"`
			AfterMergeCheck
		} `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", issue, err)
	}
	checks := map[string]AfterMergeCheck{}
	for _, check := range read.Checks {
		checks[check.BlockID] = check.AfterMergeCheck
	}
	return checks
}
