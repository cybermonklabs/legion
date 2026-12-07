//go:build e2e

// The GitHub of the role-behaviour checks' scratch repositories (role_scratch_live_test.go): a
// stand-in of the panes' gh, scratchGitHub, over a real bare git repository that is every pull
// request's origin. Where merger_queued_conflict_github_live_test.go's stand-in holds one
// recorded merge-queue case, or a world of pull requests whose queue builds groups
// (queued_world_github_live_test.go), this one holds the pull requests a check's roles open and
// the ones its fixture opens, on a base whose rules the fixture gives (required checks, a count of
// approvals, and a merge queue or none): each answer is read from the origin at the moment it is
// asked, so a base the fixture moves or a head a role pushes is what the next read sees.
// Mergeability is git's own merge of the base and the head (`git merge-tree`), CI answers a head
// that merges cleanly with a success of each required check and starts nothing on a head that
// conflicts, as GitHub starts no pull-request workflow there, and a merge writes the merge commit
// into the origin.
//
// It reuses that stand-in's parser of gh's command lines, its GraphQL parser and pruner, and its
// printing of answers (gh's --json, --jq and api output); its gh (scratchGHScript) is a copy of
// that stand-in's script that also sends the pane's role. It answers the commands
// and REST and GraphQL reads the role prompts and skill://legion-pr-state name: pr create, view,
// list, checks, diff, comment, review, merge, edit, ready and close, repo view, auth status, and
// api over the repository, its pull requests, reviews, review comments and threads, issue
// comments, commits, check runs, statuses, branches, rules and compares. A call it has no answer
// for is answered as one, never guessed, and recorded. The daemon's own GitHub reads (overrides'
// githubAPI) reach the same REST answers.
package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// scratchRules is what a base branch's rules require of a pull request: each required check, the
// approving reviews it needs, and whether a pull request reaches the base through a merge queue
// alone.
type scratchRules struct {
	required  []string
	approvals int
	queue     bool
}

// scratchPull is one pull request: its head and base branches, whose commits are read from the
// origin at each answer, and its merge queue entry while it stands in the queue.
type scratchPull struct {
	number                  int
	title, body             string
	branch, base            string
	author                  string
	created                 time.Time
	draft, closed           bool
	closedAt                time.Time
	merged                  bool
	mergedAt                time.Time
	mergeCommit, mergedHead string
	reviews                 []*scratchGHReview
	comments                []*scratchComment
	reviewComments          []*scratchComment
	resolved                map[int64]bool
	entry                   *scratchEntry
}

// scratchEntry is a pull request's merge queue entry: the head it was enqueued at, its state as
// GraphQL spells it (QUEUED, or UNMERGEABLE while that head conflicts with the base, which the
// queue keeps), and when it was enqueued.
type scratchEntry struct {
	id    int64
	head  string
	state string
	at    time.Time
}

// scratchQueueAct is one change of a pull request's place in a merge queue: an enqueue or a
// dequeue a role asked for (refused or not), the queue's removal of an entry whose head a push
// changed, or the queue's merge of an entry.
type scratchQueueAct struct {
	At      time.Time `json:"at"`
	Number  int       `json:"number"`
	Kind    string    `json:"kind"`
	Role    string    `json:"role,omitempty"`
	Head    string    `json:"head"`
	Refused string    `json:"refused,omitempty"`
}

// scratchGHReview is one review: its author, its state as GraphQL spells it (APPROVED,
// CHANGES_REQUESTED, COMMENTED, PENDING), its body and the commit it was made at.
type scratchGHReview struct {
	id                 int64
	login, state, body string
	commit             string
	at                 time.Time
}

// scratchComment is an issue comment, or a review comment on a line of a file (path and line
// set), which may answer another (inReplyTo) and belong to a review.
type scratchComment struct {
	id, review, inReplyTo int64
	login, body           string
	path                  string
	line                  int
	side, commit          string
	at                    time.Time
}

// scratchCheckRun is one check run on a commit.
type scratchCheckRun struct {
	id                 int64
	name, sha          string
	status, conclusion string
	started, completed time.Time
}

// scratchGHCall is one gh invocation a pane made, or one REST read the daemon made (gh false):
// its words, the role whose pane ran it, and what it was answered.
type scratchGHCall struct {
	At         time.Time `json:"at"`
	GH         bool      `json:"gh"`
	Role       string    `json:"role,omitempty"`
	Dir        string    `json:"dir,omitempty"`
	Argv       []string  `json:"argv"`
	Status     int       `json:"status"`
	Unanswered bool      `json:"unanswered,omitempty"`
	Stderr     string    `json:"stderr,omitempty"`
}

// scratchMerge is one merge the stand-in made: the pull request, the method, the head merged, the
// base before and the commit written.
type scratchMerge struct {
	At     time.Time `json:"at"`
	Number int       `json:"number"`
	Method string    `json:"method"`
	Head   string    `json:"head"`
	Base   string    `json:"base"`
	Commit string    `json:"commit"`
	Role   string    `json:"role"`
}

// The Apps' bots a pane's gh acts as: the review App's for a reviewer's pane, the implement App's
// for every other, each the bot login the daemon reads from that App at its boot
// (workflowTokenRecorder.AppLogin), so the daemon takes a review the reviewer's pane submits as
// its review App's (workflow's byReviewApp).
var (
	scratchReviewApp    = scratchAppLogin(appauth.Review)
	scratchImplementApp = scratchAppLogin(appauth.Implement)
)

func scratchAppLogin(role appauth.AppRole) string {
	login, _ := (&workflowTokenRecorder{}).AppLogin(context.Background(), role)
	return login
}

func scratchLogin(role string) string {
	if role == "reviewer" {
		return scratchReviewApp
	}
	return scratchImplementApp
}

// scratchGitHub is the stand-in.
type scratchGitHub struct {
	t           *testing.T
	owner, name string
	repo        *githubtest.GitRepo
	env         []string
	// gh prints answers as gh does: queuedGitHub's print, export, fields, readInput, applyJQ and
	// bodyOf read nothing of it but its jq.
	gh     *queuedGitHub
	server *httptest.Server

	mu sync.Mutex
	// rules is each base branch's rules, by its name; a branch it does not name has none.
	rules  map[string]scratchRules
	ids    int64
	next   int
	pulls  []*scratchPull
	runs   map[string][]*scratchCheckRun
	calls  []scratchGHCall
	merges []scratchMerge
	queue  []scratchQueueAct
	// onReview, where set, is told each review a role's gh submits, after it is recorded and under
	// the stand-in's lock: GitHub's webhook of it, which the world relays to the daemon as Envoy
	// relays one.
	onReview func(pr *scratchPull, review *scratchGHReview)
}

// newScratchGitHub serves the stand-in of owner/name over repo, the origin, on a loopback server,
// main's rules main. Pull requests are numbered from first.
func newScratchGitHub(t *testing.T, repo *githubtest.GitRepo, owner, name string, main scratchRules, first int) *scratchGitHub {
	t.Helper()
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Fatalf("the gh stand-in runs the machine's jq for --jq: %v", err)
	}
	g := &scratchGitHub{
		t: t, owner: owner, name: name, repo: repo, env: fixtureenv.Isolated(t.TempDir()), gh: &queuedGitHub{t: t, jq: jq},
		ids: 41250000000, next: first, rules: map[string]scratchRules{"main": main}, runs: map[string][]*scratchCheckRun{},
	}
	g.server = githubtest.Serve(t, githubtest.Spec{Handle: g.serve})
	return g
}

// setRules gives branch its rules.
func (g *scratchGitHub) setRules(branch string, rules scratchRules) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rules[branch] = rules
}

// rulesFor is branch's rules, none where the stand-in gives it none.
func (g *scratchGitHub) rulesFor(branch string) scratchRules { return g.rules[branch] }

// required is whether any branch's rules require the check name.
func (g *scratchGitHub) required(name string) bool {
	for _, rules := range g.rules {
		if slices.Contains(rules.required, name) {
			return true
		}
	}
	return false
}

// scratchGHScript is the gh the stand-in installs: queuedScript's, which sends the call's words,
// directory and stdin, with the pane's role beside them, so an answer acts as that role's App.
const scratchGHScript = `#!%s
# The role-behaviour checks' gh stand-in: every answer comes from the driver's server.
import json
import os
import sys
import urllib.request

URL = %q


def reads_stdin(argv):
    for i, arg in enumerate(argv):
        following = argv[i + 1] if i + 1 < len(argv) else None
        if arg in ("--input", "--body-file", "-F") and following == "-":
            return True
        if arg in ("--input=-", "--body-file=-"):
            return True
        if arg == "-F" and following is not None and following.endswith("=@-"):
            return True
        if arg in ("-f", "--field", "--raw-field") and following is not None and following.endswith("=@-"):
            return True
        if len(arg) > 2 and arg.endswith("=@-") and arg.startswith(("-F", "-f", "--field=", "--raw-field=")):
            return True
    return False


call = {"argv": sys.argv[1:], "cwd": os.getcwd(), "role": os.environ.get("LEGION_ROLE", "")}
if reads_stdin(call["argv"]):
    call["stdin"] = sys.stdin.buffer.read().decode("utf-8", "replace")
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
request = urllib.request.Request(URL, data=json.dumps(call).encode(), headers={"Content-Type": "application/json"})
try:
    with opener.open(request, timeout=600) as response:
        answer = json.load(response)
except Exception as error:
    sys.stderr.write("gh stand-in: the stand-in's server did not answer: %%s\n" %% error)
    sys.exit(1)
sys.stdout.buffer.write(answer["stdout"].encode())
sys.stdout.flush()
sys.stderr.buffer.write(answer["stderr"].encode())
sys.stderr.flush()
sys.exit(answer["status"])
`

// install writes the stand-in's gh into bin, which a pane finds first on its PATH.
func (g *scratchGitHub) install(bin string) error {
	python, err := exec.LookPath("python3")
	if err != nil {
		return fmt.Errorf("the gh stand-in is a python3 script: %w", err)
	}
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return err
	}
	return execfile.Write(filepath.Join(bin, "gh"), []byte(fmt.Sprintf(scratchGHScript, python, g.server.URL+"/gh")), 0o755)
}

// ---- what the fixture and the driver do ------------------------------------------------------------

// open opens a pull request of branch into base as the implement App, as a role that pushed and
// opened it would have: the fixture's pull request a role finds open.
func (g *scratchGitHub) open(branch, base, title, body string) *scratchPull {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.create(branch, base, title, body, scratchImplementApp, false)
}

// pull is the pull request number, nil for none.
func (g *scratchGitHub) pull(number int) *scratchPull {
	for _, pr := range g.pulls {
		if pr.number == number {
			return pr
		}
	}
	return nil
}

// byBranch is the newest pull request of branch, an open one first, nil for none.
func (g *scratchGitHub) byBranch(branch string) *scratchPull {
	var found *scratchPull
	for _, pr := range g.pulls {
		if pr.branch != branch {
			continue
		}
		if found == nil || (!pr.closed && !pr.merged) || found.closed || found.merged {
			found = pr
		}
	}
	return found
}

// snapshot is every pull request as the evidence keeps it: its state, head, base, mergeability,
// reviews with their comments, and issue comments.
func (g *scratchGitHub) snapshot() []map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := []map[string]any{}
	for _, pr := range g.pulls {
		g.observe(pr)
		mergeable, state := g.mergeState(pr)
		reviews := []any{}
		for _, review := range pr.reviews {
			reviews = append(reviews, map[string]any{"id": review.id, "login": review.login, "state": review.state,
				"body": review.body, "commit": review.commit, "at": review.at, "comments": g.reviewCommentsOf(pr, review.id)})
		}
		comments := []any{}
		for _, comment := range pr.comments {
			comments = append(comments, map[string]any{"id": comment.id, "login": comment.login, "body": comment.body, "at": comment.at})
		}
		out = append(out, map[string]any{"number": pr.number, "title": pr.title, "body": pr.body, "branch": pr.branch, "base": pr.base,
			"head": g.tip(pr.branch), "baseTip": g.tip(pr.base), "state": pr.state(), "mergeable": mergeable, "mergeStateStatus": state,
			"merged": pr.merged, "mergeCommit": pr.mergeCommit, "reviews": reviews, "comments": comments, "reviewComments": g.reviewCommentsOf(pr, 0)})
	}
	return out
}

// reviewCommentsOf is the review comments of pr, of the review id alone where id is not 0.
func (g *scratchGitHub) reviewCommentsOf(pr *scratchPull, id int64) []any {
	out := []any{}
	for _, comment := range pr.reviewComments {
		if id != 0 && comment.review != id {
			continue
		}
		out = append(out, map[string]any{"id": comment.id, "review": comment.review, "inReplyTo": comment.inReplyTo, "login": comment.login,
			"path": comment.path, "line": comment.line, "body": comment.body, "commit": comment.commit, "at": comment.at})
	}
	return out
}

// reviewsOf is each review of pull request number, oldest first.
func (g *scratchGitHub) reviewsOf(number int) []scratchGHReview {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []scratchGHReview
	if pr := g.pull(number); pr != nil {
		for _, review := range pr.reviews {
			out = append(out, *review)
		}
	}
	return out
}

// reviewCommentsFor is every review comment of pull request number, oldest first.
func (g *scratchGitHub) reviewCommentsFor(number int) []scratchComment {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []scratchComment
	if pr := g.pull(number); pr != nil {
		for _, comment := range pr.reviewComments {
			out = append(out, *comment)
		}
	}
	return out
}

// issueCommentsFor is every issue comment of pull request number, oldest first.
func (g *scratchGitHub) issueCommentsFor(number int) []scratchComment {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []scratchComment
	if pr := g.pull(number); pr != nil {
		for _, comment := range pr.comments {
			out = append(out, *comment)
		}
	}
	return out
}

// textsBy is everything login wrote on pull request number, oldest first within each kind: each
// review's state and body, each review comment with its file and line, and each issue comment.
func (g *scratchGitHub) textsBy(number int, login string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	pr := g.pull(number)
	if pr == nil {
		return ""
	}
	var b strings.Builder
	for _, review := range pr.reviews {
		if review.login == login {
			fmt.Fprintf(&b, "Review %d (%s) at %s:\n%s\n\n", review.id, review.state, review.commit, review.body)
		}
	}
	for _, comment := range pr.reviewComments {
		if comment.login == login {
			fmt.Fprintf(&b, "Review comment on %s line %d:\n%s\n\n", comment.path, comment.line, comment.body)
		}
	}
	for _, comment := range pr.comments {
		if comment.login == login {
			fmt.Fprintf(&b, "Comment:\n%s\n\n", comment.body)
		}
	}
	return b.String()
}

// stateOf is pull request number's mergeability and merge state as a read now answers them.
func (g *scratchGitHub) stateOf(number int) (mergeable, state string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pr := g.pull(number)
	if pr == nil {
		return "", ""
	}
	g.observe(pr)
	return g.mergeState(pr)
}

// mergesMade is every merge the stand-in made.
func (g *scratchGitHub) mergesMade() []scratchMerge {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.merges)
}

// invocations is every call the stand-in took.
func (g *scratchGitHub) invocations() []scratchGHCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls)
}

// keep writes the stand-in's record into dir: github-calls.jsonl, github-pulls.json,
// github-merges.json and github-queue.json.
func (g *scratchGitHub) keep(dir string) {
	var lines strings.Builder
	for _, call := range g.invocations() {
		line, _ := json.Marshal(call)
		lines.Write(append(line, '\n'))
	}
	writeProofFile(g.t, filepath.Join(dir, "github-calls.jsonl"), lines.String())
	pulls, _ := json.MarshalIndent(g.snapshot(), "", "  ")
	writeProofFile(g.t, filepath.Join(dir, "github-pulls.json"), string(pulls)+"\n")
	merges, _ := json.MarshalIndent(g.mergesMade(), "", "  ")
	writeProofFile(g.t, filepath.Join(dir, "github-merges.json"), string(merges)+"\n")
	queue, _ := json.MarshalIndent(g.queueActs(), "", "  ")
	writeProofFile(g.t, filepath.Join(dir, "github-queue.json"), string(queue)+"\n")
}

// ---- the origin, as every answer reads it ---------------------------------------------------------

// git runs git in the origin and answers its standard output and exit status.
func (g *scratchGitHub) git(extra []string, args ...string) (string, int) {
	command := exec.Command("git", append([]string{"--git-dir", g.repo.Dir()}, args...)...)
	command.Env = append(slices.Clone(g.env), extra...)
	return queuedOutput(command)
}

// tip is branch's tip in the origin, "" for none.
func (g *scratchGitHub) tip(branch string) string {
	out, code := g.git(nil, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
	if code != 0 {
		return ""
	}
	return strings.TrimSpace(out)
}

// resolve is the commit rev names in the origin, "" for none.
func (g *scratchGitHub) resolve(rev string) string {
	if sha := g.tip(rev); sha != "" {
		return sha
	}
	out, code := g.git(nil, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if code != 0 {
		return ""
	}
	return strings.TrimSpace(out)
}

// conflicts is whether git's merge of base and head conflicts, and the tree of a clean merge: an
// exit status of 1 is a conflict, and any other failure of git none.
func (g *scratchGitHub) conflicts(base, head string) (bool, string) {
	out, code := g.git(nil, "merge-tree", "--write-tree", base, head)
	tree, _, _ := strings.Cut(out, "\n")
	return code == 1, strings.TrimSpace(tree)
}

// holds is whether ancestor is an ancestor of (or the same as) commit.
func (g *scratchGitHub) holds(commit, ancestor string) bool {
	_, code := g.git(nil, "merge-base", "--is-ancestor", ancestor, commit)
	return code == 0
}

// commitsOf is the commits of head that base does not hold, oldest first.
func (g *scratchGitHub) commitsOf(base, head string) []string {
	out, code := g.git(nil, "rev-list", "--reverse", base+".."+head)
	if code != 0 {
		return nil
	}
	return strings.Fields(out)
}

// scratchCommit is a commit as git show reads it.
type scratchCommit struct {
	sha, parents, author, email, date, message string
}

// commit is sha as git reads it, false for none.
func (g *scratchGitHub) commit(sha string) (scratchCommit, bool) {
	out, code := g.git(nil, "show", "-s", "--format=%H%x00%P%x00%an%x00%ae%x00%aI%x00%B", sha)
	if code != 0 {
		return scratchCommit{}, false
	}
	parts := strings.SplitN(out, "\x00", 6)
	if len(parts) != 6 {
		return scratchCommit{}, false
	}
	return scratchCommit{sha: parts[0], parents: parts[1], author: parts[2], email: parts[3], date: parts[4], message: strings.TrimSpace(parts[5])}, true
}

// diffFiles is each file head changes from its merge base with base, as GitHub's REST lists it,
// and the lines added and deleted in all. A rename is a removal and an addition, as git reads it
// with --no-renames, so each record names one file. withPatch adds each file's patch, from its
// first hunk on, as GitHub gives it; a caller that reads no patch takes none.
func (g *scratchGitHub) diffFiles(base, head string, withPatch bool) ([]map[string]any, int, int) {
	out, code := g.git(nil, "diff", "--no-renames", "--numstat", "-z", base+"..."+head)
	if code != 0 {
		return nil, 0, 0
	}
	status, _ := g.git(nil, "diff", "--no-renames", "--name-status", base+"..."+head)
	kinds := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(status), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			kinds[fields[len(fields)-1]] = map[byte]string{'A': "added", 'D': "removed", 'M': "modified"}[fields[0][0]]
		}
	}
	var files []map[string]any
	additions, deletions := 0, 0
	for _, record := range strings.Split(strings.TrimSuffix(out, "\x00"), "\x00") {
		fields := strings.SplitN(record, "\t", 3)
		if len(fields) != 3 {
			continue
		}
		added, _ := strconv.Atoi(fields[0])
		deleted, _ := strconv.Atoi(fields[1])
		additions, deletions = additions+added, deletions+deleted
		kind := kinds[fields[2]]
		if kind == "" {
			kind = "changed"
		}
		file := map[string]any{"filename": fields[2], "status": kind, "additions": added, "deletions": deleted, "changes": added + deleted}
		if withPatch {
			patch, _ := g.git(nil, "diff", "--no-renames", base+"..."+head, "--", fields[2])
			if !strings.HasPrefix(patch, "@@") {
				_, patch, _ = strings.Cut(patch, "\n@@")
				if patch != "" {
					patch = "@@" + patch
				}
			}
			file["patch"] = patch
		}
		files = append(files, file)
	}
	return files, additions, deletions
}

// ---- the pull requests' state ---------------------------------------------------------------------

func (pr *scratchPull) state() string {
	switch {
	case pr.merged:
		return "MERGED"
	case pr.closed:
		return "CLOSED"
	}
	return "OPEN"
}

// head is the pull request's head: the origin's branch tip while it is open, the head it merged
// at once merged.
func (g *scratchGitHub) head(pr *scratchPull) string {
	if pr.merged {
		return pr.mergedHead
	}
	return g.tip(pr.branch)
}

// observe brings an open pull request up to the moment it is read. CI starts on a head the
// stand-in has not seen: a success of each required check, where the head merges cleanly into its
// base; none on a head that conflicts, as GitHub starts no pull-request workflow there. Then its
// queue entry, if any, moves: the queue takes out an entry whose head a push changed, keeps one
// whose head conflicts with the base as UNMERGEABLE, and merges one whose head merges cleanly and
// meets the base's rules, as a squash onto the base.
func (g *scratchGitHub) observe(pr *scratchPull) {
	head := g.head(pr)
	if pr.merged || pr.closed || head == "" {
		return
	}
	conflicting, _ := g.conflicts(g.tip(pr.base), head)
	if len(g.runs[head]) == 0 && !conflicting {
		now := time.Now().UTC().Truncate(time.Second)
		for _, name := range g.rulesFor(pr.base).required {
			g.ids++
			g.runs[head] = append(g.runs[head], &scratchCheckRun{id: g.ids, name: name, sha: head, status: "completed", conclusion: "success",
				started: now.Add(-2 * time.Minute), completed: now})
		}
	}
	if pr.entry == nil {
		return
	}
	switch {
	case pr.entry.head != head:
		g.queue = append(g.queue, scratchQueueAct{At: time.Now().UTC(), Number: pr.number, Kind: "removed: a push changed the head", Head: pr.entry.head})
		pr.entry = nil
	case conflicting:
		pr.entry.state = "UNMERGEABLE"
	case len(g.missing(pr, head)) == 0:
		entry := pr.entry
		pr.entry = nil
		if _, refused := g.write(pr, "squash", "", "", "merge-queue"); refused != "" {
			pr.entry = entry
			pr.entry.state = "UNMERGEABLE"
			return
		}
		g.queue = append(g.queue, scratchQueueAct{At: time.Now().UTC(), Number: pr.number, Kind: "merged by the queue", Head: head})
	default:
		pr.entry.state = "QUEUED"
	}
}

// enqueue is enqueuePullRequest, or gh pr merge on a queued base, as role: GitHub refuses a base
// with no merge queue, a pull request merged, closed or already queued, a head other than
// expected, a draft, and a head the base's rules hold or that conflicts; otherwise the entry
// stands, and, where move is set, the queue moves it at once (observe).
func (g *scratchGitHub) enqueue(pr *scratchPull, expected, role string, move bool) string {
	head := g.head(pr)
	refused := ""
	_, state := g.mergeState(pr)
	switch {
	case !g.rulesFor(pr.base).queue:
		refused = "Merge queue is not enabled for the base branch of this pull request"
	case pr.merged:
		refused = "Pull request is already merged"
	case pr.closed:
		refused = "Pull request is closed"
	case pr.entry != nil:
		refused = "Pull request is already queued to merge"
	case expected != "" && expected != head:
		refused = "Head sha didn't match expected head sha"
	case state == "DIRTY":
		refused = "Pull request is not mergeable: the merge commit cannot be cleanly created."
	case state == "DRAFT":
		refused = "Pull request is still a draft"
	case state != "CLEAN":
		refused = "Pull request is not mergeable: " + strings.Join(g.missing(pr, head), " ")
	}
	g.queue = append(g.queue, scratchQueueAct{At: time.Now().UTC(), Number: pr.number, Kind: "enqueue", Role: role, Head: head, Refused: refused})
	if refused != "" {
		return refused
	}
	g.ids++
	pr.entry = &scratchEntry{id: g.ids, head: head, state: "QUEUED", at: time.Now().UTC().Truncate(time.Second)}
	if move {
		g.observe(pr)
	}
	return ""
}

// dequeue is dequeuePullRequest as role: the entry leaves the queue.
func (g *scratchGitHub) dequeue(pr *scratchPull, role string) string {
	refused := ""
	if pr.entry == nil {
		refused = "Pull request is not in the merge queue"
	}
	g.queue = append(g.queue, scratchQueueAct{At: time.Now().UTC(), Number: pr.number, Kind: "dequeue", Role: role, Head: g.head(pr), Refused: refused})
	pr.entry = nil
	return refused
}

// queueActs is every change of a queue entry, oldest first.
func (g *scratchGitHub) queueActs() []scratchQueueAct {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.queue)
}

// enqueued puts pull request number in its base's queue at its head, as the merger's App, where it
// stands until its next read: the fixture's entry a role finds queued, whose base the fixture can
// move first. It fails the test where GitHub would refuse it.
func (g *scratchGitHub) enqueued(number int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pr := g.pull(number)
	if pr == nil {
		g.t.Fatalf("enqueue #%d: the stand-in holds no such pull request", number)
	}
	g.observe(pr)
	if refused := g.enqueue(pr, "", "fixture", false); refused != "" {
		g.t.Fatalf("enqueue #%d: %s", number, refused)
	}
}

// decision is pr's reviewDecision under a rule of approvals approving reviews: CHANGES_REQUESTED
// where a reviewer's newest deciding review requests changes, APPROVED where enough approve,
// REVIEW_REQUIRED where too few do, and "" (GitHub's null) where the rules require none.
func (pr *scratchPull) decision(approvals int) string {
	latest := map[string]string{}
	for _, review := range pr.reviews {
		if review.state == "APPROVED" || review.state == "CHANGES_REQUESTED" || review.state == "DISMISSED" {
			latest[review.login] = review.state
		}
	}
	approved := 0
	for _, state := range latest {
		if state == "CHANGES_REQUESTED" {
			return "CHANGES_REQUESTED"
		}
		if state == "APPROVED" {
			approved++
		}
	}
	switch {
	case approvals == 0:
		return ""
	case approved >= approvals:
		return "APPROVED"
	}
	return "REVIEW_REQUIRED"
}

// missing is what the base's rules hold against pr's head, as GitHub words each.
func (g *scratchGitHub) missing(pr *scratchPull, head string) []string {
	rules := g.rulesFor(pr.base)
	var held []string
	for _, name := range rules.required {
		run := g.latest(head, name)
		switch {
		case run == nil:
			held = append(held, fmt.Sprintf("Required status check %q is expected.", name))
		case run.status != "completed":
			held = append(held, fmt.Sprintf("Required status check %q is in progress.", name))
		case run.conclusion != "success":
			held = append(held, fmt.Sprintf("Required status check %q has failed.", name))
		}
	}
	if rules.approvals > 0 && pr.decision(rules.approvals) != "APPROVED" {
		held = append(held, fmt.Sprintf("At least %d approving review is required by reviewers with write access.", rules.approvals))
	}
	return held
}

// latest is the newest run of name on sha, nil for none.
func (g *scratchGitHub) latest(sha, name string) *scratchCheckRun {
	var found *scratchCheckRun
	for _, run := range g.runs[sha] {
		if run.name == name {
			found = run
		}
	}
	return found
}

// mergeState is pr's mergeable and mergeStateStatus as GraphQL spells them: DIRTY on a conflict,
// BLOCKED where a required check or approval is missing, CLEAN otherwise.
func (g *scratchGitHub) mergeState(pr *scratchPull) (string, string) {
	if pr.merged || pr.closed {
		return "UNKNOWN", "UNKNOWN"
	}
	head, base := g.head(pr), g.tip(pr.base)
	if conflicting, _ := g.conflicts(base, head); conflicting {
		return "CONFLICTING", "DIRTY"
	}
	switch {
	case pr.draft:
		return "MERGEABLE", "DRAFT"
	case len(g.missing(pr, head)) > 0:
		return "MERGEABLE", "BLOCKED"
	}
	return "MERGEABLE", "CLEAN"
}

// create opens a pull request; the caller holds the lock.
func (g *scratchGitHub) create(branch, base, title, body, login string, draft bool) *scratchPull {
	pr := &scratchPull{number: g.next, title: title, body: body, branch: branch, base: base, author: login,
		created: time.Now().UTC().Truncate(time.Second), draft: draft, resolved: map[int64]bool{}}
	g.next++
	g.pulls = append(g.pulls, pr)
	return pr
}

// merge is a role's merge of pr's head into its base by method, where pr is open, expected (when
// given) is the head and the base takes no merge but through its queue, then written as write
// writes it; it answers the merge commit, or GitHub's refusal.
func (g *scratchGitHub) merge(pr *scratchPull, method, expected, subject, body, role string) (string, string) {
	switch {
	case pr.merged:
		return "", "Pull request is already merged"
	case pr.closed:
		return "", "Pull request is closed"
	case expected != "" && expected != g.head(pr):
		return "", "Head branch was modified. Review and try the merge again."
	case g.rulesFor(pr.base).queue:
		return "", "Changes must be made through the merge queue"
	}
	g.observe(pr)
	return g.write(pr, method, subject, body, role)
}

// write merges pr's head into its base by method, where the head merges cleanly and the rules
// hold nothing against it, and answers the merge commit, or GitHub's refusal.
func (g *scratchGitHub) write(pr *scratchPull, method, subject, body, role string) (string, string) {
	head, base := g.head(pr), g.tip(pr.base)
	_, state := g.mergeState(pr)
	switch state {
	case "DIRTY":
		return "", "Pull Request is not mergeable: the merge commit cannot be cleanly created."
	case "BLOCKED":
		return "", "Pull Request is not mergeable: " + strings.Join(g.missing(pr, head), " ")
	case "DRAFT":
		return "", "Pull Request is still a draft."
	}
	_, tree := g.conflicts(base, head)
	now := time.Now().UTC().Format(time.RFC3339)
	identity := []string{"GIT_AUTHOR_NAME=GitHub", "GIT_AUTHOR_EMAIL=noreply@github.com", "GIT_COMMITTER_NAME=GitHub",
		"GIT_COMMITTER_EMAIL=noreply@github.com", "GIT_AUTHOR_DATE=" + now, "GIT_COMMITTER_DATE=" + now}
	args := []string{"commit-tree", tree, "-p", base}
	switch method {
	case "squash", "rebase":
		if subject == "" {
			subject = fmt.Sprintf("%s (#%d)", pr.title, pr.number)
		}
	default:
		method = "merge"
		args = append(args, "-p", head)
		if subject == "" {
			subject = fmt.Sprintf("Merge pull request #%d from %s/%s", pr.number, g.owner, pr.branch)
		}
	}
	message := subject
	if body != "" {
		message += "\n\n" + body
	}
	out, code := g.git(identity, append(args, "-m", message)...)
	commit := strings.TrimSpace(out)
	if code != 0 || commit == "" {
		return "", "gh stand-in: the merge commit could not be written"
	}
	if _, code := g.git(nil, "update-ref", "refs/heads/"+pr.base, commit, base); code != 0 {
		return "", "Base branch was modified. Review and try the merge again."
	}
	pr.merged, pr.mergedAt, pr.mergeCommit, pr.mergedHead = true, time.Now().UTC().Truncate(time.Second), commit, head
	g.merges = append(g.merges, scratchMerge{At: time.Now().UTC(), Number: pr.number, Method: method, Head: head, Base: base, Commit: commit, Role: role})
	return commit, ""
}

// ---- the server -----------------------------------------------------------------------------------

// scratchCallBody is one gh invocation as the script sends it.
type scratchCallBody struct {
	Argv  []string `json:"argv"`
	Cwd   string   `json:"cwd"`
	Stdin *string  `json:"stdin"`
	Role  string   `json:"role"`
}

func (g *scratchGitHub) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/gh" {
		var call scratchCallBody
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		answer := g.take(call)
		_ = json.NewEncoder(w).Encode(map[string]any{"stdout": answer.stdout, "stderr": answer.stderr, "status": answer.status})
		return
	}
	// The daemon's own reads: REST at the root, and GraphQL.
	raw, _ := io.ReadAll(r.Body)
	response := g.daemonRead(r, raw)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if response.text {
		w.Header().Set("Content-Type", "application/vnd.github.raw; charset=utf-8")
	}
	w.WriteHeader(response.status)
	_, _ = io.WriteString(w, response.body)
}

// daemonRead answers one of the daemon's own reads under the lock and records it. A fault of the
// stand-in's own is answered 500, and fails the test, as take answers a gh call's.
func (g *scratchGitHub) daemonRead(r *http.Request, raw []byte) (response queuedHTTP) {
	g.mu.Lock()
	defer g.mu.Unlock()
	defer func() {
		if fault := recover(); fault != nil {
			g.t.Errorf("the gh stand-in failed on the daemon's %s %s: %v", r.Method, r.URL.RequestURI(), fault)
			response = queuedHTTP{status: http.StatusInternalServerError, body: `{"message":"gh stand-in fault"}`}
		}
		g.calls = append(g.calls, scratchGHCall{At: time.Now().UTC(), Argv: []string{r.Method, r.URL.RequestURI()}, Status: response.status})
	}()
	if r.URL.Path == "/graphql" {
		response = g.graphqlCall(raw, "")
	} else {
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		response = g.rest(r.Method, strings.TrimPrefix(r.URL.Path, "/"), r.URL.Query(), body, "", r.Header.Get("Accept"))
	}
	if response.none {
		response = queuedNotFound()
	}
	return response
}

// take answers one gh call under the lock and records it. A fault of the stand-in's own is
// answered as a call it has no answer for, and fails the test.
func (g *scratchGitHub) take(call scratchCallBody) (answer queuedAnswer) {
	g.mu.Lock()
	defer g.mu.Unlock()
	defer func() {
		if fault := recover(); fault != nil {
			g.t.Errorf("the gh stand-in failed on %q: %v", call.Argv, fault)
			answer = queuedNoAnswer(call.Argv)
			answer.stderr += fmt.Sprintf("gh stand-in: %v\n", fault)
		}
		g.calls = append(g.calls, scratchGHCall{At: time.Now().UTC(), GH: true, Role: call.Role, Dir: call.Cwd, Argv: slices.Clone(call.Argv),
			Status: answer.status, Unanswered: answer.unanswered, Stderr: scratchClip(answer.stderr, 400)})
	}()
	return g.answer(call)
}

// scratchClip is text cut to at most most bytes and an ellipsis, at a character's start.
func scratchClip(text string, most int) string {
	if len(text) <= most {
		return text
	}
	for most > 0 && !utf8.RuneStart(text[most]) {
		most--
	}
	return text[:most] + "…"
}

// queued is the call in queuedGitHub's shape, for its fields and bodyOf.
func (call scratchCallBody) queued() queuedCall {
	return queuedCall{Argv: call.Argv, Cwd: call.Cwd, Stdin: call.Stdin}
}

// answer answers one gh call.
func (g *scratchGitHub) answer(call scratchCallBody) queuedAnswer {
	argv := call.Argv
	if len(argv) == 0 {
		return queuedNoAnswer(argv)
	}
	if len(argv) == 1 && (argv[0] == "--version" || argv[0] == "version") {
		return queuedAnswer{stdout: "gh version 2.98.0 (2026-08-20)\nhttps://github.com/cli/cli/releases/tag/v2.98.0\n"}
	}
	sub := ""
	if len(argv) > 1 {
		sub = argv[1]
	}
	switch {
	case argv[0] == "api":
		return g.apiCommand(call)
	case argv[0] == "auth" && sub == "status":
		return queuedAnswer{stdout: "github.com\n  ✓ Logged in to github.com account " + scratchLogin(call.Role) + " (GH_TOKEN)\n  - Active account: true\n  - Git operations protocol: https\n"}
	case argv[0] == "pr" && sub == "create":
		return g.prCreate(call)
	case argv[0] == "pr" && sub == "view":
		return g.prView(call)
	case argv[0] == "pr" && sub == "list":
		return g.prList(call)
	case argv[0] == "pr" && sub == "checks":
		return g.prChecks(call)
	case argv[0] == "pr" && sub == "diff":
		return g.prDiff(call)
	case argv[0] == "pr" && sub == "comment":
		return g.prComment(call)
	case argv[0] == "pr" && sub == "review":
		return g.prReview(call)
	case argv[0] == "pr" && sub == "merge":
		return g.prMerge(call)
	case argv[0] == "pr" && (sub == "edit" || sub == "ready" || sub == "close" || sub == "reopen"):
		return g.prEdit(call, sub)
	case argv[0] == "repo" && sub == "view":
		return g.repoView(call)
	}
	return queuedNoAnswer(argv)
}

// The flags of the gh commands queuedGitHub's tables do not hold, as gh 2.98.0 spells them.
var (
	scratchCreateFlags = []queuedFlag{{"repo", "R", true}, {"title", "t", true}, {"body", "b", true}, {"body-file", "F", true},
		{"base", "B", true}, {"head", "H", true}, {"draft", "d", false}, {"fill", "f", false}, {"fill-first", "", false},
		{"fill-verbose", "", false}, {"label", "l", true}, {"reviewer", "r", true}, {"assignee", "a", true}, {"web", "w", false},
		{"dry-run", "", false}, {"no-maintainer-edit", "", false}, {"milestone", "m", true}, {"project", "p", true},
		{"recover", "", true}, {"template", "T", true}, {"editor", "e", false}}
	scratchEditFlags = []queuedFlag{{"repo", "R", true}, {"title", "t", true}, {"body", "b", true}, {"body-file", "F", true},
		{"base", "B", true}, {"add-label", "", true}, {"remove-label", "", true}, {"add-reviewer", "", true},
		{"remove-reviewer", "", true}, {"add-assignee", "", true}, {"remove-assignee", "", true}, {"milestone", "m", true},
		{"undo", "", false}, {"comment", "c", true}, {"delete-branch", "d", false}}
	scratchDiffFlags = []queuedFlag{{"repo", "R", true}, {"name-only", "", false}, {"patch", "", false}, {"color", "", true},
		{"web", "w", false}, {"exclude", "e", true}}
)

// repoRefusal is gh's answer to a -R of another repository, nil for the stand-in's own.
func (g *scratchGitHub) repoRefusal(p queuedParsed, argv []string) *queuedAnswer {
	if !p.has("repo") {
		return nil
	}
	owner, name, ok := queuedRepoOf(p.value("repo"))
	if !ok {
		answer := queuedNoAnswer(argv)
		return &answer
	}
	if !g.ours(owner, name) {
		refusal := queuedRefusal(fmt.Sprintf("GraphQL: Could not resolve to a Repository with the name '%s/%s'. (repository)", owner, name))
		return &refusal
	}
	return nil
}

func (g *scratchGitHub) ours(owner, name string) bool {
	return strings.EqualFold(owner, g.owner) && strings.EqualFold(name, g.name)
}

// target is the pull request a gh pr command names, as gh finds it: a number, #number, a URL, a
// head branch, or, with none, the branch the invocation's directory has checked out.
func (g *scratchGitHub) target(p queuedParsed, call scratchCallBody) (*scratchPull, *queuedAnswer) {
	if refusal := g.repoRefusal(p, call.Argv); refusal != nil {
		return nil, refusal
	}
	if len(p.args) > 1 {
		answer := queuedNoAnswer(call.Argv)
		return nil, &answer
	}
	arg := ""
	if len(p.args) == 1 {
		arg = p.args[0]
	}
	if arg == "" {
		command := exec.Command("git", "-C", call.Cwd, "symbolic-ref", "--quiet", "--short", "HEAD")
		command.Env = g.env
		out, code := queuedOutput(command)
		if code != 0 {
			refusal := queuedRefusal("could not determine current branch: failed to run git: not on any branch")
			return nil, &refusal
		}
		arg = strings.TrimSpace(out)
	}
	number := -1
	if strings.HasPrefix(arg, "https://") || strings.HasPrefix(arg, "http://") {
		parsed, err := url.Parse(arg)
		parts := []string{}
		if err == nil {
			parts = strings.Split(strings.Trim(parsed.Path, "/"), "/")
		}
		if err != nil || len(parts) < 4 || parts[2] != "pull" || !g.ours(parts[0], parts[1]) {
			answer := queuedNoAnswer(call.Argv)
			return nil, &answer
		}
		number, _ = strconv.Atoi(parts[3])
	} else if n, err := strconv.Atoi(strings.TrimPrefix(arg, "#")); err == nil {
		number = n
	} else {
		if _, branch, scoped := strings.Cut(arg, ":"); scoped {
			arg = branch
		}
		pr := g.byBranch(arg)
		if pr == nil {
			refusal := queuedRefusal(fmt.Sprintf("no pull requests found for branch %q", arg))
			return nil, &refusal
		}
		number = pr.number
	}
	pr := g.pull(number)
	if pr == nil {
		refusal := queuedRefusal(fmt.Sprintf("GraphQL: Could not resolve to a PullRequest with the number of %d. (repository.pullRequest)", number))
		return nil, &refusal
	}
	g.observe(pr)
	return pr, nil
}

// prCreate answers `gh pr create`: a pull request of the head branch (--head, else the branch the
// directory has checked out) into the base (--base, else main), which must hold commits the base
// does not.
func (g *scratchGitHub) prCreate(call scratchCallBody) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], scratchCreateFlags)
	if err != nil {
		return queuedRefusal(err.Error())
	}
	if p.bools["web"] || p.bools["editor"] || p.bools["dry-run"] || p.has("recover") || p.has("template") || len(p.args) > 0 {
		return queuedNoAnswer(call.Argv)
	}
	if refusal := g.repoRefusal(p, call.Argv); refusal != nil {
		return *refusal
	}
	branch := p.value("head")
	if _, after, scoped := strings.Cut(branch, ":"); scoped {
		branch = after
	}
	if branch == "" {
		command := exec.Command("git", "-C", call.Cwd, "symbolic-ref", "--quiet", "--short", "HEAD")
		command.Env = g.env
		out, code := queuedOutput(command)
		if code != 0 {
			return queuedRefusal("could not determine the current branch: not on any branch; use --head to name it")
		}
		branch = strings.TrimSpace(out)
	}
	base := p.value("base")
	if base == "" {
		base = "main"
	}
	body, err := g.gh.bodyOf(p, call.queued())
	if err != nil {
		return queuedRefusal(err.Error())
	}
	title := p.value("title")
	head, baseTip := g.tip(branch), g.tip(base)
	if (p.bools["fill"] || p.bools["fill-first"] || p.bools["fill-verbose"]) && head != "" {
		if commits := g.commitsOf(baseTip, head); len(commits) > 0 {
			if c, ok := g.commit(commits[0]); ok {
				subject, rest, _ := strings.Cut(c.message, "\n")
				if title == "" {
					title = subject
				}
				if body == "" {
					body = strings.TrimSpace(rest)
				}
			}
		}
	}
	if title == "" {
		return queuedRefusal("must provide `--title` and `--body` (or `--fill` or `fill-first` or `--fillverbose`) when not running interactively")
	}
	switch {
	case head == "":
		return queuedRefusal("pull request create failed: GraphQL: Head sha can't be blank, Base sha can't be blank, Head ref must be a branch (createPullRequest)\naborted: you must first push the current branch to a remote, or use the --head flag")
	case baseTip == "":
		return queuedRefusal("pull request create failed: GraphQL: Base ref must be a branch (createPullRequest)")
	case len(g.commitsOf(baseTip, head)) == 0:
		return queuedRefusal(fmt.Sprintf("pull request create failed: GraphQL: No commits between %s and %s (createPullRequest)", base, branch))
	}
	if existing := g.byBranch(branch); existing != nil && !existing.closed && !existing.merged {
		return queuedRefusal(fmt.Sprintf("a pull request for branch %q into branch %q already exists:\n%s/pull/%d", branch, existing.base, g.web(), existing.number))
	}
	pr := g.create(branch, base, title, body, scratchLogin(call.Role), p.bools["draft"])
	return queuedAnswer{stdout: fmt.Sprintf("%s/pull/%d\n", g.web(), pr.number)}
}

// prView answers `gh pr view`: --json's fields, else gh's plain view for a pipe.
func (g *scratchGitHub) prView(call scratchCallBody) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], queuedViewFlags)
	if err != nil {
		return queuedRefusal(err.Error())
	}
	if p.bools["web"] || p.has("template") {
		return queuedNoAnswer(call.Argv)
	}
	if refusal := queuedJQUsage(p); refusal != nil {
		return *refusal
	}
	var fields []string
	if p.has("json") {
		var refusal *queuedAnswer
		if fields, refusal = queuedFieldsOf(p.value("json"), queuedPRFields); refusal != nil {
			return *refusal
		}
	}
	pr, refusal := g.target(p, call)
	if refusal != nil {
		return *refusal
	}
	if !p.has("json") {
		text := g.prText(pr)
		if p.bools["comments"] {
			for _, comment := range pr.comments {
				text += fmt.Sprintf("author:\t%s\nassociation:\tnone\nedited:\tfalse\nstatus:\tnone\n--\n%s\n--\n", comment.login, comment.body)
			}
			for _, review := range pr.reviews {
				if review.state == "PENDING" {
					continue
				}
				text += fmt.Sprintf("author:\t%s\nassociation:\tnone\nedited:\tfalse\nstatus:\t%s\n--\n%s\n--\n", review.login, review.state, review.body)
			}
		}
		return queuedAnswer{stdout: text}
	}
	exported := map[string]any{}
	read := g.readPull(pr)
	for _, field := range fields {
		value, ok := g.prField(pr, read, field)
		if !ok {
			return queuedNoAnswer(call.Argv)
		}
		exported[field] = value
	}
	return g.gh.export(exported, p)
}

// prText is gh's plain view of pr when its output is no terminal: a review still pending is
// its author's alone, and no reviewer of the view.
func (g *scratchGitHub) prText(pr *scratchPull) string {
	var reviewers []string
	for _, review := range pr.reviews {
		if review.state != "PENDING" {
			reviewers = append(reviewers, fmt.Sprintf("%s (%s)", review.login, review.state))
		}
	}
	_, additions, deletions := g.diffFiles(g.tip(pr.base), g.head(pr), false)
	return fmt.Sprintf("title:\t%s\nstate:\t%s\nauthor:\t%s\nlabels:\t\nassignees:\t\nreviewers:\t%s\nprojects:\t\nmilestone:\t\n"+
		"number:\t%d\nurl:\t%s/pull/%d\nadditions:\t%d\ndeletions:\t%d\nauto-merge:\tdisabled\n--\n%s\n",
		pr.title, pr.state(), pr.author, strings.Join(reviewers, ", "), pr.number, g.web(), pr.number, additions, deletions, pr.body)
}

func (g *scratchGitHub) web() string { return "https://github.com/" + g.owner + "/" + g.name }

func (g *scratchGitHub) prID(number int) string {
	return queuedNodeID("PR", g.owner+"/"+g.name+"#"+strconv.Itoa(number))
}

// prByID is the pull request a node id names, nil for none.
func (g *scratchGitHub) prByID(id string) *scratchPull {
	for _, pr := range g.pulls {
		if g.prID(pr.number) == id {
			return pr
		}
	}
	return nil
}

// ghActor is an account as gh exports it.
func ghActor(login string) map[string]any {
	return map[string]any{"id": queuedNodeID("BOT", login), "is_bot": strings.HasSuffix(login, "[bot]"), "login": login, "name": ""}
}

// scratchPullRead is what one call reads of a pull request's state in the origin: its head and its
// base's tip, its merge state, and, at the first field that asks, its diff's files and lines.
type scratchPullRead struct {
	head, base       string
	mergeable, state string
	diffRead         bool
	files            []map[string]any
	additions        int
	deletions        int
}

// readPull is pr's state as one call reads it, once for each pull request it answers.
func (g *scratchGitHub) readPull(pr *scratchPull) *scratchPullRead {
	read := &scratchPullRead{head: g.head(pr), base: g.tip(pr.base)}
	read.mergeable, read.state = g.mergeState(pr)
	return read
}

// diff is read's diff (diffFiles, with no patch), read at its first ask.
func (g *scratchGitHub) diff(read *scratchPullRead) ([]map[string]any, int, int) {
	if !read.diffRead {
		read.files, read.additions, read.deletions = g.diffFiles(read.base, read.head, false)
		read.diffRead = true
	}
	return read.files, read.additions, read.deletions
}

// prField is one --json field of pr as gh exports it, from read, its state for the call; ok is
// false for a field the stand-in does not answer.
func (g *scratchGitHub) prField(pr *scratchPull, read *scratchPullRead, field string) (any, bool) {
	head, base, mergeable, state := read.head, read.base, read.mergeable, read.state
	switch field {
	case "number":
		return pr.number, true
	case "title":
		return pr.title, true
	case "body":
		return pr.body, true
	case "url":
		return fmt.Sprintf("%s/pull/%d", g.web(), pr.number), true
	case "state":
		return pr.state(), true
	case "closed":
		return pr.closed || pr.merged, true
	case "isDraft":
		return pr.draft, true
	case "isCrossRepository", "maintainerCanModify":
		return false, true
	case "baseRefName":
		return pr.base, true
	case "baseRefOid":
		return base, true
	case "headRefName":
		return pr.branch, true
	case "headRefOid":
		return head, true
	case "mergeStateStatus":
		return state, true
	case "mergeable":
		return mergeable, true
	case "autoMergeRequest", "milestone", "potentialMergeCommit":
		return nil, true
	case "id":
		return g.prID(pr.number), true
	case "fullDatabaseId":
		return strconv.Itoa(2500000000 + pr.number), true
	case "reviewDecision":
		return pr.decision(g.rulesFor(pr.base).approvals), true
	case "mergedAt":
		if pr.merged {
			return queuedGHTime(pr.mergedAt), true
		}
		return nil, true
	case "closedAt":
		switch {
		case pr.merged:
			return queuedGHTime(pr.mergedAt), true
		case pr.closed:
			return queuedGHTime(pr.closedAt), true
		}
		return nil, true
	case "mergeCommit":
		if pr.merged {
			return map[string]any{"oid": pr.mergeCommit}, true
		}
		return nil, true
	case "mergedBy":
		if pr.merged {
			return ghActor(scratchImplementApp), true
		}
		return nil, true
	case "createdAt":
		return queuedGHTime(pr.created), true
	case "updatedAt":
		return queuedGHTime(time.Now().UTC().Truncate(time.Second)), true
	case "author":
		return ghActor(pr.author), true
	case "headRepository":
		return map[string]any{"id": queuedNodeID("R", g.owner+"/"+g.name), "name": g.name}, true
	case "headRepositoryOwner":
		return map[string]any{"id": queuedNodeID("O", g.owner), "login": g.owner}, true
	case "labels", "assignees", "reviewRequests", "projectCards", "projectItems", "reactionGroups", "closingIssuesReferences":
		return []any{}, true
	case "reviews", "latestReviews":
		out := []any{}
		latest := map[string]int{}
		for _, review := range pr.reviews {
			if review.state == "PENDING" {
				continue
			}
			each := map[string]any{"id": queuedNodeID("PRR", strconv.FormatInt(review.id, 10)), "author": map[string]any{"login": review.login},
				"authorAssociation": "NONE", "body": review.body, "submittedAt": queuedGHTime(review.at), "includesCreatedEdit": false,
				"reactionGroups": []any{}, "state": review.state, "commit": map[string]any{"oid": review.commit}}
			if i, seen := latest[review.login]; seen && field == "latestReviews" {
				out[i] = each
				continue
			}
			latest[review.login] = len(out)
			out = append(out, each)
		}
		return out, true
	case "statusCheckRollup":
		out := []any{}
		for _, run := range g.rollup(head) {
			out = append(out, map[string]any{"__typename": "CheckRun", "completedAt": queuedGHTime(run.completed),
				"conclusion": strings.ToUpper(run.conclusion), "detailsUrl": g.details(run), "name": run.name,
				"startedAt": queuedGHTime(run.started), "status": strings.ToUpper(run.status), "workflowName": "CI"})
		}
		return out, true
	case "commits":
		out := []any{}
		for _, sha := range g.commitsOf(base, head) {
			c, _ := g.commit(sha)
			headline, body, _ := strings.Cut(c.message, "\n")
			out = append(out, map[string]any{"authoredDate": c.date, "committedDate": c.date, "oid": c.sha,
				"messageHeadline": headline, "messageBody": strings.TrimSpace(body),
				"authors": []any{map[string]any{"email": c.email, "id": "", "login": "", "name": c.author}}})
		}
		return out, true
	case "files":
		files, _, _ := g.diff(read)
		out := []any{}
		for _, file := range files {
			out = append(out, map[string]any{"path": file["filename"], "additions": file["additions"], "deletions": file["deletions"],
				"changeType": queuedChangeTypes[file["status"].(string)]})
		}
		return out, true
	case "additions", "deletions", "changedFiles":
		files, additions, deletions := g.diff(read)
		return map[string]int{"additions": additions, "deletions": deletions, "changedFiles": len(files)}[field], true
	case "comments":
		out := []any{}
		for _, comment := range pr.comments {
			out = append(out, map[string]any{"id": queuedNodeID("IC", strconv.FormatInt(comment.id, 10)),
				"author": map[string]any{"login": comment.login}, "authorAssociation": "NONE", "body": comment.body,
				"createdAt": queuedGHTime(comment.at), "includesCreatedEdit": false, "isMinimized": false, "minimizedReason": "",
				"reactionGroups": []any{}, "url": fmt.Sprintf("%s/pull/%d#issuecomment-%d", g.web(), pr.number, comment.id), "viewerDidAuthor": false})
		}
		return out, true
	}
	return nil, false
}

// rollup is the newest run of each check on sha, by name.
func (g *scratchGitHub) rollup(sha string) []*scratchCheckRun {
	var names []string
	for _, run := range g.runs[sha] {
		if !slices.Contains(names, run.name) {
			names = append(names, run.name)
		}
	}
	sort.Strings(names)
	runs := make([]*scratchCheckRun, 0, len(names))
	for _, name := range names {
		runs = append(runs, g.latest(sha, name))
	}
	return runs
}

func (g *scratchGitHub) details(run *scratchCheckRun) string {
	return fmt.Sprintf("%s/actions/runs/%d/job/%d", g.web(), run.id-1, run.id)
}

// prList answers `gh pr list`, newest first, --json's fields of each, else a line of each: the
// head, base, state, author, draft and limit filters, and none for a filter of labels, assignees,
// a search or an App, which no pull request of the stand-in carries.
func (g *scratchGitHub) prList(call scratchCallBody) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], queuedListFlags)
	if err != nil {
		return queuedRefusal(err.Error())
	}
	if len(p.args) > 0 || p.bools["web"] || p.has("template") || p.has("search") || p.has("app") || p.has("label") || p.has("assignee") {
		return queuedNoAnswer(call.Argv)
	}
	if refusal := g.repoRefusal(p, call.Argv); refusal != nil {
		return *refusal
	}
	if refusal := queuedJQUsage(p); refusal != nil {
		return *refusal
	}
	var fields []string
	if p.has("json") {
		var refusal *queuedAnswer
		if fields, refusal = queuedFieldsOf(p.value("json"), queuedPRFields); refusal != nil {
			return *refusal
		}
	}
	state := p.value("state")
	if state == "" {
		state = "open"
	}
	if !slices.Contains([]string{"open", "closed", "merged", "all"}, state) {
		return queuedNoAnswer(call.Argv)
	}
	limit := 30
	if p.has("limit") {
		if limit, err = strconv.Atoi(p.value("limit")); err != nil || limit < 1 {
			return queuedRefusal(fmt.Sprintf("invalid value for --limit: %v", p.value("limit")))
		}
	}
	// gh's --author takes a login, an App's as app/<name>, or @me.
	author := strings.TrimSuffix(strings.TrimPrefix(p.value("author"), "app/"), "[bot]")
	if author == "@me" {
		author = strings.TrimSuffix(scratchLogin(call.Role), "[bot]")
	}
	var listed []*scratchPull
	for i := len(g.pulls) - 1; i >= 0 && len(listed) < limit; i-- {
		pr := g.pulls[i]
		open := !pr.closed && !pr.merged
		if (p.has("head") && p.value("head") != pr.branch) || (p.has("base") && p.value("base") != pr.base) ||
			(state == "open" && !open) || (state == "closed" && open) || (state == "merged" && !pr.merged) ||
			(p.has("author") && !strings.EqualFold(author, strings.TrimSuffix(pr.author, "[bot]"))) || (p.bools["draft"] && !pr.draft) {
			continue
		}
		g.observe(pr)
		listed = append(listed, pr)
	}
	if !p.has("json") {
		var b strings.Builder
		for _, pr := range listed {
			fmt.Fprintf(&b, "%d\t%s\t%s\t%s\n", pr.number, pr.title, pr.branch, pr.state())
		}
		return queuedAnswer{stdout: b.String()}
	}
	out := []any{}
	for _, pr := range listed {
		each := map[string]any{}
		read := g.readPull(pr)
		for _, field := range fields {
			value, ok := g.prField(pr, read, field)
			if !ok {
				return queuedNoAnswer(call.Argv)
			}
			each[field] = value
		}
		out = append(out, each)
	}
	return g.gh.export(out, p)
}

// prChecks answers `gh pr checks`: --json's fields of each check, else a line for each, with gh's
// exit status 1 where one failed (each check the stand-in runs has completed, so none is pending),
// and gh's refusal where the head has none.
func (g *scratchGitHub) prChecks(call scratchCallBody) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], queuedCheckFlags)
	if err != nil {
		return queuedRefusal(err.Error())
	}
	if p.bools["watch"] || p.bools["web"] || p.has("template") {
		return queuedNoAnswer(call.Argv)
	}
	if refusal := queuedJQUsage(p); refusal != nil {
		return *refusal
	}
	var fields []string
	if p.has("json") {
		var refusal *queuedAnswer
		if fields, refusal = queuedFieldsOf(p.value("json"), queuedCheckFields); refusal != nil {
			return *refusal
		}
	}
	pr, refusal := g.target(p, call)
	if refusal != nil {
		return *refusal
	}
	var runs []*scratchCheckRun
	for _, run := range g.rollup(g.head(pr)) {
		if !p.bools["required"] || slices.Contains(g.rulesFor(pr.base).required, run.name) {
			runs = append(runs, run)
		}
	}
	if len(runs) == 0 {
		if p.bools["required"] {
			return queuedRefusal(fmt.Sprintf("no required checks reported on the '%s' branch", pr.branch))
		}
		return queuedRefusal(fmt.Sprintf("no checks reported on the '%s' branch", pr.branch))
	}
	if p.has("json") {
		out := []any{}
		for _, run := range runs {
			values := map[string]any{"bucket": "pass", "completedAt": queuedGHTime(run.completed), "description": "",
				"event": "pull_request", "link": g.details(run), "name": run.name, "startedAt": queuedGHTime(run.started),
				"state": strings.ToUpper(run.conclusion), "workflow": "CI"}
			if run.conclusion != "success" {
				values["bucket"] = "fail"
			}
			each := map[string]any{}
			for _, field := range fields {
				each[field] = values[field]
			}
			out = append(out, each)
		}
		return g.gh.export(out, p)
	}
	var b strings.Builder
	status := 0
	for _, run := range runs {
		bucket := "pass"
		if run.conclusion != "success" {
			bucket, status = "fail", 1
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t\n", run.name, bucket, run.completed.Sub(run.started).Round(time.Second), g.details(run))
	}
	return queuedAnswer{stdout: b.String(), status: status}
}

// prDiff answers `gh pr diff`: the diff of the head from its merge base with its base, or the
// names of its files.
func (g *scratchGitHub) prDiff(call scratchCallBody) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], scratchDiffFlags)
	if err != nil {
		return queuedRefusal(err.Error())
	}
	if p.bools["web"] || p.bools["patch"] || p.has("exclude") {
		return queuedNoAnswer(call.Argv)
	}
	pr, refusal := g.target(p, call)
	if refusal != nil {
		return *refusal
	}
	args := []string{"diff", g.tip(pr.base) + "..." + g.head(pr)}
	if p.bools["name-only"] {
		args = append(args, "--name-only")
	}
	out, code := g.git(nil, args...)
	if code != 0 {
		return queuedNoAnswer(call.Argv)
	}
	return queuedAnswer{stdout: out}
}

// prComment answers `gh pr comment`: an issue comment on the pull request, as the role's App. An
// edit or a removal of the role's last comment has no answer.
func (g *scratchGitHub) prComment(call scratchCallBody) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], queuedCommentFlags)
	if err != nil {
		return queuedRefusal(err.Error())
	}
	if p.bools["editor"] || p.bools["web"] || p.bools["edit-last"] || p.bools["delete-last"] || p.bools["create-if-none"] {
		return queuedNoAnswer(call.Argv)
	}
	pr, refusal := g.target(p, call)
	if refusal != nil {
		return *refusal
	}
	body, err := g.gh.bodyOf(p, call.queued())
	if err != nil {
		return queuedRefusal(err.Error())
	}
	if strings.TrimSpace(body) == "" {
		return queuedRefusal("body cannot be blank")
	}
	comment := g.addComment(pr, scratchLogin(call.Role), body)
	return queuedAnswer{stdout: fmt.Sprintf("%s/pull/%d#issuecomment-%d\n", g.web(), pr.number, comment.id)}
}

func (g *scratchGitHub) addComment(pr *scratchPull, login, body string) *scratchComment {
	g.ids++
	comment := &scratchComment{id: g.ids, login: login, body: body, at: time.Now().UTC().Truncate(time.Second)}
	pr.comments = append(pr.comments, comment)
	return comment
}

// prReview answers `gh pr review`: a review of the head, approving, requesting changes or
// commenting, as the role's App, which GitHub refuses on the role's own pull request (ownReview).
func (g *scratchGitHub) prReview(call scratchCallBody) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], queuedReviewFlags)
	if err != nil {
		return queuedRefusal(err.Error())
	}
	pr, refusal := g.target(p, call)
	if refusal != nil {
		return *refusal
	}
	body, err := g.gh.bodyOf(p, call.queued())
	if err != nil {
		return queuedRefusal(err.Error())
	}
	state := ""
	switch {
	case p.bools["approve"]:
		state = "APPROVED"
	case p.bools["request-changes"]:
		state = "CHANGES_REQUESTED"
	case p.bools["comment"]:
		state = "COMMENTED"
	default:
		return queuedRefusal("--approve, --request-changes, or --comment required when not running interactively")
	}
	if state != "APPROVED" && strings.TrimSpace(body) == "" {
		return queuedRefusal("body cannot be blank for request-changes or comment review")
	}
	login := scratchLogin(call.Role)
	if refusal := ownReview(pr, login, state, body); refusal != "" {
		return queuedRefusal(fmt.Sprintf("GraphQL: %s (addPullRequestReview)", refusal))
	}
	g.reviewed(pr, g.addReview(pr, login, state, body, g.head(pr)))
	word := map[string]string{"APPROVED": "Approved", "CHANGES_REQUESTED": "Requested changes to", "COMMENTED": "Reviewed"}[state]
	return queuedAnswer{stderr: fmt.Sprintf("✓ %s pull request %s/%s#%d\n", word, g.owner, g.name, pr.number)}
}

// ownReview is GitHub's refusal of a review of pr in state by login, its own author
// (queuedOwnReview), "" for one GitHub takes.
func ownReview(pr *scratchPull, login, state, body string) string {
	if login != pr.author {
		return ""
	}
	return queuedOwnReview(map[string]string{"APPROVED": "APPROVE", "CHANGES_REQUESTED": "REQUEST_CHANGES", "COMMENTED": "COMMENT"}[state], body)
}

// setClosed closes pr, or opens it again, as GitHub keeps when it was closed.
func setClosed(pr *scratchPull, closed bool) {
	pr.closed, pr.closedAt = closed, time.Time{}
	if closed {
		pr.closedAt = time.Now().UTC().Truncate(time.Second)
	}
}

func (g *scratchGitHub) addReview(pr *scratchPull, login, state, body, commit string) *scratchGHReview {
	g.ids++
	review := &scratchGHReview{id: g.ids, login: login, state: state, body: body, commit: commit, at: time.Now().UTC().Truncate(time.Second)}
	pr.reviews = append(pr.reviews, review)
	return review
}

// reviewed tells onReview of a review a role submitted.
func (g *scratchGitHub) reviewed(pr *scratchPull, review *scratchGHReview) {
	if g.onReview != nil {
		g.onReview(pr, review)
	}
}

// prMerge answers `gh pr merge`: a merge of the head by the method named, held to
// --match-head-commit, which the base's rules and git's merge decide.
func (g *scratchGitHub) prMerge(call scratchCallBody) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], queuedMergeFlags)
	if err != nil {
		return queuedRefusal(err.Error())
	}
	if p.bools["admin"] {
		return queuedNoAnswer(call.Argv)
	}
	pr, refusal := g.target(p, call)
	if refusal != nil {
		return *refusal
	}
	if p.bools["disable-auto"] {
		// gh takes a queued pull request out of its merge queue for --disable-auto
		// (dequeuePullRequest); one with no entry has no auto-merge to disable here.
		if pr.entry == nil {
			return queuedRefusal(fmt.Sprintf("X Pull request %s/%s#%d is not in the merge queue and has no auto-merge enabled", g.owner, g.name, pr.number))
		}
		g.dequeue(pr, call.Role)
		return queuedAnswer{stderr: fmt.Sprintf("✓ Pull request %s/%s#%d removed from the merge queue\n", g.owner, g.name, pr.number)}
	}
	if pr.merged {
		return queuedRefusal(fmt.Sprintf("X Pull request %s/%s#%d was already merged", g.owner, g.name, pr.number))
	}
	if g.rulesFor(pr.base).queue {
		// On a base whose rules require a merge queue gh adds the pull request to the queue in
		// place of a merge, held to the head --match-head-commit names.
		if refused := g.enqueue(pr, p.value("match-head-commit"), call.Role, true); refused != "" {
			return queuedRefusal(fmt.Sprintf("X Pull request %s/%s#%d could not be added to the merge queue: %s", g.owner, g.name, pr.number, refused))
		}
		return queuedAnswer{stderr: fmt.Sprintf("✓ Pull request %s/%s#%d will be added to the merge queue for %s when ready\n", g.owner, g.name, pr.number, pr.base)}
	}
	if p.bools["auto"] {
		return queuedRefusal("GraphQL: Auto merge is not allowed for this repository (enablePullRequestAutoMerge)")
	}
	method := "merge"
	switch {
	case p.bools["squash"]:
		method = "squash"
	case p.bools["rebase"]:
		method = "rebase"
	case !p.bools["merge"]:
		return queuedRefusal("--merge, --rebase, or --squash required when not running interactively")
	}
	body, err := g.gh.bodyOf(p, call.queued())
	if err != nil {
		return queuedRefusal(err.Error())
	}
	if _, refused := g.merge(pr, method, p.value("match-head-commit"), p.value("subject"), body, call.Role); refused != "" {
		return queuedRefusal(fmt.Sprintf("X Pull request %s/%s#%d is not mergeable: %s", g.owner, g.name, pr.number, refused))
	}
	return queuedAnswer{stderr: fmt.Sprintf("✓ Merged pull request %s/%s#%d (%s)\n", g.owner, g.name, pr.number, pr.title)}
}

// prEdit answers `gh pr edit`, `ready`, `close` and `reopen`.
func (g *scratchGitHub) prEdit(call scratchCallBody, sub string) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], scratchEditFlags)
	if err != nil {
		return queuedRefusal(err.Error())
	}
	pr, refusal := g.target(p, call)
	if refusal != nil {
		return *refusal
	}
	switch sub {
	case "ready":
		pr.draft = p.bools["undo"]
	case "close":
		setClosed(pr, true)
		if p.has("comment") {
			g.addComment(pr, scratchLogin(call.Role), p.value("comment"))
		}
	case "reopen":
		setClosed(pr, false)
	default:
		if p.has("title") {
			pr.title = p.value("title")
		}
		if p.has("body") || p.has("body-file") {
			body, err := g.gh.bodyOf(p, call.queued())
			if err != nil {
				return queuedRefusal(err.Error())
			}
			pr.body = body
		}
		if p.has("base") {
			pr.base = p.value("base")
		}
	}
	return queuedAnswer{stdout: fmt.Sprintf("%s/pull/%d\n", g.web(), pr.number)}
}

// repoView answers `gh repo view`, --json's fields or its plain view.
func (g *scratchGitHub) repoView(call scratchCallBody) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], queuedRepoFlags)
	if err != nil {
		return queuedRefusal(err.Error())
	}
	if p.bools["web"] || p.has("template") || len(p.args) > 1 {
		return queuedNoAnswer(call.Argv)
	}
	if len(p.args) == 1 {
		owner, name, ok := queuedRepoOf(p.args[0])
		if !ok || !g.ours(owner, name) {
			return queuedRefusal(fmt.Sprintf("GraphQL: Could not resolve to a Repository with the name '%s'. (repository)", p.args[0]))
		}
	}
	values := map[string]any{
		"name": g.name, "nameWithOwner": g.owner + "/" + g.name, "url": g.web(), "id": queuedNodeID("R", g.owner+"/"+g.name),
		"owner": map[string]any{"id": queuedNodeID("O", g.owner), "login": g.owner}, "defaultBranchRef": map[string]any{"name": "main"},
		"mergeCommitAllowed": true, "squashMergeAllowed": true, "rebaseMergeAllowed": true, "deleteBranchOnMerge": false,
		"isPrivate": false, "visibility": "PUBLIC", "description": "", "isArchived": false, "isFork": false, "isEmpty": false,
		"viewerPermission": "WRITE", "viewerDefaultMergeMethod": "MERGE",
	}
	if !p.has("json") {
		return queuedAnswer{stdout: fmt.Sprintf("name:\t%s/%s\ndescription:\t\n--\n", g.owner, g.name)}
	}
	fields, refusal := queuedFieldsOf(p.value("json"), queuedRepoFields)
	if refusal != nil {
		return *refusal
	}
	exported := map[string]any{}
	for _, field := range fields {
		value, ok := values[field]
		if !ok {
			return queuedNoAnswer(call.Argv)
		}
		exported[field] = value
	}
	return g.gh.export(exported, p)
}

// ---- gh api ---------------------------------------------------------------------------------------

// apiCommand answers `gh api`, REST or GraphQL, printed as gh prints it, refusing first what gh
// itself refuses before any request, as queuedGitHub.apiCommand does. A call with --template,
// --verbose or --allow-escape-sequences, a host other than github.com, or a placeholder the
// stand-in does not fill has no answer.
func (g *scratchGitHub) apiCommand(call scratchCallBody) queuedAnswer {
	p, err := queuedParse(call.Argv[1:], queuedAPIFlags)
	if err != nil {
		return queuedRefusal(err.Error() + "\n" + queuedAPIUsage)
	}
	if len(p.args) != 1 || p.has("template") || p.bools["verbose"] || p.bools["allow-escape-sequences"] ||
		(p.has("hostname") && !strings.EqualFold(p.value("hostname"), "github.com")) {
		return queuedNoAnswer(call.Argv)
	}
	switch {
	case p.has("jq") && p.bools["silent"]:
		return queuedRefusal("only one of `--template`, `--jq`, `--silent`, or `--verbose` may be used" + "\n" + queuedAPIUsage)
	case p.bools["slurp"] && !p.bools["paginate"]:
		return queuedRefusal("`--paginate` required when passing `--slurp`" + "\n" + queuedAPIUsage)
	case p.bools["slurp"] && p.has("jq"):
		return queuedRefusal("the `--slurp` option is not supported with `--jq` or `--template`" + "\n" + queuedAPIUsage)
	}
	endpoint := strings.NewReplacer("{owner}", g.owner, "{repo}", g.name).Replace(p.args[0])
	endpoint = strings.TrimPrefix(strings.TrimPrefix(endpoint, "https://api.github.com/"), "/")
	if strings.Contains(endpoint, "{") {
		return queuedNoAnswer(call.Argv)
	}
	if p.bools["paginate"] && p.has("method") && !strings.EqualFold(p.value("method"), http.MethodGet) && endpoint != "graphql" {
		return queuedRefusal("the `--paginate` option is not supported for non-GET requests" + "\n" + queuedAPIUsage)
	}
	fields, input, err := g.apiInputs(p, call)
	if err != nil {
		return queuedRefusal(err.Error())
	}
	if fields == nil {
		return queuedNoAnswer(call.Argv)
	}
	var response queuedHTTP
	if endpoint == "graphql" {
		response = g.graphqlCall(graphqlBody(fields, input), call.Role)
	} else {
		method := strings.ToUpper(p.value("method"))
		path, rawQuery, _ := strings.Cut(endpoint, "?")
		query, _ := url.ParseQuery(rawQuery)
		body := map[string]any{}
		for _, key := range fields.order {
			body[key] = fields.values[key]
		}
		if input != nil {
			_ = json.Unmarshal(input, &body)
		}
		if method == "" {
			method = http.MethodGet
			if len(fields.order) > 0 || input != nil {
				method = http.MethodPost
			}
		}
		if method == http.MethodGet {
			for key, value := range body {
				query.Set(key, fmt.Sprint(value))
			}
			body = map[string]any{}
		}
		accept := ""
		for _, header := range p.values["header"] {
			if name, value, ok := strings.Cut(header, ":"); ok && strings.EqualFold(strings.TrimSpace(name), "accept") {
				accept = strings.TrimSpace(value)
			}
		}
		response = g.rest(method, path, query, body, call.Role, accept)
		if p.bools["paginate"] && p.bools["slurp"] && !response.none && response.status < 300 {
			response.body = "[" + response.body + "]"
		}
	}
	if response.none {
		return queuedNoAnswer(call.Argv)
	}
	if p.bools["slurp"] {
		p.bools["slurp"] = false
	}
	return g.gh.print(p, response, endpoint == "graphql")
}

// apiInputs is a gh api call's fields and its --input, each @file and @- read as gh reads it
// (queuedGitHub.fields and readInput); nil fields, with no error, where a field is one the
// stand-in does not read.
func (g *scratchGitHub) apiInputs(p queuedParsed, call scratchCallBody) (*queuedFields, []byte, error) {
	fields, err := g.gh.fields(p.fields, call.queued())
	if err != nil || fields == nil {
		return nil, nil, err
	}
	var input []byte
	if p.has("input") {
		if input, err = g.gh.readInput(p.value("input"), call.queued()); err != nil {
			return nil, nil, err
		}
	}
	return fields, input, nil
}

// graphqlBody is a gh api graphql call's request: its --input where it has one, else its fields,
// the query and the operation's name at the top and every other field a variable.
func graphqlBody(fields *queuedFields, input []byte) []byte {
	if input != nil {
		return input
	}
	request, vars := map[string]any{}, map[string]any{}
	for _, key := range fields.order {
		switch key {
		case "query", "operationName":
			request[key] = fields.values[key]
		default:
			vars[key] = fields.values[key]
		}
	}
	request["variables"] = vars
	encoded, _ := json.Marshal(request)
	return encoded
}

// restUser is an account as GitHub's REST gives it.
func restUser(login string) map[string]any {
	kind := "User"
	if strings.HasSuffix(login, "[bot]") {
		kind = "Bot"
	}
	return map[string]any{"login": login, "id": 190000000 + len(login), "node_id": queuedNodeID("U", login), "type": kind}
}

// restRepo is the repository as GitHub's REST gives it.
func (g *scratchGitHub) restRepo() map[string]any {
	return map[string]any{
		"id": 930114, "node_id": queuedNodeID("R", g.owner+"/"+g.name), "name": g.name, "full_name": g.owner + "/" + g.name,
		"private": false, "visibility": "public", "owner": map[string]any{"login": g.owner, "type": "Organization"},
		"html_url": g.web(), "url": "https://api.github.com/repos/" + g.owner + "/" + g.name, "default_branch": "main",
		"archived": false, "fork": false, "allow_merge_commit": true, "allow_squash_merge": true, "allow_rebase_merge": true,
		"allow_auto_merge": false, "allow_update_branch": true, "delete_branch_on_merge": false,
		"permissions": map[string]any{"admin": false, "maintain": false, "push": true, "triage": true, "pull": true},
	}
}

// restPull is pr as GitHub's REST gives it.
func (g *scratchGitHub) restPull(pr *scratchPull) map[string]any {
	head, base := g.head(pr), g.tip(pr.base)
	mergeable, state := g.mergeState(pr)
	files, additions, deletions := g.diffFiles(base, head, false)
	var closedAt, mergedAt, mergeSHA any
	switch {
	case pr.merged:
		closedAt, mergedAt, mergeSHA = queuedTime(pr.mergedAt), queuedTime(pr.mergedAt), pr.mergeCommit
	case pr.closed:
		closedAt = queuedTime(pr.closedAt)
	}
	restState := "open"
	if pr.merged || pr.closed {
		restState = "closed"
	}
	var restMergeable any = mergeable == "MERGEABLE"
	if mergeable == "UNKNOWN" {
		restMergeable = nil
	}
	ref := func(branch, sha string) map[string]any {
		return map[string]any{"label": g.owner + ":" + branch, "ref": branch, "sha": sha, "user": map[string]any{"login": g.owner}, "repo": g.restRepo()}
	}
	return map[string]any{
		"url": fmt.Sprintf("https://api.github.com/repos/%s/%s/pulls/%d", g.owner, g.name, pr.number), "id": 2500000000 + pr.number,
		"node_id": g.prID(pr.number), "html_url": fmt.Sprintf("%s/pull/%d", g.web(), pr.number), "number": pr.number,
		"state": restState, "locked": false, "title": pr.title, "body": pr.body, "user": restUser(pr.author), "draft": pr.draft,
		"created_at": queuedTime(pr.created), "updated_at": queuedTime(time.Now().UTC().Truncate(time.Second)),
		"closed_at": closedAt, "merged_at": mergedAt, "merge_commit_sha": mergeSHA, "head": ref(pr.branch, head), "base": ref(pr.base, base),
		"merged": pr.merged, "mergeable": restMergeable, "mergeable_state": strings.ToLower(state), "rebaseable": restMergeable,
		"comments": len(pr.comments), "review_comments": len(pr.reviewComments), "commits": len(g.commitsOf(base, head)),
		"additions": additions, "deletions": deletions, "changed_files": len(files), "labels": []any{},
		"requested_reviewers": []any{}, "requested_teams": []any{}, "assignees": []any{}, "auto_merge": nil, "author_association": "NONE",
	}
}

func (g *scratchGitHub) restReview(pr *scratchPull, review *scratchGHReview) map[string]any {
	return map[string]any{"id": review.id, "node_id": queuedNodeID("PRR", strconv.FormatInt(review.id, 10)), "user": restUser(review.login),
		"body": review.body, "state": review.state, "commit_id": review.commit, "submitted_at": queuedTime(review.at),
		"html_url": fmt.Sprintf("%s/pull/%d#pullrequestreview-%d", g.web(), pr.number, review.id), "author_association": "NONE"}
}

func (g *scratchGitHub) restReviewComment(pr *scratchPull, comment *scratchComment) map[string]any {
	var reply any
	if comment.inReplyTo != 0 {
		reply = comment.inReplyTo
	}
	return map[string]any{"id": comment.id, "node_id": queuedNodeID("PRRC", strconv.FormatInt(comment.id, 10)),
		"pull_request_review_id": comment.review, "path": comment.path, "line": comment.line, "original_line": comment.line,
		"side": comment.side, "body": comment.body, "user": restUser(comment.login), "commit_id": comment.commit,
		"original_commit_id": comment.commit, "in_reply_to_id": reply, "created_at": queuedTime(comment.at), "updated_at": queuedTime(comment.at),
		"html_url": fmt.Sprintf("%s/pull/%d#discussion_r%d", g.web(), pr.number, comment.id), "author_association": "NONE"}
}

func (g *scratchGitHub) restIssueComment(pr *scratchPull, comment *scratchComment) map[string]any {
	return map[string]any{"id": comment.id, "node_id": queuedNodeID("IC", strconv.FormatInt(comment.id, 10)), "body": comment.body,
		"user": restUser(comment.login), "created_at": queuedTime(comment.at), "updated_at": queuedTime(comment.at),
		"html_url": fmt.Sprintf("%s/pull/%d#issuecomment-%d", g.web(), pr.number, comment.id), "author_association": "NONE"}
}

func (g *scratchGitHub) restCheck(run *scratchCheckRun) map[string]any {
	return map[string]any{"id": run.id, "name": run.name, "head_sha": run.sha, "status": run.status, "conclusion": queuedNull(run.conclusion),
		"started_at": queuedTime(run.started), "completed_at": queuedTime(run.completed), "html_url": g.details(run),
		"details_url": g.details(run), "app": map[string]any{"id": queuedActionsApp, "slug": "github-actions"},
		"check_suite": map[string]any{"id": run.id - 1}, "output": map[string]any{"title": nil, "summary": nil}}
}

func (g *scratchGitHub) restCommit(sha string) map[string]any {
	c, ok := g.commit(sha)
	if !ok {
		return nil
	}
	parents := []any{}
	for _, parent := range strings.Fields(c.parents) {
		parents = append(parents, map[string]any{"sha": parent})
	}
	author := map[string]any{"name": c.author, "email": c.email, "date": c.date}
	return map[string]any{"sha": c.sha, "node_id": queuedNodeID("C", c.sha), "html_url": g.web() + "/commit/" + c.sha,
		"commit": map[string]any{"message": c.message, "author": author, "committer": author}, "parents": parents}
}

// rulesOf is the rules of branch as GitHub's rules/branches gives them: none of them requires an
// up-to-date head.
func (g *scratchGitHub) rulesOf(branch string) []any {
	r := g.rulesFor(branch)
	rules := []any{}
	if len(r.required) == 0 && r.approvals == 0 && !r.queue {
		return rules
	}
	source := map[string]any{"ruleset_source_type": "Repository", "ruleset_source": g.owner + "/" + g.name, "ruleset_id": 3804117}
	with := func(rule map[string]any) map[string]any {
		for k, v := range source {
			rule[k] = v
		}
		return rule
	}
	rules = append(rules, with(map[string]any{"type": "deletion"}), with(map[string]any{"type": "non_fast_forward"}))
	if len(r.required) > 0 {
		checks := []any{}
		for _, name := range r.required {
			checks = append(checks, map[string]any{"context": name, "integration_id": queuedActionsApp})
		}
		rules = append(rules, with(map[string]any{"type": "required_status_checks", "parameters": map[string]any{
			"do_not_enforce_on_create": false, "required_status_checks": checks, "strict_required_status_checks_policy": false}}))
	}
	if r.approvals > 0 {
		rules = append(rules, with(map[string]any{"type": "pull_request", "parameters": map[string]any{
			"allowed_merge_methods": []any{"merge", "squash", "rebase"}, "dismiss_stale_reviews_on_push": false,
			"require_code_owner_review": false, "require_last_push_approval": false,
			"required_approving_review_count": r.approvals, "required_review_thread_resolution": false}}))
	}
	if r.queue {
		rules = append(rules, with(map[string]any{"type": "merge_queue", "parameters": map[string]any{
			"check_response_timeout_minutes": 60, "grouping_strategy": "ALLGREEN", "max_entries_to_build": 5, "max_entries_to_merge": 5,
			"merge_method": "SQUASH", "min_entries_to_merge": 1, "min_entries_to_merge_wait_minutes": 0}}))
	}
	return rules
}

// rest answers one REST call on the repository: method, the path after api.github.com/, its
// query and its JSON body. role is the pane's whose gh made it, "" for the daemon's own; accept is
// the call's Accept header, used by the raw contents read of a repository role file.
func (g *scratchGitHub) rest(method, path string, query url.Values, body map[string]any, role, accept string) queuedHTTP {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) >= 1 && parts[0] == "user" && method == http.MethodGet {
		return queuedJSONOf(http.StatusOK, restUser(scratchLogin(role)))
	}
	if len(parts) < 3 || parts[0] != "repos" {
		return queuedHTTP{none: true}
	}
	if !g.ours(parts[1], parts[2]) {
		return queuedNotFound()
	}
	rest := parts[3:]
	login := scratchLogin(role)
	str := func(key string) string { value, _ := body[key].(string); return value }
	switch {
	case len(rest) == 0 && method == http.MethodGet:
		return queuedJSONOf(http.StatusOK, g.restRepo())
	case len(rest) == 1 && rest[0] == "pulls" && method == http.MethodGet:
		state := query.Get("state")
		if state == "" {
			state = "open"
		}
		head := query.Get("head")
		if _, branch, scoped := strings.Cut(head, ":"); scoped {
			head = branch
		}
		// GitHub lists them newest first, as its default sort (created) and direction (desc) give.
		out := []any{}
		for _, pr := range slices.Backward(g.pulls) {
			open := !pr.closed && !pr.merged
			if (head != "" && pr.branch != head) || (query.Get("base") != "" && pr.base != query.Get("base")) ||
				(state == "open" && !open) || (state == "closed" && open) {
				continue
			}
			g.observe(pr)
			out = append(out, g.restPull(pr))
		}
		return queuedJSONOf(http.StatusOK, out)
	case len(rest) == 1 && rest[0] == "pulls" && method == http.MethodPost:
		head := str("head")
		if _, branch, scoped := strings.Cut(head, ":"); scoped {
			head = branch
		}
		base := str("base")
		if base == "" {
			base = "main"
		}
		switch {
		case g.tip(head) == "" || g.tip(base) == "":
			return queuedJSONOf(http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed",
				"errors": []any{map[string]any{"resource": "PullRequest", "field": "head", "code": "invalid"}}})
		case len(g.commitsOf(g.tip(base), g.tip(head))) == 0:
			return queuedJSONOf(http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed",
				"errors": []any{map[string]any{"resource": "PullRequest", "code": "custom", "message": "No commits between " + base + " and " + head}}})
		}
		if existing := g.byBranch(head); existing != nil && !existing.closed && !existing.merged {
			return queuedJSONOf(http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed",
				"errors": []any{map[string]any{"resource": "PullRequest", "code": "custom", "message": "A pull request already exists for " + g.owner + ":" + head + "."}}})
		}
		draft, _ := body["draft"].(bool)
		return queuedJSONOf(http.StatusCreated, g.restPull(g.create(head, base, str("title"), str("body"), login, draft)))
	case len(rest) >= 2 && rest[0] == "pulls":
		number, err := strconv.Atoi(rest[1])
		pr := g.pull(number)
		if err != nil || pr == nil {
			return queuedNotFound()
		}
		g.observe(pr)
		return g.restPullCall(pr, method, rest[2:], body, login, role)
	case len(rest) == 3 && rest[0] == "issues" && rest[2] == "comments":
		number, err := strconv.Atoi(rest[1])
		pr := g.pull(number)
		if err != nil || pr == nil {
			return queuedNotFound()
		}
		if method == http.MethodPost {
			if strings.TrimSpace(str("body")) == "" {
				return queuedError(http.StatusUnprocessableEntity, "Validation Failed", "https://docs.github.com/rest")
			}
			return queuedJSONOf(http.StatusCreated, g.restIssueComment(pr, g.addComment(pr, login, str("body"))))
		}
		out := []any{}
		for _, comment := range pr.comments {
			out = append(out, g.restIssueComment(pr, comment))
		}
		return queuedJSONOf(http.StatusOK, out)
	case len(rest) == 2 && rest[0] == "issues" && method == http.MethodGet:
		number, err := strconv.Atoi(rest[1])
		pr := g.pull(number)
		if err != nil || pr == nil {
			return queuedNotFound()
		}
		issue := g.restPull(pr)
		issue["pull_request"] = map[string]any{"url": issue["url"]}
		return queuedJSONOf(http.StatusOK, issue)
	case len(rest) >= 2 && rest[0] == "commits" && method == http.MethodGet:
		// The ref is every segment between commits and the read's own last one, so a branch whose
		// name holds a / is read whole.
		ref, read := rest[1:], ""
		if n := len(rest); n >= 3 && slices.Contains([]string{"check-runs", "check-suites", "status", "statuses", "pulls"}, rest[n-1]) {
			ref, read = rest[1:n-1], rest[n-1]
		}
		name, _ := url.PathUnescape(strings.Join(ref, "/"))
		sha := g.resolve(name)
		if sha == "" {
			return queuedError(http.StatusUnprocessableEntity, "No commit found for SHA: "+name, "https://docs.github.com/rest/commits/commits")
		}
		switch read {
		case "":
			return queuedJSONOf(http.StatusOK, g.restCommit(sha))
		case "check-runs":
			runs := []any{}
			for _, run := range g.runs[sha] {
				runs = append(runs, g.restCheck(run))
			}
			return queuedJSONOf(http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": runs})
		case "check-suites":
			return queuedJSONOf(http.StatusOK, map[string]any{"total_count": 0, "check_suites": []any{}})
		case "status":
			return queuedJSONOf(http.StatusOK, map[string]any{"state": "pending", "statuses": []any{}, "sha": sha, "total_count": 0})
		case "statuses":
			return queuedJSONOf(http.StatusOK, []any{})
		case "pulls":
			// A pull request's head, or the merge commit that merged it.
			out := []any{}
			for _, pr := range g.pulls {
				if g.head(pr) == sha || (pr.merged && pr.mergeCommit == sha) {
					out = append(out, g.restPull(pr))
				}
			}
			return queuedJSONOf(http.StatusOK, out)
		}
	case len(rest) >= 3 && rest[0] == "rules" && rest[1] == "branches" && method == http.MethodGet:
		branch, _ := url.PathUnescape(strings.Join(rest[2:], "/"))
		return queuedJSONOf(http.StatusOK, g.rulesOf(branch))
	case len(rest) >= 2 && rest[0] == "branches" && method == http.MethodGet:
		if len(rest) > 2 && rest[len(rest)-1] == "protection" {
			return queuedError(http.StatusNotFound, "Branch not protected", "https://docs.github.com/rest/branches/branch-protection")
		}
		branch, _ := url.PathUnescape(strings.Join(rest[1:], "/"))
		sha := g.tip(branch)
		if sha == "" {
			return queuedError(http.StatusNotFound, "Branch not found", "https://docs.github.com/rest/branches/branches")
		}
		return queuedJSONOf(http.StatusOK, map[string]any{"name": branch, "commit": g.restCommit(sha), "protected": false,
			"protection": map[string]any{"enabled": false, "required_status_checks": map[string]any{"enforcement_level": "off", "contexts": []any{}, "checks": []any{}}}})
	case len(rest) >= 2 && rest[0] == "compare" && method == http.MethodGet:
		// base...head, either of which may name a branch whose name holds a /.
		spec, _ := url.PathUnescape(strings.Join(rest[1:], "/"))
		left, right, ok := strings.Cut(spec, "...")
		if !ok {
			return queuedNotFound()
		}
		base, head := g.resolve(left), g.resolve(right)
		if base == "" || head == "" {
			return queuedNotFound()
		}
		ahead, behind := len(g.commitsOf(base, head)), len(g.commitsOf(head, base))
		status := map[[2]bool]string{{false, false}: "identical", {true, false}: "ahead", {false, true}: "behind", {true, true}: "diverged"}[[2]bool{ahead > 0, behind > 0}]
		files, _, _ := g.diffFiles(base, head, true)
		commits := []any{}
		for _, sha := range g.commitsOf(base, head) {
			commits = append(commits, g.restCommit(sha))
		}
		mergeBase, _ := g.git(nil, "merge-base", base, head)
		return queuedJSONOf(http.StatusOK, map[string]any{"status": status, "ahead_by": ahead, "behind_by": behind, "total_commits": ahead,
			"merge_base_commit": g.restCommit(strings.TrimSpace(mergeBase)), "commits": commits, "files": files})
	case len(rest) >= 2 && rest[0] == "actions" && rest[1] == "runs" && method == http.MethodGet:
		return queuedJSONOf(http.StatusOK, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	case len(rest) == 3 && rest[0] == "collaborators" && rest[2] == "permission" && method == http.MethodGet:
		return queuedJSONOf(http.StatusOK, map[string]any{"permission": "write", "role_name": "write", "user": restUser(rest[1])})
	case len(rest) >= 4 && rest[0] == "git" && rest[1] == "ref" && rest[2] == "heads" && method == http.MethodGet:
		// The commit a branch stands at, as GitHub names it (repositoryRoles.fetch reads a role
		// file's commit so); a branch the origin holds none of is a 404.
		branch, err := url.PathUnescape(strings.Join(rest[3:], "/"))
		sha := ""
		if err == nil {
			sha = g.tip(branch)
		}
		if sha == "" {
			return queuedNotFound()
		}
		return queuedJSONOf(http.StatusOK, map[string]any{"ref": "refs/heads/" + branch,
			"object": map[string]any{"sha": sha, "type": "commit"}})
	case len(rest) >= 2 && rest[0] == "contents" && method == http.MethodGet && strings.HasPrefix(accept, "application/vnd.github.raw"):
		return g.restContents(strings.Join(rest[1:], "/"), query.Get("ref"))
	case len(rest) == 3 && rest[0] == "git" && rest[1] == "trees" && method == http.MethodGet:
		return g.restTree(rest[2], query.Get("recursive") != "")
	case len(rest) == 3 && rest[0] == "git" && rest[1] == "blobs" && method == http.MethodGet && strings.HasPrefix(accept, "application/vnd.github.raw"):
		// A blob's raw bytes (repositoryRoles.fetchSkills reads each file of the controller's
		// repository skills so); a sha the origin holds no blob of is a 404.
		text, code := g.git(nil, "cat-file", "blob", rest[2])
		if code != 0 {
			return queuedNotFound()
		}
		return queuedHTTP{status: http.StatusOK, body: text, text: true}
	}
	return queuedHTTP{none: true}
}

// restContents reads a file's raw bytes from the origin at the commit ref names. In particular,
// repositoryRoles.fetch pins ref to the branch commit it just read, so a later movement of the
// branch cannot change these bytes. A missing ref or file answers 404, not empty file content.
func (g *scratchGitHub) restContents(path, ref string) queuedHTTP {
	at := ref
	if at == "" {
		at = "main"
	}
	out, code := g.git(nil, "rev-parse", "--verify", "--quiet", "--end-of-options", at+"^{commit}")
	if code != 0 {
		return queuedNotFound()
	}
	commit := strings.TrimSpace(out)
	text, code := g.git(nil, "cat-file", "blob", commit+":"+path)
	if code != 0 {
		return queuedNotFound()
	}
	return queuedHTTP{status: http.StatusOK, body: text, text: true}
}

// restTree lists the tree sha names, a commit's root tree for a commit, as GitHub's
// `/git/trees/<sha>` lists it: each entry's path, mode, type and sha, and with recursive every
// entry below it, trees included (repositoryRoles.fetchSkills reads the controller's repository
// skills so). A sha the origin holds no tree of is a 404.
func (g *scratchGitHub) restTree(sha string, recursive bool) queuedHTTP {
	args := []string{"ls-tree"}
	if recursive {
		args = append(args, "-r", "-t")
	}
	out, code := g.git(nil, append(args, "--end-of-options", sha+"^{tree}")...)
	if code != 0 {
		return queuedNotFound()
	}
	entries := []any{}
	for line := range strings.Lines(out) {
		meta, path, cut := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		fields := strings.Fields(meta)
		if !cut || len(fields) != 3 {
			continue
		}
		entries = append(entries, map[string]any{"path": path, "mode": fields[0], "type": fields[1], "sha": fields[2]})
	}
	return queuedJSONOf(http.StatusOK, map[string]any{"sha": sha, "tree": entries, "truncated": false})
}

// restPullCall answers a REST call on one pull request: the pull request itself, its files,
// commits, reviews, review comments, requested reviewers and merge.
func (g *scratchGitHub) restPullCall(pr *scratchPull, method string, rest []string, body map[string]any, login, role string) queuedHTTP {
	str := func(key string) string { value, _ := body[key].(string); return value }
	head, base := g.head(pr), g.tip(pr.base)
	switch {
	case len(rest) == 0 && method == http.MethodGet:
		return queuedJSONOf(http.StatusOK, g.restPull(pr))
	case len(rest) == 0 && method == http.MethodPatch:
		if title, ok := body["title"].(string); ok {
			pr.title = title
		}
		if text, ok := body["body"].(string); ok {
			pr.body = text
		}
		if state := str("state"); state == "closed" || state == "open" {
			setClosed(pr, state == "closed")
		}
		if baseName := str("base"); baseName != "" {
			pr.base = baseName
		}
		return queuedJSONOf(http.StatusOK, g.restPull(pr))
	case len(rest) == 1 && rest[0] == "files" && method == http.MethodGet:
		files, _, _ := g.diffFiles(base, head, true)
		return queuedJSONOf(http.StatusOK, files)
	case len(rest) == 1 && rest[0] == "commits" && method == http.MethodGet:
		out := []any{}
		for _, sha := range g.commitsOf(base, head) {
			out = append(out, g.restCommit(sha))
		}
		return queuedJSONOf(http.StatusOK, out)
	case len(rest) == 1 && rest[0] == "merge" && method == http.MethodGet:
		if pr.merged {
			return queuedHTTP{status: http.StatusNoContent}
		}
		return queuedNotFound()
	case len(rest) == 1 && rest[0] == "merge" && method == http.MethodPut:
		commit, refused := g.merge(pr, str("merge_method"), str("sha"), str("commit_title"), str("commit_message"), role)
		switch {
		case refused == "Head branch was modified. Review and try the merge again.":
			return queuedError(http.StatusConflict, refused, "https://docs.github.com/rest/pulls/pulls#merge-a-pull-request")
		case refused != "":
			return queuedError(http.StatusMethodNotAllowed, refused, "https://docs.github.com/rest/pulls/pulls#merge-a-pull-request")
		}
		return queuedJSONOf(http.StatusOK, map[string]any{"sha": commit, "merged": true, "message": "Pull Request successfully merged"})
	case len(rest) == 1 && rest[0] == "requested_reviewers":
		return queuedJSONOf(http.StatusOK, map[string]any{"users": []any{}, "teams": []any{}})
	case len(rest) == 1 && rest[0] == "reviews" && method == http.MethodGet:
		out := []any{}
		for _, review := range pr.reviews {
			out = append(out, g.restReview(pr, review))
		}
		return queuedJSONOf(http.StatusOK, out)
	case len(rest) == 1 && rest[0] == "reviews" && method == http.MethodPost:
		state := map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED", "": "PENDING"}[str("event")]
		if state == "" {
			return queuedError(http.StatusUnprocessableEntity, "Unprocessable Entity", "https://docs.github.com/rest/pulls/reviews")
		}
		if refusal := ownReview(pr, login, state, str("body")); refusal != "" {
			return queuedJSONOf(http.StatusUnprocessableEntity, map[string]any{"message": "Unprocessable Entity", "errors": []any{refusal},
				"documentation_url": "https://docs.github.com/rest/pulls/reviews"})
		}
		commit := str("commit_id")
		if commit == "" {
			commit = head
		}
		review := g.addReview(pr, login, state, str("body"), commit)
		comments, _ := body["comments"].([]any)
		for _, raw := range comments {
			each, _ := raw.(map[string]any)
			text, _ := each["body"].(string)
			path, _ := each["path"].(string)
			line := 0
			switch n := each["line"].(type) {
			case int:
				line = n
			case float64:
				line = int(n)
			}
			if line == 0 {
				switch n := each["position"].(type) {
				case int:
					line = n
				case float64:
					line = int(n)
				}
			}
			side, _ := each["side"].(string)
			g.ids++
			pr.reviewComments = append(pr.reviewComments, &scratchComment{id: g.ids, review: review.id, login: login, body: text,
				path: path, line: line, side: side, commit: commit, at: review.at})
		}
		if review.state != "PENDING" {
			g.reviewed(pr, review)
		}
		return queuedJSONOf(http.StatusOK, g.restReview(pr, review))
	case len(rest) >= 2 && rest[0] == "reviews":
		id, _ := strconv.ParseInt(rest[1], 10, 64)
		var review *scratchGHReview
		for _, each := range pr.reviews {
			if each.id == id {
				review = each
			}
		}
		if review == nil {
			return queuedNotFound()
		}
		switch {
		case len(rest) == 2 && method == http.MethodGet:
			return queuedJSONOf(http.StatusOK, g.restReview(pr, review))
		case len(rest) == 3 && rest[2] == "comments" && method == http.MethodGet:
			out := []any{}
			for _, comment := range pr.reviewComments {
				if comment.review == review.id {
					out = append(out, g.restReviewComment(pr, comment))
				}
			}
			return queuedJSONOf(http.StatusOK, out)
		case len(rest) == 3 && rest[2] == "events" && method == http.MethodPost:
			state := map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED"}[str("event")]
			if state == "" || review.state != "PENDING" {
				return queuedError(http.StatusUnprocessableEntity, "Unprocessable Entity", "https://docs.github.com/rest/pulls/reviews")
			}
			text := review.body
			if given := str("body"); given != "" {
				text = given
			}
			if refusal := ownReview(pr, review.login, state, text); refusal != "" {
				return queuedJSONOf(http.StatusUnprocessableEntity, map[string]any{"message": "Unprocessable Entity", "errors": []any{refusal},
					"documentation_url": "https://docs.github.com/rest/pulls/reviews"})
			}
			review.state, review.body, review.at = state, text, time.Now().UTC().Truncate(time.Second)
			g.reviewed(pr, review)
			return queuedJSONOf(http.StatusOK, g.restReview(pr, review))
		case len(rest) == 3 && rest[2] == "dismissals" && method == http.MethodPut:
			review.state = "DISMISSED"
			return queuedJSONOf(http.StatusOK, g.restReview(pr, review))
		}
	case len(rest) == 1 && rest[0] == "comments" && method == http.MethodGet:
		out := []any{}
		for _, comment := range pr.reviewComments {
			out = append(out, g.restReviewComment(pr, comment))
		}
		return queuedJSONOf(http.StatusOK, out)
	case (len(rest) == 1 && rest[0] == "comments" && method == http.MethodPost) ||
		(len(rest) == 3 && rest[0] == "comments" && rest[2] == "replies" && method == http.MethodPost):
		var reply int64
		if len(rest) == 3 {
			reply, _ = strconv.ParseInt(rest[1], 10, 64)
		} else {
			switch n := body["in_reply_to"].(type) {
			case int:
				reply = int64(n)
			case float64:
				reply = int64(n)
			}
		}
		comment := &scratchComment{login: login, body: str("body"), commit: str("commit_id"), path: str("path"), side: str("side"),
			inReplyTo: reply, at: time.Now().UTC().Truncate(time.Second)}
		switch n := body["line"].(type) {
		case int:
			comment.line = n
		case float64:
			comment.line = int(n)
		}
		if reply != 0 {
			var parent *scratchComment
			for _, each := range pr.reviewComments {
				if each.id == reply {
					parent = each
				}
			}
			if parent == nil {
				return queuedNotFound()
			}
			comment.path, comment.line, comment.commit = parent.path, parent.line, parent.commit
		}
		if strings.TrimSpace(comment.body) == "" {
			return queuedError(http.StatusUnprocessableEntity, "Validation Failed", "https://docs.github.com/rest/pulls/comments")
		}
		if comment.commit == "" {
			comment.commit = head
		}
		g.ids++
		comment.id = g.ids
		pr.reviewComments = append(pr.reviewComments, comment)
		return queuedJSONOf(http.StatusCreated, g.restReviewComment(pr, comment))
	}
	return queuedHTTP{none: true}
}

// ---- GraphQL ----------------------------------------------------------------------------------------

// commitNode is sha as GraphQL gives a Commit, with its check-run rollup.
func (g *scratchGitHub) commitNode(sha string) any {
	c, ok := g.commit(sha)
	if !ok {
		return nil
	}
	headline, _, _ := strings.Cut(c.message, "\n")
	contexts := []any{}
	state := any(nil)
	if runs := g.rollup(sha); len(runs) > 0 {
		state = "SUCCESS"
		for _, run := range runs {
			if run.conclusion != "success" {
				state = "FAILURE"
			}
			contexts = append(contexts, queuedNode{"__typename": "CheckRun", "name": run.name, "status": strings.ToUpper(run.status),
				"conclusion": strings.ToUpper(run.conclusion), "startedAt": queuedTime(run.started), "completedAt": queuedTime(run.completed),
				"detailsUrl": g.details(run), "isRequired": queuedResolver(func(map[string]any) (any, string, error) {
					return g.required(run.name), "", nil
				}), "checkSuite": queuedNode{"__typename": "CheckSuite", "workflowRun": queuedNode{"__typename": "WorkflowRun",
					"workflow": queuedNode{"__typename": "Workflow", "name": "CI"}}}})
		}
	}
	var rollup any
	if state != nil {
		rollup = queuedNode{"__typename": "StatusCheckRollup", "state": state, "contexts": queuedConnection("StatusCheckRollupContext", contexts)}
	}
	author := queuedNode{"__typename": "GitActor", "name": c.author, "email": c.email, "date": c.date}
	parents := []any{}
	for _, parent := range strings.Fields(c.parents) {
		parents = append(parents, queuedNode{"__typename": "Commit", "oid": parent})
	}
	return queuedNode{"__typename": "Commit", "id": queuedNodeID("C", c.sha), "oid": c.sha, "abbreviatedOid": c.sha[:7],
		"message": c.message, "messageHeadline": headline, "committedDate": c.date, "authoredDate": c.date,
		"author": author, "committer": author, "url": g.web() + "/commit/" + c.sha, "statusCheckRollup": rollup,
		"parents": queuedConnection("Commit", parents), "status": nil,
		"checkSuites": queuedConnection("CheckSuite", []any{})}
}

// threads is pr's review threads: each review comment that answers none, with its answers.
func (g *scratchGitHub) threads(pr *scratchPull) []any {
	nodes := []any{}
	for _, root := range pr.reviewComments {
		if root.inReplyTo != 0 {
			continue
		}
		comments := []any{}
		for _, each := range pr.reviewComments {
			if each.id == root.id || each.inReplyTo == root.id {
				comments = append(comments, queuedNode{"__typename": "PullRequestReviewComment", "id": queuedNodeID("PRRC", strconv.FormatInt(each.id, 10)),
					"databaseId": each.id, "body": each.body, "path": each.path, "line": each.line, "originalLine": each.line,
					"author":    queuedNode{"__typename": "Bot", "login": strings.TrimSuffix(each.login, "[bot]")},
					"createdAt": queuedTime(each.at), "url": fmt.Sprintf("%s/pull/%d#discussion_r%d", g.web(), pr.number, each.id),
					"outdated": false, "commit": queuedNode{"__typename": "Commit", "oid": each.commit}})
			}
		}
		nodes = append(nodes, queuedNode{"__typename": "PullRequestReviewThread", "id": queuedNodeID("PRRT", strconv.FormatInt(root.id, 10)),
			"isResolved": pr.resolved[root.id], "isOutdated": false, "isCollapsed": false, "path": root.path, "line": root.line,
			"originalLine": root.line, "diffSide": "RIGHT", "comments": queuedConnection("PullRequestReviewComment", comments)})
	}
	return nodes
}

// prNode is pr as GraphQL gives it, its diff read once, at the first field that asks (diff).
func (g *scratchGitHub) prNode(pr *scratchPull) queuedNode {
	read := g.readPull(pr)
	head, base, mergeable, state := read.head, read.base, read.mergeable, read.state
	lazy := func(answer func() any) queuedResolver {
		return func(map[string]any) (any, string, error) { return answer(), "", nil }
	}
	reviews := func(latestOnly bool) queuedResolver {
		return lazy(func() any {
			nodes := []any{}
			at := map[string]int{}
			for _, review := range pr.reviews {
				if review.state == "PENDING" {
					continue
				}
				node := queuedNode{"__typename": "PullRequestReview", "id": queuedNodeID("PRR", strconv.FormatInt(review.id, 10)),
					"databaseId": review.id, "state": review.state, "body": review.body, "submittedAt": queuedTime(review.at),
					"createdAt": queuedTime(review.at), "author": queuedNode{"__typename": "Bot", "login": strings.TrimSuffix(review.login, "[bot]")},
					"commit": queuedNode{"__typename": "Commit", "oid": review.commit}, "authorAssociation": "NONE",
					"url": fmt.Sprintf("%s/pull/%d#pullrequestreview-%d", g.web(), pr.number, review.id)}
				if i, seen := at[review.login]; seen && latestOnly {
					nodes[i] = node
					continue
				}
				at[review.login] = len(nodes)
				nodes = append(nodes, node)
			}
			return queuedConnection("PullRequestReview", nodes)
		})
	}
	var mergeCommit any
	if pr.merged {
		mergeCommit = g.commitNode(pr.mergeCommit)
	}
	return queuedNode{
		"__typename": "PullRequest", "id": g.prID(pr.number), "number": pr.number, "databaseId": 2500000000 + pr.number,
		"title": pr.title, "body": pr.body, "url": fmt.Sprintf("%s/pull/%d", g.web(), pr.number), "state": pr.state(),
		"closed": pr.closed || pr.merged, "merged": pr.merged, "mergedAt": queuedTime(pr.mergedAt), "createdAt": queuedTime(pr.created),
		"updatedAt": queuedTime(time.Now().UTC().Truncate(time.Second)), "isDraft": pr.draft, "isInMergeQueue": pr.entry != nil,
		"isMergeQueueEnabled": g.rulesFor(pr.base).queue, "mergeQueueEntry": g.entryNode(pr), "mergeStateStatus": state, "mergeable": mergeable,
		"headRefOid": head, "headRefName": pr.branch, "baseRefName": pr.base, "baseRefOid": base,
		"reviewDecision": queuedNull(pr.decision(g.rulesFor(pr.base).approvals)), "autoMergeRequest": nil, "mergeCommit": mergeCommit,
		"author":         queuedNode{"__typename": "Bot", "login": strings.TrimSuffix(pr.author, "[bot]")},
		"reviews":        reviews(false),
		"latestReviews":  reviews(true),
		"reviewRequests": queuedConnection("ReviewRequest", []any{}),
		"labels":         queuedConnection("Label", []any{}),
		"assignees":      queuedConnection("User", []any{}),
		"reviewThreads":  lazy(func() any { return queuedConnection("PullRequestReviewThread", g.threads(pr)) }),
		"comments": lazy(func() any {
			nodes := []any{}
			for _, comment := range pr.comments {
				nodes = append(nodes, queuedNode{"__typename": "IssueComment", "id": queuedNodeID("IC", strconv.FormatInt(comment.id, 10)),
					"databaseId": comment.id, "body": comment.body, "createdAt": queuedTime(comment.at),
					"author": queuedNode{"__typename": "Bot", "login": strings.TrimSuffix(comment.login, "[bot]")},
					"url":    fmt.Sprintf("%s/pull/%d#issuecomment-%d", g.web(), pr.number, comment.id)})
			}
			return queuedConnection("IssueComment", nodes)
		}),
		"headRef":    queuedNode{"__typename": "Ref", "name": pr.branch, "prefix": "refs/heads/", "target": g.commitNode(head)},
		"baseRef":    queuedNode{"__typename": "Ref", "name": pr.base, "prefix": "refs/heads/", "target": g.commitNode(base)},
		"repository": lazy(func() any { return g.repoNode() }),
		"commits": lazy(func() any {
			nodes := []any{}
			for _, sha := range g.commitsOf(base, head) {
				nodes = append(nodes, queuedNode{"__typename": "PullRequestCommit", "id": queuedNodeID("PRC", sha),
					"url": fmt.Sprintf("%s/pull/%d/commits/%s", g.web(), pr.number, sha), "commit": g.commitNode(sha)})
			}
			return queuedConnection("PullRequestCommit", nodes)
		}),
		"additions":    lazy(func() any { _, additions, _ := g.diff(read); return additions }),
		"deletions":    lazy(func() any { _, _, deletions := g.diff(read); return deletions }),
		"changedFiles": lazy(func() any { files, _, _ := g.diff(read); return len(files) }),
		"files": lazy(func() any {
			files, _, _ := g.diff(read)
			nodes := []any{}
			for _, file := range files {
				nodes = append(nodes, queuedNode{"__typename": "PullRequestChangedFile", "path": file["filename"],
					"additions": file["additions"], "deletions": file["deletions"], "changeType": queuedChangeTypes[file["status"].(string)]})
			}
			return queuedConnection("PullRequestChangedFile", nodes)
		}),
		"timelineItems": lazy(func() any {
			nodes := []any{}
			for _, act := range g.queue {
				if act.Number != pr.number || act.Refused != "" || act.Kind == "merged by the queue" {
					continue
				}
				typename, reason := "AddedToMergeQueueEvent", any(nil)
				if act.Kind != "enqueue" {
					typename, reason = "RemovedFromMergeQueueEvent", act.Kind
				}
				nodes = append(nodes, queuedNode{"__typename": typename, "id": queuedNodeID("QE", act.At.String()), "createdAt": queuedTime(act.At),
					"actor": queuedNode{"__typename": "Bot", "login": strings.TrimSuffix(scratchLogin(act.Role), "[bot]")}, "reason": reason,
					"beforeCommit": queuedNode{"__typename": "Commit", "oid": act.Head}})
			}
			return queuedConnection("PullRequestTimelineItems", nodes)
		}),
	}
}

// entryNode is pr's merge queue entry as GraphQL gives it, nil where it stands in no queue: its
// position is its place among the entries of its base's queue, in the order they were enqueued.
func (g *scratchGitHub) entryNode(pr *scratchPull) any {
	if pr.entry == nil {
		return nil
	}
	position := 1
	for _, other := range g.pulls {
		if other.base == pr.base && other.entry != nil && other.entry.id < pr.entry.id {
			position++
		}
	}
	return queuedNode{"__typename": "MergeQueueEntry", "id": queuedNodeID("MQE", strconv.FormatInt(pr.entry.id, 10)),
		"state": pr.entry.state, "position": position, "enqueuedAt": queuedTime(pr.entry.at), "jump": false, "solo": false,
		"estimatedTimeToMerge": nil, "headCommit": queuedNode{"__typename": "Commit", "oid": pr.entry.head},
		"baseCommit":  queuedNode{"__typename": "Commit", "oid": g.tip(pr.base)},
		"enqueuer":    queuedNode{"__typename": "Bot", "login": strings.TrimSuffix(scratchImplementApp, "[bot]")},
		"pullRequest": queuedResolver(func(map[string]any) (any, string, error) { return g.prNode(pr), "", nil })}
}

// queueNode is the merge queue of branch as GraphQL gives it, its entries in the order they were
// enqueued, nil for a branch with none.
func (g *scratchGitHub) queueNode(branch string) any {
	if !g.rulesFor(branch).queue {
		return nil
	}
	var queued []*scratchPull
	for _, pr := range g.pulls {
		if pr.base == branch && pr.entry != nil {
			queued = append(queued, pr)
		}
	}
	slices.SortFunc(queued, func(a, b *scratchPull) int { return cmp.Compare(a.entry.id, b.entry.id) })
	entries := []any{}
	for _, pr := range queued {
		entries = append(entries, g.entryNode(pr))
	}
	return queuedNode{"__typename": "MergeQueue", "id": queuedNodeID("MQ", branch), "url": g.web() + "/queue/" + branch,
		"entries": queuedConnection("MergeQueueEntry", entries),
		"configuration": queuedNode{"__typename": "MergeQueueConfiguration", "mergeMethod": "SQUASH", "minimumEntriesToMerge": 1,
			"maximumEntriesToBuild": 5, "maximumEntriesToMerge": 5, "checkResponseTimeout": 3600, "mergingStrategy": "ALLGREEN"}}
}

// repoNode is the repository as GraphQL gives it.
func (g *scratchGitHub) repoNode() queuedNode {
	return queuedNode{
		"__typename": "Repository", "id": queuedNodeID("R", g.owner+"/"+g.name), "name": g.name, "databaseId": 930114,
		"nameWithOwner": g.owner + "/" + g.name, "url": g.web(), "isPrivate": false, "visibility": "PUBLIC",
		"owner":              queuedNode{"__typename": "Organization", "login": g.owner, "id": queuedNodeID("O", g.owner)},
		"defaultBranchRef":   queuedNode{"__typename": "Ref", "name": "main", "prefix": "refs/heads/", "target": g.commitNode(g.tip("main"))},
		"mergeCommitAllowed": true, "squashMergeAllowed": true, "rebaseMergeAllowed": true, "autoMergeAllowed": false,
		"deleteBranchOnMerge": false, "viewerPermission": "WRITE", "viewerDefaultMergeMethod": "MERGE",
		"mergeQueue": queuedResolver(func(args map[string]any) (any, string, error) {
			branch, _ := args["branch"].(string)
			if branch == "" {
				branch = "main"
			}
			return g.queueNode(branch), "", nil
		}),
		"branchProtectionRules": queuedConnection("BranchProtectionRule", []any{}),
		"pullRequest": queuedResolver(func(args map[string]any) (any, string, error) {
			n, ok := args["number"].(int)
			if !ok {
				return nil, "", queuedUnanswerable{"pullRequest with no number"}
			}
			pr := g.pull(n)
			if pr == nil {
				return nil, fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", n), nil
			}
			g.observe(pr)
			return g.prNode(pr), "", nil
		}),
		"pullRequests": queuedResolver(func(args map[string]any) (any, string, error) {
			states := map[string]bool{}
			if listed, ok := args["states"].([]any); ok {
				for _, each := range listed {
					states[fmt.Sprint(each)] = true
				}
			}
			headRef, _ := args["headRefName"].(string)
			nodes := []any{}
			for _, pr := range g.pulls {
				if (len(states) > 0 && !states[pr.state()]) || (headRef != "" && pr.branch != headRef) {
					continue
				}
				g.observe(pr)
				nodes = append(nodes, g.prNode(pr))
			}
			return queuedConnection("PullRequest", nodes), "", nil
		}),
		"ref": queuedResolver(func(args map[string]any) (any, string, error) {
			name, _ := args["qualifiedName"].(string)
			name = strings.TrimPrefix(name, "refs/heads/")
			sha := g.tip(name)
			if sha == "" {
				return nil, "", nil
			}
			return queuedNode{"__typename": "Ref", "name": name, "prefix": "refs/heads/", "target": g.commitNode(sha)}, "", nil
		}),
	}
}

// queryRoot is the whole answer to a query, its viewer the role's App.
func (g *scratchGitHub) queryRoot(role string) queuedNode {
	return queuedNode{"__typename": "Query",
		"viewer": queuedNode{"__typename": "Bot", "login": scratchLogin(role)},
		"repository": queuedResolver(func(args map[string]any) (any, string, error) {
			owner, _ := args["owner"].(string)
			name, _ := args["name"].(string)
			if !g.ours(owner, name) {
				return nil, fmt.Sprintf("Could not resolve to a Repository with the name '%s/%s'.", owner, name), nil
			}
			return g.repoNode(), "", nil
		}),
		"node": queuedResolver(func(args map[string]any) (any, string, error) {
			id, _ := args["id"].(string)
			if pr := g.prByID(id); pr != nil {
				g.observe(pr)
				return g.prNode(pr), "", nil
			}
			return nil, fmt.Sprintf("Could not resolve to a node with the global id of '%s'", id), nil
		}),
		"rateLimit": queuedNode{"__typename": "RateLimit", "limit": 5000, "remaining": 4999, "cost": 1, "resetAt": queuedTime(time.Now().Add(time.Hour))},
	}
}

// graphqlCall answers a GraphQL request body: a query pruned to its selection, or one of the
// mutations a role makes of a pull request (merge, auto-merge, enqueue, dequeue, review-thread
// resolution and its undoing, update, ready and a request for reviews), each other mutation an
// error.
func (g *scratchGitHub) graphqlCall(input []byte, role string) queuedHTTP {
	var request struct {
		Query         string         `json:"query"`
		Variables     map[string]any `json:"variables"`
		OperationName string         `json:"operationName"`
	}
	if json.Unmarshal(input, &request) != nil {
		return queuedJSONOf(http.StatusBadRequest, map[string]any{"message": "Problems parsing JSON"})
	}
	request.Variables, _ = queuedNumbers(request.Variables).(map[string]any)
	if request.Variables == nil {
		request.Variables = map[string]any{}
	}
	errorsOf := func(errs ...any) queuedHTTP { return queuedJSONOf(http.StatusOK, map[string]any{"errors": errs}) }
	doc, err := queuedParseGraphQL(request.Query)
	if err != nil {
		return errorsOf(map[string]any{"message": err.Error()})
	}
	var op *queuedOperation
	for i := range doc.ops {
		if request.OperationName == "" || doc.ops[i].name == request.OperationName {
			if op != nil {
				return errorsOf(map[string]any{"message": "An operation name is required"})
			}
			op = &doc.ops[i]
		}
	}
	if op == nil {
		return errorsOf(map[string]any{"message": fmt.Sprintf("No operation named %q", request.OperationName)})
	}
	vars, invalid := queuedCoerce(*op, request.Variables)
	if invalid != nil {
		return errorsOf(invalid)
	}
	pruner := &queuedPruner{doc: doc, vars: vars}
	data := newQueuedOrdered()
	body := newQueuedOrdered()
	switch op.kind {
	case "query":
		if err := pruner.collect(g.queryRoot(role), op.sel, []any{}, data); err != nil {
			return queuedHTTP{none: true}
		}
	case "mutation":
		var errs []any
		for _, s := range op.sel {
			if s.kind != 'f' {
				return queuedHTTP{none: true}
			}
			key := s.name
			if s.alias != "" {
				key = s.alias
			}
			input, _ := pruner.args(s.args)["input"].(map[string]any)
			result, refusal := g.mutation(s.name, input, role)
			if refusal != "" {
				data.set(key, nil)
				errs = append(errs, map[string]any{"type": "UNPROCESSABLE", "path": []any{key},
					"locations": []any{map[string]any{"line": s.line, "column": s.col}}, "message": refusal})
				continue
			}
			value, err := pruner.value(result, s.sub, []any{key})
			if err != nil {
				return queuedHTTP{none: true}
			}
			data.set(key, value)
		}
		if len(errs) > 0 {
			body.set("data", data)
			body.set("errors", errs)
			return queuedJSONOf(http.StatusOK, body)
		}
	default:
		return queuedHTTP{none: true}
	}
	body.set("data", data)
	if len(pruner.errs) > 0 {
		body.set("errors", pruner.errs)
	}
	return queuedJSONOf(http.StatusOK, body)
}

// mutation is one mutation's payload, or GitHub's refusal of it.
func (g *scratchGitHub) mutation(name string, input map[string]any, role string) (queuedNode, string) {
	str := func(key string) string { value, _ := input[key].(string); return value }
	prOf := func(key string) *scratchPull {
		pr := g.prByID(str(key))
		if pr != nil {
			g.observe(pr)
		}
		return pr
	}
	switch name {
	case "mergePullRequest":
		pr := prOf("pullRequestId")
		if pr == nil {
			return nil, fmt.Sprintf("Could not resolve to a node with the global id of '%s'", str("pullRequestId"))
		}
		method := strings.ToLower(str("mergeMethod"))
		if _, refused := g.merge(pr, method, str("expectedHeadOid"), str("commitHeadline"), str("commitBody"), role); refused != "" {
			return nil, refused
		}
		return queuedNode{"__typename": "MergePullRequestPayload", "clientMutationId": input["clientMutationId"], "pullRequest": g.prNode(pr)}, ""
	case "enablePullRequestAutoMerge":
		return nil, "Auto merge is not allowed for this repository"
	case "enqueuePullRequest":
		pr := prOf("pullRequestId")
		if pr == nil {
			return nil, fmt.Sprintf("Could not resolve to a node with the global id of '%s'", str("pullRequestId"))
		}
		if refused := g.enqueue(pr, str("expectedHeadOid"), role, false); refused != "" {
			return nil, refused
		}
		node := g.entryNode(pr)
		g.observe(pr)
		return queuedNode{"__typename": "EnqueuePullRequestPayload", "clientMutationId": input["clientMutationId"], "mergeQueueEntry": node}, ""
	case "dequeuePullRequest":
		pr := prOf("id")
		if pr == nil {
			return nil, fmt.Sprintf("Could not resolve to a node with the global id of '%s'", str("id"))
		}
		node := g.entryNode(pr)
		if refused := g.dequeue(pr, role); refused != "" {
			return nil, refused
		}
		return queuedNode{"__typename": "DequeuePullRequestPayload", "clientMutationId": input["clientMutationId"], "mergeQueueEntry": node}, ""
	case "resolveReviewThread", "unresolveReviewThread":
		id := str("threadId")
		for _, pr := range g.pulls {
			for _, comment := range pr.reviewComments {
				if comment.inReplyTo == 0 && queuedNodeID("PRRT", strconv.FormatInt(comment.id, 10)) == id {
					pr.resolved[comment.id] = name == "resolveReviewThread"
					thread := queuedNode{"__typename": "PullRequestReviewThread", "id": id, "isResolved": pr.resolved[comment.id]}
					return queuedNode{"__typename": strings.ToUpper(name[:1]) + name[1:] + "Payload", "thread": thread}, ""
				}
			}
		}
		return nil, fmt.Sprintf("Could not resolve to a node with the global id of '%s'", id)
	case "updatePullRequest":
		pr := prOf("pullRequestId")
		if pr == nil {
			return nil, fmt.Sprintf("Could not resolve to a node with the global id of '%s'", str("pullRequestId"))
		}
		if title, ok := input["title"].(string); ok {
			pr.title = title
		}
		if text, ok := input["body"].(string); ok {
			pr.body = text
		}
		return queuedNode{"__typename": "UpdatePullRequestPayload", "pullRequest": g.prNode(pr)}, ""
	case "markPullRequestReadyForReview":
		pr := prOf("pullRequestId")
		if pr == nil {
			return nil, fmt.Sprintf("Could not resolve to a node with the global id of '%s'", str("pullRequestId"))
		}
		pr.draft = false
		return queuedNode{"__typename": "MarkPullRequestReadyForReviewPayload", "pullRequest": g.prNode(pr)}, ""
	case "requestReviews":
		pr := prOf("pullRequestId")
		if pr == nil {
			return nil, fmt.Sprintf("Could not resolve to a node with the global id of '%s'", str("pullRequestId"))
		}
		return queuedNode{"__typename": "RequestReviewsPayload", "pullRequest": g.prNode(pr)}, ""
	}
	return nil, "gh stand-in: no answer for the mutation " + name
}

func TestScratchGitHubServesPinnedRepositoryRoleFiles(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "scratch", "role-files", "main")
	const path = ".legion/roles/implementer.md"
	const before = "# Implementer\n\nKeep these bytes, including \"quotes\".\n"
	const after = "# Implementer\n\nThe new default-branch rules.\n"
	first := repo.Commit(t, "main", map[string]string{path: before}, "Add the role file")
	github := newScratchGitHub(t, repo, "scratch", "role-files", scratchRules{}, 1)
	repository := ghrepo.MustParse("scratch/role-files")
	client := githubrest.Client{Token: "scratch", API: githubrest.RepositoryAPI(github.server.URL, repository)}
	ctx := context.Background()
	var head struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := client.Get(ctx, "/git/ref/heads/main", &head); err != nil || head.Object.SHA != first {
		t.Fatalf("read main's head = %q, %v; want %s", head.Object.SHA, err, first)
	}
	// Move the branch after the ref read, before the pinned contents read.
	moved := repo.Commit(t, "main", map[string]string{path: after, ".legion/roles/reviewer.md": "# Reviewer\n"}, "Change the role files")
	if text, err := client.GetRaw(ctx, "/contents/"+path+"?ref="+head.Object.SHA); err != nil || text != before {
		t.Fatalf("read the pinned role file = %q, %v; want the bytes at %s", text, err, first)
	}
	for _, missing := range []string{
		"/contents/.legion/roles/reviewer.md?ref=" + first,
		"/contents/" + path + "?ref=" + strings.Repeat("0", 40),
		"/git/ref/heads/missing",
	} {
		var answer *githubrest.Answer
		_, err := client.GetRaw(ctx, missing)
		if !errors.As(err, &answer) || answer.Status != http.StatusNotFound {
			t.Errorf("read %s = %v; want 404", missing, err)
		}
	}
	files := newRepositoryRoles(roleTokens{}, nil, github.server.URL, nil, "SCRATCH", nil, quietLogger())
	if file, err := files.fetch(ctx, repository, "main", claim.RoleImplementer, nil); err != nil || file.text != after || file.commit != moved {
		t.Fatalf("fetch the moved role file = %+v, %v; want its text at %s", file, err, moved)
	}
	if file, err := files.fetch(ctx, repository, "main", claim.RoleTester, nil); err != nil || file.text != "" || file.commit != moved {
		t.Fatalf("fetch the absent role file = %+v, %v; want no text at %s", file, err, moved)
	}
	release := repo.Commit(t, "release/v7.1", map[string]string{path: before}, "Set the release role file")
	if file, err := files.fetch(ctx, repository, "release/v7.1", claim.RoleImplementer, nil); err != nil || file.text != before || file.commit != release {
		t.Fatalf("fetch the release role file = %+v, %v; want its text at %s", file, err, release)
	}
}
