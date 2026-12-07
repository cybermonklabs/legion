package collect

import (
	"cmp"
	"context"
	"fmt"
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

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The window every fixture of these tests collects: its span, the reach before it and the run-out
// after it, so the inputs' reach is [09:00, 13:30).
const (
	fixtureFrom   = "2001-03-05T10:00:00Z"
	fixtureTo     = "2001-03-05T13:00:00Z"
	fixtureBefore = time.Hour
	fixtureAfter  = 30 * time.Minute
)

// The credentials the fixture's servers take: a request that carries another is refused, so a
// collect that reads with no token or the wrong one fails. GitHub's fake takes the token of the
// owner of each request's repository, as GitHub takes the token of an installation of it.
const (
	fixtureDispatchToken = "dispatch-token-of-the-test"
	fixtureGitHubToken   = "github-token-of-the-test"
)

// fixtureOtherPull is the one pull request each repository of another owner holds, and
// fixtureOtherHead and fixtureOtherBase its head and the commit it stands on, which no clone
// given holds.
const fixtureOtherPull = 30

var (
	fixtureOtherHead = strings.Repeat("f", 40)
	fixtureOtherBase = strings.Repeat("9", 40)
)

// The repository's ruleset, whose history GitHub refuses as it refuses the real one.
const fixtureRuleset = 4242

// fixtureRepositoryID is acme/repo-1's numeric id, which GitHub's Link header may name a later
// page of one of its listings by, under /repositories/<id>/.
const fixtureRepositoryID = "4107"

// fixtureSharedBranch is the second base branch a fixture that shares commits holds, and
// fixtureSharedPull the pull request based on it, which the daemon's lines name.
const (
	fixtureSharedBranch = "release"
	fixtureSharedPull   = 40
)

// fixtureDeletedBase is the base branch #20 stands on where the fixture holds one GitHub no
// longer does: the branch of a pull request that closed, whose ref was removed, so GitHub
// answers no commit of it and the window's merges name no tip of it.
const fixtureDeletedBase = "stacked"

// The two commits a fixture that runs past the window gives the base branch after the run-out:
// fixtureAfterTheRunOut, inside the mergesMargin the walk reads past the inputs' end, and
// fixturePastTheBound, after that margin, with the moment each was committed. Neither is in the
// clone, so a merges file that held one would leave the git phase a base commit it cannot read.
const (
	fixtureAfterTheRunOutAt = "2001-03-05T14:10:00Z"
	fixturePastTheBoundAt   = "2001-03-07T09:00:00Z"
)

var (
	fixtureAfterTheRunOut = strings.Repeat("5", 40)
	fixturePastTheBound   = strings.Repeat("6", 40)
)

// fixtureWalkPull is the pull request the subject of the base branch's second commit names by
// GitHub's squash suffix where the fixture runs past the window: a pull request no issue of the
// window names, which the walk alone reads and no file of the raw directory holds.
const fixtureWalkPull = 55

// request is one request a fixture's server served, with the bearer it carried.
type request struct {
	method, path, query, bearer string
}

// served is what a fixture's server served, which the server's own goroutine writes and a test
// reads.
type served struct {
	mu   sync.Mutex
	list []request
}

// record keeps r, as githubtest.Spec's Record takes it.
func (s *served) record(r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = append(s.list, request{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery,
		bearer: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")})
}

// all is every request served so far.
func (s *served) all() []request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.list)
}

// count is how many requests the server has served, which a test marks to read the requests of
// one collection apart from those of the collection before it.
func (s *served) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.list)
}

// since is every request served after the count mark.
func (s *served) since(mark int) []request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.list[min(mark, len(s.list)):])
}

// fixture is one window to collect: a real git repository the collector reads, fake Dispatch and
// GitHub servers that answer the window's reads, and the record of what each served.
type fixture struct {
	clone                                       string
	base1, base2, base3, head10, head20, head11 string
	dispatch, github                            *served
	// others is each repository of the window beside acme/repo-1, each of another owner, and
	// tokens the token the fake GitHub takes of a request for a repository of each owner.
	others []string
	tokens map[string]string
	// commitsJSON, where set, is GitHub's commit listing of acme/repo-1's base branch in place
	// of the fixture's own, which a test of a walk cut at the listing's bound gives.
	commitsJSON string
	// renamed is the name GitHub renamed acme/repo-1 from, which the daemon's older lines name
	// it by, "" for a window whose inputs name it by the name it has now.
	renamed string
	// sharedBranch, where set, is a second base branch of acme/repo-1, which the pull request
	// fixtureSharedPull is based on: its commits are the first two of the main branch's, so the
	// walks of the two branches share them.
	sharedBranch string
	// deletedBase, where set, is the base branch #20 stands on, which GitHub holds no commit
	// of: the window's merges name no tip of it, and #20 closed there without merging, as a
	// pull request of a branch that was removed did.
	deletedBase string
	// merge20 is the commit GitHub records #20 as merged as where the fixture holds a deleted
	// base branch: GitHub's own merge of the head with the branch's tip, whose first parent is
	// that tip. It stands in the repository under the branch merge-20, which a clone of the
	// pull requests' heads fetches no ref of.
	merge20 string
	// noReads, where set, has the daemon's lines hold no read of a merge state at all and the
	// issue's phase moves in their place, as every window of a deployment before the release
	// that wrote those reads holds: the reader of the raw directory builds a read at the end of
	// each stretch of the issue's recorded work.
	noReads bool
	// linksPull, where set, has ACME-1's Dispatch events link #20, whose branch names no issue:
	// nothing but those links makes that pull request the issue's.
	linksPull bool
	// blocked, where set, has ACME-1's Dispatch events show it blocked by an issue Dispatch
	// does not have, and its first recorded move leave a phase past implementing: the stretch
	// that move leaves opens at the start of the issue's first work segment, which rests on the
	// slot those blocked_by states decide.
	blocked bool
	// afterRunOut, where set, gives the base branch the two commits it took after the window's
	// run-out (fixtureAfterTheRunOut and fixturePastTheBound), has the subject of its second
	// commit name fixtureWalkPull, the pull request that merged as it, and has GitHub list no
	// pull request at all of its oldest commit, an input the window lacks.
	afterRunOut bool
	// longChain, where set, gives the base branch four more commits after #10's merge, each
	// changing the file #20's head changes (later, oldest first), and has the daemon's lines read
	// #20's merge state twice: on the second base commit, and on the fifth, whose answer GitHub
	// gave as unknown. So one head is read at two bases in force, each with several base commits
	// of its chain touching it, which is what a cap on each head's merges chooses among.
	longChain bool
	later     []string
	// approved77, where set, gives #77, the queue's entry of no issue of the window, the head
	// #10's head was pushed under (head11), which the clone holds, and a review that approved it
	// inside the window: its stretch overlaps #10's and #20's, and its head changes the file
	// theirs change, so the repository holds three pairs of pull requests, of three pairs of
	// heads, whose verdicts git gives.
	approved77 bool
	// refuseAt, where above zero, is the request of the fake GitHub past which it refuses every
	// read, as a deployment's broker refuses the reads of a collection whose grant has ended.
	refuseAt int
	// rulesetRefused, where set, has the fake GitHub refuse the read of the merge queue's
	// ruleset, as GitHub refuses a read the token's App holds no permission of.
	rulesetRefused bool
	// gitArgv is every git command line the collector ran, which its seam records.
	gitArgv         [][]string
	mu              sync.Mutex
	cfg             Config
	capacityHandler func(http.ResponseWriter, *http.Request) bool
}

// newFixture builds the repository, stands up the two servers and writes the local log, launcher
// and provider files, and answers the fixture with the Config that collects it into out.
func newFixture(t *testing.T, out string) *fixture {
	t.Helper()
	return newFixtureOf(t, out)
}

// newFixtureOf is newFixture whose window names, beside acme/repo-1, a pull request of each
// repository of others: the daemon's lines hold a read of its merge state, the fake GitHub
// answers its reads under the token of its own owner, and no clone of it is given.
func newFixtureOf(t *testing.T, out string, others ...string) *fixture {
	t.Helper()
	return newFixtureNamed(t, out, "", others...)
}

// newFixtureSharing is newFixture whose acme/repo-1 holds a second base branch, which the pull
// request fixtureSharedPull is based on: the walks of the two branches share the base commits the
// main branch's oldest two are, so a commit two walks meet is one a collection reads once.
func newFixtureSharing(t *testing.T, out string) *fixture {
	t.Helper()
	f := &fixture{sharedBranch: fixtureSharedBranch}
	return f.build(t, out)
}

// newFixtureOnADeletedBase is newFixture whose #20 stands on a base branch GitHub holds no
// commit of and closed there without merging: the window's merges name no tip of that branch,
// so the git phase reads the tip #20's heads are read against from the commit GitHub records it
// merged as, whose first parent is that tip (readTip).
func newFixtureOnADeletedBase(t *testing.T, out string) *fixture {
	t.Helper()
	f := &fixture{deletedBase: fixtureDeletedBase}
	return f.build(t, out)
}

// newFixtureAfterTheRunOut is newFixture whose base branch took two commits after the window's
// run-out, one inside the margin the walk reads past the inputs' end and one past that margin,
// and whose second commit GitHub records the merge of fixtureWalkPull as: a pull request the
// walk alone reads, since no issue of the window names it.
func newFixtureAfterTheRunOut(t *testing.T, out string) *fixture {
	t.Helper()
	f := &fixture{afterRunOut: true}
	return f.build(t, out)
}

// newFixtureWithoutReads is newFixture whose daemon lines hold no read of a merge state at all,
// and hold the issue's phase moves instead: the window built from it holds the reads its reader
// builds at the end of each stretch of the issue's recorded work.
func newFixtureWithoutReads(t *testing.T, out string) *fixture {
	t.Helper()
	f := &fixture{noReads: true}
	return f.build(t, out)
}

// newFixtureLinkingItsPull is newFixtureWithoutReads whose ACME-1 links #20 in its Dispatch
// events, and nothing else names that pull request for it: no read of a merge state, no move of
// a pull request from one issue to another, and a branch that names no issue.
func newFixtureLinkingItsPull(t *testing.T, out string) *fixture {
	t.Helper()
	f := &fixture{noReads: true, linksPull: true}
	return f.build(t, out)
}

// newFixtureBlocked is newFixtureWithoutReads whose ACME-1 is blocked in its Dispatch events and
// whose first recorded move leaves reviewing: whether the stretch that move leaves opens at all
// rests on the issue's first work segment, and so on the slot those states decide.
func newFixtureBlocked(t *testing.T, out string) *fixture {
	t.Helper()
	f := &fixture{noReads: true, blocked: true}
	return f.build(t, out)
}

// newFixtureOfALongChain is newFixture whose base branch takes four more commits after #10's
// merge, each touching #20's head, and whose daemon's lines read #20's merge state on two of
// its base commits (fixture.longChain).
func newFixtureOfALongChain(t *testing.T, out string) *fixture {
	t.Helper()
	f := &fixture{longChain: true}
	return f.build(t, out)
}

// newFixtureOfThreePairs is newFixture whose #77 stands on a head the clone holds, approved
// inside the window (fixture.approved77): the repository's pairs file holds three verdicts.
func newFixtureOfThreePairs(t *testing.T, out string) *fixture {
	t.Helper()
	f := &fixture{approved77: true}
	return f.build(t, out)
}

// newFixtureNamed is newFixtureOf whose daemon lines name acme/repo-1 by renamed, a name GitHub
// renamed it from, where one is given: the fake GitHub answers a read of that name with the
// repository's canonical name, as GitHub answers a read of a name it has renamed once the
// redirect is followed, and any other read of that name fails the test.
func newFixtureNamed(t *testing.T, out, renamed string, others ...string) *fixture {
	t.Helper()
	f := &fixture{others: others, renamed: renamed}
	return f.build(t, out)
}

// build stands the fixture up: the repository, the two servers, the local log, launcher and
// provider files, and the Config that collects the window into out.
func (f *fixture) build(t *testing.T, out string) *fixture {
	t.Helper()
	f.dispatch, f.github = &served{}, &served{}
	f.tokens = map[string]string{"acme": fixtureGitHubToken}
	if f.renamed != "" {
		f.tokens[ownerOf(f.renamed)] = fixtureGitHubToken
	}
	for _, repo := range f.others {
		owner, _, _ := strings.Cut(repo, "/")
		f.tokens[owner] = "github-token-of-" + owner
	}
	f.clone, f.base1, f.base2, f.base3, f.head10, f.head20, f.head11 = buildRepository(t)
	if f.longChain {
		f.later = extendChain(t, f.clone)
	}
	if f.deletedBase != "" {
		f.merge20 = testMerge(t, f.clone, f.base2, f.head20)
	}
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.dispatch.record(r)
		f.serveDispatch(t, w, r)
	}))
	t.Cleanup(dispatch.Close)
	github := githubtest.Server(t, githubtest.Spec{
		Record: f.github.record,
		Handle: func(w http.ResponseWriter, r *http.Request) { f.serveGitHub(t, w, r) },
	})
	inputs := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(inputs, name)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	logs := write("daemon.jsonl", f.daemonLog())
	launcher := write("launcher.jsonl", f.launcherLog())
	provider := write("provider.jsonl", f.providerRecord())
	f.cfg = Config{
		Project:         "ACME",
		From:            at(t, fixtureFrom),
		To:              at(t, fixtureTo),
		Before:          fixtureBefore,
		After:           fixtureAfter,
		DispatchURL:     dispatch.URL,
		DispatchToken:   fixtureDispatchToken,
		GitHubAPI:       github,
		GitHubTokens:    map[string]string{"": fixtureGitHubToken},
		Logs:            []string{logs},
		LauncherLogs:    []string{launcher},
		Provider:        provider,
		GitDirs:         map[string]string{"acme/repo-1": f.clone},
		TickInterval:    5 * time.Minute,
		GateSteps:       []string{"spec"},
		DefaultAssignee: "person-1",
		Parts: []raw.RawPart{{
			Start:   at(t, "2001-03-05T09:00:00Z"),
			Release: "legion-v20.42.5",
			Commit:  strings.Repeat("a", 40),
			Rule:    "legion-v20.42.5",
		}},
		Collector: strings.Repeat("b", 40),
		Out:       out,
		Wait:      func(context.Context, time.Duration) error { return nil },
		OnGit:     f.recordGit,
		// Two collections of one window record the settings they read as read at one moment, so
		// the directory a resumed collection leaves is the one an uninterrupted collection leaves.
		Now: func() time.Time { return at(t, fixtureTo).Add(fixtureAfter) },
	}
	return f
}

// recordGit keeps one git command line the collector ran (Config.OnGit).
func (f *fixture) recordGit(argv []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gitArgv = append(f.gitArgv, slices.Clone(argv))
}

// gitCommands is every git command line the collector ran.
func (f *fixture) gitCommands() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.gitArgv)
}

// refuseAfter has the fake GitHub answer the next n requests and refuse every one that follows,
// as a deployment's broker refuses the reads of a collection whose grant has ended; 0 lifts the
// refusal.
func (f *fixture) refuseAfter(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n == 0 {
		f.refuseAt = 0
		return
	}
	f.refuseAt = f.github.count() + n
}

// refuses says whether the fake GitHub refuses the request it is serving.
func (f *fixture) refuses() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refuseAt > 0 && f.github.count() > f.refuseAt
}

// refuseRuleset has the fake GitHub refuse the read of the merge queue's ruleset where refused
// is set, and answer it where it is not.
func (f *fixture) refuseRuleset(refused bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rulesetRefused = refused
}

// refusesRuleset says whether the fake GitHub refuses the read of the merge queue's ruleset.
func (f *fixture) refusesRuleset() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rulesetRefused
}

// marks is how many requests each fake has served, which since reads the requests after.
type marks struct{ dispatch, github int }

// mark is the two servers' counts now, so that a test reads the requests of the collection it is
// about to run apart from those of the collections before it.
func (f *fixture) mark() marks {
	return marks{dispatch: f.dispatch.count(), github: f.github.count()}
}

// since is every request either fake served after the mark.
func (f *fixture) since(m marks) []request {
	return append(f.dispatch.since(m.dispatch), f.github.since(m.github)...)
}

// at is s as a time, which a fixture's hand-written stamps are.
func at(t *testing.T, s string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return parsed.UTC()
}

// buildRepository builds the repository the collector reads with git: a base branch of three
// commits, and two pull request heads off the first that each change the file the second base
// commit changes, so git's merge of either head with that base commit conflicts, and so does its
// merge of the two heads with each other. The third base commit is the merge of the first pull
// request, so the heads of that pull request are read against the second.
func buildRepository(t *testing.T) (clone, base1, base2, base3, head10, head20, head11 string) {
	t.Helper()
	run := fixturegit.Isolated(t, t.TempDir()).With(
		"GIT_AUTHOR_DATE=2001-03-05T09:00:00Z", "GIT_COMMITTER_DATE=2001-03-05T09:00:00Z")
	clone = filepath.Join(t.TempDir(), "repo-1")
	run.Run("", fixturegit.InitWorkTree(clone, "main")...)
	commit := func(message string, files map[string]string) string {
		t.Helper()
		for name, text := range files {
			if err := os.WriteFile(filepath.Join(clone, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		run.Run(clone, "git", "add", "--all")
		run.Run(clone, "git", "commit", "--quiet", "--message", message)
		return strings.TrimSpace(run.Out(clone, "git", "rev-parse", "HEAD"))
	}
	base1 = commit("base one", map[string]string{"shared.txt": "one\n", "a.txt": "a\n"})
	base2 = commit("base two", map[string]string{"shared.txt": "two\n"})
	base3 = commit("base three", map[string]string{"c.txt": "c\n"})
	run.Run(clone, "git", "checkout", "--quiet", "-b", "head-10", base1)
	head10 = commit("ten", map[string]string{"shared.txt": "ten\n"})
	head11 = commit("eleven", map[string]string{"shared.txt": "eleven\n"})
	run.Run(clone, "git", "checkout", "--quiet", "-b", "head-20", base1)
	head20 = commit("twenty", map[string]string{"shared.txt": "twenty\n"})
	run.Run(clone, "git", "checkout", "--quiet", "main")
	return clone, base1, base2, base3, head10, head20, head11
}

// fixtureLaterAt is the moment the base branch took each commit a fixture of a long chain gives
// it after #10's merge, oldest first (fixture.later).
var fixtureLaterAt = []string{
	"2001-03-05T12:32:00Z", "2001-03-05T12:36:00Z", "2001-03-05T12:40:00Z", "2001-03-05T12:44:00Z",
}

// extendChain gives the repository's base branch four more commits after its third, each
// changing the file #20's head changes, so each touches that head and git's merge of the head
// with each conflicts. It answers them oldest first.
func extendChain(t *testing.T, clone string) []string {
	t.Helper()
	run := fixturegit.Isolated(t, t.TempDir()).With(
		"GIT_AUTHOR_DATE=2001-03-05T09:00:00Z", "GIT_COMMITTER_DATE=2001-03-05T09:00:00Z")
	later := make([]string, 0, len(fixtureLaterAt))
	for _, name := range []string{"four", "five", "six", "seven"} {
		if err := os.WriteFile(filepath.Join(clone, "shared.txt"), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		run.Run(clone, "git", "add", "--all")
		run.Run(clone, "git", "commit", "--quiet", "--message", "base "+name)
		later = append(later, strings.TrimSpace(run.Out(clone, "git", "rev-parse", "HEAD")))
	}
	return later
}

// testMerge is the commit GitHub records a pull request that did not merge as: GitHub's own
// merge of the head with the base branch's tip, made while the two stood as they stand here,
// whose first parent is that tip. It holds the tip's own tree, which nothing of a collection
// reads, and stands under the branch merge-20, which a clone of the pull requests' heads
// fetches no ref of: an operator brings it in by its sha, as the simulator's page has them.
func testMerge(t *testing.T, clone, tip, head string) string {
	t.Helper()
	run := fixturegit.Isolated(t, t.TempDir()).With(
		"GIT_AUTHOR_DATE=2001-03-05T12:50:00Z", "GIT_COMMITTER_DATE=2001-03-05T12:50:00Z")
	merge := strings.TrimSpace(run.Out(clone, "git", "commit-tree", tip+"^{tree}", "-p", tip, "-p", head,
		"-m", "Merge the pull request"))
	run.Run(clone, "git", "branch", "merge-20", merge)
	return merge
}

// daemonLog is the daemon's lines the collector reads from a local file: a line before the reach,
// which it leaves out; the boot the window's part stands on; a slot taken; the read of a merge
// state, which names the repository, by the name the window's inputs give it, and the pull
// request of ACME-1; a line of a kind the reader keeps none of; a second pull request, which a
// queue line names and a read of its own merge state follows; a read of the merge state of the
// pull request each repository of another owner holds; and a slot released.
//
// A fixture whose log holds no read of a merge state, as every window of a deployment before
// the release that wrote those reads is, holds the issue's phase moves in their place: a
// conflict sends it back from testing, which ends one stretch of its recorded work, and its
// merge ends the next. A fixture of a long chain reads #20's merge state twice, on the second
// base commit and on the fifth (fixture.longChain).
func (f *fixture) daemonLog() string {
	lines := []string{
		`{"time":"2001-03-05T09:30:00Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}`,
		fmt.Sprintf(`{"time":"2001-03-05T11:30:00Z","level":"INFO","msg":"workflow: a pull request in merging left the merge queue; `+
			`the daemon reads it from GitHub once","issue":"ACME-1","pullRequest":20,"head":%q}`, f.head20),
		`{"time":"2001-03-05T12:35:00Z","level":"INFO","msg":"a line of a kind the reader keeps none of","issue":"ACME-1"}`,
	}
	if !f.blocked {
		lines = append(lines,
			`{"time":"2001-03-05T08:30:00Z","level":"INFO","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
			`{"time":"2001-03-05T10:05:00Z","level":"INFO","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`)
	}
	if f.noReads {
		moves := [][3]string{
			{"2001-03-05T10:20:00Z", "implementing testing", "implementation_ready"},
			{"2001-03-05T11:20:00Z", "testing implementing", "conflict"},
			{"2001-03-05T12:10:00Z", "implementing testing", "implementation_ready"},
			{"2001-03-05T12:45:00Z", "testing merging", "tester_passed"},
			{"2001-03-05T12:50:00Z", "merging done", "pull_request_merged"},
		}
		if f.blocked {
			// The issue's first recorded move leaves reviewing and its work never reaches
			// merging, a phase the rule keeps no slot in: so whether the stretch that first
			// move ends opens at all rests on the work segments the reader reads, and those
			// rest on the issue's Dispatch events.
			moves = [][3]string{
				{"2001-03-05T10:20:00Z", "reviewing implementing", "review_rejected"},
				{"2001-03-05T11:20:00Z", "implementing testing", "implementation_ready"},
				{"2001-03-05T12:10:00Z", "testing implementing", "conflict"},
			}
		}
		for _, move := range moves {
			from, to, _ := strings.Cut(move[1], " ")
			lines = append(lines, fmt.Sprintf(`{"time":%q,"level":"INFO","msg":"workflow: phase changed",`+
				`"issue":"ACME-1","tree":"ACME-1","from":%q,"to":%q,"trigger":%q,"status":"in_progress"}`,
				move[0], from, to, move[2]))
		}
	} else {
		read20 := func(moment, baseSHA, mergeable, state string) string {
			return fmt.Sprintf(`{"time":%q,"level":"INFO","msg":"workflow: GitHub's merge state of a pull request was read",`+
				`"issue":"ACME-1","repo":%q,"pullRequest":20,"head":%q,"recordedHead":%q,"base":%q,"baseSha":%q,`+
				`"mergeable":%q,"mergeState":%q,"readAt":%q}`,
				moment, f.namedRepo(), f.head20, f.head20, cmp.Or(f.deletedBase, "main"), baseSHA, mergeable, state, moment)
		}
		lines = append(lines,
			fmt.Sprintf(`{"time":"2001-03-05T11:00:00Z","level":"INFO","msg":"workflow: GitHub's merge state of a pull request was read",`+
				`"issue":"ACME-1","repo":%q,"pullRequest":10,"head":%q,"recordedHead":%q,"base":"main","baseSha":%q,`+
				`"mergeable":"MERGEABLE","mergeState":"clean","readAt":"2001-03-05T11:00:00Z"}`,
				f.namedRepo(), f.head10, f.head10, f.base2))
		if f.longChain {
			// The later read comes first in the file: which read of a head is the earliest is
			// a matter of their moments, not of the order the lines were gathered in.
			lines = append(lines,
				read20("2001-03-05T12:38:00Z", f.later[1], "UNKNOWN", "unknown"),
				read20("2001-03-05T11:45:00Z", f.base2, "MERGEABLE", "clean"))
		} else {
			lines = append(lines, read20("2001-03-05T11:35:00Z", f.base2, "MERGEABLE", "clean"))
		}
	}
	for i, repo := range f.others {
		lines = append(lines, fmt.Sprintf(`{"time":"2001-03-05T12:36:00Z","level":"INFO",`+
			`"msg":"workflow: GitHub's merge state of a pull request was read","issue":%q,"repo":%q,"pullRequest":%d,`+
			`"head":%q,"recordedHead":%q,"base":"main","baseSha":%q,"mergeable":"MERGEABLE","mergeState":"clean",`+
			`"readAt":"2001-03-05T12:36:00Z"}`, otherIssue(i), repo, fixtureOtherPull, fixtureOtherHead, fixtureOtherHead,
			fixtureOtherBase))
	}
	if f.sharedBranch != "" {
		lines = append(lines, fmt.Sprintf(`{"time":"2001-03-05T11:45:00Z","level":"INFO","msg":"workflow: a pull request in `+
			`merging left the merge queue; the daemon reads it from GitHub once","issue":"ACME-1","pullRequest":%d,"head":%q}`,
			fixtureSharedPull, f.head20))
	}
	if !f.blocked {
		lines = append(lines,
			`{"time":"2001-03-05T12:40:00Z","level":"INFO","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`)
	}
	return strings.Join(lines, "\n") + "\n"
}

// namedRepo is the name the window's inputs give acme/repo-1: the name GitHub renamed it from
// where the fixture has one, else the name it has now.
func (f *fixture) namedRepo() string {
	if f.renamed != "" {
		return f.renamed
	}
	return "acme/repo-1"
}

// launcherLog is the launcher's lines of the project's pods, as an export writes them.
func (f *fixture) launcherLog() string {
	return `{"timestamp":"2001-03-05T10:10:00Z","pod":"legion-acme-acme-1","text":"launcher: memory guard: started act_percent=85 ` +
		`floor_percent=10 wait=5s interval=100ms limit=8589934592 reading=23052288"}` + "\n" +
		`{"timestamp":"2001-03-05T08:00:00Z","pod":"legion-acme-acme-1","text":"launcher: memory guard: started act_percent=85 ` +
		`floor_percent=10 wait=5s interval=100ms limit=8589934592 reading=23052288"}` + "\n"
}

// providerRecord is the deployment's record of the model provider, one line a minute.
func (f *fixture) providerRecord() string {
	return `{"minute":"2001-03-05T10:00:00Z","uncached":2825036,"limit":5500000,"limit_source":"deployment-log",` +
		`"limit_scope":"a-model","own":0,"provider":0}` + "\n" +
		`{"minute":"2001-03-05T10:01:00Z","uncached":2408497,"limit":5500000,"limit_source":"deployment-log",` +
		`"limit_scope":"a-model","own":1,"provider":0}` + "\n" +
		`{"minute":"2001-03-05T08:00:00Z","uncached":11,"limit":5500000,"limit_source":"deployment-log",` +
		`"limit_scope":"a-model","own":0,"provider":0}` + "\n"
}

// serveDispatch answers the reads of Dispatch a collect makes: a page of the whole event log, a
// page of the project's issues, an issue's detail and an issue's events. The ancestor OTHERA-99,
// which OTHERA-1 stands under, is one Dispatch does not have.
func (f *fixture) serveDispatch(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	if r.Header.Get("Authorization") != "Bearer "+fixtureDispatchToken {
		http.Error(w, `{"error":"bad credentials"}`, http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	path := r.URL.Path
	switch {
	case path == "/api/v1/events/log":
		if r.URL.Query().Get("after") != "0" {
			fmt.Fprint(w, "[]")
			return
		}
		fmt.Fprint(w, `[`+
			`{"id":1,"seq":1,"project":"ACME","type":"settings.project_default_assignee.updated",`+
			`"actor":{"kind":"person","id":"person-1"},"created_at":"2001-03-05T08:00:00Z","payload":{"assignee":"person-1"}},`+
			`{"id":101,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created",`+
			`"actor":{"kind":"person","id":"person-1"},"created_at":"2001-03-05T09:10:00Z","payload":{"status":"triage"}}`+
			`]`)
	case path == "/api/v1/issues":
		if r.URL.Query().Get("offset") != "0" {
			fmt.Fprint(w, `{"issues":[],"limit":250,"offset":1,"total":1}`)
			return
		}
		fmt.Fprintf(w, `{"issues":[%s],"limit":250,"offset":0,"total":1}`, issueDetail("ACME-1"))
	case strings.HasPrefix(path, "/api/v1/issues/") && strings.HasSuffix(path, "/events"):
		key := strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/issues/"), "/events")
		events, held := f.eventsOf(key)
		if !held {
			http.Error(w, `{"error":"no such issue"}`, http.StatusNotFound)
			return
		}
		fmt.Fprint(w, events)
	case strings.HasPrefix(path, "/api/v1/issues/"):
		key := strings.TrimPrefix(path, "/api/v1/issues/")
		if _, held := f.eventsOf(key); !held {
			http.Error(w, `{"error":"no such issue"}`, http.StatusNotFound)
			return
		}
		fmt.Fprint(w, f.detailOf(key))
	default:
		t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.RequestURI())
		http.Error(w, `{"error":"no such route"}`, http.StatusNotFound)
	}
}

// issueEvents is each issue Dispatch has beside ACME-1, by its key: OTHERA-1, the parent of
// another project ACME-1 stands under, which itself stands under OTHERA-99, which Dispatch does
// not have.
var issueEvents = map[string]string{
	"OTHERA-1": `[` +
		`{"id":201,"seq":1,"issue_key":"OTHERA-1","project":"OTHERA","type":"issue.created",` +
		`"actor":{"kind":"person","id":"person-2"},"created_at":"2001-03-04T08:00:00Z",` +
		`"payload":{"key":"OTHERA-1","status":"triage","priority":0,"rank":"a","parent":"OTHERA-99","changed":["status"]}}` +
		`]`,
}

// acmeOneEvents is the events Dispatch has of ACME-1, the window's issue: its creation and one
// update, which carry the pull request its external links name where the fixture links one, and
// the issue it is blocked by where the fixture blocks it.
func (f *fixture) acmeOneEvents() string {
	links, blockers := "", "[]"
	if f.linksPull {
		links = `"external_links":[{"url":"https://github.com/acme/repo-1/pull/20"}],`
	}
	if f.blocked {
		blockers = `["ACME-8"]`
	}
	return fmt.Sprintf(`[`+
		`{"id":101,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created",`+
		`"actor":{"kind":"person","id":"person-1"},"created_at":"2001-03-05T09:10:00Z",`+
		`"payload":{"key":"ACME-1","status":"triage","priority":2,"resolved_priority":2,"rank":"m","parent":"OTHERA-1",`+
		`"repo":"acme/repo-1","labels":["legion"],%s"blocked_by":%s,"changed":["status","repo","parent"]}},`+
		`{"id":102,"seq":2,"issue_key":"ACME-1","project":"ACME","type":"issue.updated",`+
		`"actor":{"kind":"person","id":"person-1"},"created_at":"2001-03-05T10:30:00Z",`+
		`"payload":{"key":"ACME-1","status":"in_progress","priority":2,"resolved_priority":2,"rank":"m","parent":"OTHERA-1",`+
		`"repo":"acme/repo-1",%s"blocked_by":%s,"changed":["status"]}}`+
		`]`, links, blockers, links, blockers)
}

// issueDetail is the issue key as Dispatch's detail serves it.
func issueDetail(key string) string {
	if key == "OTHERA-1" {
		return `{"key":"OTHERA-1","project":"OTHERA","status":"triage","parent":"OTHERA-99","priority":0,"resolved_priority":0,` +
			`"rank":"a","blocked_by":[],"labels":[],"created_at":"2001-03-04T08:00:00Z","updated_at":"2001-03-04T08:00:00Z",` +
			`"closed_at":null,"last_seq":1}`
	}
	return `{"key":"ACME-1","project":"ACME","status":"in_progress","parent":"OTHERA-1","priority":2,"resolved_priority":2,` +
		`"rank":"m","blocked_by":[],"labels":["legion"],"created_at":"2001-03-05T09:10:00Z","updated_at":"2001-03-05T10:30:00Z",` +
		`"closed_at":null,"last_seq":2}`
}

// otherIssue is the key of the issue the i-th repository of another owner holds the work of: an
// issue of the window's own project, in a repository of its own.
func otherIssue(i int) string { return fmt.Sprintf("ACME-%d", i+2) }

// otherIssues is the repository of each issue of a repository of another owner, by its key.
func (f *fixture) otherIssues() map[string]string {
	issues := make(map[string]string, len(f.others))
	for i, repo := range f.others {
		issues[otherIssue(i)] = repo
	}
	return issues
}

// eventsOf is the events Dispatch has of the issue, and whether it has the issue at all: ACME-1's
// own (acmeOneEvents), those of issueEvents, and the creation of the issue of each repository of
// another owner, which names that repository.
func (f *fixture) eventsOf(key string) (string, bool) {
	if repo, held := f.otherIssues()[key]; held {
		return fmt.Sprintf(`[{"id":301,"seq":1,"issue_key":%q,"project":"ACME","type":"issue.created",`+
			`"actor":{"kind":"person","id":"person-3"},"created_at":"2001-03-05T09:20:00Z",`+
			`"payload":{"key":%q,"status":"in_progress","priority":2,"resolved_priority":2,"rank":"n","repo":%q,`+
			`"labels":["legion"],"blocked_by":[],"changed":["status","repo"]}}]`, key, key, repo), true
	}
	if key == "ACME-1" {
		return f.acmeOneEvents(), true
	}
	events, held := issueEvents[key]
	return events, held
}

// detailOf is the issue as Dispatch's detail serves it: issueDetail's, and the issue of each
// repository of another owner.
func (f *fixture) detailOf(key string) string {
	if _, held := f.otherIssues()[key]; held {
		return fmt.Sprintf(`{"key":%q,"project":"ACME","status":"in_progress","priority":2,"resolved_priority":2,`+
			`"rank":"n","blocked_by":[],"labels":["legion"],"created_at":"2001-03-05T09:20:00Z",`+
			`"updated_at":"2001-03-05T09:20:00Z","closed_at":null,"last_seq":1}`, key)
	}
	return issueDetail(key)
}

// serveGitHub answers the reads of GitHub's REST API a collect makes: the repository itself,
// whose full_name a read of a name GitHub renamed answers with, each pull request and its
// timeline, the base branch's commits and the pull requests of each, the Actions runs of the
// window, and the merge queue's settings, whose history it refuses as GitHub refuses the real
// one. Every request must carry the token of the owner of the repository it names, as a request
// of GitHub carries the token of an installation of that owner's repositories. The capacity
// reads are answered (serveCapacity) only for a collection that names a census repository, the
// one kind that sends them; any other collection that sends one meets githubtest.Unexpected,
// but for an all-event runs listing of another owner's repository, which serveOther answers as
// it answers that repository's event listings. A test that reads an occupancy repository alone
// answers its runs and jobs itself (capacityHandler).
func (f *fixture) serveGitHub(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	path := r.URL.Path
	owner, _, _ := strings.Cut(strings.TrimPrefix(path, "/repos/"), "/")
	if strings.HasPrefix(path, "/repositories/"+fixtureRepositoryID+"/") {
		// GitHub's Link can name a later page of acme/repo-1 by the repository's numeric id
		// (githubrest.PathUnder); the request still carries the token of its owner.
		owner = "acme"
	}
	if token, taken := f.tokens[owner]; !taken || r.Header.Get("Authorization") != "Bearer "+token {
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
		return
	}
	if f.refuses() {
		http.Error(w, `{"message":"Bad credentials: the request carries no live grant"}`, http.StatusUnauthorized)
		return
	}
	if f.capacityHandler != nil && f.capacityHandler(w, r) {
		return
	}
	if f.cfg.CensusRepository != "" && f.serveCapacity(w, r) {
		return
	}
	if f.serveOther(w, path) {
		return
	}
	const repo = "/repos/acme/repo-1"
	switch {
	case path == repo, f.renamed != "" && path == "/repos/"+f.renamed:
		fmt.Fprint(w, `{"full_name":"acme/repo-1","default_branch":"main"}`)
	case path == repo+"/pulls/10":
		fmt.Fprint(w, f.pull10())
	case path == repo+"/pulls/20":
		fmt.Fprint(w, f.pull20())
	case path == repo+"/pulls/77":
		fmt.Fprint(w, f.pull77())
	case path == repo+"/issues/10/timeline":
		fmt.Fprint(w, f.timeline10())
	case path == repo+"/issues/20/timeline":
		fmt.Fprint(w, f.timeline20())
	case path == repo+"/issues/77/timeline":
		fmt.Fprint(w, f.timeline77())
	case path == repo+"/pulls/"+strconv.Itoa(fixtureSharedPull) && f.sharedBranch != "":
		fmt.Fprint(w, f.sharedPull())
	case path == repo+fmt.Sprintf("/issues/%d/timeline", fixtureSharedPull) && f.sharedBranch != "":
		fmt.Fprint(w, `[]`)
	case path == repo+"/rules/branches/"+f.sharedBranch && f.sharedBranch != "":
		fmt.Fprint(w, `[]`)
	case path == repo+"/rules/branches/"+f.deletedBase && f.deletedBase != "":
		fmt.Fprint(w, `[]`)
	case path == repo+"/commits":
		if r.URL.Query().Get("sha") == f.sharedBranch && f.sharedBranch != "" {
			fmt.Fprint(w, f.sharedCommits())
			return
		}
		if r.URL.Query().Get("sha") == f.deletedBase && f.deletedBase != "" {
			// GitHub answers no commit of a branch whose ref was removed, so the window's
			// merges name no tip of it.
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		fmt.Fprint(w, cmp.Or(f.commitsJSON, f.commits()))
	case f.afterRunOut && path == repo+"/commits/"+f.base1+"/pulls":
		// GitHub lists no pull request of the branch's oldest commit at all, an input the window
		// lacks and which it names wherever the collection that read it stopped.
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	case path == repo+"/commits/"+f.base3+"/pulls":
		fmt.Fprintf(w, `[%s]`, f.pull10())
	case path == repo+"/commits/"+f.base2+"/pulls", path == repo+"/commits/"+f.base1+"/pulls":
		fmt.Fprint(w, `[]`)
	case f.longChain && slices.ContainsFunc(f.later, func(sha string) bool { return path == repo+"/commits/"+sha+"/pulls" }):
		fmt.Fprint(w, `[]`)
	case f.afterRunOut && path == repo+fmt.Sprintf("/pulls/%d", fixtureWalkPull):
		fmt.Fprint(w, f.walkPull())
	case f.afterRunOut && (path == repo+"/commits/"+fixtureAfterTheRunOut+"/pulls" ||
		path == repo+"/commits/"+fixturePastTheBound+"/pulls"):
		fmt.Fprint(w, `[]`)
	case path == repo+"/actions/runs" && r.URL.Query().Get("event") != "":
		fmt.Fprint(w, f.runs(r.URL.Query().Get("event")))
	case path == repo+"/rules/branches/main":
		fmt.Fprintf(w, `[{"type":"merge_queue","ruleset_id":%d,"parameters":%s}]`, fixtureRuleset, queueParameters)
	case path == fmt.Sprintf("%s/rulesets/%d", repo, fixtureRuleset) && f.refusesRuleset():
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"Resource not accessible by integration","status":"403"}`)
	case path == fmt.Sprintf("%s/rulesets/%d", repo, fixtureRuleset):
		fmt.Fprintf(w, `{"id":%d,"name":"main","updated_at":"2001-03-01T00:00:00Z",`+
			`"rules":[{"type":"merge_queue","parameters":%s}]}`, fixtureRuleset, queueParameters)
	case path == fmt.Sprintf("%s/rulesets/%d/history", repo, fixtureRuleset):
		w.Header().Set("X-Accepted-GitHub-Permissions", "administration=write")
		// The refusal is written into the raw directory whole, headers and all, so the fake dates
		// it by the window's own clock: two collections of one window write the same bytes.
		w.Header().Set("Date", "Mon, 05 Mar 2001 13:30:00 GMT")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"Resource not accessible by integration",`+
			`"documentation_url":"https://docs.github.com/rest","status":"403"}`)
	default:
		githubtest.Unexpected(t, w, r)
	}
}

// serveOther answers the reads of a repository of another owner, which holds the one open pull
// request fixtureOtherPull off main and nothing else: no Actions run, no commit of its base
// branch and no rule of it, and no name but its own. It says whether it answered.
func (f *fixture) serveOther(w http.ResponseWriter, path string) bool {
	for _, name := range f.others {
		under, held := strings.CutPrefix(path, "/repos/"+name)
		if !held {
			continue
		}
		switch under {
		case "":
			fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, name)
		case "/actions/runs":
			fmt.Fprint(w, `{"total_count":0,"workflow_runs":[]}`)
		case fmt.Sprintf("/pulls/%d", fixtureOtherPull):
			fmt.Fprintf(w, `{"number":%d,"state":"open","draft":false,"user":{"login":"person-3"},`+
				`"head":{"ref":"legion/ACME-1-three","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","sha":%q,"repo":{"full_name":%q,"default_branch":"main"}},`+
				`"created_at":"2001-03-05T12:20:00Z","closed_at":null,"merged_at":null,"merge_commit_sha":null}`,
				fixtureOtherPull, fixtureOtherHead, name, fixtureOtherBase, name)
		case fmt.Sprintf("/issues/%d/timeline", fixtureOtherPull):
			fmt.Fprint(w, `[]`)
		case "/commits", "/rules/branches/main":
			fmt.Fprint(w, `[]`)
		default:
			return false
		}
		return true
	}
	return false
}

// queueParameters is the merge queue rule's parameters, every member of them.
const queueParameters = `{"merge_method":"SQUASH","max_entries_to_build":5,"min_entries_to_merge":1,"max_entries_to_merge":4,` +
	`"min_entries_to_merge_wait_minutes":5,"grouping_strategy":"ALLGREEN","check_response_timeout_minutes":60}`

// pull10 is the pull request of ACME-1, which merged as the third base commit. Its base names
// the repository, as every pull request GitHub serves does, whichever of its names was read.
func (f *fixture) pull10() string {
	return fmt.Sprintf(`{"number":10,"state":"closed","draft":false,"user":{"login":"person-1"},`+
		`"head":{"ref":"legion/ACME-1","sha":%q,"repo":{"full_name":"acme/repo-1"}},"base":{"ref":"main","sha":%q,"repo":{"full_name":"acme/repo-1","default_branch":"main"}},`+
		`"created_at":"2001-03-05T09:40:00Z","closed_at":"2001-03-05T12:30:00Z","merged_at":"2001-03-05T12:30:00Z",`+
		`"merge_commit_sha":%q}`, f.head10, f.base1, f.base3)
}

// pull20 is the second pull request of ACME-1, which is still open; where the fixture holds a
// base branch GitHub no longer does, it stands on that branch and closed without merging, and
// GitHub records its merge of the head with the branch's tip as the commit it merged as.
func (f *fixture) pull20() string {
	if f.deletedBase != "" {
		return fmt.Sprintf(`{"number":20,"state":"closed","draft":false,"user":{"login":"person-1"},`+
			`"head":{"ref":"legion/ACME-1-two","sha":%q,"repo":{"full_name":"acme/repo-1"}},"base":{"ref":%q,"sha":%q,"repo":{"full_name":"acme/repo-1","default_branch":"main"}},`+
			`"created_at":"2001-03-05T09:45:00Z","closed_at":"2001-03-05T12:50:00Z","merged_at":null,`+
			`"merge_commit_sha":%q}`, f.head20, f.deletedBase, f.base2, f.merge20)
	}
	return fmt.Sprintf(`{"number":20,"state":"open","draft":false,"user":{"login":"person-1"},`+
		`"head":{"ref":"legion/ACME-1-two","sha":%q,"repo":{"full_name":"acme/repo-1"}},"base":{"ref":"main","sha":%q,"repo":{"full_name":"acme/repo-1","default_branch":"main"}},`+
		`"created_at":"2001-03-05T09:45:00Z","closed_at":null,"merged_at":null,"merge_commit_sha":null}`, f.head20, f.base1)
}

// pull77 is a pull request of no issue of the window, which a merge group of the queue holds: an
// entry of the queue the window's issues do not name, whose head no clone holds, unless the
// fixture approves it (fixture.approved77).
func (f *fixture) pull77() string {
	return fmt.Sprintf(`{"number":77,"state":"closed","draft":false,"user":{"login":"person-2"},`+
		`"head":{"ref":"other","sha":%q,"repo":{"full_name":"acme/repo-1"}},"base":{"ref":"main","sha":%q,"repo":{"full_name":"acme/repo-1","default_branch":"main"}},`+
		`"created_at":"2001-03-05T10:50:00Z","closed_at":"2001-03-05T11:50:00Z","merged_at":null,`+
		`"merge_commit_sha":null}`, f.head77(), f.base1)
}

// head77 is the head of #77: one no clone holds, or the clone's head11 where the fixture
// approves #77.
func (f *fixture) head77() string {
	if f.approved77 {
		return f.head11
	}
	return strings.Repeat("c", 40)
}

// sharedPull is the pull request based on the second base branch, which the daemon's lines name
// where the fixture holds that branch: the branch is the one the window reads the commits of
// beside the main branch's.
func (f *fixture) sharedPull() string {
	return fmt.Sprintf(`{"number":%d,"state":"open","draft":false,"user":{"login":"person-1"},`+
		`"head":{"ref":"legion/ACME-1-four","sha":%q,"repo":{"full_name":"acme/repo-1"}},"base":{"ref":%q,"sha":%q,"repo":{"full_name":"acme/repo-1","default_branch":"main"}},`+
		`"created_at":"2001-03-05T11:40:00Z","closed_at":null,"merged_at":null,"merge_commit_sha":null}`,
		fixtureSharedPull, f.head20, f.sharedBranch, f.base1)
}

// sharedCommits is GitHub's listing of the second base branch's commits, newest first: the first
// two commits of the main branch, which the walks of the two branches share.
func (f *fixture) sharedCommits() string {
	return fmt.Sprintf(`[`+
		`{"sha":%q,"commit":{"message":"base two","committer":{"date":"2001-03-05T11:40:00Z"}},"parents":[{"sha":%q}]},`+
		`{"sha":%q,"commit":{"message":"base one","committer":{"date":"2001-03-05T08:00:00Z"}},"parents":[]}`+
		`]`, f.base2, f.base1, f.base1)
}

// timeline10 is the timeline of #10: its head, its approval, its stay in the merge queue, the
// queue's removal of it and its merge. A fixture whose issue's work segments rest on its
// Dispatch events gives it a second head, pushed between the two stretches of that work, so
// that the two ends stand on two heads.
func (f *fixture) timeline10() string {
	pushed := ""
	if f.blocked {
		pushed = fmt.Sprintf(`{"event":"committed","sha":%q,"committer":{"date":"2001-03-05T11:00:00Z"}},`, f.head11)
	}
	return fmt.Sprintf(`[`+
		`{"event":"committed","sha":%q,"committer":{"date":"2001-03-05T09:50:00Z"}},`+
		`%s`+
		`{"event":"reviewed","id":5001,"state":"approved","submitted_at":"2001-03-05T11:00:00Z","commit_id":%q,`+
		`"user":{"login":"person-2"}},`+
		`{"event":"added_to_merge_queue","id":5002,"created_at":"2001-03-05T12:00:00Z","actor":{"login":"person-1"}},`+
		`{"event":"removed_from_merge_queue","id":5003,"created_at":"2001-03-05T12:30:00Z",`+
		`"actor":{"login":"github-merge-queue[bot]"}},`+
		`{"event":"merged","id":5004,"created_at":"2001-03-05T12:30:00Z","commit_id":%q,`+
		`"actor":{"login":"github-merge-queue[bot]"}}`+
		`]`, f.head10, pushed, f.head10, f.base3)
}

// timeline77 is the timeline of the queue's other entry: one head, which no clone holds, and,
// where the fixture approves #77, the clone's head11 and a review approving it.
func (f *fixture) timeline77() string {
	approval := ""
	if f.approved77 {
		approval = fmt.Sprintf(`,{"event":"reviewed","id":7001,"state":"approved","submitted_at":"2001-03-05T11:00:00Z",`+
			`"commit_id":%q,"user":{"login":"person-1"}}`, f.head77())
	}
	return fmt.Sprintf(`[{"event":"committed","sha":%q,"committer":{"date":"2001-03-05T10:45:00Z"}}%s]`,
		f.head77(), approval)
}

// timeline20 is the timeline of #20: its head and its approval, whose stretch overlaps #10's.
func (f *fixture) timeline20() string {
	return fmt.Sprintf(`[`+
		`{"event":"committed","sha":%q,"committer":{"date":"2001-03-05T09:55:00Z"}},`+
		`{"event":"reviewed","id":6001,"state":"approved","submitted_at":"2001-03-05T11:30:00Z","commit_id":%q,`+
		`"user":{"login":"person-2"}}`+
		`]`, f.head20, f.head20)
}

// commits is GitHub's listing of the base branch's commits, newest first. No subject names a
// pull request, so the merge of each is read from the pull requests GitHub lists of the commit,
// unless the fixture runs past the window: then the branch took two more commits after the
// run-out, and the second commit's subject names the pull request that merged as it. A fixture
// of a long chain lists the four commits the branch took after #10's merge first.
func (f *fixture) commits() string {
	listed := fmt.Sprintf(
		`{"sha":%q,"commit":{"message":"base three","committer":{"date":"2001-03-05T12:28:00Z"}},"parents":[{"sha":%q}]},`+
			`{"sha":%q,"commit":{"message":%q,"committer":{"date":"2001-03-05T11:40:00Z"}},"parents":[{"sha":%q}]},`+
			`{"sha":%q,"commit":{"message":"base one","committer":{"date":"2001-03-05T08:00:00Z"}},"parents":[]}`,
		f.base3, f.base2, f.base2, f.secondSubject(), f.base1, f.base1)
	if f.afterRunOut {
		listed = fmt.Sprintf(
			`{"sha":%q,"commit":{"message":"base five","committer":{"date":%q}},"parents":[{"sha":%q}]},`+
				`{"sha":%q,"commit":{"message":"base four","committer":{"date":%q}},"parents":[{"sha":%q}]},`,
			fixturePastTheBound, fixturePastTheBoundAt, fixtureAfterTheRunOut,
			fixtureAfterTheRunOut, fixtureAfterTheRunOutAt, f.base3) + listed
	}
	for at, sha := range f.later {
		parent := f.base3
		if at > 0 {
			parent = f.later[at-1]
		}
		listed = fmt.Sprintf(`{"sha":%q,"commit":{"message":"base %d","committer":{"date":%q}},"parents":[{"sha":%q}]},`,
			sha, at+4, fixtureLaterAt[at], parent) + listed
	}
	return "[" + listed + "]"
}

// secondSubject is the subject of the base branch's second commit: GitHub's squash suffix of
// fixtureWalkPull where the fixture runs past the window, and a subject naming no pull request
// otherwise.
func (f *fixture) secondSubject() string {
	if f.afterRunOut {
		return fmt.Sprintf("base two (#%d)", fixtureWalkPull)
	}
	return "base two"
}

// walkPull is the pull request GitHub records the merge of the base branch's second commit as,
// where the fixture runs past the window: no issue of the window names it, so the walk is the
// only read of it and no file of the raw directory holds it.
func (f *fixture) walkPull() string {
	return fmt.Sprintf(`{"number":%d,"state":"closed","draft":false,"user":{"login":"person-2"},`+
		`"head":{"ref":"other-two","sha":%q},"base":{"ref":"main","sha":%q,"repo":{"full_name":"acme/repo-1","default_branch":"main"}},`+
		`"created_at":"2001-03-05T10:10:00Z","closed_at":"2001-03-05T11:40:00Z","merged_at":"2001-03-05T11:40:00Z",`+
		`"merge_commit_sha":%q}`, fixtureWalkPull, strings.Repeat("8", 40), f.base1, f.base2)
}

// runs is GitHub's listing of the window's Actions runs of one event: the merge group of #10 and
// one of #77, a pull request of the queue the window's issues do not name, and the check run of
// #10's head.
func (f *fixture) runs(event string) string {
	if event == "merge_group" {
		return fmt.Sprintf(`{"total_count":2,"workflow_runs":[`+
			`{"id":9001,"name":"CI","event":"merge_group","head_branch":"gh-readonly-queue/main/pr-10-%s","head_sha":%q,`+
			`"status":"completed","conclusion":"failure","run_attempt":1,"created_at":"2001-03-05T12:05:00Z",`+
			`"run_started_at":"2001-03-05T12:06:00Z","updated_at":"2001-03-05T12:20:00Z"},`+
			`{"id":9002,"name":"CI","event":"merge_group","head_branch":"gh-readonly-queue/main/pr-77-%s","head_sha":%q,`+
			`"status":"completed","conclusion":"success","run_attempt":1,"created_at":"2001-03-05T11:05:00Z",`+
			`"run_started_at":"2001-03-05T11:06:00Z","updated_at":"2001-03-05T11:20:00Z"}`+
			`]}`, f.base2, strings.Repeat("d", 40), f.base1, strings.Repeat("e", 40))
	}
	return fmt.Sprintf(`{"total_count":1,"workflow_runs":[`+
		`{"id":9100,"name":"CI","event":"pull_request","head_branch":"legion/ACME-1","head_sha":%q,`+
		`"status":"completed","conclusion":"success","run_attempt":1,"created_at":"2001-03-05T09:51:00Z",`+
		`"run_started_at":"2001-03-05T09:52:00Z","updated_at":"2001-03-05T10:05:00Z","pull_requests":[{"number":10}]}`+
		`]}`, f.head10)
}
