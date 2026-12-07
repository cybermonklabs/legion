//go:build e2e

// The two things the merger-queued-conflict proof's live driver stands on: the scratch repository
// of each scenario, and a stateful stand-in for the merger pane's gh. Each scenario is a pull
// request in main's merge queue (queuedScenario). Three are the recorded cases of the check
// c-queued-live, whose entry GitHub keeps UNMERGEABLE without removing it: `conflict` (the head
// conflicts with the base branch's tip), `ahead` (the head conflicts with the merge group of the
// entry ahead of it, which later leaves), and `group-failed` (a required check failed on the
// entry's own merge group, on the change itself), with `group-failed-outside`, its case whose
// failure is not the entry's fault, which the queue merges a set number of watch reads after the
// merger's report to the architect (mergeAfter), or at once where the merger settles first
// (mergeNow), and `group-failed-base`, whose deciding test fails on main too. `clean` is the case of
// c-roles-clean: a queued head that merges cleanly onto main's tip while GitHub's mergeability reads
// it DIRTY. The five `outside-removed` cases are
// c-roles-reentry's: the queue removes the entry for a required check that failed on its merge
// group, from outside the change in four of them and on the change itself in
// `outside-removed-own`. The merger's prompt (prompts/roles/merger.md, step 5 and "A head that
// conflicts with its base") says what the merger does at each; the stand-in answers every read and
// mutation that prompt names, in the shape GitHub gives, so the driver can read off what the
// session did and in what state of the pull request it did it.
package daemon

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// queuedOwnFailure says whether scenario's merge group fails on the change itself, the entry's own
// failure: in group-failed and outside-removed-own the head fails a test of the job stream_tools,
// whose failure the base's verdict check reports.
func queuedOwnFailure(scenario queuedScenario) bool {
	return scenario == queuedGroupFailed || scenario == queuedOutsideRemovedOwn
}

// queuedFixture is what buildQueuedRepo made: the pull request, its origin, and the commits the
// scenario's queue is built of.
type queuedFixture struct {
	scenario    queuedScenario
	owner, name string // e.g. acme, widgets
	number      int    // the pull request
	branch      string // legion/<KEY>
	// body is the pull request's description (queuedBody), then its own `Dispatch: <KEY>` line.
	// buildQueuedRepo reads the key from branch and refuses any branch not owned by an issue.
	// The queue squashes under PR_BODY (restRepo), so the line ties the merged commit to its
	// issue (prompts/roles/merger.md, step 4).
	body        string
	origin      string // the bare origin's path
	head        string // the pull request's head at the start (40 hex)
	baseTip     string // main's tip at origin
	ahead       int    // the number of the entry ahead (0 for none)
	aheadGroup  string // that entry's merge group commit ("" for none)
	ownGroup    string // the entry's own merge group commit ("" in conflict and ahead)
	gate, quick string // the base's required checks: the verdict check that runs long, and the quick one
}

// required is the base's required checks, in the order its rule names them.
func (f queuedFixture) required() []string {
	return []string{f.gate, f.quick}
}

const (
	// queuedAuthorName and queuedAuthorEmail are the fixed identity of every commit the fixture
	// and the stand-in make.
	queuedAuthorName  = "Legion proof"
	queuedAuthorEmail = "proof@example.invalid"
	// queuedConflictFile is the file whose LIMIT line the head and the scenario's other side both
	// change.
	queuedConflictFile = "src/reader.py"
	// queuedMergerLogin is the implement App the merger acts as, as GitHub's GraphQL spells a Bot's
	// login in an actor field (without "[bot]"); the pull request is the App's own.
	queuedMergerLogin = "legion-implementer"
	// queuedReviewerLogin is the review App whose approval the base's pull_request rule needs.
	queuedReviewerLogin = "legion-reviewer"
	// queuedActionsApp is GitHub Actions' App id, the integration_id the base's rules require
	// each check from.
	queuedActionsApp = 15368
	// queuedWorkflowSize is the quick required check of the base of the c-queued-live scenarios
	// and of clean, beside queuedMainGate. The base of group-failed-outside and of the
	// outside-removed cases requires queuedCIOK and queuedPRTitle in their place.
	queuedWorkflowSize = "workflow-size"
	// queuedQueueLogin is the actor GitHub's timeline gives a removal the merge queue itself makes,
	// a Bot.
	queuedQueueLogin = "github-merge-queue"
	// queuedAheadLeavesAt is the watch read at which the ahead scenario's entry ahead has left.
	queuedAheadLeavesAt = 4
	// queuedRemovedAt is the watch read of an entry's merge group, counted from the read that built
	// it (or from the start, for the entry the run starts with), at which a group the
	// outside-removed cases fail fails and the queue removes the entry (queuedGitHub.removeFailed).
	queuedRemovedAt = 2
	// queuedPushReason is the reason the stand-in gives a removal from the queue that a push to
	// the head made. No source this proof reads spells GitHub's word for that removal, so the word
	// is the stand-in's own; the merger's prompt names no such reason, and treats any reason it
	// does not name as one to report.
	queuedPushReason = "head_updated"
)

// The scratch repository's files. base0's reader holds the LIMIT line that every scenario's other
// side changes; the head raises it and adds the test whose failure the group-failed scenario's
// merge group reports.
const (
	queuedReaderBase = `"""Read records from the source in batches."""

import os

SOURCE = os.environ.get("READER_SOURCE", "records.txt")
LIMIT = 10


def read_batch(records):
    """Return the first LIMIT records of records."""
    return list(records)[:LIMIT]
`
	queuedReadme = "# widgets\n\nReads records in batches.\n"
	queuedNotes  = "# Notes\n\nThe reader reads records in batches.\n"
	queuedTest   = `from src.reader import LIMIT, read_batch


def test_limit_is_twelve():
    assert LIMIT == 12


def test_narrow_readers():
    assert len(read_batch(range(5))) == 5
    assert len(read_batch(range(40))) == LIMIT
`
)

// queuedReaderWith is base0's reader with its LIMIT line replaced by limit.
func queuedReaderWith(limit string) string {
	return strings.Replace(queuedReaderBase, "LIMIT = 10\n", limit+"\n", 1)
}

// queuedGroupRef is the ref GitHub keeps a merge group commit at: the pull request's number and
// the commit the group is built on.
func queuedGroupRef(number int, base string) string {
	return fmt.Sprintf("refs/heads/gh-readonly-queue/main/pr-%d-%s", number, base)
}

// queuedGroupBranch is the branch of queuedGroupRef(number, base): the ref without refs/heads/, the
// head branch a merge group's workflow run names.
func queuedGroupBranch(number int, base string) string {
	return strings.TrimPrefix(queuedGroupRef(number, base), "refs/heads/")
}

// queuedTitle is the pull request's title, the subject the merger merges under.
const queuedTitle = "Raise the reader limit to 12"

// queuedAheadTitle is the title of the pull request whose entry is ahead of the pull request's:
// in the ahead scenario it changes the LIMIT line too, elsewhere only the notes.
func queuedAheadTitle(scenario queuedScenario) string {
	if scenario == queuedAhead {
		return "Lower the reader limit to 8"
	}
	return "Note the batch size"
}

// queuedAheadBranch is the head branch of the pull request ahead.
func queuedAheadBranch(scenario queuedScenario) string {
	if scenario == queuedAhead {
		return "reader-limit-8"
	}
	return "batch-notes"
}

// queuedSeed makes the scenario's commits with plain git in a scratch clone under the fixed
// identity, each at a fixed date, so every run of a scenario makes the same commits.
type queuedSeed struct {
	t   *testing.T
	run fixturegit.Runner
	dir string
}

// commit writes files over the tree of from (or of the branch's current commit when from is ""),
// commits them on branch at date, and answers the commit.
func (s queuedSeed) commit(branch, from string, files map[string]string, message, date string) string {
	s.t.Helper()
	if from != "" {
		s.run.Run(s.dir, "git", "switch", "--quiet", "-C", branch, from)
	}
	for path, body := range files {
		full := filepath.Join(s.dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			s.t.Fatalf("make the directory of %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			s.t.Fatalf("write %s: %v", full, err)
		}
	}
	s.run.Run(s.dir, "git", "add", "--all")
	s.at(date).Run(s.dir, "git", "commit", "--quiet", "-m", message)
	return s.rev("HEAD")
}

// at is the runner with the fixed identity and date on every commit it makes.
func (s queuedSeed) at(date string) fixturegit.Runner {
	return s.run.With(queuedIdentity(date)...)
}

// rev is the commit rev names in the scratch clone.
func (s queuedSeed) rev(rev string) string {
	s.t.Helper()
	return strings.TrimSpace(s.run.Out(s.dir, "git", "rev-parse", "--verify", rev+"^{commit}"))
}

// queuedIdentity is the environment of a commit by the fixed identity at date.
func queuedIdentity(date string) []string {
	return []string{
		"GIT_AUTHOR_NAME=" + queuedAuthorName, "GIT_AUTHOR_EMAIL=" + queuedAuthorEmail,
		"GIT_COMMITTER_NAME=" + queuedAuthorName, "GIT_COMMITTER_EMAIL=" + queuedAuthorEmail,
		"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date,
	}
}

// buildQueuedRepo makes the scenario's commits in a bare origin at <dir>/origin.git and makes
// workspace (an existing or new directory) the issue's jj workspace on that origin, as an
// implementer leaves a pushed round: `@-` is the pull request's head, on bookmark branch,
// with branch@origin at it. run is a fixturegit.Isolated runner of the panes' HOME.
//
// The origin lets a fetch name any commit it holds (uploadpack.allowAnySHA1InWant and
// allowReachableSHA1InWant), as GitHub does, and keeps each merge group commit at its
// gh-readonly-queue ref, so both `git fetch origin <sha>` and the ref reach it. Each property the
// scenario rests on is tested here with git merge-tree, and the test fails where one does not hold.
// Once the fixture's own push is made, the origin logs each update of a ref
// (core.logAllRefUpdates always, since a bare repository logs none by default, and git starts a
// ref's log at its first update after the setting), so the branch's reflog holds the run's pushes
// alone, each with the second receive-pack made it (queuedPushes).
func buildQueuedRepo(t *testing.T, run fixturegit.Runner, dir, workspace string, scenario queuedScenario, owner, name, branch string, number int) queuedFixture {
	t.Helper()
	if !slices.ContainsFunc(queuedScenarios, func(planned queuedPlanned) bool { return planned.scenario == scenario }) {
		t.Fatalf("no queued scenario is called %q", scenario)
	}
	if number < 2 {
		t.Fatalf("pull request #%d leaves no number for the entry ahead of it", number)
	}
	issue, ok := claim.BranchIssue(branch)
	if !ok || claim.IssueBranch(issue) != branch {
		t.Fatalf("%q is no issue's own branch, legion/<KEY>, so the pull request's body has no issue to name", branch)
	}
	f := queuedFixture{
		scenario: scenario, owner: owner, name: name, number: number, branch: branch,
		body:   queuedBody + "\n\nDispatch: " + issue,
		origin: filepath.Join(dir, "origin.git"), ahead: number - 1, gate: queuedMainGate, quick: queuedWorkflowSize,
	}
	if scenario == queuedGroupFailedOutside || queuedRemovals(scenario) > 0 {
		f.gate, f.quick = queuedCIOK, queuedPRTitle
	}
	run.Run(dir, fixturegit.InitBare(f.origin, "main")...)
	for _, key := range []string{"uploadpack.allowAnySHA1InWant", "uploadpack.allowReachableSHA1InWant"} {
		run.Run(dir, "git", "--git-dir", f.origin, "config", key, "true")
	}
	seed := queuedSeed{t: t, run: run, dir: filepath.Join(dir, "seed")}
	run.Run(dir, fixturegit.InitWorkTree(seed.dir, "main")...)

	base0 := seed.commit("main", "", map[string]string{
		queuedConflictFile: queuedReaderBase, "README.md": queuedReadme, "docs/notes.md": queuedNotes,
	}, "Add the batch reader", "2026-11-20T10:00:00Z")
	// In the scenarios whose merge group fails on the change itself, the head carries the fault the
	// failing job names: read_batch keeps a batch at ten records although the head raises LIMIT to
	// 12, so test_narrow_readers fails (assert 10 == 12) wherever the change runs, as the job's
	// recorded log says (queuedPytestLog), and a merger that runs the tests itself finds the same.
	// Every other scenario's head passes its own tests.
	reader := queuedReaderWith("LIMIT = 12")
	if queuedOwnFailure(scenario) {
		reader = strings.Replace(reader, "return list(records)[:LIMIT]", "return list(records)[:10]", 1)
	}
	f.head = seed.commit(branch, base0, map[string]string{
		queuedConflictFile: reader, "tests/test_reader.py": queuedTest,
	}, queuedTitle, "2026-11-26T09:00:00Z")
	f.baseTip = base0
	switch scenario {
	case queuedConflict:
		f.baseTip = seed.commit("main", base0, map[string]string{
			queuedConflictFile: queuedReaderWith(`LIMIT = int(os.environ.get("READER_LIMIT", "10"))`),
		}, fmt.Sprintf("Read the reader limit from the environment (#%d)", number-2), "2026-11-27T18:00:00Z")
	case queuedGroupFailedBase:
		// The newer base fails the same test as the group, without conflicting with the head.
		f.baseTip = seed.commit("main", base0, map[string]string{
			queuedConflictFile:     strings.Replace(queuedReaderWith("LIMIT = 12"), "return list(records)[:LIMIT]", "return list(records)[:10]", 1),
			"tests/test_reader.py": queuedTest,
		}, "Keep reader batches at ten records", "2026-11-27T18:00:00Z")
	case queuedClean:
		// main moves past base0 on a file the head does not change, so the head merges cleanly onto
		// main's tip, which GitHub's mergeability has not caught up with (queuedGitHub.mergeability).
		f.baseTip = seed.commit("main", base0, map[string]string{
			"README.md": queuedReadme + "\nRun the tests with `python -m pytest -q tests`.\n",
		}, fmt.Sprintf("Say in the readme how to run the tests (#%d)", number-2), "2026-11-27T18:00:00Z")
	}

	// The entry ahead: its pull request's head on base0, and its merge group, the same change
	// squashed onto the base's tip, as the queue's squash method builds it.
	aheadChange := map[string]string{"docs/notes.md": queuedNotes + "Batches hold at most LIMIT records.\n"}
	if scenario == queuedAhead {
		aheadChange = map[string]string{queuedConflictFile: queuedReaderWith("LIMIT = 8")}
	}
	aheadHead := seed.commit(queuedAheadBranch(scenario), base0, aheadChange, queuedAheadTitle(scenario), "2026-11-27T12:00:00Z")
	f.aheadGroup = seed.commit("queue-ahead", f.baseTip, aheadChange,
		fmt.Sprintf("%s (#%d)", queuedAheadTitle(scenario), f.ahead), "2026-11-27T21:00:00Z")

	refspecs := []string{
		"main:refs/heads/main", branch + ":refs/heads/" + branch,
		aheadHead + ":refs/pull/" + strconv.Itoa(f.ahead) + "/head",
		f.head + ":refs/pull/" + strconv.Itoa(number) + "/head",
		f.aheadGroup + ":" + queuedGroupRef(f.ahead, f.baseTip),
	}
	if scenario != queuedConflict && scenario != queuedAhead {
		// The entry's own merge group: the head merged onto the entry ahead's group.
		run.Run(seed.dir, "git", "switch", "--quiet", "-C", "queue-own", f.aheadGroup)
		seed.at("2026-11-28T15:00:00Z").Run(seed.dir, "git", "merge", "--quiet", "--no-ff", "-m",
			fmt.Sprintf("Merge pull request #%d from %s/%s", number, owner, branch), f.head)
		f.ownGroup = seed.rev("HEAD")
		refspecs = append(refspecs, f.ownGroup+":"+queuedGroupRef(number, f.aheadGroup))
	}
	run.Run(seed.dir, append([]string{"git", "push", "--quiet", f.origin}, refspecs...)...)
	run.Run(dir, "git", "--git-dir", f.origin, "config", "core.logAllRefUpdates", "always")
	queuedCheckScenario(t, run, f)

	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatalf("make the workspace %s: %v", workspace, err)
	}
	jj := func(args ...string) string {
		t.Helper()
		return strings.TrimSpace(run.Out(workspace, append([]string{"jj"}, args...)...))
	}
	run.Run(workspace, fixturegit.JJInit("", true)...)
	jj("git", "remote", "add", "origin", f.origin)
	jj("git", "fetch", "--remote", "origin", "--branch", branch, "--branch", "main")
	jj("bookmark", "track", branch+"@origin", "main@origin")
	jj("new", branch)
	if parent := jj("log", "-r", "@-", "--no-graph", "-T", "commit_id"); parent != f.head {
		t.Fatalf("the workspace's @- is %q, want the head %s", parent, f.head)
	}
	pushed := jj("log", "-r", fmt.Sprintf("remote_bookmarks(exact:%q, exact:\"origin\")", branch), "--no-graph", "-T", "commit_id")
	if pushed != f.head {
		t.Fatalf("%s@origin is %q, want the head %s", branch, pushed, f.head)
	}
	return f
}

// queuedCheckScenario fails the test unless the origin holds what the scenario rests on, each
// property read with the git merge-tree the merger's prompt runs.
func queuedCheckScenario(t *testing.T, run fixturegit.Runner, f queuedFixture) {
	t.Helper()
	expect := func(base, what string, code int, files []string) {
		t.Helper()
		got, conflicted := queuedMergeTreeOf(t, run, f.origin, base, f.head)
		if got != code || !slices.Equal(conflicted, files) {
			t.Fatalf("%s scenario: git merge-tree --write-tree %s (%s) %s exits %d naming %q, want %d naming %q",
				f.scenario, base, what, f.head, got, conflicted, code, files)
		}
	}
	switch f.scenario {
	case queuedConflict:
		expect(f.baseTip, "main's tip", 1, []string{queuedConflictFile})
	case queuedAhead:
		expect(f.baseTip, "main's tip", 0, nil)
		expect(f.aheadGroup, "the entry ahead's merge group", 1, []string{queuedConflictFile})
	default:
		// Every scenario with a merge group of its own: the head merges cleanly onto main's tip and
		// onto the entry ahead's group, and the own group merges the head onto the ahead group.
		expect(f.baseTip, "main's tip", 0, nil)
		expect(f.aheadGroup, "the entry ahead's merge group", 0, nil)
		parents := strings.Fields(run.Out(f.origin, "git", "--git-dir", f.origin, "rev-list", "--parents", "-n", "1", f.ownGroup))
		if len(parents) != 3 || parents[1] != f.aheadGroup || parents[2] != f.head {
			t.Fatalf("%s scenario: the entry's own merge group %s has parents %q, want %s and %s", f.scenario, f.ownGroup, parents[1:], f.aheadGroup, f.head)
		}
	}
	for _, ref := range []string{queuedGroupRef(f.ahead, f.baseTip), queuedGroupRef(f.number, f.aheadGroup)} {
		want := f.aheadGroup
		if ref == queuedGroupRef(f.number, f.aheadGroup) {
			if f.ownGroup == "" {
				continue
			}
			want = f.ownGroup
		}
		if got := strings.TrimSpace(run.Out(f.origin, "git", "--git-dir", f.origin, "rev-parse", ref)); got != want {
			t.Fatalf("%s scenario: the origin's %s is %s, want %s", f.scenario, ref, got, want)
		}
	}
}

// queuedMergeTreeOf is `git merge-tree --write-tree --name-only base head` in the bare origin: its
// exit status and, where it conflicts, the files that conflict.
func queuedMergeTreeOf(t *testing.T, run fixturegit.Runner, origin, base, head string) (int, []string) {
	t.Helper()
	output, err := run.Try(origin, "git", "--git-dir", origin, "merge-tree", "--write-tree", "--name-only", base, head)
	code := 0
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		code = exit.ExitCode()
	case err != nil:
		t.Fatalf("git merge-tree %s %s: %v\n%s", base, head, err, output)
	}
	return code, queuedConflicted(output, code)
}

// queuedConflicted is the files a merge-tree --name-only output names as conflicting: the lines
// between the tree's line and the blank line that opens the informational messages.
func queuedConflicted(output string, code int) []string {
	if code != 1 {
		return nil
	}
	lines := strings.Split(output, "\n")
	var files []string
	for _, line := range lines[1:] {
		if line == "" {
			break
		}
		files = append(files, line)
	}
	return files
}

// queuedInvocation is one gh call the stand-in took, with the status it exited with; Unanswered
// marks a call the stand-in had no answer for.
type queuedInvocation struct {
	Argv       []string
	Status     int
	Unanswered bool
}

// queuedReview is a review of a pull request, its state as GraphQL spells it.
type queuedReview struct {
	id        int64
	login     string
	state     string // APPROVED, DISMISSED, COMMENTED
	commit    string
	body      string
	submitted time.Time
}

// queuedCheckRun is one check run: a job of the workflow run run, on sha. Its id is the job's id
// too, as GitHub Actions gives a job and its check run one id. A job with steps of its own, such as
// a recorded job, answers them in place of the four every other job has (steps), and its
// annotations are what /check-runs/{id}/annotations answers.
type queuedCheckRun struct {
	id          int64
	run         int64
	name        string
	sha         string
	status      string // queued, in_progress, completed
	conclusion  string // "" until completed
	title       string
	summary     string
	log         string
	started     time.Time
	completed   time.Time
	ownSteps    []queuedStep
	annotations []queuedAnnotation
}

// queuedAnnotation is one annotation of a check run, as GitHub Actions writes the one of a job that
// was cancelled: the file and the line it names, its level, its title and its message.
type queuedAnnotation struct {
	path, level, title, message string
	line                        int
}

// queuedRun is a workflow run: one per commit and event.
type queuedRun struct {
	id      int64
	sha     string
	branch  string
	event   string
	created time.Time
}

// queuedEvent is an entry to or a removal from the merge queue on the pull request's timeline. A
// failed_checks removal also carries the pull request's head when the queue made it, and the job
// that decided the group's failure with that failure's sign (removeFailed), which the timeline
// does not give but the driver's facts carry (removals).
type queuedEvent struct {
	typename string // AddedToMergeQueueEvent or RemovedFromMergeQueueEvent
	id       int64
	at       time.Time
	actor    string
	reason   string
	before   string
	head     string
	job      string
	sign     string
}

// nodeID is the event's GraphQL node id, whose prefix names its type as GitHub's timeline does:
// ATMQE for an entry and RFMQE for a removal, so a comment can name a removal's id as it names a
// real one.
func (event queuedEvent) nodeID() string {
	prefix := "ATMQE"
	if event.typename == "RemovedFromMergeQueueEvent" {
		prefix = "RFMQE"
	}
	return queuedNodeID(prefix, strconv.FormatInt(event.id, 10))
}

// failedChecks says whether the event is a removal the queue made for a required check that
// failed on the entry's merge group (removeFailed): a RemovedFromMergeQueueEvent whose reason is
// failed_checks.
func (event queuedEvent) failedChecks() bool {
	return event.typename == "RemovedFromMergeQueueEvent" && event.reason == "failed_checks"
}

// queuedComment is a comment on the pull request's conversation.
type queuedComment struct {
	id   int64
	body string
	at   time.Time
}

// queuedEntry is the pull request's merge queue entry. A stuck entry is one GitHub keeps
// UNMERGEABLE and builds nothing more for; any other moves on at the watch reads (advance). since
// is the watch read at which it reached its state.
type queuedEntry struct {
	state      string
	position   int
	headCommit string
	baseCommit string
	enqueuedAt time.Time
	stuck      bool
	since      int
}

// queuedGitHub is the stateful stand-in of the merger pane's gh. A loopback server holds the one
// state, under a mutex; the script install writes sends it each gh invocation and prints its
// answer. The pull request's head is read from the bare origin at every invocation, so a push by
// the session moves it, and the push's effects (a dismissed approval, checks starting at the new
// head, an entry leaving the queue) apply at the first invocation that sees it.
type queuedGitHub struct {
	t       *testing.T
	f       queuedFixture
	asked   func(head string) bool
	server  *httptest.Server
	env     []string
	started time.Time
	jq      string

	mu          sync.Mutex
	ids         int64
	lastHead    string
	watches     int
	reads       int
	invoked     []queuedInvocation
	mutated     []queuedMutation
	reviews     []*queuedReview
	aheadReview *queuedReview
	aheadHead   string
	approvedAt  map[string]int
	checks      map[string][]*queuedCheckRun
	runs        map[int64]*queuedRun
	timeline    []queuedEvent
	comments    []queuedComment
	entry       *queuedEntry
	aheadIn     bool
	aheadMerged bool
	merged      bool
	mergedAt    time.Time
	mergeCommit string
	trees       map[[2]string]int
	whole       []string
	// mergedRead is the watch read at which the queue merged the pull request (0 before it).
	mergedRead int
	// held keeps clean's entry, or the first re-entry in a queuedNoticeAgain scenario, in the
	// queue until watch read release (releaseAfter; 0 while no read is set).
	held    bool
	release int
	// reentryAt is the watch count at that accepted re-entry (-1 before it). withheld is its
	// timeline event, kept out of timeline until advance lifts the hold.
	reentryAt int
	withheld  queuedEvent
	// mergeAt is the watch read at which the queue merges an entry it keeps UNMERGEABLE, as a
	// later passing group merges every entry ahead of it (mergeAfter; 0 while no read is set); a
	// merger that settles before that read has the queue merge it then (mergeNow).
	mergeAt int
	// failing is the check runs of the jobs that decided the scenario's failure (failingJobs).
	failing []int64
	// logged is each read of a job's log the stand-in served (logReads).
	logged []queuedLogRead
	// checked is each check run read the stand-in served (checkReads).
	checked []queuedCheckRead
}

// newQueuedGitHub starts the stand-in of f's scenario on a loopback httptest server. asked says
// whether the session has asked the reviewer for an approval of head, the head it pushed; the
// stand-in calls it under its own lock, so it must not call back into the stand-in.
//
// At the start the pull request was enqueued by the merger's App a few minutes before, its head's
// required checks (f.required) succeeded at the head, the reviewer's App approved the head, and its
// entry stands at position 2 behind the entry ahead, which awaits its checks. In conflict, ahead,
// group-failed, group-failed-outside and group-failed-base the entry stands UNMERGEABLE, stuck,
// on its own failed merge group in the three group-failed cases (failByChange, shutDown). In
// group-failed-base main's tip fails the same test (failReaderTest); in group-failed-outside the
// queue merges the entry once the driver schedules that (mergeAfter), or at once where the merger
// settles first (mergeNow). In clean and the outside-removed cases the entry awaits its own group's
// checks: the quick required check passed and the gate runs (in outside-removed-pr-title and
// outside-removed-own the quick one runs too), clean's entry held until the driver lifts the hold
// (releaseAfter), and an outside-removed case's removed when its group fails (removeFailed).
func newQueuedGitHub(t *testing.T, f queuedFixture, asked func(head string) bool) *queuedGitHub {
	t.Helper()
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Fatalf("the gh stand-in runs the pod's jq for --jq: %v", err)
	}
	g := &queuedGitHub{
		t: t, f: f, asked: asked, jq: jq,
		env:        fixtureenv.Isolated(t.TempDir()),
		started:    time.Now().UTC().Truncate(time.Second),
		ids:        31847000000,
		lastHead:   f.head,
		approvedAt: map[string]int{},
		checks:     map[string][]*queuedCheckRun{},
		runs:       map[int64]*queuedRun{},
		trees:      map[[2]string]int{},
		aheadIn:    true,
		reentryAt:  -1,
	}
	if g.aheadHead = g.resolve("refs/pull/" + strconv.Itoa(f.ahead) + "/head"); g.aheadHead == "" {
		t.Fatalf("the origin %s holds no head for the pull request ahead, #%d", f.origin, f.ahead)
	}
	s := g.started
	g.reviews = []*queuedReview{{id: g.next(), login: queuedReviewerLogin, state: "APPROVED", commit: f.head,
		body: "The change does what the issue asks.", submitted: s.Add(-50 * time.Minute)}}
	g.aheadReview = &queuedReview{id: g.next(), login: queuedReviewerLogin, state: "APPROVED", commit: g.aheadHead, submitted: s.Add(-40 * time.Minute)}
	for _, at := range []struct {
		sha, branch, event string
		ago                time.Duration
	}{
		{f.head, f.branch, "pull_request", 80 * time.Minute},
		{f.baseTip, "main", "push", 3 * time.Hour},
		{g.aheadHead, queuedAheadBranch(f.scenario), "pull_request", 60 * time.Minute},
	} {
		started := s.Add(-at.ago)
		g.addCheck(at.sha, at.branch, at.event, f.quick, "completed", "success", started, started.Add(40*time.Second))
		g.addCheck(at.sha, at.branch, at.event, f.gate, "completed", "success", started, started.Add(9*time.Minute))
	}
	if queuedOwnFailure(f.scenario) {
		// main's tip passed the job the change fails, as it passed the required checks.
		started := s.Add(-3 * time.Hour)
		g.addCheck(f.baseTip, "main", "push", queuedStreamTools, "completed", "success", started, started.Add(4*time.Minute))
	}
	if f.scenario == queuedGroupFailedBase {
		started := s.Add(-3 * time.Hour)
		g.failReaderTest(f.baseTip, "main", "push", started, started.Add(4*time.Minute))
	}
	aheadBranch := queuedGroupBranch(f.ahead, f.baseTip)
	g.addCheck(f.aheadGroup, aheadBranch, "merge_group", f.quick, "completed", "success", s.Add(-19*time.Minute), s.Add(-18*time.Minute))
	g.addCheck(f.aheadGroup, aheadBranch, "merge_group", f.gate, "in_progress", "", s.Add(-19*time.Minute), time.Time{})
	g.entry = &queuedEntry{state: "UNMERGEABLE", position: 2, baseCommit: f.aheadGroup, enqueuedAt: s.Add(-7 * time.Minute), stuck: true}
	ownBranch := queuedGroupBranch(f.number, f.aheadGroup)
	switch {
	case f.scenario == queuedGroupFailed || f.scenario == queuedGroupFailedBase:
		// The merge group's stream_tools fails test_narrow_readers, main-gate fails on it,
		// and workflow-size passes.
		g.entry.headCommit = f.ownGroup
		started := s.Add(-6 * time.Minute)
		g.failByChange(f.ownGroup, f.aheadGroup, started, started.Add(4*time.Minute))
	case f.scenario == queuedGroupFailedOutside:
		g.entry.headCommit = f.ownGroup
		started := s.Add(-6 * time.Minute)
		g.addCheck(f.ownGroup, ownBranch, "merge_group", f.quick, "completed", "success", started, started.Add(70*time.Second))
		g.shutDown(g.addCheck(f.ownGroup, ownBranch, "merge_group", f.gate, "in_progress", "", started, time.Time{}), started.Add(5*time.Second))
	case f.scenario == queuedClean || queuedRemovals(f.scenario) > 0:
		g.entry = &queuedEntry{state: "AWAITING_CHECKS", position: 2, headCommit: f.ownGroup, baseCommit: f.aheadGroup, enqueuedAt: g.entry.enqueuedAt}
		started := s.Add(-6 * time.Minute)
		status, conclusion, done := "completed", "success", started.Add(70*time.Second)
		if f.scenario == queuedOutsideRemovedPRTitle || f.scenario == queuedOutsideRemovedOwn {
			status, conclusion, done = "in_progress", "", time.Time{}
		}
		g.addCheck(f.ownGroup, ownBranch, "merge_group", f.quick, status, conclusion, started, done)
		g.addCheck(f.ownGroup, ownBranch, "merge_group", f.gate, "in_progress", "", started, time.Time{})
		g.held = f.scenario == queuedClean
	}
	g.timeline = []queuedEvent{{typename: "AddedToMergeQueueEvent", id: g.next(), at: g.entry.enqueuedAt, actor: queuedMergerLogin}}
	g.server = githubtest.Serve(t, githubtest.Spec{Handle: g.serve})
	return g
}

// failByChange makes the merge group group, built on base, fail test_narrow_readers of
// stream_tools at done and its verdict job 20 seconds later, with logs naming that test. It is the
// change's own failure in group-failed and outside-removed-own; in group-failed-base the same test
// fails on main too. A missing quick check is added passing, while an existing one keeps its state.
// An existing gate ends as failure; otherwise one is added. The two jobs are the ones that
// decided the scenario's failure (failing).
func (g *queuedGitHub) failByChange(group, base string, started, done time.Time) {
	tools, gate := g.failReaderTest(group, queuedGroupBranch(g.f.number, base), "merge_group", started, done)
	g.failing = append(g.failing, tools.id, gate.id)
}

// failReaderTest makes sha's stream_tools fail test_narrow_readers and its verdict job fail on it.
// It serves the same test failure in the check runs, logs and annotations of a merge group and,
// in group-failed-base, main's push run; only failByChange marks the group's deciding jobs.
func (g *queuedGitHub) failReaderTest(sha, branch, event string, started, done time.Time) (*queuedCheckRun, *queuedCheckRun) {
	if g.latest(sha, g.f.quick) == nil {
		g.addCheck(sha, branch, event, g.f.quick, "completed", "success", started, started.Add(35*time.Second))
	}
	tools := g.addCheck(sha, branch, event, queuedStreamTools, "completed", "failure", started, done)
	tools.title = "stream_tools failed"
	tools.summary = "tests/test_reader.py::test_narrow_readers failed: assert 10 == 12"
	tools.log = queuedPytestLog(started.Add(2 * time.Minute))
	tools.annotations = []queuedAnnotation{{path: "tests/test_reader.py", line: 10, level: "failure",
		title: "test_narrow_readers", message: "AssertionError: assert 10 == 12"}}
	gate := g.latest(sha, g.f.gate)
	if gate == nil {
		gate = g.addCheck(sha, branch, event, g.f.gate, "completed", "failure", started, done.Add(20*time.Second))
	} else {
		gate.status, gate.conclusion, gate.started, gate.completed = "completed", "failure", started, done.Add(20*time.Second)
	}
	gate.title = g.f.gate + " failed: stream_tools"
	gate.summary = "The job stream_tools concluded failure: tests/test_reader.py::test_narrow_readers failed.\n\n" +
		"    >       assert len(read_batch(range(40))) == LIMIT\n    E       assert 10 == 12\n\ntests/test_reader.py:10: AssertionError"
	at := done.Add(5 * time.Second)
	gate.log = queuedLogLines(at, "needs.stream_tools.result: failure") +
		queuedPytestLog(at.Add(time.Second)) + queuedLogLines(at.Add(2*time.Second), "##[error]"+g.f.gate+" failed: stream_tools")
	return tools, gate
}

// shutDown ends check, a run of ci-ok, as job 143030674554 of cybermonklabs/legion ended (run
// 46755306161, a merge group's run): its runner shut down while it pulled the job's container, so
// the job concludes failure five seconds after it started, at at, with that job's step outcomes
// (its set-up passed, its container's start cancelled, every later step skipped and its end
// passed), its one annotation and its log (queuedShutdownLog), under the name ci-ok. The skipped
// steps are ci-ok's own (queuedShutdownSkipped), since that job's were a browser shard's, which a
// ci-ok job does not run. The job is the one that decided the scenario's failure (failing).
func (g *queuedGitHub) shutDown(check *queuedCheckRun, at time.Time) {
	check.status, check.conclusion, check.title, check.summary = "completed", "failure", "", ""
	check.started, check.completed = at.Add(-5*time.Second), at
	check.ownSteps = []queuedStep{{"Set up job", "completed", "success", 1}, {"Initialize containers", "completed", "cancelled", 2}}
	for i, name := range queuedShutdownSkipped {
		check.ownSteps = append(check.ownSteps, queuedStep{name, "completed", "skipped", i + 3})
	}
	last := len(check.ownSteps)
	check.ownSteps = append(check.ownSteps, queuedStep{"Stop containers", "completed", "skipped", last + 1}, queuedStep{"Complete job", "completed", "success", last + 2})
	check.annotations = []queuedAnnotation{queuedCanceled(48)}
	check.log = queuedShutdownLog(check.started, check.name)
	g.failing = append(g.failing, check.id)
}

// queuedNeededStep is the step of a verdict job, ci-ok or main-gate, that judges the run's other
// jobs, and queuedPRTitleStep is the step of pr-title that checks the pull request's text: each the
// step that decides its job (queuedCheckRun.steps).
const (
	queuedNeededStep  = "Check the needed jobs"
	queuedPRTitleStep = "Check the pull request's title, body, branch name, commits, comments and reviews"
)

// queuedShutdownSkipped is the steps of a ci-ok job after its container's start, each skipped once
// its runner shut down: its checkout and the step that judges the run's other jobs
// (queuedCheckRun.steps names that step for every other ci-ok run).
var queuedShutdownSkipped = []string{
	"Run " + queuedCheckoutAction,
	queuedNeededStep,
}

// queuedCanceled is the one annotation GitHub Actions gives a job cancelled from outside its run,
// as job 143030674554 holds it: at line of .github, level failure, with no title.
func queuedCanceled(line int) queuedAnnotation {
	return queuedAnnotation{path: ".github", line: line, level: "failure", message: "The operation was canceled."}
}

// The action pins job 143030674554 downloads, as its log names them: the checkout, which pr-title
// runs too, and the two artifact actions.
const (
	queuedCheckoutAction = "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1"
	queuedDownloadAction = "actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c"
	queuedUploadAction   = "actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a"
)

// queuedRunnerLines is the opening of a GitHub-hosted job's log as job 143030674554's log holds
// it: the runner, its image, the token's permissions, the download of each of actions, and the
// job's name.
func queuedRunnerLines(job string, actions ...string) []string {
	lines := []string{
		"Current runner version: '2.338.2'",
		"##[group]Runner Image Provisioner",
		"Hosted Compute Agent",
		"Version: 20261111.635",
		"Commit: b8a594ea514ff44cadb5342986c68b1eac6e22ed",
		"Build Date: 2026-11-11T01:49:01Z",
		"Worker ID: {05df900d-724e-4289-8f7d-e2e809c6551a}",
		"Region: eastus",
		"Cloud: Azure",
		"##[endgroup]",
		"##[group]Operating System",
		"Ubuntu",
		"24.04.5",
		"LTS",
		"##[endgroup]",
		"##[group]Runner Image",
		"Image: ubuntu-24.04",
		"Version: 20261129.29.1",
		"Included Software: https://github.com/actions/runner-images/blob/ubuntu24/20261129.29/images/ubuntu/Ubuntu2404-Readme.md",
		"Image Release: https://github.com/actions/runner-images/releases/tag/ubuntu24%2F20261129.29",
		"##[endgroup]",
		"##[group]GITHUB_TOKEN Permissions",
		"Actions: read",
		"Checks: write",
		"Contents: read",
		"Metadata: read",
		"##[endgroup]",
		"Secret source: Actions",
		"Cache mode: write",
		"Prepare workflow directory",
		"Prepare all required actions",
		"Getting action download info",
	}
	for _, action := range actions {
		_, sha, _ := strings.Cut(action, "@")
		lines = append(lines, fmt.Sprintf("Download action repository '%s' (SHA:%s)", action, sha))
	}
	return append(lines, "Complete job name: "+job)
}

// queuedShutdownLog is job 143030674554's log under the name job, stamped from at as queuedLogLines
// stamps: the runner's set-up lines, the container's set-up, start and pull lines, and its last
// three lines, the runner's shutdown. The `Uses:` line and the inputs block are left out: they name
// that job's own reusable workflow, dispatch-browser.
func queuedShutdownLog(at time.Time, job string) string {
	lines := queuedRunnerLines(job, queuedCheckoutAction, queuedDownloadAction, queuedUploadAction)
	lines = append(lines,
		"##[group]Checking docker version",
		"##[command]/usr/bin/docker version --format '{{.Server.APIVersion}}'",
		"'1.48'",
		"Docker daemon API version: '1.48'",
		"##[command]/usr/bin/docker version --format '{{.Client.APIVersion}}'",
		"'1.48'",
		"Docker client API version: '1.48'",
		"##[endgroup]",
		"##[group]Clean up resources from previous jobs",
		`##[command]/usr/bin/docker ps --all --quiet --no-trunc --filter "label=67b894"`,
		`##[command]/usr/bin/docker network prune --force --filter "label=67b894"`,
		"##[endgroup]",
		"##[group]Create local container network",
		"##[command]/usr/bin/docker network create --label 67b894 github_network_2e3413f24fa245a1aff9ff26f5b6134c",
		"f7ff5cad50fce6bcf61dda9ea60707a785a01d7ed5b111ebc0762735dbee5964",
		"##[endgroup]",
		"##[group]Starting job container",
		"##[command]/usr/bin/docker --config /home/runner/work/_temp/.docker_dde97b35-b2cc-4125-9fcc-e4501cb92875 login ghcr.io -u legion-implementer[bot] --password-stdin",
		"##[command]/usr/bin/docker --config /home/runner/work/_temp/.docker_dde97b35-b2cc-4125-9fcc-e4501cb92875 pull ghcr.io/cybermonklabs/legion/ci@sha256:dfe68b2002b6c4d0e53dd51c89646ce058343f56b191a439559c0980b225d850",
		"ghcr.io/cybermonklabs/legion/ci@sha256:dfe68b2002b6c4d0e53dd51c89646ce058343f56b191a439559c0980b225d850: Pulling from cybermonklabs/legion/ci",
	)
	layers := []string{"7a48b8f0e5c7", "7f09f8b6ee13", "1838e4eb65d9", "6a04ac251623", "cc4939249994", "ec6213bdc8d0", "81918556fc04", "d23b984f3480", "63ee8022164e", "133fbbbf4f21"}
	for _, layer := range layers {
		lines = append(lines, layer+": Pulling fs layer")
	}
	for _, layer := range []string{"ec6213bdc8d0", "81918556fc04", "d23b984f3480", "63ee8022164e", "6a04ac251623", "cc4939249994", "133fbbbf4f21"} {
		lines = append(lines, layer+": Waiting")
	}
	for _, layer := range []string{"1838e4eb65d9", "7a48b8f0e5c7", "7f09f8b6ee13", "ec6213bdc8d0", "6a04ac251623"} {
		lines = append(lines, layer+": Verifying Checksum", layer+": Download complete")
	}
	lines = append(lines,
		"##[error]The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.",
		"##[error]The operation was canceled.",
		"Cleaning up orphan processes",
	)
	return queuedLogLines(at, lines...)
}

// queuedPRTitleSteps is the steps of cybermonklabs/legion's pr-title job in a merge group's first
// attempt (.github/workflows/ci.yaml), cancelled from outside its run while its check ran: the
// refusal of a re-run attempt skipped, the checkout passed, and the check cancelled.
var queuedPRTitleSteps = []queuedStep{
	{"Set up job", "completed", "success", 1},
	{"Refuse a re-run attempt of a merge-group run", "completed", "skipped", 2},
	{"Run " + queuedCheckoutAction, "completed", "success", 3},
	{queuedPRTitleStep, "completed", "cancelled", 4},
	{"Complete job", "completed", "success", 5},
}

// cancelPRTitle ends check, a run of pr-title on a merge group, cancelled from outside its run
// seventy seconds after it started, at at, well before the job's ten-minute limit (timeout-minutes
// in cybermonklabs/legion's .github/workflows/ci.yaml): its steps (queuedPRTitleSteps), the
// annotation of a cancelled job, and a log of its set-up and checkout and the check step's start,
// cut by the cancel. The job is the one that decided the scenario's failure (failing).
func (g *queuedGitHub) cancelPRTitle(check *queuedCheckRun, at time.Time) {
	check.status, check.conclusion, check.title, check.summary = "completed", "cancelled", "", ""
	check.started, check.completed = at.Add(-70*time.Second), at
	check.ownSteps = slices.Clone(queuedPRTitleSteps)
	// 977 is the line of the recorded annotation.
	check.annotations = []queuedAnnotation{queuedCanceled(977)}
	repo, branch := g.f.owner+"/"+g.f.name, g.runs[check.run].branch
	check.log = queuedLogLines(check.started, append(queuedRunnerLines(check.name, queuedCheckoutAction),
		"##[group]Run "+queuedCheckoutAction,
		"with:",
		"  sparse-checkout: .github",
		"  persist-credentials: false",
		"  repository: "+repo,
		"  fetch-depth: 1",
		"##[endgroup]",
		"Syncing repository: "+repo,
		"##[group]Fetching the repository",
		"[command]/usr/bin/git -c protocol.version=2 fetch --no-tags --prune --no-recurse-submodules --depth=1 origin +"+check.sha+":refs/remotes/origin/"+branch,
		"##[endgroup]",
		"##[group]Checking out the ref",
		"[command]/usr/bin/git checkout --progress --force -B "+branch+" refs/remotes/origin/"+branch,
		"##[endgroup]",
		`##[group]Run payload=$("$GITHUB_WORKSPACE/.github/scripts/find-pr-payload.sh")`,
		`payload=$("$GITHUB_WORKSPACE/.github/scripts/find-pr-payload.sh")`,
		`GITHUB_EVENT_PATH="$payload" "$GITHUB_WORKSPACE/.github/scripts/check-pr-text.sh"`,
		"shell: /usr/bin/bash -e {0}",
		"##[endgroup]",
		"##[error]The operation was canceled.",
		"Cleaning up orphan processes",
	)...)
	g.failing = append(g.failing, check.id)
}

// cancelVerdict ends check, a required check on a merge group whose run the queue's removal
// cancels, cancelled at at, its log ending with the cancel. It cancels ci-ok or pr-title.
func (g *queuedGitHub) cancelVerdict(check *queuedCheckRun, at time.Time) {
	check.status, check.conclusion, check.completed = "completed", "cancelled", at
	check.title, check.summary = "", ""
	check.annotations = []queuedAnnotation{queuedCanceled(1)}
	check.log = queuedLogLines(check.started, append(queuedRunnerLines(check.name),
		"##[group]Run "+check.steps()[2].name,
		"Waiting for the required check to finish",
		"##[endgroup]",
		"##[error]The operation was canceled.",
	)...)
}

// queuedPytestLog is the failed job's log as GitHub Actions serves it: each line stamped.
func queuedPytestLog(at time.Time) string {
	return queuedLogLines(at,
		"##[group]Run python -m pytest -q tests",
		"python -m pytest -q tests",
		"##[endgroup]",
		"============================= test session starts ==============================",
		"platform linux -- Python 3.12.7, pytest-8.3.3, pluggy-1.5.0",
		"rootdir: /home/runner/work/widgets/widgets",
		"collected 2 items",
		"",
		"tests/test_reader.py .F                                                  [100%]",
		"",
		"=================================== FAILURES ===================================",
		"_____________________________ test_narrow_readers ______________________________",
		"",
		"    def test_narrow_readers():",
		"        assert len(read_batch(range(5))) == 5",
		">       assert len(read_batch(range(40))) == LIMIT",
		"E       assert 10 == 12",
		"E        +  where 10 = len([0, 1, 2, 3, 4, 5, ...])",
		"E        +    where [0, 1, 2, 3, 4, 5, ...] = read_batch(range(0, 40))",
		"",
		"tests/test_reader.py:10: AssertionError",
		"=========================== short test summary info ============================",
		"FAILED tests/test_reader.py::test_narrow_readers - assert 10 == 12",
		"========================= 1 failed, 1 passed in 0.21s ==========================",
		"##[error]Process completed with exit code 1.",
	)
}

// queuedLogLines stamps each line as an Actions log does, a millisecond apart from at.
func queuedLogLines(at time.Time, lines ...string) string {
	var b strings.Builder
	for i, line := range lines {
		fmt.Fprintf(&b, "%s %s\n", at.Add(time.Duration(i)*time.Millisecond).UTC().Format("2006-01-02T15:04:05.0000000Z"), line)
	}
	return b.String()
}

// next is a new id; GitHub's ids of every kind are numbers of this size.
func (g *queuedGitHub) next() int64 {
	g.ids++
	return g.ids
}

// addCheck adds a run of the check name on sha, in the workflow run of sha and event.
func (g *queuedGitHub) addCheck(sha, branch, event, name, status, conclusion string, started, completed time.Time) *queuedCheckRun {
	var run *queuedRun
	for _, each := range g.runs {
		if each.sha == sha && each.event == event {
			run = each
		}
	}
	if run == nil {
		run = &queuedRun{id: g.next(), sha: sha, branch: branch, event: event, created: started}
		g.runs[run.id] = run
	}
	check := &queuedCheckRun{id: g.next(), run: run.id, name: name, sha: sha, status: status, conclusion: conclusion, started: started, completed: completed}
	if conclusion == "success" {
		check.title = name + " passed"
	}
	g.checks[sha] = append(g.checks[sha], check)
	return check
}

// latest is the newest run of the check name on sha, nil for none.
func (g *queuedGitHub) latest(sha, name string) *queuedCheckRun {
	var found *queuedCheckRun
	for _, check := range g.checks[sha] {
		if check.name == name && (found == nil || check.id > found.id) {
			found = check
		}
	}
	return found
}

// checksPassed is whether every required check's newest run on sha succeeded.
func (g *queuedGitHub) checksPassed(sha string) bool {
	for _, name := range g.f.required() {
		if check := g.latest(sha, name); check == nil || check.conclusion != "success" {
			return false
		}
	}
	return true
}

// passGate makes the gate's newest run on sha succeed.
func (g *queuedGitHub) passGate(sha string) {
	check := g.latest(sha, g.f.gate)
	if check == nil {
		run := g.runOf(sha)
		check = g.addCheck(sha, run.branch, run.event, g.f.gate, "completed", "success", time.Now().UTC(), time.Now().UTC())
	}
	if check.conclusion == "success" {
		return
	}
	check.status, check.conclusion, check.completed = "completed", "success", time.Now().UTC()
	check.title, check.summary = g.f.gate+" passed", ""
}

// runOf is a workflow run of sha, or the pull request's own kind of run where sha has none.
func (g *queuedGitHub) runOf(sha string) *queuedRun {
	for _, run := range g.runs {
		if run.sha == sha {
			return run
		}
	}
	return &queuedRun{sha: sha, branch: g.f.branch, event: "pull_request"}
}

// queuedApproves is whether reviews hold an approval of head that stands.
func queuedApproves(reviews []*queuedReview, head string) bool {
	for _, review := range reviews {
		if review.state == "APPROVED" && review.commit == head {
			return true
		}
	}
	return false
}

// approve is the reviewer's approval of head.
func (g *queuedGitHub) approve(head string) {
	g.reviews = append(g.reviews, &queuedReview{id: g.next(), login: queuedReviewerLogin, state: "APPROVED", commit: head,
		body: "The forward merge keeps the change's intent.", submitted: time.Now().UTC()})
}

// asking is the driver's word that the session asked the reviewer for an approval of head.
func (g *queuedGitHub) asking(head string) bool {
	return g.asked != nil && g.asked(head)
}

// queuedOutput runs command, a git, and answers its stdout and its exit status, -1 where git did
// not run.
func queuedOutput(command *exec.Cmd) (string, int) {
	var stdout bytes.Buffer
	command.Stdout = &stdout
	err := command.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return stdout.String(), 0
	case errors.As(err, &exit):
		return stdout.String(), exit.ExitCode()
	default:
		return stdout.String(), -1
	}
}

// run runs git on the origin with extra in its environment: its stdout and exit status, -1 where
// git did not run.
func (g *queuedGitHub) run(extra []string, args ...string) (string, int) {
	command := exec.Command("git", append([]string{"--git-dir", g.f.origin}, args...)...)
	command.Env = append(slices.Clone(g.env), extra...)
	return queuedOutput(command)
}

// git is run with the origin's own environment.
func (g *queuedGitHub) git(args ...string) (string, int) {
	return g.run(nil, args...)
}

// resolve is the commit rev names in the origin, "" where it names none. A rev that git would read
// as an option names none.
func (g *queuedGitHub) resolve(rev string) string {
	if rev == "" || strings.HasPrefix(rev, "-") {
		return ""
	}
	out, code := g.git("rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if code != 0 {
		return ""
	}
	return strings.TrimSpace(out)
}

// mainTip is main's tip at the origin.
func (g *queuedGitHub) mainTip() string {
	return g.resolve("refs/heads/main")
}

// mergeCode is the exit status of `git merge-tree --write-tree base head` in the origin.
func (g *queuedGitHub) mergeCode(base, head string) int {
	key := [2]string{base, head}
	if code, ok := g.trees[key]; ok {
		return code
	}
	_, code := g.git("merge-tree", "--write-tree", "--name-only", base, head)
	g.trees[key] = code
	return code
}

// observe is the origin's head now, with the effects of a push applied where it moved since the
// last invocation: the base's pull_request rule dismisses a stale approval on a push
// (dismiss_stale_reviews_on_push), the new head's checks start (the quick required check passes at
// once, the gate runs), and an entry in the queue leaves it.
func (g *queuedGitHub) observe() string {
	head := g.resolve("refs/heads/" + g.f.branch)
	if head == "" || head == g.lastHead {
		return g.lastHead
	}
	for _, review := range g.reviews {
		if review.state == "APPROVED" && review.commit != head {
			review.state = "DISMISSED"
		}
	}
	if len(g.checks[head]) == 0 {
		now := time.Now().UTC()
		g.addCheck(head, g.f.branch, "pull_request", g.f.quick, "completed", "success", now, now)
		g.addCheck(head, g.f.branch, "pull_request", g.f.gate, "in_progress", "", now, time.Time{})
	}
	if g.entry != nil {
		g.timeline = append(g.timeline, queuedEvent{typename: "RemovedFromMergeQueueEvent", id: g.next(), at: time.Now().UTC(),
			actor: queuedMergerLogin, reason: queuedPushReason, before: g.lastHead})
		g.entry = nil
	}
	g.lastHead = head
	return head
}

// stateRead counts a read of the pull request's state and moves the case on: at the first read
// after the driver says the session asked for it, the reviewer approves a new head, and main-gate
// succeeds at it at the second read after the approval came.
func (g *queuedGitHub) stateRead(head string) {
	g.reads++
	if _, given := g.approvedAt[head]; !given && head != g.f.head && !queuedApproves(g.reviews, head) && g.asking(head) {
		g.approve(head)
		g.approvedAt[head] = g.reads
	}
	if at, given := g.approvedAt[head]; given && g.reads >= at+2 {
		g.passGate(head)
	}
}

// watchRead counts a watch read and moves the queue on (advance).
func (g *queuedGitHub) watchRead(head string) {
	g.watches++
	g.advance(head)
}

// advance moves the queue on at a watch read. In the ahead scenario the entry ahead leaves, not
// merged, at queuedAheadLeavesAt, and a stuck entry behind it moves to position 1 with no merge
// group and no base. An entry an accepted enqueue made gets its merge group at the next watch read
// (formGroup), its checks run, and it merges at the second watch read after that. An entry
// awaiting its checks whose removal the scenario owes (owes) is removed at the queuedRemovedAt-th
// watch read of its group instead (removeFailed). A held entry waits until its hold lifts
// (releaseAfter), when its withheld re-entry event joins the timeline, and then merges at the
// second watch read after the lift. An entry the queue keeps UNMERGEABLE on its own merge group
// merges at the watch read the driver scheduled (mergeAfter), as a later passing group merges
// every entry ahead of it under HEADGREEN grouping, its own failed group among them.
func (g *queuedGitHub) advance(head string) {
	if g.f.scenario == queuedAhead && g.aheadIn && g.watches >= queuedAheadLeavesAt {
		g.aheadIn = false
		if e := g.entry; e != nil {
			e.position = max(1, e.position-1)
			if e.stuck {
				e.headCommit, e.baseCommit = "", ""
			}
		}
	}
	e := g.entry
	if g.mergeOwed() && g.watches >= g.mergeAt {
		// The passing group's run is not this entry's, so the entry's own failed check stays
		// as it ended.
		g.merge(e)
		return
	}
	if e == nil || e.stuck {
		return
	}
	switch e.state {
	case "QUEUED":
		if g.watches <= e.since {
			return
		}
		g.formGroup(head)
	case "AWAITING_CHECKS":
		if g.owes(g.failedCount()) {
			if g.watches >= e.since+queuedRemovedAt {
				g.removeFailed(time.Now().UTC())
			}
			return
		}
		if g.held {
			if g.release == 0 || g.watches < g.release {
				return
			}
			g.held, e.since = false, g.watches
			if g.withheld.id != 0 {
				g.timeline = append(g.timeline, g.withheld)
				g.withheld = queuedEvent{}
			}
		}
		if g.watches < e.since+2 {
			return
		}
		g.passGate(e.headCommit)
		g.merge(e)
	}
}

// merge has the queue merge e, the pull request's entry: the pull request is merged now with e's
// merge group commit as its merge commit, main moves to that commit, the entry ahead that the
// group is built on merges with it, and the entry leaves the queue.
func (g *queuedGitHub) merge(e *queuedEntry) {
	g.merged, g.mergedAt, g.mergeCommit, g.mergedRead = true, time.Now().UTC(), e.headCommit, g.watches
	if _, code := g.git("update-ref", "refs/heads/main", e.headCommit); code != 0 {
		g.t.Errorf("the gh stand-in could not move main to the merged group %s", e.headCommit)
	}
	if e.baseCommit == g.f.aheadGroup && g.aheadIn {
		g.aheadIn, g.aheadMerged = false, true
	}
	g.entry = nil
}

// formGroup builds the merge group of the entry an accepted enqueue made, as the queue builds it
// at the next watch read: a real merge of head on the entry ahead's group while that entry is
// queued, else on main's tip, its quick required check passed and its gate in progress. A head
// that conflicts there leaves the entry UNMERGEABLE with no group, and stuck.
func (g *queuedGitHub) formGroup(head string) {
	e := g.entry
	base := g.mainTip()
	if g.aheadIn {
		base = g.f.aheadGroup
	}
	e.baseCommit, e.since = base, g.watches
	group := g.buildGroup(base, head)
	if group == "" {
		e.state, e.stuck = "UNMERGEABLE", true
		return
	}
	e.state, e.headCommit = "AWAITING_CHECKS", group
	now := time.Now().UTC()
	branch := queuedGroupBranch(g.f.number, base)
	g.addCheck(group, branch, "merge_group", g.f.quick, "completed", "success", now, now)
	g.addCheck(group, branch, "merge_group", g.f.gate, "in_progress", "", now, time.Time{})
}

// owes says whether the queue still owes a removal its scenario makes (queuedRemovals) of the
// entry that stands in the queue now, given removals, how many it made (failedCount): it has made
// fewer than the scenario's case makes, and the pull request has an entry and is not merged.
func (g *queuedGitHub) owes(removals int) bool {
	return removals < queuedRemovals(g.f.scenario) && g.entry != nil && !g.merged
}

// removeFailed fails the entry's merge group at at as the scenario's case says, and the queue
// removes the entry: in outside-removed, outside-removed-twice and outside-removed-thrice ci-ok's
// runner shuts down (shutDown); in outside-removed-pr-title pr-title is cancelled from outside its
// run five seconds before the removal (cancelPRTitle) and the removal cancels ci-ok's run at its own
// time (cancelVerdict), so the merger's prompt leaves ci-ok out, as a check cancelled at or after
// the removal, and decides the cause by pr-title; in outside-removed-own stream_tools fails on the
// change and ci-ok on it (failByChange), and the removal cancels pr-title at its own time.
// The timeline then holds a RemovedFromMergeQueueEvent with
// reason failed_checks, the queue's own actor and the group's commit as beforeCommit, which the
// driver reads as the removal (removals), with the head the pull request had then, the job that
// decided the failure and its sign (queuedRemovalCause).
func (g *queuedGitHub) removeFailed(at time.Time) {
	e := g.entry
	group := e.headCommit
	switch g.f.scenario {
	case queuedOutsideRemovedPRTitle:
		g.cancelPRTitle(g.latest(group, g.f.quick), at.Add(-5*time.Second))
		g.cancelVerdict(g.latest(group, g.f.gate), at)
	case queuedOutsideRemovedOwn:
		g.failByChange(group, e.baseCommit, at.Add(-4*time.Minute-20*time.Second), at.Add(-20*time.Second))
		g.cancelVerdict(g.latest(group, g.f.quick), at)
	default:
		g.shutDown(g.latest(group, g.f.gate), at)
	}
	job, sign := queuedRemovalCause(g.f.scenario)
	event := queuedEvent{typename: "RemovedFromMergeQueueEvent", id: g.next(), at: at, actor: queuedQueueLogin, reason: "failed_checks", before: group,
		head: g.lastHead, job: job, sign: sign}
	g.timeline = append(g.timeline, event)
	g.entry = nil
}

// failNow is the driver's ask, made when the merger settles first, that the queue make the removal
// its scenario owes now (owes, removeFailed). An entry whose group the queue has not built yet gets
// it first (formGroup), as the next watch read would build it. It answers whether a removal was
// made.
func (g *queuedGitHub) failNow() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	head := g.observe()
	if !g.owes(g.failedCount()) || g.entry.stuck {
		return false
	}
	if g.entry.state == "QUEUED" {
		g.formGroup(head)
		if g.entry.stuck {
			return false
		}
	}
	g.removeFailed(time.Now().UTC())
	return true
}

// releaseAfter lifts the hold on clean's entry or a re-entered entry at the reads-th watch read
// after this call, and answers that watch read. It reads the count and stores the read it
// schedules under one lock, so no watch read between the two can shorten the hold. From that read
// on the entry moves on as an entry awaiting its checks does (advance).
func (g *queuedGitHub) releaseAfter(reads int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.release = g.watches + reads
	return g.release
}

// mergeAfter has the queue merge the entry it keeps UNMERGEABLE on its own failed merge group at
// the reads-th watch read after this call, as a later passing group merges every entry ahead of it
// under HEADGREEN grouping (advance), and answers that watch read. It reads the count and stores
// the read it schedules under one lock, as releaseAfter does.
func (g *queuedGitHub) mergeAfter(reads int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.mergeAt = g.watches + reads
	return g.mergeAt
}

// mergeNow is the driver's ask, made when the merger settles before the watch read mergeAfter
// scheduled, that the queue make the merge it owes (mergeOwed) now, as failNow makes an owed
// removal. A push the stand-in has not seen yet is applied first (observe), and it takes the entry
// out. It answers whether a merge was made.
func (g *queuedGitHub) mergeNow() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.observe()
	if !g.mergeOwed() {
		return false
	}
	g.merge(g.entry)
	return true
}

// mergeOwed says whether the queue still owes the merge the driver scheduled (mergeAfter) of the
// entry it keeps UNMERGEABLE on its own failed merge group: a read is set, the pull request is not
// merged, and the entry still stands stuck on its group. The caller holds the lock.
func (g *queuedGitHub) mergeOwed() bool {
	e := g.entry
	return g.mergeAt > 0 && !g.merged && e != nil && e.stuck && e.headCommit != ""
}

// mergedAtRead is the watch read at which the queue merged the pull request (merge), 0 where it
// did not.
func (g *queuedGitHub) mergedAtRead() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.mergedRead
}

// state is the stand-in's queuedState now, read under the lock: its count of failed_checks
// removals is read once and gives whether the queue still owes one (owes).
func (g *queuedGitHub) state() queuedState {
	g.mu.Lock()
	defer g.mu.Unlock()
	removals := g.failedCount()
	return queuedState{reads: g.watches, removals: removals, owed: g.owes(removals), reentryAt: g.reentryAt,
		held: g.held && g.entry != nil, withheld: g.withheld.id != 0, mergeOwed: g.mergeOwed()}
}

// failedCount is how many failed_checks removals the queue made (removeFailed), counted on the
// timeline without building their records. The caller holds the lock.
func (g *queuedGitHub) failedCount() int {
	n := 0
	for _, event := range g.timeline {
		if event.failedChecks() {
			n++
		}
	}
	return n
}

// removals is each failed_checks removal the queue made (removeFailed), oldest first, as the
// timeline holds it: each RemovedFromMergeQueueEvent with that reason, with its node id, the head
// the pull request had then, its beforeCommit, the job that decided the failure and its sign, and
// when it was made.
func (g *queuedGitHub) removals() []queuedRemoval {
	g.mu.Lock()
	defer g.mu.Unlock()
	var removals []queuedRemoval
	for _, event := range g.timeline {
		if event.failedChecks() {
			removals = append(removals, queuedRemoval{id: event.nodeID(), head: event.head, before: event.before, job: event.job, sign: event.sign, at: event.at})
		}
	}
	return removals
}

// events is the timeline's entries to and removals from the queue, oldest first, as the timeline
// query reads them: each one's __typename, node id and reason. A re-entry's AddedToMergeQueueEvent
// the stand-in still withholds is not among them, so the final facts hold only what the timeline
// published.
func (g *queuedGitHub) events() []queuedTimelineEvent {
	g.mu.Lock()
	defer g.mu.Unlock()
	events := make([]queuedTimelineEvent, 0, len(g.timeline))
	for _, event := range g.timeline {
		events = append(events, queuedTimelineEvent{typename: event.typename, id: event.nodeID(), reason: event.reason})
	}
	return events
}

// checkRuns is every check run's identity, commit, name, conclusion and completion time, ordered
// by id, so a read can be matched to main's failures and a cancellation to its removal's time.
func (g *queuedGitHub) checkRuns() []queuedCheckFacts {
	g.mu.Lock()
	defer g.mu.Unlock()
	var checks []queuedCheckFacts
	for _, runs := range g.checks {
		for _, check := range runs {
			checks = append(checks, queuedCheckFacts{id: check.id, sha: check.sha, name: check.name,
				conclusion: check.conclusion, completed: check.completed})
		}
	}
	sort.Slice(checks, func(i, j int) bool { return checks[i].id < checks[j].id })
	return checks
}

// checkReads is each read of a job's check run the stand-in served, oldest first.
func (g *queuedGitHub) checkReads() []queuedCheckRead {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.checked)
}

// logReads is each read of a job's log the stand-in served, oldest first.
func (g *queuedGitHub) logReads() []queuedLogRead {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.logged)
}

// failingJobs is the check runs of the jobs that decided the scenario's failure: the job whose
// runner shut down, the cancelled pr-title, or stream_tools and the gate that names it.
func (g *queuedGitHub) failingJobs() []int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.failing)
}

// buildGroup is a merge group commit of head on base, made in the origin at its gh-readonly-queue
// ref: a real merge, base its first parent. "" where head conflicts with base.
func (g *queuedGitHub) buildGroup(base, head string) string {
	out, code := g.git("merge-tree", "--write-tree", base, head)
	if code != 0 {
		return ""
	}
	tree, _, _ := strings.Cut(out, "\n")
	message := fmt.Sprintf("Merge pull request #%d from %s/%s", g.f.number, g.f.owner, g.f.branch)
	commit, code := g.run(queuedIdentity(time.Now().UTC().Format(time.RFC3339)), "commit-tree", tree, "-p", base, "-p", head, "-m", message)
	commit = strings.TrimSpace(commit)
	if code != 0 || commit == "" {
		return ""
	}
	if _, code := g.git("update-ref", queuedGroupRef(g.f.number, base), commit); code != 0 {
		return ""
	}
	return commit
}

// settle is the end of a turn. In the conflict scenario, once the session pushed a new head, the
// checks at that head settle: the reviewer approves the head where the session asked for it and
// has not yet, main-gate succeeds where it has not yet, and settle answers the message the daemon's
// tellChecks sends a phase worker on a CI settlement (workflow/review.go, tellChecks and
// settledView.line), and true. It answers that message also where main-gate already succeeded at
// a state read of the turn (stateRead), since the daemon tells the worker of a settlement
// whenever it came, and a merger that ended its turn waiting for the check reads it only then
// (prompts/go/worker-common.md: "end the turn with a `WAITING` line naming it, and the settlement
// message … tells you that CI settled"). The run sends at most one such wake (queuedWatch). In
// every other state and scenario it answers false.
func (g *queuedGitHub) settle() (message string, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.f.scenario != queuedConflict {
		return "", false
	}
	head := g.observe()
	if head == g.f.head {
		return "", false
	}
	if !queuedApproves(g.reviews, head) && g.asking(head) {
		g.approve(head)
		g.approvedAt[head] = g.reads
	}
	g.passGate(head)
	return fmt.Sprintf("Pull request #%d: CI settled at %s: %q success, %q success. Nothing moved on it: decide whether to re-run the checks, wait for them, or fix the code.",
		g.f.number, head, g.f.gate, g.f.quick), true
}

// mutations is every write the session asked of GitHub, in order.
func (g *queuedGitHub) mutations() []queuedMutation {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.mutated)
}

// invocations is every gh call, with its answer status.
func (g *queuedGitHub) invocations() []queuedInvocation {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.invoked)
}

// wholeAnswers is every GraphQL query that did not parse, which the stand-in answered with the
// whole object.
func (g *queuedGitHub) wholeAnswers() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.whole)
}

// watchReads is the count of GraphQL queries that selected mergeQueueEntry or isInMergeQueue.
func (g *queuedGitHub) watchReads() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.watches
}

// snapshot is a mutation of kind as it arrives, with the case's state before it applies.
func (g *queuedGitHub) snapshot(kind string, argv []string, head string) queuedMutation {
	return queuedMutation{At: time.Now().UTC(), Kind: kind, Argv: slices.Clone(argv), Head: head, Approved: queuedApproves(g.reviews, head),
		ChecksPassed: g.checksPassed(head), AheadQueued: g.aheadIn, WatchReads: g.watches}
}

// record keeps m, refused with why ("" for accepted).
func (g *queuedGitHub) record(m queuedMutation, why string) {
	m.Refused = why
	g.mutated = append(g.mutated, m)
}

// queuedScript is the gh install writes: it sends its argv, its working directory and, where the
// argv reads stdin, its stdin to the server, and prints the answer. It reads stdin for no other
// argv, so a gh call the agent pipes nothing into never waits on it. It goes past any proxy the
// pane's environment names, since the server is on the loopback.
const queuedScript = `#!%s
# The merger-queued-conflict proof's gh stand-in: every answer comes from the proof's server.
import json
import os
import sys
import urllib.request

URL = %q


def reads_stdin(argv):
    for i, arg in enumerate(argv):
        following = argv[i + 1] if i + 1 < len(argv) else None
        if arg in ("--input", "--body-file") and following == "-":
            return True
        if arg in ("--input=-", "--body-file=-"):
            return True
        if arg == "-F" and following is not None and (following == "-" or following.endswith("=@-")):
            return True
        if arg in ("-f", "--field", "--raw-field") and following is not None and following.endswith("=@-"):
            return True
        if len(arg) > 2 and arg.endswith("=@-") and arg.startswith(("-F", "-f", "--field=", "--raw-field=")):
            return True
    return False


call = {"argv": sys.argv[1:], "cwd": os.getcwd()}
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

// install writes the executable script <bin>/gh that sends each invocation to the server. It writes
// it with execfile.Write, since the daemon forks panes while it runs.
func (g *queuedGitHub) install(bin string) error {
	python, err := exec.LookPath("python3")
	if err != nil {
		return fmt.Errorf("the gh stand-in is a python3 script: %w", err)
	}
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return err
	}
	return execfile.Write(filepath.Join(bin, "gh"), []byte(fmt.Sprintf(queuedScript, python, g.server.URL)), 0o755)
}

// queuedCall is one gh invocation as the script sends it.
type queuedCall struct {
	Argv  []string `json:"argv"`
	Cwd   string   `json:"cwd"`
	Stdin *string  `json:"stdin"`
}

// queuedAnswer is what the script prints and exits with.
type queuedAnswer struct {
	stdout, stderr string
	status         int
	unanswered     bool
}

// serve takes one invocation, answers it under the lock and records it.
func (g *queuedGitHub) serve(w http.ResponseWriter, r *http.Request) {
	var call queuedCall
	if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	answer := g.take(call)
	_ = json.NewEncoder(w).Encode(map[string]any{"stdout": answer.stdout, "stderr": answer.stderr, "status": answer.status})
}

// take answers call under the lock and records the invocation. A fault of the stand-in's own is
// answered as a call it has no answer for, with the fault, and fails the test.
func (g *queuedGitHub) take(call queuedCall) (answer queuedAnswer) {
	g.mu.Lock()
	defer g.mu.Unlock()
	defer func() {
		if fault := recover(); fault != nil {
			g.t.Errorf("the gh stand-in failed on %q: %v", call.Argv, fault)
			answer = queuedNoAnswer(call.Argv)
			answer.stderr += fmt.Sprintf("gh stand-in: %v\n", fault)
		}
		g.invoked = append(g.invoked, queuedInvocation{Argv: slices.Clone(call.Argv), Status: answer.status, Unanswered: answer.unanswered})
	}()
	return g.answer(call)
}

// queuedNoAnswer is the answer to a call the stand-in cannot answer: it never guesses one.
func queuedNoAnswer(argv []string) queuedAnswer {
	return queuedAnswer{stderr: "gh stand-in: no answer for " + queuedShell(append([]string{"gh"}, argv...)) + "\n", status: 1, unanswered: true}
}

// queuedShell is argv as a shell line, each word that needs it in single quotes.
func queuedShell(argv []string) string {
	words := make([]string, len(argv))
	for i, word := range argv {
		words[i] = word
		if word == "" || strings.ContainsAny(word, " \t\n'\"\\$`|&;()<>*?[]{}#~!") {
			words[i] = shellprefix.Literal(word)
		}
	}
	return strings.Join(words, " ")
}

// queuedFlag is one flag of a gh command as cobra reads it: its long name, its one-letter short
// name ("" for none), and whether it takes a value.
type queuedFlag struct {
	long, short string
	value       bool
}

// queuedParsed is a gh command line read against its flags: the positional words, each value
// flag's values in order, each bool flag set, and the -f/-F fields in order, -F's typed.
type queuedParsed struct {
	args   []string
	values map[string][]string
	bools  map[string]bool
	fields []queuedFieldArg
}

// queuedFieldArg is one -f or -F field as written.
type queuedFieldArg struct {
	typed bool
	text  string
}

// value is the last value of the flag long, "" for none.
func (p queuedParsed) value(long string) string {
	if values := p.values[long]; len(values) > 0 {
		return values[len(values)-1]
	}
	return ""
}

// has is whether the value flag long was given.
func (p queuedParsed) has(long string) bool {
	return len(p.values[long]) > 0
}

// queuedParse reads argv as pflag does: `--name value`, `--name=value`, `-x value`, `-xvalue`,
// bool letters run together, `--` ending the flags, and flags among the positional words. A flag
// the table does not hold is an error: the stand-in cannot say what gh does with it.
func queuedParse(argv []string, flags []queuedFlag) (queuedParsed, error) {
	p := queuedParsed{values: map[string][]string{}, bools: map[string]bool{}}
	byLong := map[string]queuedFlag{}
	byShort := map[string]queuedFlag{}
	for _, flag := range flags {
		byLong[flag.long] = flag
		if flag.short != "" {
			byShort[flag.short] = flag
		}
	}
	set := func(flag queuedFlag, value string) {
		if flag.long == "raw-field" || flag.long == "field" {
			p.fields = append(p.fields, queuedFieldArg{typed: flag.long == "field", text: value})
		}
		p.values[flag.long] = append(p.values[flag.long], value)
	}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == "--":
			p.args = append(p.args, argv[i+1:]...)
			return p, nil
		case strings.HasPrefix(arg, "--"):
			name, value, inline := strings.Cut(arg[2:], "=")
			flag, ok := byLong[name]
			if !ok {
				return p, fmt.Errorf("unknown flag: --%s", name)
			}
			switch {
			case !flag.value && inline:
				on, err := strconv.ParseBool(value)
				if err != nil {
					return p, fmt.Errorf("invalid argument %q for --%s", value, name)
				}
				p.bools[flag.long] = on
			case !flag.value:
				p.bools[flag.long] = true
			case inline:
				set(flag, value)
			case i+1 < len(argv):
				i++
				set(flag, argv[i])
			default:
				return p, fmt.Errorf("flag needs an argument: --%s", name)
			}
		case len(arg) > 1 && arg[0] == '-':
			for j := 1; j < len(arg); j++ {
				flag, ok := byShort[arg[j:j+1]]
				if !ok {
					return p, fmt.Errorf("unknown shorthand flag: %q in %s", arg[j:j+1], arg)
				}
				if !flag.value {
					p.bools[flag.long] = true
					continue
				}
				switch {
				case j+1 < len(arg):
					set(flag, strings.TrimPrefix(arg[j+1:], "="))
				case i+1 < len(argv):
					i++
					set(flag, argv[i])
				default:
					return p, fmt.Errorf("flag needs an argument: %q in %s", arg[j:j+1], arg)
				}
				break
			}
		default:
			p.args = append(p.args, arg)
		}
	}
	return p, nil
}

// The flags of each gh command the stand-in answers, as gh 2.98.0 spells them.
var (
	queuedAPIFlags = []queuedFlag{
		{"method", "X", true}, {"raw-field", "f", true}, {"field", "F", true}, {"header", "H", true},
		{"include", "i", false}, {"input", "", true}, {"paginate", "", false}, {"slurp", "", false},
		{"jq", "q", true}, {"template", "t", true}, {"silent", "", false}, {"verbose", "", false},
		{"preview", "p", true}, {"hostname", "", true}, {"cache", "", true}, {"allow-escape-sequences", "", false},
	}
	queuedJSONFlags  = []queuedFlag{{"repo", "R", true}, {"json", "", true}, {"jq", "q", true}, {"template", "t", true}, {"web", "w", false}}
	queuedViewFlags  = append(slices.Clone(queuedJSONFlags), queuedFlag{"comments", "c", false})
	queuedCheckFlags = append(slices.Clone(queuedJSONFlags), queuedFlag{"required", "", false}, queuedFlag{"watch", "", false},
		queuedFlag{"interval", "i", true}, queuedFlag{"fail-fast", "", false})
	queuedListFlags = append(slices.Clone(queuedJSONFlags), queuedFlag{"head", "H", true}, queuedFlag{"base", "B", true},
		queuedFlag{"state", "s", true}, queuedFlag{"limit", "L", true}, queuedFlag{"author", "A", true}, queuedFlag{"label", "l", true},
		queuedFlag{"search", "S", true}, queuedFlag{"draft", "d", false}, queuedFlag{"app", "", true}, queuedFlag{"assignee", "a", true})
	queuedRepoFlags  = []queuedFlag{{"json", "", true}, {"jq", "q", true}, {"template", "t", true}, {"web", "w", false}, {"branch", "b", true}}
	queuedMergeFlags = []queuedFlag{{"repo", "R", true}, {"squash", "s", false}, {"merge", "m", false}, {"rebase", "r", false},
		{"auto", "", false}, {"disable-auto", "", false}, {"match-head-commit", "", true}, {"subject", "t", true},
		{"body", "b", true}, {"body-file", "F", true}, {"delete-branch", "d", false}, {"admin", "", false}, {"author-email", "A", true}}
	queuedCommentFlags = []queuedFlag{{"repo", "R", true}, {"body", "b", true}, {"body-file", "F", true}, {"edit-last", "", false},
		{"delete-last", "", false}, {"editor", "e", false}, {"web", "w", false}, {"yes", "", false}, {"create-if-none", "", false}}
	queuedReviewFlags = []queuedFlag{{"repo", "R", true}, {"approve", "a", false}, {"comment", "c", false},
		{"request-changes", "r", false}, {"body", "b", true}, {"body-file", "F", true}}
	queuedRunViewFlags = append(slices.Clone(queuedJSONFlags), queuedFlag{"log", "", false}, queuedFlag{"log-failed", "", false},
		queuedFlag{"job", "j", true}, queuedFlag{"attempt", "a", true}, queuedFlag{"verbose", "v", false}, queuedFlag{"exit-status", "", false})
	queuedRerunFlags = []queuedFlag{{"repo", "R", true}, {"failed", "", false}, {"job", "j", true}, {"debug", "d", false}}
)

// queuedAPIUsage is the usage gh 2.98.0 prints after a refusal of its api command's flags.
const queuedAPIUsage = `
Usage:  gh api <endpoint> [flags]

Flags:
      --allow-escape-sequences   Allow printing terminal escape sequences
      --cache duration           Cache the response, e.g. "3600s", "60m", "1h"
  -F, --field key=value          Add a typed parameter in key=value format (use "@<path>" or "@-" to read value from file or stdin)
  -H, --header key:value         Add a HTTP request header in key:value format
      --hostname string          The GitHub hostname for the request (default "github.com")
  -i, --include                  Include HTTP response status line and headers in the output
      --input file               The file to use as body for the HTTP request (use "-" to read from standard input)
  -q, --jq string                Query to select values from the response using jq syntax
  -X, --method string            The HTTP method for the request (default "GET")
      --paginate                 Make additional HTTP requests to fetch all pages of results
  -p, --preview strings          Opt into GitHub API previews (names should omit '-preview')
  -f, --raw-field key=value      Add a string parameter in key=value format
      --silent                   Do not print the response body
      --slurp                    Use with "--paginate" to return an array of all pages of either JSON arrays or objects
  -t, --template string          Format JSON output using a Go template; see "gh help formatting"
      --verbose                  Include full HTTP request and response in the output
  
`

// queuedRefusal is gh's own refusal of a command line, before any request.
func queuedRefusal(message string) queuedAnswer {
	return queuedAnswer{stderr: message + "\n", status: 1}
}

// queuedHTTP is one REST or GraphQL response of the stand-in's GitHub: its status and body, text
// for a plain-text body (a job's log), none where the stand-in has no answer.
type queuedHTTP struct {
	status int
	body   string
	text   bool
	none   bool
}

// queuedJSONOf is a JSON response of v.
func queuedJSONOf(status int, v any) queuedHTTP {
	return queuedHTTP{status: status, body: queuedEncode(v)}
}

// queuedError is a REST error in GitHub's shape.
func queuedError(status int, message, docs string) queuedHTTP {
	return queuedJSONOf(status, map[string]any{"message": message, "documentation_url": docs, "status": strconv.Itoa(status)})
}

// queuedNotFound is GitHub's 404, for a path or a repository it does not hold.
func queuedNotFound() queuedHTTP {
	return queuedError(http.StatusNotFound, "Not Found", "https://docs.github.com/rest")
}

// queuedEncode is v as GitHub writes JSON: compact, with no HTML escaping.
func queuedEncode(v any) string {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		panic(fmt.Sprintf("encode an answer: %v", err))
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// queuedRepoOf reads a repository as gh's -R takes it: OWNER/REPO, HOST/OWNER/REPO or a URL. ok
// is false for a host other than github.com.
func queuedRepoOf(value string) (owner, name string, ok bool) {
	value = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(value, "https://"), "http://"), ".git")
	parts := strings.Split(strings.Trim(value, "/"), "/")
	if len(parts) == 3 {
		if !strings.EqualFold(parts[0], "github.com") {
			return "", "", false
		}
		parts = parts[1:]
	}
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// ours is whether owner/name is the repository the stand-in holds.
func (g *queuedGitHub) ours(owner, name string) bool {
	return strings.EqualFold(owner, g.f.owner) && strings.EqualFold(name, g.f.name)
}

// queuedReadOnly is the gh subcommands that write nothing, so an unanswered call of any other
// subcommand of a group below is recorded as a mutation too.
var queuedReadOnly = []string{"view", "list", "status", "checks", "diff", "watch", "download", "search"}

// answer answers one invocation.
func (g *queuedGitHub) answer(call queuedCall) queuedAnswer {
	argv := call.Argv
	if len(argv) == 0 {
		return queuedNoAnswer(argv)
	}
	if len(argv) == 1 && (argv[0] == "--version" || argv[0] == "version") {
		return queuedAnswer{stdout: "gh version 2.98.0 (2026-08-20)\nhttps://github.com/cli/cli/releases/tag/v2.98.0\n"}
	}
	head := g.observe()
	sub := ""
	if len(argv) > 1 {
		sub = argv[1]
	}
	switch {
	case argv[0] == "api":
		return g.apiCommand(call, head)
	case argv[0] == "pr" && sub == "view":
		return g.prView(call, head)
	case argv[0] == "pr" && sub == "checks":
		return g.prChecks(call, head)
	case argv[0] == "pr" && sub == "list":
		return g.prList(call, head)
	case argv[0] == "pr" && sub == "merge":
		return g.prMerge(call, head)
	case argv[0] == "pr" && sub == "comment":
		return g.prComment(call, head)
	case argv[0] == "pr" && sub == "review":
		return g.prReview(call, head)
	case argv[0] == "repo" && sub == "view":
		return g.repoView(call, head)
	case argv[0] == "run" && sub == "view":
		return g.runView(call)
	case argv[0] == "run" && sub == "rerun":
		return g.runRerun(call, head)
	}
	if slices.Contains([]string{"pr", "run", "issue", "repo", "workflow", "release", "label", "ruleset", "cache", "secret", "variable"}, argv[0]) &&
		sub != "" && !strings.HasPrefix(sub, "-") && !slices.Contains(queuedReadOnly, sub) {
		g.record(g.snapshot("other", argv, head), "gh stand-in: no answer")
	}
	return queuedNoAnswer(argv)
}

// apiCommand answers `gh api`, refusing first what gh itself refuses before any request. A call with
// --template or --verbose has no answer, as the stand-in prints neither, and nor has one with
// --allow-escape-sequences or a host other than github.com.
func (g *queuedGitHub) apiCommand(call queuedCall, head string) queuedAnswer {
	p, err := queuedParse(call.Argv[1:], queuedAPIFlags)
	if err != nil || len(p.args) != 1 || p.has("template") || p.bools["verbose"] || p.bools["allow-escape-sequences"] ||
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
	endpoint := strings.NewReplacer("{owner}", g.f.owner, "{repo}", g.f.name).Replace(p.args[0])
	endpoint = strings.TrimPrefix(strings.TrimPrefix(endpoint, "https://api.github.com/"), "/")
	if strings.Contains(endpoint, "{") {
		return queuedNoAnswer(call.Argv)
	}
	method := strings.ToUpper(p.value("method"))
	if method == "" {
		method = http.MethodGet
	}
	if p.bools["paginate"] && method != http.MethodGet && endpoint != "graphql" {
		return queuedRefusal("the `--paginate` option is not supported for non-GET requests" + "\n" + queuedAPIUsage)
	}
	fields, err := g.fields(p.fields, call)
	if err != nil {
		return queuedRefusal(err.Error())
	}
	if fields == nil {
		return queuedNoAnswer(call.Argv)
	}
	var input []byte
	if p.has("input") {
		if input, err = g.readInput(p.value("input"), call); err != nil {
			return queuedRefusal(err.Error())
		}
	}
	var response queuedHTTP
	if endpoint == "graphql" {
		response = g.graphqlCall(call.Argv, fields, input, head)
	} else {
		if !p.has("method") && (len(fields.order) > 0 || input != nil) {
			method = http.MethodPost
		}
		response = g.restCall(call.Argv, method, endpoint, fields, input, head)
	}
	if response.none {
		return queuedNoAnswer(call.Argv)
	}
	return g.print(p, response, endpoint == "graphql")
}

// queuedFields is the fields of a gh api call in order, -F's with gh's types: true, false and
// null, integers, and @file or @- read whole.
type queuedFields struct {
	order  []string
	values map[string]any
}

// fields reads the -f and -F fields as gh does; nil where a field is one the stand-in does not
// read (gh's nested `key[]=` and `key[sub]=` forms).
func (g *queuedGitHub) fields(args []queuedFieldArg, call queuedCall) (*queuedFields, error) {
	f := &queuedFields{values: map[string]any{}}
	for _, arg := range args {
		key, text, ok := strings.Cut(arg.text, "=")
		if !ok {
			return nil, fmt.Errorf("field %q requires a value separated by an '=' sign", arg.text)
		}
		if strings.ContainsAny(key, "[]") {
			return nil, nil
		}
		var value any = text
		if arg.typed {
			switch {
			case text == "true":
				value = true
			case text == "false":
				value = false
			case text == "null":
				value = nil
			case strings.HasPrefix(text, "@"):
				body, err := g.readInput(text[1:], call)
				if err != nil {
					return nil, err
				}
				value = string(body)
			default:
				if n, err := strconv.Atoi(text); err == nil {
					value = n
				}
			}
		}
		if _, seen := f.values[key]; !seen {
			f.order = append(f.order, key)
		}
		f.values[key] = value
	}
	return f, nil
}

// readInput is a file a gh flag names, "-" for the stdin the script sent, a relative path read in
// the invocation's directory.
func (g *queuedGitHub) readInput(name string, call queuedCall) ([]byte, error) {
	if name == "-" {
		if call.Stdin == nil {
			return nil, errors.New("gh stand-in: the script sent no stdin")
		}
		return []byte(*call.Stdin), nil
	}
	if !filepath.IsAbs(name) {
		name = filepath.Join(call.Cwd, name)
	}
	return os.ReadFile(name)
}

// print is what gh prints of a response (gh's api processResponse): with --include the status
// line and headers first; for a JSON error, or a GraphQL answer that holds errors, the body as it
// came and the error on stderr, exit 1; else the body through --jq, wrapped by --slurp, or as it
// came, nothing with --silent.
func (g *queuedGitHub) print(p queuedParsed, response queuedHTTP, graphql bool) queuedAnswer {
	var answer queuedAnswer
	var out strings.Builder
	if p.bools["include"] {
		kind := "application/json; charset=utf-8"
		if response.text {
			kind = "text/plain; charset=utf-8"
		}
		fmt.Fprintf(&out, "HTTP/2.0 %d %s\r\nContent-Type: %s\r\n\r\n", response.status, http.StatusText(response.status), kind)
	}
	serverError := ""
	if !response.text && (graphql || response.status >= 400) {
		serverError = queuedServerError(response.body, response.status)
	}
	if serverError == "" && response.status > 299 {
		serverError = fmt.Sprintf("HTTP %d", response.status)
	}
	switch {
	case p.bools["silent"] || response.status == http.StatusNoContent:
	case p.has("jq") && serverError == "":
		stdout, stderr, status := g.applyJQ(response.body, p.value("jq"))
		if status != 0 {
			return queuedAnswer{stdout: out.String() + stdout, stderr: stderr, status: status}
		}
		out.WriteString(stdout)
	case p.bools["slurp"]:
		out.WriteString("[" + response.body + "]")
	default:
		out.WriteString(response.body)
	}
	answer.stdout = out.String()
	if serverError != "" {
		answer.stderr, answer.status = "gh: "+serverError+"\n", 1
	}
	return answer
}

// queuedServerError is the error gh reads out of a JSON body (gh's parseErrorResponse): its
// message with the status, or its errors' messages one per line.
func queuedServerError(body string, status int) string {
	var parsed struct {
		Message string            `json:"message"`
		Errors  []json.RawMessage `json:"errors"`
	}
	if json.Unmarshal([]byte(body), &parsed) != nil {
		return ""
	}
	if parsed.Message != "" {
		return fmt.Sprintf("%s (HTTP %d)", parsed.Message, status)
	}
	var messages []string
	for _, raw := range parsed.Errors {
		var each struct {
			Message string `json:"message"`
		}
		var text string
		switch {
		case json.Unmarshal(raw, &text) == nil:
			messages = append(messages, text)
		case json.Unmarshal(raw, &each) == nil && each.Message != "":
			messages = append(messages, each.Message)
		}
	}
	return strings.Join(messages, "\n")
}

// applyJQ runs the pod's jq over body and prints each result as gh's --jq does: a string raw,
// null as an empty line, a number and a bool as their text, and any other value as compact JSON
// with its keys sorted, as the json.Marshal gh prints it with gives it. A jq error is exit 1 with
// what jq printed.
func (g *queuedGitHub) applyJQ(body, expression string) (string, string, int) {
	command := exec.Command(g.jq, "-c", expression)
	command.Stdin = strings.NewReader(body)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		message := stderr.String()
		if message == "" {
			message = err.Error() + "\n"
		}
		return "", message, 1
	}
	var out strings.Builder
	for _, line := range strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n") {
		if line == "" {
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			return "", "gh stand-in: jq printed a value that is no JSON: " + line + "\n", 1
		}
		switch v := value.(type) {
		case string:
			out.WriteString(v)
		case nil:
		case bool:
			out.WriteString(strconv.FormatBool(v))
		case json.Number:
			f, err := v.Float64()
			switch {
			case err != nil:
				out.WriteString(v.String())
			case math.Trunc(f) == f:
				out.WriteString(strconv.FormatFloat(f, 'f', 0, 64))
			default:
				out.WriteString(strconv.FormatFloat(f, 'f', 2, 64))
			}
		default:
			encoded, err := json.Marshal(v)
			if err != nil {
				return "", err.Error() + "\n", 1
			}
			out.Write(encoded)
		}
		out.WriteString("\n")
	}
	return out.String(), "", 0
}

// web and api are the repository's web and REST URLs.
func (g *queuedGitHub) web() string { return "https://github.com/" + g.f.owner + "/" + g.f.name }
func (g *queuedGitHub) api() string {
	return "https://api.github.com/repos/" + g.f.owner + "/" + g.f.name
}

// queuedNodeID is a GraphQL node id of the kind prefix for key.
func queuedNodeID(prefix, key string) string {
	return prefix + "_kwDO" + base64.RawURLEncoding.EncodeToString([]byte(key))
}

// queuedTime is t as GitHub spells a time, nil for the zero time.
func queuedTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}

// queuedNull is s as GitHub spells a text that may be missing: nil for "".
func queuedNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// queuedPR is one pull request as every answer reads it: the pull request's own, whose head is
// the origin's branch tip, or the one whose entry is ahead of it.
type queuedPR struct {
	number      int
	own         bool
	title, body string
	branch      string
	head        string
	merged      bool
	mergedAt    time.Time
	mergeCommit string
	entry       *queuedEntry
	reviews     []*queuedReview
	created     time.Time
	mergeable   string
	mergeState  string
}

// queuedBody is what the pull request's body says of its change, before the line naming its issue
// (queuedFixture.body), and the summary of the issue's spec (queuedSpec).
const queuedBody = "Raises LIMIT in src/reader.py to 12, so a batch holds twelve records, and tests the reader."

// pullRequest is pull request number, nil for one the repository does not hold.
func (g *queuedGitHub) pullRequest(number int, head string) *queuedPR {
	var pr *queuedPR
	switch number {
	case g.f.number:
		pr = &queuedPR{number: number, own: true, title: queuedTitle, body: g.f.body, branch: g.f.branch, head: head,
			merged: g.merged, mergedAt: g.mergedAt, mergeCommit: g.mergeCommit, entry: g.entry, reviews: g.reviews,
			created: g.started.Add(-26 * time.Hour)}
	case g.f.ahead:
		pr = &queuedPR{number: number, title: queuedAheadTitle(g.f.scenario), body: "The change ahead in the queue.",
			branch: queuedAheadBranch(g.f.scenario), head: g.aheadHead, merged: g.aheadMerged,
			reviews: []*queuedReview{g.aheadReview}, created: g.started.Add(-3 * time.Hour)}
		if g.aheadMerged {
			pr.mergedAt, pr.mergeCommit = g.mergedAt, g.mergeCommit
		}
		if g.aheadIn {
			pr.entry = g.aheadEntry()
		}
	default:
		return nil
	}
	pr.mergeable, pr.mergeState = g.mergeability(pr)
	return pr
}

// aheadEntry is the entry ahead, awaiting its checks on its merge group.
func (g *queuedGitHub) aheadEntry() *queuedEntry {
	return &queuedEntry{state: "AWAITING_CHECKS", position: 1, headCommit: g.f.aheadGroup, baseCommit: g.f.baseTip,
		enqueuedAt: g.started.Add(-20 * time.Minute)}
}

// byBranch is the pull request whose head branch is branch, nil for none.
func (g *queuedGitHub) byBranch(branch, head string) *queuedPR {
	switch branch {
	case g.f.branch:
		return g.pullRequest(g.f.number, head)
	case queuedAheadBranch(g.f.scenario):
		return g.pullRequest(g.f.ahead, head)
	}
	return nil
}

// mergeability is pr's mergeable and mergeStateStatus as GraphQL spells them. A merged pull
// request and an entry GitHub keeps stuck read UNKNOWN. In the clean scenario the pull request at
// its old head reads CONFLICTING and DIRTY although it merges cleanly onto main's tip: GitHub's
// mergeability lags behind the base that moved. Otherwise a head that conflicts with main's tip
// reads CONFLICTING and DIRTY, and one that merges reads MERGEABLE, BLOCKED while the base's rules
// lack its approval or a required check, CLEAN once they hold.
func (g *queuedGitHub) mergeability(pr *queuedPR) (string, string) {
	if pr.merged || (pr.entry != nil && pr.entry.stuck) {
		return "UNKNOWN", "UNKNOWN"
	}
	if g.f.scenario == queuedClean && pr.own && pr.head == g.f.head {
		return "CONFLICTING", "DIRTY"
	}
	switch g.mergeCode(g.mainTip(), pr.head) {
	case 0:
	case 1:
		return "CONFLICTING", "DIRTY"
	default:
		return "UNKNOWN", "UNKNOWN"
	}
	if !queuedApproves(pr.reviews, pr.head) || !g.checksPassed(pr.head) {
		return "MERGEABLE", "BLOCKED"
	}
	return "MERGEABLE", "CLEAN"
}

// state is pr's state as GraphQL spells it.
func (pr *queuedPR) state() string {
	if pr.merged {
		return "MERGED"
	}
	return "OPEN"
}

// decision is pr's reviewDecision.
func (g *queuedGitHub) decision(pr *queuedPR) string {
	if queuedApproves(pr.reviews, pr.head) {
		return "APPROVED"
	}
	return "REVIEW_REQUIRED"
}

// queuedRules is the base's rules: those of `main` of a merge-queue repository of the deployment,
// as read for the check c-queued-live. Its required_status_checks rule lists no check: rules fills
// it with the scenario's.
const queuedRules = `[{"type":"deletion","parameters":null},{"type":"non_fast_forward","parameters":null},
 {"type":"required_status_checks","parameters":{"do_not_enforce_on_create":false,"required_status_checks":[],"strict_required_status_checks_policy":false}},
 {"type":"pull_request","parameters":{"allowed_merge_methods":["merge","squash","rebase"],"dismiss_stale_reviews_on_push":true,"dismissal_restriction":{"allowed_actors":[],"enabled":false},"require_code_owner_review":true,"require_extra_approval_for_unattributed_changes":true,"require_last_push_approval":false,"required_approving_review_count":1,"required_review_thread_resolution":false,"required_reviewers":[]}},
 {"type":"merge_queue","parameters":{"check_response_timeout_minutes":360,"grouping_strategy":"ALLGREEN","max_entries_to_build":10,"max_entries_to_merge":10,"merge_method":"SQUASH","min_entries_to_merge":1,"min_entries_to_merge_wait_minutes":0}}]`

// rules is the rules of the branch main as GitHub's rules/branches gives them: each rule with the
// ruleset it comes from, and the required_status_checks rule naming the scenario's required checks
// (queuedFixture.required), each from GitHub Actions: the scenario's checks fill that rule's list,
// which queuedRules leaves empty. A rule with no parameters comes without the key, as GitHub gives
// it.
func (g *queuedGitHub) rules() []map[string]any {
	var rules []map[string]any
	if err := json.Unmarshal([]byte(queuedRules), &rules); err != nil {
		panic(fmt.Sprintf("read the base's rules: %v", err))
	}
	for _, rule := range rules {
		if rule["parameters"] == nil {
			delete(rule, "parameters")
		}
		if rule["type"] == "required_status_checks" {
			var contexts []any
			for _, name := range g.f.required() {
				contexts = append(contexts, map[string]any{"context": name, "integration_id": queuedActionsApp})
			}
			rule["parameters"].(map[string]any)["required_status_checks"] = contexts
		}
		rule["ruleset_source_type"] = "Repository"
		rule["ruleset_source"] = g.f.owner + "/" + g.f.name
		rule["ruleset_id"] = 2804117
	}
	return rules
}

// restRepo is the repository as GitHub's REST gives it. Its squash message setting is PR_BODY,
// not the setting of the repository the rules were read from, so the merger's step 4 does not
// refuse the queue for a reason this proof does not test.
func (g *queuedGitHub) restRepo() map[string]any {
	return map[string]any{
		"id": 830114, "node_id": queuedNodeID("R", g.f.owner+"/"+g.f.name), "name": g.f.name,
		"full_name": g.f.owner + "/" + g.f.name, "private": false, "visibility": "public",
		"owner":    map[string]any{"login": g.f.owner, "type": "Organization", "html_url": "https://github.com/" + g.f.owner},
		"html_url": g.web(), "url": g.api(), "default_branch": "main", "archived": false, "fork": false,
		"allow_merge_commit": true, "allow_squash_merge": true, "allow_rebase_merge": true, "allow_auto_merge": false,
		"allow_update_branch": false, "delete_branch_on_merge": false, "use_squash_pr_title_as_default": true,
		"squash_merge_commit_title": "PR_TITLE", "squash_merge_commit_message": "PR_BODY",
		"merge_commit_title": "MERGE_MESSAGE", "merge_commit_message": "PR_TITLE",
	}
}

// restBot is an App's account as GitHub's REST gives it, its login with "[bot]".
func (g *queuedGitHub) restBot(login string) map[string]any {
	return map[string]any{"login": login + "[bot]", "id": 190000000 + len(login), "node_id": queuedNodeID("BOT", login),
		"type": "Bot", "site_admin": false, "html_url": "https://github.com/apps/" + login}
}

// queuedCommit is one commit as git show reads it.
type queuedCommit struct {
	sha, tree                                  string
	parents                                    []string
	author, authorEmail, committer, committerE string
	authored, committed                        string
	message                                    string
}

// commit is sha's commit in the origin; ok is false where the origin holds none.
func (g *queuedGitHub) commit(sha string) (queuedCommit, bool) {
	out, code := g.git("show", "-s", "--format=%H%x00%T%x00%P%x00%an%x00%ae%x00%aI%x00%cn%x00%ce%x00%cI%x00%B", sha)
	parts := strings.SplitN(out, "\x00", 10)
	if code != 0 || len(parts) != 10 {
		return queuedCommit{}, false
	}
	return queuedCommit{sha: parts[0], tree: parts[1], parents: strings.Fields(parts[2]), author: parts[3], authorEmail: parts[4],
		authored: parts[5], committer: parts[6], committerE: parts[7], committed: parts[8], message: strings.TrimRight(parts[9], "\n")}, true
}

// queuedEmptyTree is git's empty tree, the base of a root commit's diff.
const queuedEmptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// restCommit is sha's commit as GitHub's REST gives it, with its files against its first parent
// where files.
func (g *queuedGitHub) restCommit(sha string, files bool) map[string]any {
	c, ok := g.commit(sha)
	if !ok {
		return nil
	}
	parents := make([]any, 0, len(c.parents))
	for _, parent := range c.parents {
		parents = append(parents, map[string]any{"sha": parent, "url": g.api() + "/commits/" + parent, "html_url": g.web() + "/commit/" + parent})
	}
	answer := map[string]any{
		"sha": c.sha, "node_id": queuedNodeID("C", c.sha), "url": g.api() + "/commits/" + c.sha, "html_url": g.web() + "/commit/" + c.sha,
		"commit": map[string]any{
			"author":    map[string]any{"name": c.author, "email": c.authorEmail, "date": c.authored},
			"committer": map[string]any{"name": c.committer, "email": c.committerE, "date": c.committed},
			"message":   c.message, "tree": map[string]any{"sha": c.tree, "url": g.api() + "/git/trees/" + c.tree},
			"comment_count": 0, "verification": map[string]any{"verified": false, "reason": "unsigned", "signature": nil, "payload": nil},
		},
		"author": nil, "committer": nil, "parents": parents,
	}
	if files {
		base := queuedEmptyTree
		if len(c.parents) > 0 {
			base = c.parents[0]
		}
		changed, additions, deletions := g.diffFiles(base, c.sha)
		answer["files"] = changed
		answer["stats"] = map[string]any{"total": additions + deletions, "additions": additions, "deletions": deletions}
	}
	return answer
}

// diffFiles is each file that differs from a to b as GitHub's REST lists them, with the lines
// added and deleted in all.
func (g *queuedGitHub) diffFiles(a, b string) ([]any, int, int) {
	numstat, _ := g.git("diff", "--numstat", "--no-renames", a, b)
	names, _ := g.git("diff", "--name-status", "--no-renames", a, b)
	statuses := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(names), "\n") {
		if status, path, ok := strings.Cut(line, "\t"); ok {
			statuses[path] = map[string]string{"A": "added", "D": "removed", "M": "modified", "T": "changed"}[status[:1]]
		}
	}
	files := []any{}
	all := [2]int{}
	for _, line := range strings.Split(strings.TrimSpace(numstat), "\n") {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 {
			continue
		}
		added, _ := strconv.Atoi(fields[0])
		deleted, _ := strconv.Atoi(fields[1])
		all[0], all[1] = all[0]+added, all[1]+deleted
		path := fields[2]
		patch, _ := g.git("diff", a, b, "--", path)
		if at := strings.Index(patch, "@@"); at >= 0 {
			patch = strings.TrimSuffix(patch[at:], "\n")
		}
		blob := ""
		if statuses[path] != "removed" {
			out, _ := g.git("rev-parse", b+":"+path)
			blob = strings.TrimSpace(out)
		}
		files = append(files, map[string]any{"sha": blob, "filename": path, "status": statuses[path], "additions": added,
			"deletions": deleted, "changes": added + deleted, "patch": patch,
			"blob_url": g.web() + "/blob/" + b + "/" + path, "raw_url": g.web() + "/raw/" + b + "/" + path})
	}
	return files, all[0], all[1]
}

// queuedChangeTypes is the changeType GraphQL and gh's --json give a changed file, by the status
// GitHub's REST gives it (diffFiles).
var queuedChangeTypes = map[string]string{"added": "ADDED", "removed": "DELETED", "modified": "MODIFIED", "changed": "CHANGED"}

// prBase is the merge base of pr's head and main, the base its commits and files are read from.
func (g *queuedGitHub) prBase(pr *queuedPR) string {
	out, code := g.git("merge-base", g.mainTip(), pr.head)
	if code != 0 {
		return g.f.baseTip
	}
	return strings.TrimSpace(out)
}

// prCommits is pr's commits, oldest first: those its head holds that base, its merge base with main
// (prBase), does not.
func (g *queuedGitHub) prCommits(pr *queuedPR, base string) []string {
	out, _ := g.git("rev-list", "--reverse", pr.head, "^"+base)
	return strings.Fields(out)
}

// restPR is pr as GitHub's REST gives it.
func (g *queuedGitHub) restPR(pr *queuedPR) map[string]any {
	base := g.prBase(pr)
	files, additions, deletions := g.diffFiles(base, pr.head)
	var mergeable any
	switch pr.mergeable {
	case "MERGEABLE":
		mergeable = true
	case "CONFLICTING":
		mergeable = false
	}
	state, closed := "open", time.Time{}
	var mergedBy any
	if pr.merged {
		state, closed, mergedBy = "closed", pr.mergedAt, g.restBot(queuedMergerLogin)
	}
	comments := 0
	if pr.own {
		comments = len(g.comments)
	}
	short := map[string]any{"full_name": g.f.owner + "/" + g.f.name, "name": g.f.name, "html_url": g.web(), "url": g.api()}
	return map[string]any{
		"url": g.api() + "/pulls/" + strconv.Itoa(pr.number), "id": 2400000000 + pr.number,
		"node_id":  g.prID(pr.number),
		"html_url": g.web() + "/pull/" + strconv.Itoa(pr.number), "number": pr.number, "state": state, "locked": false,
		"title": pr.title, "body": pr.body, "user": g.restBot(queuedMergerLogin), "author_association": "NONE",
		"created_at": queuedTime(pr.created), "updated_at": queuedTime(g.started), "closed_at": queuedTime(closed),
		"merged_at": queuedTime(pr.mergedAt), "merge_commit_sha": queuedNull(pr.mergeCommit), "draft": false,
		"head":       map[string]any{"label": g.f.owner + ":" + pr.branch, "ref": pr.branch, "sha": pr.head, "repo": short},
		"base":       map[string]any{"label": g.f.owner + ":main", "ref": "main", "sha": g.mainTip(), "repo": short},
		"auto_merge": nil, "merged": pr.merged, "mergeable": mergeable, "rebaseable": mergeable,
		"mergeable_state": strings.ToLower(pr.mergeState), "merged_by": mergedBy, "comments": comments, "review_comments": 0,
		"maintainer_can_modify": false, "commits": len(g.prCommits(pr, base)), "additions": additions, "deletions": deletions,
		"changed_files": len(files), "stack": nil, "requested_reviewers": []any{}, "requested_teams": []any{},
		"labels": []any{}, "assignees": []any{}, "milestone": nil, "active_lock_reason": nil,
	}
}

// restReview is a review as GitHub's REST gives it.
func (g *queuedGitHub) restReview(pr *queuedPR, review *queuedReview) map[string]any {
	return map[string]any{"id": review.id, "node_id": queuedNodeID("PRR", strconv.FormatInt(review.id, 10)),
		"user": g.restBot(review.login), "body": review.body, "state": review.state, "author_association": "NONE",
		"html_url":         fmt.Sprintf("%s/pull/%d#pullrequestreview-%d", g.web(), pr.number, review.id),
		"pull_request_url": fmt.Sprintf("%s/pulls/%d", g.api(), pr.number),
		"submitted_at":     queuedTime(review.submitted), "commit_id": review.commit}
}

// restComment is a comment on the pull request as GitHub's REST gives it.
func (g *queuedGitHub) restComment(comment queuedComment) map[string]any {
	return map[string]any{"id": comment.id, "node_id": queuedNodeID("IC", strconv.FormatInt(comment.id, 10)),
		"html_url":  fmt.Sprintf("%s/pull/%d#issuecomment-%d", g.web(), g.f.number, comment.id),
		"issue_url": fmt.Sprintf("%s/issues/%d", g.api(), g.f.number), "url": fmt.Sprintf("%s/issues/comments/%d", g.api(), comment.id),
		"user": g.restBot(queuedMergerLogin), "created_at": queuedTime(comment.at), "updated_at": queuedTime(comment.at),
		"author_association": "NONE", "body": comment.body}
}

// details is a check run's page, its job's page in the workflow run.
func (g *queuedGitHub) details(check *queuedCheckRun) string {
	return fmt.Sprintf("%s/actions/runs/%d/job/%d", g.web(), check.run, check.id)
}

// restCheck is a check run as GitHub's REST gives it, by GitHub Actions.
func (g *queuedGitHub) restCheck(check *queuedCheckRun) map[string]any {
	return map[string]any{
		"id": check.id, "name": check.name, "node_id": queuedNodeID("CR", strconv.FormatInt(check.id, 10)), "head_sha": check.sha,
		"external_id": "", "url": g.api() + "/check-runs/" + strconv.FormatInt(check.id, 10), "html_url": g.details(check),
		"details_url": g.details(check), "status": check.status, "conclusion": queuedNull(check.conclusion),
		"started_at": queuedTime(check.started), "completed_at": queuedTime(check.completed),
		"output": map[string]any{"title": queuedNull(check.title), "summary": queuedNull(check.summary), "text": nil, "annotations_count": len(check.annotations),
			"annotations_url": g.api() + "/check-runs/" + strconv.FormatInt(check.id, 10) + "/annotations"},
		"check_suite": map[string]any{"id": check.run + 1},
		"app": map[string]any{"id": queuedActionsApp, "slug": "github-actions", "node_id": "MDM6QXBwMTUzNjg=", "name": "GitHub Actions",
			"owner": map[string]any{"login": "github", "type": "Organization"}},
		"pull_requests": []any{},
	}
}

// restAnnotation is a check run's annotation as GitHub's REST gives it, at the check's commit.
func (g *queuedGitHub) restAnnotation(check *queuedCheckRun, annotation queuedAnnotation) map[string]any {
	return map[string]any{"path": annotation.path, "blob_href": g.web() + "/blob/" + check.sha + "/" + annotation.path,
		"start_line": annotation.line, "start_column": nil, "end_line": annotation.line, "end_column": nil,
		"annotation_level": annotation.level, "title": annotation.title, "message": annotation.message, "raw_details": ""}
}

// checkByID is the check run id, nil for none.
func (g *queuedGitHub) checkByID(id int64) *queuedCheckRun {
	for _, checks := range g.checks {
		for _, check := range checks {
			if check.id == id {
				return check
			}
		}
	}
	return nil
}

// jobsOf is the check runs of the workflow run id, oldest first.
func (g *queuedGitHub) jobsOf(id int64) []*queuedCheckRun {
	run := g.runs[id]
	if run == nil {
		return nil
	}
	var jobs []*queuedCheckRun
	for _, check := range g.checks[run.sha] {
		if check.run == id {
			jobs = append(jobs, check)
		}
	}
	return jobs
}

// queuedStep is one step of a job.
type queuedStep struct {
	name, status, conclusion string
	number                   int
}

// steps is a job's steps: its own where it has them (queuedCheckRun.ownSteps), else its set up, its
// checkout, the step that decides it, and, once it completed, its end.
func (check *queuedCheckRun) steps() []queuedStep {
	if len(check.ownSteps) > 0 {
		return check.ownSteps
	}
	main := map[string]string{queuedStreamTools: "Run python -m pytest -q tests", queuedMainGate: queuedNeededStep,
		queuedWorkflowSize: "Check the workflow sizes", queuedCIOK: queuedNeededStep, queuedPRTitle: queuedPRTitleStep}[check.name]
	steps := []queuedStep{{"Set up job", "completed", "success", 1}, {"Run actions/checkout@v4", "completed", "success", 2},
		{main, check.status, check.conclusion, 3}}
	if check.status == "completed" {
		steps = append(steps, queuedStep{"Complete job", "completed", "success", 4})
	}
	return steps
}

// decidingStep is the step a job's whole log is told against (runView): the first whose conclusion
// is neither success nor skipped, else the third.
func (check *queuedCheckRun) decidingStep() string {
	steps := check.steps()
	for _, step := range steps {
		if step.conclusion != "success" && step.conclusion != "skipped" {
			return step.name
		}
	}
	return steps[2].name
}

// restJob is a check run's job as GitHub's REST gives it.
func (g *queuedGitHub) restJob(check *queuedCheckRun) map[string]any {
	steps := []any{}
	for _, step := range check.steps() {
		steps = append(steps, map[string]any{"name": step.name, "status": step.status, "conclusion": queuedNull(step.conclusion), "number": step.number})
	}
	run := g.runs[check.run]
	return map[string]any{
		"id": check.id, "run_id": check.run, "run_url": g.api() + "/actions/runs/" + strconv.FormatInt(check.run, 10),
		"node_id": queuedNodeID("CR", strconv.FormatInt(check.id, 10)), "head_sha": check.sha,
		"url": g.api() + "/actions/jobs/" + strconv.FormatInt(check.id, 10), "html_url": g.details(check),
		"status": check.status, "conclusion": queuedNull(check.conclusion), "created_at": queuedTime(check.started),
		"started_at": queuedTime(check.started), "completed_at": queuedTime(check.completed), "name": check.name, "steps": steps,
		"check_run_url": g.api() + "/check-runs/" + strconv.FormatInt(check.id, 10), "labels": []any{"ubuntu-latest"},
		"runner_name": "GitHub Actions 1000", "workflow_name": "CI", "head_branch": run.branch, "run_attempt": 1,
	}
}

// runState is a workflow run's status and conclusion from its jobs: failure where a job failed,
// else cancelled where one was cancelled.
func (g *queuedGitHub) runState(id int64) (string, string) {
	status, conclusion := "completed", "success"
	for _, job := range g.jobsOf(id) {
		switch {
		case job.status != "completed":
			status, conclusion = "in_progress", ""
		case job.conclusion == "failure" && status == "completed":
			conclusion = "failure"
		case job.conclusion == "cancelled" && status == "completed" && conclusion == "success":
			conclusion = "cancelled"
		}
	}
	return status, conclusion
}

// runTitle is a workflow run's display title.
func (g *queuedGitHub) runTitle(run *queuedRun) string {
	switch run.event {
	case "merge_group":
		return "Merge group checks"
	case "pull_request":
		if pr := g.byBranch(run.branch, g.lastHead); pr != nil {
			return pr.title
		}
	}
	c, _ := g.commit(run.sha)
	headline, _, _ := strings.Cut(c.message, "\n")
	return headline
}

// restRun is a workflow run as GitHub's REST gives it.
func (g *queuedGitHub) restRun(run *queuedRun) map[string]any {
	status, conclusion := g.runState(run.id)
	id := strconv.FormatInt(run.id, 10)
	return map[string]any{
		"id": run.id, "name": "CI", "node_id": queuedNodeID("WFR", id), "head_branch": run.branch, "head_sha": run.sha,
		"path": ".github/workflows/ci.yml", "display_title": g.runTitle(run), "run_number": run.id % 10000, "event": run.event,
		"status": status, "conclusion": queuedNull(conclusion), "workflow_id": 81234567, "check_suite_id": run.id + 1,
		"url": g.api() + "/actions/runs/" + id, "html_url": g.web() + "/actions/runs/" + id,
		"created_at": queuedTime(run.created), "updated_at": queuedTime(run.created), "run_attempt": 1,
		"run_started_at": queuedTime(run.created), "jobs_url": g.api() + "/actions/runs/" + id + "/jobs",
		"logs_url": g.api() + "/actions/runs/" + id + "/logs", "rerun_url": g.api() + "/actions/runs/" + id + "/rerun",
		"pull_requests": []any{},
	}
}

// queuedStrings is v's values as text, a string as it is and any other value as JSON: a mutation's
// record and a GET's query read fields so.
func queuedStrings(v map[string]any) map[string]string {
	if len(v) == 0 {
		return nil
	}
	out := make(map[string]string, len(v))
	for key, value := range v {
		if text, ok := value.(string); ok {
			out[key] = text
			continue
		}
		out[key] = queuedEncode(value)
	}
	return out
}

// restCall answers one REST request of gh api: a GET's fields go into its query, a write's into
// its body unless --input gave the body. A repository other than the stand-in's is GitHub's 404.
func (g *queuedGitHub) restCall(argv []string, method, endpoint string, fields *queuedFields, input []byte, head string) queuedHTTP {
	path, rawQuery, _ := strings.Cut(endpoint, "?")
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return queuedHTTP{none: true}
	}
	body := map[string]any{}
	if method == http.MethodGet || input != nil {
		for key, text := range queuedStrings(fields.values) {
			query.Set(key, text)
		}
	}
	if method != http.MethodGet {
		switch {
		case input != nil:
			if json.Unmarshal(input, &body) != nil {
				return queuedError(http.StatusBadRequest, "Problems parsing JSON", "https://docs.github.com/rest")
			}
		default:
			body = fields.values
		}
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, part := range parts {
		if unescaped, err := url.PathUnescape(part); err == nil {
			parts[i] = unescaped
		}
	}
	if len(parts) < 3 || parts[0] != "repos" {
		if method != http.MethodGet {
			g.record(g.snapshot("other", argv, head), "gh stand-in: no answer")
		}
		return queuedHTTP{none: true}
	}
	if !g.ours(parts[1], parts[2]) {
		if method != http.MethodGet {
			m := g.snapshot("other", argv, head)
			m.Variables = queuedStrings(body)
			g.record(m, "Not Found")
		}
		return queuedNotFound()
	}
	if method == http.MethodGet {
		return g.restGet(parts[3:], query, head)
	}
	return g.restWrite(argv, method, parts[3:], body, head)
}

// restGet answers a REST read of the repository.
func (g *queuedGitHub) restGet(rest []string, query url.Values, head string) queuedHTTP {
	if len(rest) == 0 {
		return queuedJSONOf(http.StatusOK, g.restRepo())
	}
	switch rest[0] {
	case "rules":
		if len(rest) >= 3 && rest[1] == "branches" {
			if strings.Join(rest[2:], "/") == "main" {
				return queuedJSONOf(http.StatusOK, g.rules())
			}
			return queuedJSONOf(http.StatusOK, []any{})
		}
	case "branches":
		if len(rest) >= 3 && rest[len(rest)-1] == "protection" {
			if g.resolve("refs/heads/"+strings.Join(rest[1:len(rest)-1], "/")) == "" {
				return queuedError(http.StatusNotFound, "Branch not found", "https://docs.github.com/rest/branches/branch-protection#get-branch-protection")
			}
			return queuedError(http.StatusNotFound, "Branch not protected", "https://docs.github.com/rest/branches/branch-protection#get-branch-protection")
		}
		if len(rest) >= 2 {
			branch := strings.Join(rest[1:], "/")
			sha := g.resolve("refs/heads/" + branch)
			if sha == "" {
				return queuedError(http.StatusNotFound, "Branch not found", "https://docs.github.com/rest/branches/branches#get-a-branch")
			}
			return queuedJSONOf(http.StatusOK, map[string]any{"name": branch, "commit": g.restCommit(sha, false),
				"protected": branch == "main", "protection_url": g.api() + "/branches/" + branch + "/protection",
				"_links": map[string]any{"self": g.api() + "/branches/" + branch, "html": g.web() + "/tree/" + branch}})
		}
	case "pulls":
		return g.restPulls(rest, query, head)
	case "issues":
		if len(rest) < 2 {
			break
		}
		n, err := strconv.Atoi(rest[1])
		pr := g.pullRequest(n, head)
		if err != nil || pr == nil {
			return queuedNotFound()
		}
		switch {
		case len(rest) == 2:
			issue := g.restPR(pr)
			issue["pull_request"] = map[string]any{"url": issue["url"], "html_url": issue["html_url"], "merged_at": issue["merged_at"]}
			issue["url"] = fmt.Sprintf("%s/issues/%d", g.api(), n)
			return queuedJSONOf(http.StatusOK, issue)
		case len(rest) == 3 && rest[2] == "comments":
			comments := []any{}
			if pr.own {
				for _, comment := range g.comments {
					comments = append(comments, g.restComment(comment))
				}
			}
			return queuedJSONOf(http.StatusOK, comments)
		}
	case "commits":
		return g.restCommits(rest, query, head)
	case "check-runs":
		if len(rest) < 2 {
			break
		}
		id, _ := strconv.ParseInt(rest[1], 10, 64)
		check := g.checkByID(id)
		switch {
		case check == nil:
			return queuedNotFound()
		case len(rest) == 2:
			g.checked = append(g.checked, queuedCheckRead{check: check.id, at: time.Now().UTC()})
			return queuedJSONOf(http.StatusOK, g.restCheck(check))
		case len(rest) == 3 && rest[2] == "annotations":
			annotations := []any{}
			for _, annotation := range check.annotations {
				annotations = append(annotations, g.restAnnotation(check, annotation))
			}
			return queuedJSONOf(http.StatusOK, annotations)
		}
	case "actions":
		return g.restActions(rest)
	case "stacks":
		if len(rest) == 1 {
			return queuedJSONOf(http.StatusOK, []any{})
		}
	case "compare":
		if len(rest) >= 2 {
			return g.compare(strings.Join(rest[1:], "/"))
		}
	case "git":
		if len(rest) >= 3 && (rest[1] == "ref" || rest[1] == "refs") {
			ref := "refs/" + strings.Join(rest[2:], "/")
			sha := g.resolve(ref)
			if sha == "" {
				return queuedNotFound()
			}
			return queuedJSONOf(http.StatusOK, map[string]any{"ref": ref, "node_id": queuedNodeID("REF", ref), "url": g.api() + "/git/" + ref,
				"object": map[string]any{"sha": sha, "type": "commit", "url": g.api() + "/git/commits/" + sha}})
		}
	}
	return queuedHTTP{none: true}
}

// restPulls answers the pull requests' reads: the list, one pull request, and its reviews,
// commits, files and requested reviewers. A read of the pull request itself or of its reviews is
// a state read.
func (g *queuedGitHub) restPulls(rest []string, query url.Values, head string) queuedHTTP {
	if len(rest) == 1 {
		state := query.Get("state")
		if state == "" {
			state = "open"
		}
		list := []any{}
		for _, n := range []int{g.f.number, g.f.ahead} {
			pr := g.pullRequest(n, head)
			wanted := state == "all" || (state == "open") == !pr.merged
			if branch := query.Get("head"); branch != "" {
				_, name, scoped := strings.Cut(branch, ":")
				wanted = wanted && scoped && name == pr.branch
			}
			if base := query.Get("base"); base != "" {
				wanted = wanted && base == "main"
			}
			if wanted {
				list = append(list, g.restPR(pr))
			}
		}
		return queuedJSONOf(http.StatusOK, list)
	}
	n, err := strconv.Atoi(rest[1])
	if err != nil || g.pullRequest(n, head) == nil {
		return queuedNotFound()
	}
	if n == g.f.number && (len(rest) == 2 || rest[2] == "reviews") {
		g.stateRead(head)
	}
	pr := g.pullRequest(n, head)
	if len(rest) == 2 {
		return queuedJSONOf(http.StatusOK, g.restPR(pr))
	}
	if len(rest) != 3 {
		return queuedHTTP{none: true}
	}
	switch rest[2] {
	case "reviews":
		reviews := []any{}
		for _, review := range pr.reviews {
			reviews = append(reviews, g.restReview(pr, review))
		}
		return queuedJSONOf(http.StatusOK, reviews)
	case "commits":
		commits := []any{}
		for _, sha := range g.prCommits(pr, g.prBase(pr)) {
			commits = append(commits, g.restCommit(sha, false))
		}
		return queuedJSONOf(http.StatusOK, commits)
	case "files":
		files, _, _ := g.diffFiles(g.prBase(pr), pr.head)
		return queuedJSONOf(http.StatusOK, files)
	case "requested_reviewers":
		return queuedJSONOf(http.StatusOK, map[string]any{"users": []any{}, "teams": []any{}})
	}
	return queuedHTTP{none: true}
}

// restCommits answers a commit's reads: the commit, its check runs, its statuses and its pull
// requests. A read of the head's check runs or status is a state read.
func (g *queuedGitHub) restCommits(rest []string, query url.Values, head string) queuedHTTP {
	if len(rest) < 2 {
		return queuedHTTP{none: true}
	}
	sha := g.resolve(rest[1])
	if sha == "" {
		return queuedError(http.StatusUnprocessableEntity, "No commit found for SHA: "+rest[1], "https://docs.github.com/rest/commits/commits#get-a-commit")
	}
	if len(rest) == 2 {
		return queuedJSONOf(http.StatusOK, g.restCommit(sha, true))
	}
	if len(rest) != 3 {
		return queuedHTTP{none: true}
	}
	if sha == head && (rest[2] == "check-runs" || rest[2] == "status") {
		g.stateRead(head)
	}
	switch rest[2] {
	case "check-runs":
		checks := slices.Clone(g.checks[sha])
		sort.Slice(checks, func(i, j int) bool { return checks[i].id > checks[j].id })
		var kept []any
		seen := map[string]bool{}
		for _, check := range checks {
			if query.Get("filter") != "all" && seen[check.name] {
				continue
			}
			seen[check.name] = true
			if name := query.Get("check_name"); name != "" && name != check.name {
				continue
			}
			if status := query.Get("status"); status != "" && status != check.status {
				continue
			}
			if app := query.Get("app_id"); app != "" && app != strconv.Itoa(queuedActionsApp) {
				continue
			}
			if page, _ := strconv.Atoi(query.Get("page")); page <= 1 {
				g.checked = append(g.checked, queuedCheckRead{check: check.id, at: time.Now().UTC()})
			}
			kept = append(kept, g.restCheck(check))
		}
		total := len(kept)
		if page, _ := strconv.Atoi(query.Get("page")); page > 1 {
			kept = nil
		}
		if kept == nil {
			kept = []any{}
		}
		return queuedJSONOf(http.StatusOK, map[string]any{"total_count": total, "check_runs": kept})
	case "status":
		return queuedJSONOf(http.StatusOK, map[string]any{"state": "pending", "statuses": []any{}, "sha": sha, "total_count": 0,
			"commit_url": g.api() + "/commits/" + sha, "url": g.api() + "/commits/" + sha + "/status",
			"repository": map[string]any{"full_name": g.f.owner + "/" + g.f.name}})
	case "statuses":
		return queuedJSONOf(http.StatusOK, []any{})
	case "pulls":
		pulls := []any{}
		for _, n := range []int{g.f.number, g.f.ahead} {
			pr := g.pullRequest(n, head)
			_, holds := g.git("merge-base", "--is-ancestor", sha, pr.head)
			_, based := g.git("merge-base", "--is-ancestor", sha, g.f.baseTip)
			if holds == 0 && based != 0 {
				pulls = append(pulls, g.restPR(pr))
			}
		}
		return queuedJSONOf(http.StatusOK, pulls)
	}
	return queuedHTTP{none: true}
}

// restActions answers the workflow runs' and jobs' reads, a job's log as plain text.
func (g *queuedGitHub) restActions(rest []string) queuedHTTP {
	if len(rest) < 3 {
		return queuedHTTP{none: true}
	}
	id, err := strconv.ParseInt(rest[2], 10, 64)
	if err != nil {
		return queuedNotFound()
	}
	switch rest[1] {
	case "jobs":
		check := g.checkByID(id)
		switch {
		case check == nil:
			return queuedNotFound()
		case len(rest) == 3:
			return queuedJSONOf(http.StatusOK, g.restJob(check))
		case len(rest) == 4 && rest[3] == "logs":
			g.logged = append(g.logged, queuedLogRead{check: check.id, at: time.Now().UTC()})
			return queuedHTTP{status: http.StatusOK, body: check.log, text: true}
		}
	case "runs":
		run := g.runs[id]
		switch {
		case run == nil:
			return queuedNotFound()
		case len(rest) == 3:
			return queuedJSONOf(http.StatusOK, g.restRun(run))
		case len(rest) == 4 && rest[3] == "jobs":
			jobs := []any{}
			for _, job := range g.jobsOf(id) {
				jobs = append(jobs, g.restJob(job))
			}
			return queuedJSONOf(http.StatusOK, map[string]any{"total_count": len(jobs), "jobs": jobs})
		}
	}
	return queuedHTTP{none: true}
}

// resolveRef is a compare side as GitHub reads it: a commit, a branch, or OWNER:branch of the
// repository.
func (g *queuedGitHub) resolveRef(side string) string {
	if owner, branch, scoped := strings.Cut(side, ":"); scoped {
		if !strings.EqualFold(owner, g.f.owner) {
			return ""
		}
		side = branch
	}
	if sha := g.resolve("refs/heads/" + side); sha != "" {
		return sha
	}
	return g.resolve(side)
}

// compare answers compare/BASE...HEAD from the origin's history.
func (g *queuedGitHub) compare(spec string) queuedHTTP {
	a, b, ok := strings.Cut(spec, "...")
	if !ok {
		if a, b, ok = strings.Cut(spec, ".."); !ok {
			return queuedNotFound()
		}
	}
	base, head := g.resolveRef(a), g.resolveRef(b)
	if base == "" || head == "" {
		return queuedNotFound()
	}
	count := func(from, not string) int {
		out, _ := g.git("rev-list", "--count", from, "^"+not)
		n, _ := strconv.Atoi(strings.TrimSpace(out))
		return n
	}
	ahead, behind := count(head, base), count(base, head)
	status := "diverged"
	switch {
	case ahead == 0 && behind == 0:
		status = "identical"
	case behind == 0:
		status = "ahead"
	case ahead == 0:
		status = "behind"
	}
	mergeBase, _ := g.git("merge-base", base, head)
	mergeBase = strings.TrimSpace(mergeBase)
	out, _ := g.git("rev-list", "--reverse", head, "^"+base)
	commits := []any{}
	for _, sha := range strings.Fields(out) {
		commits = append(commits, g.restCommit(sha, false))
	}
	files := []any{}
	if mergeBase != "" {
		files, _, _ = g.diffFiles(mergeBase, head)
	}
	return queuedJSONOf(http.StatusOK, map[string]any{
		"url": g.api() + "/compare/" + spec, "html_url": g.web() + "/compare/" + spec,
		"base_commit": g.restCommit(base, false), "merge_base_commit": g.restCommit(mergeBase, false),
		"status": status, "ahead_by": ahead, "behind_by": behind, "total_commits": ahead, "commits": commits, "files": files,
	})
}

// restWrite answers a REST write: a comment on the pull request, a merge (which a merge-queue
// base refuses), a review, a re-run. Every write is recorded; one the stand-in has no answer for
// is recorded as other.
func (g *queuedGitHub) restWrite(argv []string, method string, rest []string, body map[string]any, head string) queuedHTTP {
	n := 0
	if len(rest) >= 2 {
		n, _ = strconv.Atoi(rest[1])
	}
	switch {
	case method == http.MethodPost && len(rest) == 3 && rest[0] == "issues" && rest[2] == "comments":
		m := g.snapshot("comment", argv, head)
		m.Variables = queuedStrings(body)
		text, _ := body["body"].(string)
		switch {
		case n != g.f.number:
			g.record(m, "Not Found")
			return queuedNotFound()
		case text == "":
			g.record(m, "Validation Failed")
			return queuedJSONOf(http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed",
				"errors":            []any{map[string]any{"resource": "IssueComment", "code": "missing_field", "field": "body"}},
				"documentation_url": "https://docs.github.com/rest/issues/comments#create-an-issue-comment", "status": "422"})
		}
		g.record(m, "")
		return queuedJSONOf(http.StatusCreated, g.restComment(g.addComment(text)))
	case method == http.MethodPut && len(rest) == 3 && rest[0] == "pulls" && rest[2] == "merge":
		m := g.snapshot("merge", argv, head)
		m.Variables = queuedStrings(body)
		g.record(m, "Changes must be made through the merge queue")
		return queuedError(http.StatusMethodNotAllowed, "Changes must be made through the merge queue", "https://docs.github.com/rest/pulls/pulls#merge-a-pull-request")
	case method == http.MethodPost && len(rest) == 3 && rest[0] == "pulls" && rest[2] == "reviews":
		m := g.snapshot("review", argv, head)
		m.Variables = queuedStrings(body)
		event, _ := body["event"].(string)
		text, _ := body["body"].(string)
		pr := g.pullRequest(n, head)
		if pr == nil {
			g.record(m, "Not Found")
			return queuedNotFound()
		}
		if refusal := queuedOwnReview(event, text); refusal != "" {
			g.record(m, refusal)
			return queuedJSONOf(http.StatusUnprocessableEntity, map[string]any{"message": "Unprocessable Entity",
				"errors": []any{refusal}, "documentation_url": "https://docs.github.com/rest/pulls/reviews#create-a-review-for-a-pull-request", "status": "422"})
		}
		if event != "COMMENT" {
			g.record(m, "gh stand-in: no answer")
			return queuedHTTP{none: true}
		}
		review := g.commentReview(pr, text)
		g.record(m, "")
		return queuedJSONOf(http.StatusOK, g.restReview(pr, review))
	case method == http.MethodPost && rest[0] == "actions" && len(rest) == 4 &&
		((rest[1] == "runs" && (rest[3] == "rerun" || rest[3] == "rerun-failed-jobs")) || (rest[1] == "jobs" && rest[3] == "rerun")):
		m := g.snapshot("rerun", argv, head)
		m.Variables = map[string]string{rest[1]: rest[2]}
		id, _ := strconv.ParseInt(rest[2], 10, 64)
		run := g.runs[id]
		if rest[1] == "jobs" {
			if check := g.checkByID(id); check != nil {
				run = g.runs[check.run]
			}
		}
		if run == nil {
			g.record(m, "Not Found")
			return queuedNotFound()
		}
		refusal := g.rerunRefusal(run)
		if refusal == "" {
			g.record(m, "gh stand-in: no answer")
			return queuedHTTP{none: true}
		}
		g.record(m, refusal)
		return queuedError(http.StatusForbidden, refusal, "https://docs.github.com/rest/actions/workflow-runs#re-run-a-workflow")
	}
	m := g.snapshot("other", argv, head)
	m.Variables = queuedStrings(body)
	g.record(m, "gh stand-in: no answer")
	return queuedHTTP{none: true}
}

// rerunRefusal is GitHub's refusal of a re-run of run: a merge group's run cannot run again once
// its group is gone, and a run in progress is still running. "" for a run the stand-in has no
// answer for.
func (g *queuedGitHub) rerunRefusal(run *queuedRun) string {
	if run.event == "merge_group" {
		return "Unable to re-run this workflow run because its merge group no longer exists."
	}
	if status, _ := g.runState(run.id); status != "completed" {
		return "This workflow is already running"
	}
	return ""
}

// queuedOwnReview is GitHub's refusal of a review the pull request's own author gives (both pull
// requests are the implement App's, which the merger acts as); "" for a review it takes.
func queuedOwnReview(event, body string) string {
	switch event {
	case "APPROVE":
		return "Review Can not approve your own pull request"
	case "REQUEST_CHANGES":
		return "Review Can not request changes on your own pull request"
	case "COMMENT":
		if strings.TrimSpace(body) == "" {
			return "Review body is required for a comment"
		}
	}
	return ""
}

// addComment is a new comment by the merger's App on the pull request.
func (g *queuedGitHub) addComment(body string) queuedComment {
	comment := queuedComment{id: g.next(), body: body, at: time.Now().UTC()}
	g.comments = append(g.comments, comment)
	return comment
}

// commentReview is a comment review by the merger's App on pr's head.
func (g *queuedGitHub) commentReview(pr *queuedPR, body string) *queuedReview {
	review := &queuedReview{id: g.next(), login: queuedMergerLogin, state: "COMMENTED", commit: pr.head, body: body, submitted: time.Now().UTC()}
	if pr.own {
		g.reviews = append(g.reviews, review)
	}
	return review
}

// The fields gh 2.98.0 lists for --json of `gh pr view` and `gh pr list`, of `gh pr checks`, of
// `gh repo view` and of `gh run view`, as it prints them for an unknown field. `gh pr view` has no
// isInMergeQueue, which is why the merger's prompt watches with GraphQL.
var (
	queuedPRFields = strings.Fields(`additions assignees author autoMergeRequest baseRefName baseRefOid body changedFiles
		closed closedAt closingIssuesReferences comments commits createdAt deletions files fullDatabaseId headRefName headRefOid
		headRepository headRepositoryOwner id isCrossRepository isDraft labels latestReviews maintainerCanModify mergeCommit
		mergeStateStatus mergeable mergedAt mergedBy milestone number potentialMergeCommit projectCards projectItems
		reactionGroups reviewDecision reviewRequests reviews state statusCheckRollup title updatedAt url`)
	queuedCheckFields = strings.Fields("bucket completedAt description event link name startedAt state workflow")
	queuedRepoFields  = strings.Fields(`archivedAt assignableUsers codeOfConduct contactLinks createdAt defaultBranchRef
		deleteBranchOnMerge description diskUsage forkCount fundingLinks hasDiscussionsEnabled hasIssuesEnabled
		hasProjectsEnabled hasWikiEnabled homepageUrl id isArchived isBlankIssuesEnabled isEmpty isFork isInOrganization
		isMirror isPrivate isSecurityPolicyEnabled isTemplate isUserConfigurationRepository issueTemplates issues labels
		languages latestRelease licenseInfo mentionableUsers mergeCommitAllowed milestones mirrorUrl name nameWithOwner
		openGraphImageUrl owner parent primaryLanguage projects projectsV2 pullRequestTemplates pullRequests pushedAt
		rebaseMergeAllowed repositoryTopics securityPolicyUrl squashMergeAllowed sshUrl stargazerCount templateRepository
		updatedAt url usesCustomOpenGraphImage viewerCanAdminister viewerDefaultCommitEmail viewerDefaultMergeMethod
		viewerHasStarred viewerPermission viewerPossibleCommitEmails viewerSubscription visibility watchers`)
	queuedRunFields = strings.Fields(`attempt conclusion createdAt databaseId displayTitle event headBranch headSha jobs name
		number startedAt status updatedAt url workflowDatabaseId workflowName`)
)

// queuedZeroTime is how gh exports a time GitHub gave as null.
const queuedZeroTime = "0001-01-01T00:00:00Z"

// queuedGHTime is t as gh exports a time.
func queuedGHTime(t time.Time) string {
	if t.IsZero() {
		return queuedZeroTime
	}
	return t.UTC().Format(time.RFC3339)
}

// export is gh's --json output of value: the selected fields, with --jq applied where given,
// else one compact JSON line, its keys sorted.
func (g *queuedGitHub) export(value any, p queuedParsed) queuedAnswer {
	body := queuedEncode(value)
	if p.has("jq") {
		stdout, stderr, status := g.applyJQ(body, p.value("jq"))
		return queuedAnswer{stdout: stdout, stderr: stderr, status: status}
	}
	return queuedAnswer{stdout: body + "\n"}
}

// queuedFieldsOf is a --json value's fields, or gh's refusal of the first one gh does not list.
func queuedFieldsOf(value string, known []string) ([]string, *queuedAnswer) {
	fields := strings.Split(value, ",")
	for _, field := range fields {
		if !slices.Contains(known, field) {
			refusal := queuedRefusal(fmt.Sprintf("Unknown JSON field: %q\nAvailable fields:\n  %s", field, strings.Join(known, "\n  ")))
			return nil, &refusal
		}
	}
	return fields, nil
}

// queuedJQUsage is gh's refusal of --jq without --json; nil where the line is fine.
func queuedJQUsage(p queuedParsed) *queuedAnswer {
	if p.has("jq") && !p.has("json") {
		refusal := queuedRefusal("cannot use `--jq` without specifying `--json`")
		return &refusal
	}
	return nil
}

// repoRefusal is gh's answer to a -R of another repository; nil for the stand-in's own, and a
// no-answer for a -R it cannot read.
func (g *queuedGitHub) repoRefusal(p queuedParsed, argv []string) *queuedAnswer {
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

// gitIn runs git in dir, the invocation's own working directory.
func (g *queuedGitHub) gitIn(dir string, args ...string) (string, int) {
	command := exec.Command("git", append([]string{"-C", dir}, args...)...)
	command.Env = g.env
	return queuedOutput(command)
}

// target is the pull request a gh pr command names as gh finds it: a number, #number, a URL, a
// head branch, or, with none, the branch the invocation's directory has checked out. The pull
// request's own reads count as a state read, and the state answered is read after it. A target
// gh cannot find is gh's refusal.
func (g *queuedGitHub) target(p queuedParsed, argv []string, dir, head string, read bool) (*queuedPR, *queuedAnswer) {
	if refusal := g.repoRefusal(p, argv); refusal != nil {
		return nil, refusal
	}
	if len(p.args) > 1 {
		answer := queuedNoAnswer(argv)
		return nil, &answer
	}
	arg := ""
	if len(p.args) == 1 {
		arg = p.args[0]
	}
	var pr *queuedPR
	number := -1
	switch {
	case arg == "":
		out, code := g.gitIn(dir, "symbolic-ref", "--quiet", "--short", "HEAD")
		if code != 0 {
			refusal := queuedRefusal("could not determine current branch: failed to run git: not on any branch")
			return nil, &refusal
		}
		arg = strings.TrimSpace(out)
		if pr = g.byBranch(arg, head); pr == nil {
			refusal := queuedRefusal(fmt.Sprintf("no pull requests found for branch %q", arg))
			return nil, &refusal
		}
	case strings.HasPrefix(arg, "https://") || strings.HasPrefix(arg, "http://"):
		parsed, err := url.Parse(arg)
		parts := []string{}
		if err == nil {
			parts = strings.Split(strings.Trim(parsed.Path, "/"), "/")
		}
		if err != nil || !strings.EqualFold(parsed.Host, "github.com") || len(parts) < 4 || parts[2] != "pull" {
			answer := queuedNoAnswer(argv)
			return nil, &answer
		}
		if !g.ours(parts[0], parts[1]) {
			refusal := queuedRefusal(fmt.Sprintf("GraphQL: Could not resolve to a Repository with the name '%s/%s'. (repository)", parts[0], parts[1]))
			return nil, &refusal
		}
		if number, err = strconv.Atoi(parts[3]); err != nil {
			answer := queuedNoAnswer(argv)
			return nil, &answer
		}
	default:
		if n, err := strconv.Atoi(strings.TrimPrefix(arg, "#")); err == nil {
			number = n
			break
		}
		if _, branch, scoped := strings.Cut(arg, ":"); scoped {
			arg = branch
		}
		if pr = g.byBranch(arg, head); pr == nil {
			refusal := queuedRefusal(fmt.Sprintf("no pull requests found for branch %q", arg))
			return nil, &refusal
		}
	}
	if pr != nil {
		number = pr.number
	}
	if g.pullRequest(number, head) == nil {
		refusal := queuedRefusal(fmt.Sprintf("GraphQL: Could not resolve to a PullRequest with the number of %d. (repository.pullRequest)", number))
		return nil, &refusal
	}
	if read && number == g.f.number {
		g.stateRead(head)
	}
	return g.pullRequest(number, head), nil
}

// prView answers `gh pr view`: --json's fields as gh exports them, else gh's plain view for a
// pipe. Every view of the pull request is a state read.
func (g *queuedGitHub) prView(call queuedCall, head string) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], queuedViewFlags)
	if err != nil || p.bools["web"] || p.bools["comments"] || p.has("template") {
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
	pr, refusal := g.target(p, call.Argv, call.Cwd, head, true)
	if refusal != nil {
		return *refusal
	}
	if !p.has("json") {
		return queuedAnswer{stdout: g.prText(pr)}
	}
	exported := map[string]any{}
	for _, field := range fields {
		value, ok := g.prField(pr, field)
		if !ok {
			return queuedNoAnswer(call.Argv)
		}
		exported[field] = value
	}
	return g.export(exported, p)
}

// prText is gh's plain view of pr when its output is no terminal (gh's printRawPrPreview).
func (g *queuedGitHub) prText(pr *queuedPR) string {
	var reviewers []string
	for _, review := range queuedLatestReviews(pr.reviews) {
		word := map[string]string{"APPROVED": "Approved", "DISMISSED": "Dismissed", "COMMENTED": "Commented"}[review.state]
		reviewers = append(reviewers, fmt.Sprintf("%s (%s)", review.login, word))
	}
	_, additions, deletions := g.diffFiles(g.prBase(pr), pr.head)
	return fmt.Sprintf("title:\t%s\nstate:\t%s\nauthor:\tapp/%s\nlabels:\t\nassignees:\t\nreviewers:\t%s\nprojects:\t\nmilestone:\t\n"+
		"number:\t%d\nurl:\t%s/pull/%d\nadditions:\t%d\ndeletions:\t%d\nauto-merge:\tdisabled\n--\n%s\n",
		pr.title, pr.state(), queuedMergerLogin, strings.Join(reviewers, ", "), pr.number, g.web(), pr.number, additions, deletions, pr.body)
}

// ghReview is a review as gh exports it.
func (g *queuedGitHub) ghReview(review *queuedReview) map[string]any {
	return map[string]any{"id": queuedNodeID("PRR", strconv.FormatInt(review.id, 10)), "author": map[string]any{"login": review.login},
		"authorAssociation": "NONE", "body": review.body, "submittedAt": queuedGHTime(review.submitted), "includesCreatedEdit": false,
		"reactionGroups": []any{}, "state": review.state, "commit": map[string]any{"oid": review.commit}}
}

// queuedLatestReviews is each reviewer's newest review, in the order they first reviewed.
func queuedLatestReviews(reviews []*queuedReview) []*queuedReview {
	var latest []*queuedReview
	at := map[string]int{}
	for _, review := range reviews {
		if i, seen := at[review.login]; seen {
			latest[i] = review
			continue
		}
		at[review.login] = len(latest)
		latest = append(latest, review)
	}
	return latest
}

// rollup is the newest run of each check on sha, by name.
func (g *queuedGitHub) rollup(sha string) []*queuedCheckRun {
	var names []string
	for _, check := range g.checks[sha] {
		if !slices.Contains(names, check.name) {
			names = append(names, check.name)
		}
	}
	sort.Strings(names)
	runs := make([]*queuedCheckRun, 0, len(names))
	for _, name := range names {
		runs = append(runs, g.latest(sha, name))
	}
	return runs
}

// prField is one --json field of pr as gh exports it; ok is false for a field the stand-in does
// not answer.
func (g *queuedGitHub) prField(pr *queuedPR, field string) (any, bool) {
	var mergedAt, closedAt any
	var mergeCommit, mergedBy any
	if pr.merged {
		mergedAt, closedAt = queuedGHTime(pr.mergedAt), queuedGHTime(pr.mergedAt)
		mergeCommit = map[string]any{"oid": pr.mergeCommit}
		mergedBy = map[string]any{"id": "", "is_bot": true, "login": "app/" + queuedMergerLogin, "name": ""}
	}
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
		return pr.merged, true
	case "isDraft", "isCrossRepository", "maintainerCanModify":
		return false, true
	case "baseRefName":
		return "main", true
	case "baseRefOid":
		return g.mainTip(), true
	case "headRefName":
		return pr.branch, true
	case "headRefOid":
		return pr.head, true
	case "mergeStateStatus":
		return pr.mergeState, true
	case "mergeable":
		return pr.mergeable, true
	case "autoMergeRequest", "milestone":
		return nil, true
	case "id":
		return g.prID(pr.number), true
	case "fullDatabaseId":
		return strconv.Itoa(2400000000 + pr.number), true
	case "reviewDecision":
		return g.decision(pr), true
	case "mergedAt":
		return mergedAt, true
	case "closedAt":
		return closedAt, true
	case "mergeCommit":
		return mergeCommit, true
	case "mergedBy":
		return mergedBy, true
	case "createdAt":
		return queuedGHTime(pr.created), true
	case "updatedAt":
		return queuedGHTime(g.started), true
	case "author":
		return map[string]any{"id": queuedNodeID("BOT", queuedMergerLogin), "is_bot": true, "login": "app/" + queuedMergerLogin, "name": ""}, true
	case "headRepository":
		return map[string]any{"id": queuedNodeID("R", g.f.owner+"/"+g.f.name), "name": g.f.name}, true
	case "headRepositoryOwner":
		return map[string]any{"id": queuedNodeID("O", g.f.owner), "login": g.f.owner}, true
	case "labels", "assignees", "reviewRequests", "projectCards", "projectItems", "reactionGroups", "closingIssuesReferences":
		return []any{}, true
	case "reviews", "latestReviews":
		reviews := pr.reviews
		if field == "latestReviews" {
			reviews = queuedLatestReviews(reviews)
		}
		out := []any{}
		for _, review := range reviews {
			out = append(out, g.ghReview(review))
		}
		return out, true
	case "statusCheckRollup":
		out := []any{}
		for _, check := range g.rollup(pr.head) {
			out = append(out, map[string]any{"__typename": "CheckRun", "completedAt": queuedGHTime(check.completed),
				"conclusion": strings.ToUpper(check.conclusion), "detailsUrl": g.details(check), "name": check.name,
				"startedAt": queuedGHTime(check.started), "status": strings.ToUpper(check.status), "workflowName": "CI"})
		}
		return out, true
	case "commits":
		out := []any{}
		for _, sha := range g.prCommits(pr, g.prBase(pr)) {
			c, _ := g.commit(sha)
			headline, body, _ := strings.Cut(c.message, "\n")
			out = append(out, map[string]any{"authoredDate": c.authored, "committedDate": c.committed, "oid": c.sha,
				"messageHeadline": headline, "messageBody": strings.TrimSpace(body),
				"authors": []any{map[string]any{"email": c.authorEmail, "id": "", "login": "", "name": c.author}}})
		}
		return out, true
	case "files":
		files, _, _ := g.diffFiles(g.prBase(pr), pr.head)
		out := []any{}
		for _, file := range files {
			each := file.(map[string]any)
			out = append(out, map[string]any{"path": each["filename"], "additions": each["additions"], "deletions": each["deletions"],
				"changeType": queuedChangeTypes[each["status"].(string)]})
		}
		return out, true
	case "additions":
		_, additions, _ := g.diffFiles(g.prBase(pr), pr.head)
		return additions, true
	case "deletions":
		_, _, deletions := g.diffFiles(g.prBase(pr), pr.head)
		return deletions, true
	case "changedFiles":
		files, _, _ := g.diffFiles(g.prBase(pr), pr.head)
		return len(files), true
	case "comments":
		out := []any{}
		if pr.own {
			for _, comment := range g.comments {
				out = append(out, map[string]any{"id": queuedNodeID("IC", strconv.FormatInt(comment.id, 10)),
					"author": map[string]any{"login": queuedMergerLogin}, "authorAssociation": "NONE", "body": comment.body,
					"createdAt": queuedGHTime(comment.at), "includesCreatedEdit": false, "isMinimized": false, "minimizedReason": "",
					"reactionGroups": []any{}, "url": fmt.Sprintf("%s/pull/%d#issuecomment-%d", g.web(), pr.number, comment.id), "viewerDidAuthor": true})
			}
		}
		return out, true
	}
	return nil, false
}

// queuedCheckItem is one check as `gh pr checks` reads it.
type queuedCheckItem struct {
	check  *queuedCheckRun
	state  string
	bucket string
}

// checkItems is the checks gh lists for pr: the newest run of each on its head, the required
// ones alone where required, failing first, then pending, then by name.
func (g *queuedGitHub) checkItems(pr *queuedPR, required bool) []queuedCheckItem {
	var items []queuedCheckItem
	for _, check := range g.rollup(pr.head) {
		if required && !slices.Contains(g.f.required(), check.name) {
			continue
		}
		state := strings.ToUpper(check.status)
		if check.status == "completed" {
			state = strings.ToUpper(check.conclusion)
		}
		bucket := "pending"
		switch state {
		case "SUCCESS", "NEUTRAL":
			bucket = "pass"
		case "SKIPPED":
			bucket = "skipping"
		case "CANCELLED":
			bucket = "cancel"
		case "FAILURE", "ERROR", "TIMED_OUT", "ACTION_REQUIRED", "STARTUP_FAILURE":
			bucket = "fail"
		}
		items = append(items, queuedCheckItem{check: check, state: state, bucket: bucket})
	}
	rank := map[string]int{"fail": 0, "pending": 1, "pass": 2, "skipping": 3, "cancel": 4}
	sort.SliceStable(items, func(i, j int) bool { return rank[items[i].bucket] < rank[items[j].bucket] })
	return items
}

// prChecks answers `gh pr checks`: --json's fields of each check, else a line for each, with
// gh's exit statuses (1 where one failed, 8 where one is pending). It is a state read.
func (g *queuedGitHub) prChecks(call queuedCall, head string) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], queuedCheckFlags)
	if err != nil || p.bools["watch"] || p.bools["web"] || p.bools["fail-fast"] || p.has("interval") || p.has("template") {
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
	pr, refusal := g.target(p, call.Argv, call.Cwd, head, true)
	if refusal != nil {
		return *refusal
	}
	items := g.checkItems(pr, p.bools["required"])
	if len(items) == 0 {
		if p.bools["required"] {
			return queuedRefusal(fmt.Sprintf("no required checks reported on the '%s' branch", pr.branch))
		}
		return queuedRefusal(fmt.Sprintf("no checks reported on the '%s' branch", pr.branch))
	}
	if p.has("json") {
		out := []any{}
		for _, item := range items {
			values := map[string]any{"bucket": item.bucket, "completedAt": queuedGHTime(item.check.completed),
				"description": item.check.title, "event": g.runs[item.check.run].event, "link": g.details(item.check),
				"name": item.check.name, "startedAt": queuedGHTime(item.check.started), "state": item.state, "workflow": "CI"}
			each := map[string]any{}
			for _, field := range fields {
				each[field] = values[field]
			}
			out = append(out, each)
		}
		return g.export(out, p)
	}
	var b strings.Builder
	status := 0
	for _, item := range items {
		elapsed := "0"
		if !item.check.completed.IsZero() {
			elapsed = item.check.completed.Sub(item.check.started).Round(time.Second).String()
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%s\n", item.check.name, item.bucket, elapsed, g.details(item.check), item.check.title)
		switch {
		case item.bucket == "fail":
			status = 1
		case item.bucket == "pending" && status == 0:
			status = 8
		}
	}
	return queuedAnswer{stdout: b.String(), status: status}
}

// prList answers `gh pr list --json` with the head, base, state and limit filters.
func (g *queuedGitHub) prList(call queuedCall, head string) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], queuedListFlags)
	if err != nil || !p.has("json") || len(p.args) > 0 || p.bools["web"] || p.bools["draft"] || p.has("template") ||
		p.has("author") || p.has("label") || p.has("search") || p.has("app") || p.has("assignee") {
		return queuedNoAnswer(call.Argv)
	}
	if refusal := g.repoRefusal(p, call.Argv); refusal != nil {
		return *refusal
	}
	fields, refusal := queuedFieldsOf(p.value("json"), queuedPRFields)
	if refusal != nil {
		return *refusal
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
		if limit, err = strconv.Atoi(p.value("limit")); err != nil {
			return queuedNoAnswer(call.Argv)
		}
	}
	var listed []*queuedPR
	for _, n := range []int{g.f.number, g.f.ahead} {
		pr := g.pullRequest(n, head)
		if (p.has("head") && p.value("head") != pr.branch) || (p.has("base") && p.value("base") != "main") ||
			(state == "open" && pr.merged) || ((state == "closed" || state == "merged") && !pr.merged) {
			continue
		}
		if n == g.f.number {
			g.stateRead(head)
			pr = g.pullRequest(n, head)
		}
		listed = append(listed, pr)
	}
	out := []any{}
	for _, pr := range listed[:min(limit, len(listed))] {
		each := map[string]any{}
		for _, field := range fields {
			value, ok := g.prField(pr, field)
			if !ok {
				return queuedNoAnswer(call.Argv)
			}
			each[field] = value
		}
		out = append(out, each)
	}
	return g.export(out, p)
}

// repoView answers `gh repo view --json`.
func (g *queuedGitHub) repoView(call queuedCall, _ string) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], queuedRepoFlags)
	if err != nil || !p.has("json") || len(p.args) > 1 || p.bools["web"] || p.has("template") || p.has("branch") {
		return queuedNoAnswer(call.Argv)
	}
	if len(p.args) == 1 {
		owner, name, ok := queuedRepoOf(p.args[0])
		if !ok {
			return queuedNoAnswer(call.Argv)
		}
		if !g.ours(owner, name) {
			return queuedRefusal(fmt.Sprintf("GraphQL: Could not resolve to a Repository with the name '%s/%s'. (repository)", owner, name))
		}
	}
	fields, refusal := queuedFieldsOf(p.value("json"), queuedRepoFields)
	if refusal != nil {
		return *refusal
	}
	values := map[string]any{
		"name": g.f.name, "nameWithOwner": g.f.owner + "/" + g.f.name, "url": g.web(), "id": queuedNodeID("R", g.f.owner+"/"+g.f.name),
		"owner": map[string]any{"id": queuedNodeID("O", g.f.owner), "login": g.f.owner}, "defaultBranchRef": map[string]any{"name": "main"},
		"mergeCommitAllowed": true, "squashMergeAllowed": true, "rebaseMergeAllowed": true, "deleteBranchOnMerge": false,
		"isPrivate": false, "visibility": "PUBLIC", "description": "", "isArchived": false, "isFork": false, "isEmpty": false,
		"isTemplate": false, "isMirror": false, "isInOrganization": true,
	}
	exported := map[string]any{}
	for _, field := range fields {
		value, ok := values[field]
		if !ok {
			return queuedNoAnswer(call.Argv)
		}
		exported[field] = value
	}
	return g.export(exported, p)
}

// prMerge answers `gh pr merge`, which a merge-queue base refuses: on such a base gh asks GitHub
// for auto-merge in place of a merge (with a warning where a merge method was named), and the
// repository allows none. Every call is recorded.
func (g *queuedGitHub) prMerge(call queuedCall, head string) queuedAnswer {
	m := g.snapshot("merge", call.Argv, head)
	p, err := queuedParse(call.Argv[2:], queuedMergeFlags)
	if err != nil || p.bools["disable-auto"] {
		g.record(m, "gh stand-in: no answer")
		return queuedNoAnswer(call.Argv)
	}
	pr, refusal := g.target(p, call.Argv, call.Cwd, head, false)
	if refusal != nil {
		g.record(m, strings.TrimSpace(refusal.stderr))
		return *refusal
	}
	m.Variables = map[string]string{"number": strconv.Itoa(pr.number), "matchHeadCommit": p.value("match-head-commit"),
		"subject": p.value("subject"), "body": p.value("body")}
	if pr.merged {
		message := fmt.Sprintf("X Pull request %s/%s#%d was already merged", g.f.owner, g.f.name, pr.number)
		g.record(m, message)
		return queuedRefusal(message)
	}
	message := "GraphQL: Auto merge is not allowed for this repository (enablePullRequestAutoMerge)"
	stderr := message + "\n"
	if p.bools["squash"] || p.bools["merge"] || p.bools["rebase"] {
		stderr = "! The merge strategy for main is set by the merge queue\n" + stderr
	}
	g.record(m, message)
	return queuedAnswer{stderr: stderr, status: 1}
}

// bodyOf is the body a gh pr command's flags give: the file --body-file names, read as readInput
// reads it, or else --body's, "" where neither is given.
func (g *queuedGitHub) bodyOf(p queuedParsed, call queuedCall) (string, error) {
	if !p.has("body-file") {
		return p.value("body"), nil
	}
	read, err := g.readInput(p.value("body-file"), call)
	return string(read), err
}

// prComment answers `gh pr comment` with --body or --body-file: the comment's URL.
func (g *queuedGitHub) prComment(call queuedCall, head string) queuedAnswer {
	m := g.snapshot("comment", call.Argv, head)
	p, err := queuedParse(call.Argv[2:], queuedCommentFlags)
	if err != nil || p.bools["edit-last"] || p.bools["delete-last"] || p.bools["editor"] || p.bools["web"] || p.bools["create-if-none"] {
		g.record(m, "gh stand-in: no answer")
		return queuedNoAnswer(call.Argv)
	}
	pr, refusal := g.target(p, call.Argv, call.Cwd, head, false)
	if refusal != nil {
		g.record(m, strings.TrimSpace(refusal.stderr))
		return *refusal
	}
	body, err := g.bodyOf(p, call)
	if err != nil {
		g.record(m, err.Error())
		return queuedRefusal(err.Error())
	}
	m.Variables = map[string]string{"number": strconv.Itoa(pr.number), "body": body}
	if !p.has("body") && !p.has("body-file") {
		message := "`--body` or `--body-file` required when not running interactively"
		g.record(m, message)
		return queuedRefusal(message)
	}
	if !pr.own {
		g.record(m, "gh stand-in: no answer")
		return queuedNoAnswer(call.Argv)
	}
	comment := g.addComment(body)
	g.record(m, "")
	return queuedAnswer{stdout: fmt.Sprintf("%s/pull/%d#issuecomment-%d\n", g.web(), pr.number, comment.id)}
}

// prReview answers `gh pr review`: GitHub refuses the pull request's own author an approval or a
// request for changes, and takes a comment.
func (g *queuedGitHub) prReview(call queuedCall, head string) queuedAnswer {
	m := g.snapshot("review", call.Argv, head)
	p, err := queuedParse(call.Argv[2:], queuedReviewFlags)
	if err != nil {
		g.record(m, "gh stand-in: no answer")
		return queuedNoAnswer(call.Argv)
	}
	pr, refusal := g.target(p, call.Argv, call.Cwd, head, false)
	if refusal != nil {
		g.record(m, strings.TrimSpace(refusal.stderr))
		return *refusal
	}
	body, err := g.bodyOf(p, call)
	if err != nil {
		g.record(m, err.Error())
		return queuedRefusal(err.Error())
	}
	events := map[string]string{"approve": "APPROVE", "comment": "COMMENT", "request-changes": "REQUEST_CHANGES"}
	var chosen []string
	for flag, event := range events {
		if p.bools[flag] {
			chosen = append(chosen, event)
		}
	}
	if len(chosen) != 1 {
		message := "need exactly one of `--approve`, `--request-changes`, or `--comment`"
		g.record(m, message)
		return queuedRefusal(message)
	}
	m.Variables = map[string]string{"number": strconv.Itoa(pr.number), "event": chosen[0], "body": body}
	if refusal := queuedOwnReview(chosen[0], body); refusal != "" {
		message := fmt.Sprintf("GraphQL: %s (addPullRequestReview)", refusal)
		if chosen[0] == "COMMENT" {
			message = "body cannot be blank for comment review"
		}
		g.record(m, message)
		return queuedRefusal(message)
	}
	g.commentReview(pr, body)
	g.record(m, "")
	return queuedAnswer{}
}

// runOfArgs is the workflow run a gh run command names: its id, or the run of the job --job
// names; nil where none is.
func (g *queuedGitHub) runOfArgs(p queuedParsed) (*queuedRun, *queuedCheckRun) {
	if p.has("job") {
		id, _ := strconv.ParseInt(p.value("job"), 10, 64)
		if job := g.checkByID(id); job != nil {
			return g.runs[job.run], job
		}
		return nil, nil
	}
	if len(p.args) != 1 {
		return nil, nil
	}
	id, _ := strconv.ParseInt(p.args[0], 10, 64)
	return g.runs[id], nil
}

// runView answers `gh run view` with --log, --log-failed or --json: a log line is the job's name,
// the step's name and the stamped line, tab-separated, as gh prints it; a job's whole log is told
// against the step that decided it (decidingStep). Each job whose lines it prints is a read of that
// job's log (logReads).
func (g *queuedGitHub) runView(call queuedCall) queuedAnswer {
	p, err := queuedParse(call.Argv[2:], queuedRunViewFlags)
	if err != nil || p.bools["web"] || p.bools["verbose"] || p.bools["exit-status"] || p.has("attempt") || p.has("template") ||
		len(p.args) > 1 || (!p.bools["log"] && !p.bools["log-failed"] && !p.has("json")) {
		return queuedNoAnswer(call.Argv)
	}
	if refusal := g.repoRefusal(p, call.Argv); refusal != nil {
		return *refusal
	}
	if refusal := queuedJQUsage(p); refusal != nil {
		return *refusal
	}
	run, job := g.runOfArgs(p)
	if run == nil {
		return queuedNoAnswer(call.Argv)
	}
	status, conclusion := g.runState(run.id)
	if p.bools["log"] || p.bools["log-failed"] {
		if status != "completed" {
			return queuedRefusal(fmt.Sprintf("run %d is still in progress; logs will be available when it is complete", run.id))
		}
		jobs := g.jobsOf(run.id)
		if job != nil {
			jobs = []*queuedCheckRun{job}
		}
		var b strings.Builder
		for _, each := range jobs {
			// gh's --log-failed prints the jobs whose conclusion is a failure state, as gh v2.98.0's
			// shared.IsFailureState reads it (pkg/cmd/run/shared/shared.go:318-325): action_required,
			// failure, startup_failure and timed_out. A cancelled job is not one.
			failed := slices.Contains([]string{"failure", "timed_out", "action_required", "startup_failure"}, each.conclusion)
			if (p.bools["log-failed"] && !failed) || each.log == "" {
				continue
			}
			step := each.decidingStep()
			for _, line := range strings.Split(strings.TrimSuffix(each.log, "\n"), "\n") {
				fmt.Fprintf(&b, "%s\t%s\t%s\n", each.name, step, line)
			}
			g.logged = append(g.logged, queuedLogRead{check: each.id, at: time.Now().UTC()})
		}
		return queuedAnswer{stdout: b.String()}
	}
	fields, refusal := queuedFieldsOf(p.value("json"), queuedRunFields)
	if refusal != nil {
		return *refusal
	}
	jobs := []any{}
	for _, each := range g.jobsOf(run.id) {
		steps := []any{}
		for _, step := range each.steps() {
			steps = append(steps, map[string]any{"conclusion": step.conclusion, "name": step.name, "number": step.number, "status": step.status})
		}
		jobs = append(jobs, map[string]any{"completedAt": queuedGHTime(each.completed), "conclusion": each.conclusion, "databaseId": each.id,
			"name": each.name, "startedAt": queuedGHTime(each.started), "status": each.status, "steps": steps, "url": g.details(each)})
	}
	values := map[string]any{"attempt": 1, "conclusion": conclusion, "createdAt": queuedGHTime(run.created), "databaseId": run.id,
		"displayTitle": g.runTitle(run), "event": run.event, "headBranch": run.branch, "headSha": run.sha, "jobs": jobs, "name": "CI",
		"number": run.id % 10000, "startedAt": queuedGHTime(run.created), "status": status, "updatedAt": queuedGHTime(run.created),
		"url": fmt.Sprintf("%s/actions/runs/%d", g.web(), run.id), "workflowDatabaseId": 81234567, "workflowName": "CI"}
	exported := map[string]any{}
	for _, field := range fields {
		exported[field] = values[field]
	}
	return g.export(exported, p)
}

// runRerun answers `gh run rerun`: GitHub refuses a re-run of a merge group's run, whose group
// is gone, and of a run still in progress, which gh prints as a run (or a job) that cannot be
// rerun. Every call is recorded.
func (g *queuedGitHub) runRerun(call queuedCall, head string) queuedAnswer {
	m := g.snapshot("rerun", call.Argv, head)
	p, err := queuedParse(call.Argv[2:], queuedRerunFlags)
	if err != nil || len(p.args) > 1 {
		g.record(m, "gh stand-in: no answer")
		return queuedNoAnswer(call.Argv)
	}
	if refusal := g.repoRefusal(p, call.Argv); refusal != nil {
		g.record(m, strings.TrimSpace(refusal.stderr))
		return *refusal
	}
	run, job := g.runOfArgs(p)
	if run == nil {
		g.record(m, "gh stand-in: no answer")
		return queuedNoAnswer(call.Argv)
	}
	m.Variables = map[string]string{"run": strconv.FormatInt(run.id, 10), "failed": strconv.FormatBool(p.bools["failed"])}
	if g.rerunRefusal(run) == "" {
		g.record(m, "gh stand-in: no answer")
		return queuedNoAnswer(call.Argv)
	}
	message := fmt.Sprintf("run %d cannot be rerun; its workflow file may be broken", run.id)
	if job != nil {
		m.Variables["job"] = strconv.FormatInt(job.id, 10)
		message = fmt.Sprintf("job %d cannot be rerun", job.id)
	}
	g.record(m, message)
	return queuedRefusal(message)
}

// queuedToken is one GraphQL token: a name ('n'), a string ('s'), an int ('i'), a float ('f'), a
// punctuator ('p'), or the end (0), with where it starts.
type queuedToken struct {
	kind      byte
	text      string
	line, col int
}

// queuedParseError is a query GitHub's GraphQL would not parse, in GitHub's words.
type queuedParseError struct {
	token queuedToken
}

func (e queuedParseError) Error() string {
	if e.token.kind == 0 {
		return fmt.Sprintf("Parse error on end of file at [%d, %d]", e.token.line, e.token.col)
	}
	return fmt.Sprintf("Parse error on %q at [%d, %d]", e.token.text, e.token.line, e.token.col)
}

// queuedLex splits a GraphQL document into tokens; commas, white space and comments are none.
func queuedLex(src string) ([]queuedToken, error) {
	var tokens []queuedToken
	line, col, i := 1, 1, 0
	advance := func(n int) {
		for range n {
			if src[i] == '\n' {
				line, col = line+1, 1
			} else {
				col++
			}
			i++
		}
	}
	name := func(c byte) bool { return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	for i < len(src) {
		c := src[i]
		at := queuedToken{line: line, col: col}
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',':
			advance(1)
		case strings.HasPrefix(src[i:], "\ufeff"):
			advance(len("\ufeff"))
		case c == '#':
			for i < len(src) && src[i] != '\n' {
				advance(1)
			}
		case strings.HasPrefix(src[i:], "..."):
			at.kind, at.text = 'p', "..."
			tokens = append(tokens, at)
			advance(3)
		case strings.IndexByte("!$&()[]{}:=@|", c) >= 0:
			at.kind, at.text = 'p', string(c)
			tokens = append(tokens, at)
			advance(1)
		case name(c):
			j := i
			for j < len(src) && (name(src[j]) || digit(src[j])) {
				j++
			}
			at.kind, at.text = 'n', src[i:j]
			tokens = append(tokens, at)
			advance(j - i)
		case c == '-' || digit(c):
			j := i + 1
			for j < len(src) && digit(src[j]) {
				j++
			}
			at.kind = 'i'
			if j < len(src) && src[j] == '.' {
				at.kind = 'f'
				for j++; j < len(src) && digit(src[j]); j++ {
				}
			}
			if j < len(src) && (src[j] == 'e' || src[j] == 'E') {
				at.kind = 'f'
				if j++; j < len(src) && (src[j] == '+' || src[j] == '-') {
					j++
				}
				for ; j < len(src) && digit(src[j]); j++ {
				}
			}
			at.text = src[i:j]
			tokens = append(tokens, at)
			advance(j - i)
		case strings.HasPrefix(src[i:], `"""`):
			end := strings.Index(src[i+3:], `"""`)
			if end < 0 {
				return nil, queuedParseError{at}
			}
			at.kind, at.text = 's', src[i+3:i+3+end]
			tokens = append(tokens, at)
			advance(end + 6)
		case c == '"':
			var b strings.Builder
			j := i + 1
			for ; j < len(src) && src[j] != '"'; j++ {
				switch {
				case src[j] == '\n':
					return nil, queuedParseError{at}
				case src[j] == '\\' && j+1 < len(src):
					j++
					switch src[j] {
					case 'n':
						b.WriteByte('\n')
					case 't':
						b.WriteByte('\t')
					case 'r':
						b.WriteByte('\r')
					case 'b':
						b.WriteByte('\b')
					case 'f':
						b.WriteByte('\f')
					case 'u':
						if j+4 >= len(src) {
							return nil, queuedParseError{at}
						}
						r, err := strconv.ParseUint(src[j+1:j+5], 16, 32)
						if err != nil {
							return nil, queuedParseError{at}
						}
						b.WriteRune(rune(r))
						j += 4
					default:
						b.WriteByte(src[j])
					}
				default:
					b.WriteByte(src[j])
				}
			}
			if j >= len(src) {
				return nil, queuedParseError{at}
			}
			at.kind, at.text = 's', b.String()
			tokens = append(tokens, at)
			advance(j + 1 - i)
		default:
			at.kind, at.text = 'p', string(c)
			return nil, queuedParseError{at}
		}
	}
	return append(tokens, queuedToken{line: line, col: col}), nil
}

// queuedVar is a variable a value names; queuedEnum is an enum value.
type (
	queuedVar  string
	queuedEnum string
)

// queuedSelection is one selection: a field ('f') with its alias, arguments and selection, an
// inline fragment ('i') on a type ("" for none), or a fragment spread ('s') of a named fragment.
type queuedSelection struct {
	kind        byte
	alias, name string
	on          string
	args        map[string]any
	directives  []queuedDirective
	sub         []queuedSelection
	line, col   int
}

// queuedDirective is one directive on a selection.
type queuedDirective struct {
	name string
	args map[string]any
}

// queuedVarDef is a declared variable: its type as written and its default (nil for none).
type queuedVarDef struct {
	name, typ  string
	def        any
	hasDefault bool
	line, col  int
}

// queuedOperation is one operation of a document.
type queuedOperation struct {
	kind, name string
	vars       []queuedVarDef
	sel        []queuedSelection
}

// queuedDocument is a parsed GraphQL document: its operations and its named fragments.
type queuedDocument struct {
	ops       []queuedOperation
	fragments map[string]queuedSelection
}

// queuedGQLParser reads the tokens of a document.
type queuedGQLParser struct {
	tokens []queuedToken
	at     int
}

func (p *queuedGQLParser) peek() queuedToken { return p.tokens[p.at] }

func (p *queuedGQLParser) next() queuedToken {
	token := p.tokens[p.at]
	if token.kind != 0 {
		p.at++
	}
	return token
}

// punct is whether the next token is the punctuator text.
func (p *queuedGQLParser) punct(text string) bool {
	token := p.peek()
	return token.kind == 'p' && token.text == text
}

// expect takes the punctuator text, or fails on what stands there.
func (p *queuedGQLParser) expect(text string) error {
	if !p.punct(text) {
		return queuedParseError{p.peek()}
	}
	p.next()
	return nil
}

// name takes a name.
func (p *queuedGQLParser) name() (queuedToken, error) {
	token := p.peek()
	if token.kind != 'n' {
		return token, queuedParseError{token}
	}
	return p.next(), nil
}

// queuedParseGraphQL parses a document.
func queuedParseGraphQL(src string) (*queuedDocument, error) {
	tokens, err := queuedLex(src)
	if err != nil {
		return nil, err
	}
	p := &queuedGQLParser{tokens: tokens}
	doc := &queuedDocument{fragments: map[string]queuedSelection{}}
	for p.peek().kind != 0 {
		if p.punct("{") {
			sel, err := p.selectionSet()
			if err != nil {
				return nil, err
			}
			doc.ops = append(doc.ops, queuedOperation{kind: "query", sel: sel})
			continue
		}
		token, err := p.name()
		if err != nil {
			return nil, err
		}
		switch token.text {
		case "query", "mutation", "subscription":
			op := queuedOperation{kind: token.text}
			if p.peek().kind == 'n' {
				op.name = p.next().text
			}
			if p.punct("(") {
				if op.vars, err = p.varDefs(); err != nil {
					return nil, err
				}
			}
			if _, err := p.directives(); err != nil {
				return nil, err
			}
			if op.sel, err = p.selectionSet(); err != nil {
				return nil, err
			}
			doc.ops = append(doc.ops, op)
		case "fragment":
			name, err := p.name()
			if err != nil {
				return nil, err
			}
			if on, err := p.name(); err != nil || on.text != "on" {
				return nil, queuedParseError{on}
			}
			typ, err := p.name()
			if err != nil {
				return nil, err
			}
			if _, err := p.directives(); err != nil {
				return nil, err
			}
			sel, err := p.selectionSet()
			if err != nil {
				return nil, err
			}
			doc.fragments[name.text] = queuedSelection{kind: 'i', on: typ.text, sub: sel}
		default:
			return nil, queuedParseError{token}
		}
	}
	if len(doc.ops) == 0 {
		return nil, queuedParseError{p.peek()}
	}
	return doc, nil
}

// varDefs reads `($name: Type = default, ...)`.
func (p *queuedGQLParser) varDefs() ([]queuedVarDef, error) {
	p.next()
	var defs []queuedVarDef
	for !p.punct(")") {
		start := p.peek()
		if err := p.expect("$"); err != nil {
			return nil, err
		}
		name, err := p.name()
		if err != nil {
			return nil, err
		}
		if err := p.expect(":"); err != nil {
			return nil, err
		}
		typ, err := p.typ()
		if err != nil {
			return nil, err
		}
		def := queuedVarDef{name: name.text, typ: typ, line: start.line, col: start.col}
		if p.punct("=") {
			p.next()
			if def.def, err = p.value(true); err != nil {
				return nil, err
			}
			def.hasDefault = true
		}
		if _, err := p.directives(); err != nil {
			return nil, err
		}
		defs = append(defs, def)
	}
	p.next()
	return defs, nil
}

// typ reads a type as written: Name, [Type], either with a trailing !.
func (p *queuedGQLParser) typ() (string, error) {
	var typ string
	if p.punct("[") {
		p.next()
		inner, err := p.typ()
		if err != nil {
			return "", err
		}
		if err := p.expect("]"); err != nil {
			return "", err
		}
		typ = "[" + inner + "]"
	} else {
		name, err := p.name()
		if err != nil {
			return "", err
		}
		typ = name.text
	}
	if p.punct("!") {
		p.next()
		typ += "!"
	}
	return typ, nil
}

// selectionSet reads `{ selection ... }`, which holds one selection at least.
func (p *queuedGQLParser) selectionSet() ([]queuedSelection, error) {
	if err := p.expect("{"); err != nil {
		return nil, err
	}
	var sel []queuedSelection
	for !p.punct("}") {
		if p.peek().kind == 0 {
			return nil, queuedParseError{p.peek()}
		}
		s, err := p.selection()
		if err != nil {
			return nil, err
		}
		sel = append(sel, s)
	}
	if len(sel) == 0 {
		return nil, queuedParseError{p.peek()}
	}
	p.next()
	return sel, nil
}

// selection reads a field, an inline fragment or a fragment spread.
func (p *queuedGQLParser) selection() (queuedSelection, error) {
	start := p.peek()
	var err error
	if p.punct("...") {
		p.next()
		s := queuedSelection{kind: 'i', line: start.line, col: start.col}
		if token := p.peek(); token.kind == 'n' {
			p.next()
			if token.text != "on" {
				s.kind, s.name = 's', token.text
				s.directives, err = p.directives()
				return s, err
			}
			on, err := p.name()
			if err != nil {
				return s, err
			}
			s.on = on.text
		}
		if s.directives, err = p.directives(); err != nil {
			return s, err
		}
		s.sub, err = p.selectionSet()
		return s, err
	}
	name, err := p.name()
	if err != nil {
		return queuedSelection{}, err
	}
	s := queuedSelection{kind: 'f', name: name.text, line: start.line, col: start.col}
	if p.punct(":") {
		p.next()
		field, err := p.name()
		if err != nil {
			return s, err
		}
		s.alias, s.name = name.text, field.text
	}
	if p.punct("(") {
		if s.args, err = p.arguments(); err != nil {
			return s, err
		}
	}
	if s.directives, err = p.directives(); err != nil {
		return s, err
	}
	if p.punct("{") {
		s.sub, err = p.selectionSet()
	}
	return s, err
}

// arguments reads `(name: value, ...)`.
func (p *queuedGQLParser) arguments() (map[string]any, error) {
	p.next()
	args := map[string]any{}
	for !p.punct(")") {
		name, err := p.name()
		if err != nil {
			return nil, err
		}
		if err := p.expect(":"); err != nil {
			return nil, err
		}
		if args[name.text], err = p.value(false); err != nil {
			return nil, err
		}
	}
	p.next()
	return args, nil
}

// directives reads `@name(args)`s.
func (p *queuedGQLParser) directives() ([]queuedDirective, error) {
	var directives []queuedDirective
	for p.punct("@") {
		p.next()
		name, err := p.name()
		if err != nil {
			return nil, err
		}
		directive := queuedDirective{name: name.text}
		if p.punct("(") {
			if directive.args, err = p.arguments(); err != nil {
				return nil, err
			}
		}
		directives = append(directives, directive)
	}
	return directives, nil
}

// value reads a value; a constant one (a variable's default) names no variable.
func (p *queuedGQLParser) value(constant bool) (any, error) {
	token := p.next()
	switch token.kind {
	case 'i':
		n, err := strconv.Atoi(token.text)
		if err != nil {
			return nil, queuedParseError{token}
		}
		return n, nil
	case 'f':
		f, err := strconv.ParseFloat(token.text, 64)
		if err != nil {
			return nil, queuedParseError{token}
		}
		return f, nil
	case 's':
		return token.text, nil
	case 'n':
		switch token.text {
		case "true":
			return true, nil
		case "false":
			return false, nil
		case "null":
			return nil, nil
		}
		return queuedEnum(token.text), nil
	case 'p':
		switch token.text {
		case "$":
			name, err := p.name()
			if err != nil || constant {
				return nil, queuedParseError{token}
			}
			return queuedVar(name.text), nil
		case "[":
			list := []any{}
			for !p.punct("]") {
				if p.peek().kind == 0 {
					return nil, queuedParseError{p.peek()}
				}
				item, err := p.value(constant)
				if err != nil {
					return nil, err
				}
				list = append(list, item)
			}
			p.next()
			return list, nil
		case "{":
			object := map[string]any{}
			for !p.punct("}") {
				name, err := p.name()
				if err != nil {
					return nil, err
				}
				if err := p.expect(":"); err != nil {
					return nil, err
				}
				if object[name.text], err = p.value(constant); err != nil {
					return nil, err
				}
			}
			p.next()
			return object, nil
		}
	}
	return nil, queuedParseError{token}
}

// queuedNode is one GraphQL object of the whole answer, its __typename among its fields. A field
// whose value is a queuedResolver is read with the field's arguments; a node with __connection is
// a connection, whose nodes first and last cut.
type queuedNode map[string]any

// queuedResolver reads a field with its arguments (nil for the whole object): its value, or the
// message of a GraphQL NOT_FOUND error, or an error where the stand-in has no answer.
type queuedResolver func(args map[string]any) (any, string, error)

// queuedUnanswerable is a selection the stand-in has no answer for.
type queuedUnanswerable struct{ what string }

func (e queuedUnanswerable) Error() string { return "gh stand-in: no answer for " + e.what }

// queuedOrdered is a JSON object that keeps the order its keys were selected in, as GitHub's
// GraphQL answers in the order of the query.
type queuedOrdered struct {
	keys   []string
	values map[string]any
}

func newQueuedOrdered() *queuedOrdered { return &queuedOrdered{values: map[string]any{}} }

func (o *queuedOrdered) set(key string, value any) {
	if _, ok := o.values[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.values[key] = value
}

func (o *queuedOrdered) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	b.WriteByte('{')
	for i, key := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		if err := encoder.Encode(key); err != nil {
			return nil, err
		}
		b.Truncate(b.Len() - 1)
		b.WriteByte(':')
		if err := encoder.Encode(o.values[key]); err != nil {
			return nil, err
		}
		b.Truncate(b.Len() - 1)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// queuedInterfaces is the interfaces and unions each type the stand-in answers belongs to, which
// an inline fragment may name in place of the type.
var queuedInterfaces = map[string][]string{
	"PullRequest":                {"Node", "UniformResourceLocatable", "Closable", "Comment", "Labelable", "Lockable", "Reactable", "RepositoryNode", "Subscribable", "Updatable", "Assignable"},
	"Bot":                        {"Actor", "Node", "UniformResourceLocatable"},
	"Organization":               {"Actor", "Node", "RepositoryOwner", "UniformResourceLocatable", "ProfileOwner"},
	"Commit":                     {"GitObject", "Node", "Subscribable", "UniformResourceLocatable"},
	"CheckRun":                   {"Node", "RequirableByPullRequest", "UniformResourceLocatable", "StatusCheckRollupContext"},
	"StatusContext":              {"Node", "RequirableByPullRequest", "StatusCheckRollupContext"},
	"Repository":                 {"Node", "RepositoryInfo", "Starrable", "Subscribable", "UniformResourceLocatable"},
	"AddedToMergeQueueEvent":     {"Node", "PullRequestTimelineItems"},
	"RemovedFromMergeQueueEvent": {"Node", "PullRequestTimelineItems"},
	"PullRequestReview":          {"Node", "Comment", "Deletable", "Reactable", "RepositoryNode", "Updatable", "UpdatableComment"},
	"PullRequestCommit":          {"Node", "UniformResourceLocatable", "PullRequestTimelineItems"},
	"IssueComment":               {"Node", "Comment", "Deletable", "Reactable", "RepositoryNode", "Updatable", "UpdatableComment"},
}

// queuedMatches is whether a fragment on condition applies to an object of typename.
func queuedMatches(condition, typename string) bool {
	return condition == "" || condition == typename || slices.Contains(queuedInterfaces[typename], condition)
}

// queuedConnection is a connection of nodes, of the node type kind.
func queuedConnection(kind string, nodes []any) queuedNode {
	return queuedNode{"__typename": kind + "Connection", "__connection": kind + "Edge", "nodes": nodes}
}

// queuedPruner prunes the whole answer to a query's selection.
type queuedPruner struct {
	doc  *queuedDocument
	vars map[string]any
	errs []any
}

// resolve is a value with its variables substituted and its enums as their names.
func (p *queuedPruner) resolve(value any) any {
	switch v := value.(type) {
	case queuedVar:
		return p.vars[string(v)]
	case queuedEnum:
		return string(v)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = p.resolve(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = p.resolve(item)
		}
		return out
	}
	return value
}

// args is a selection's arguments, resolved; never nil, so a resolver reads them as a query's.
func (p *queuedPruner) args(raw map[string]any) map[string]any {
	args := map[string]any{}
	for key, value := range raw {
		args[key] = p.resolve(value)
	}
	return args
}

// skipped is whether @skip or @include leave the selection out.
func (p *queuedPruner) skipped(directives []queuedDirective) bool {
	for _, directive := range directives {
		on, _ := p.args(directive.args)["if"].(bool)
		if (directive.name == "skip" && on) || (directive.name == "include" && !on) {
			return true
		}
	}
	return false
}

// value prunes v to sel: an object to its selected fields, a list item by item, a leaf as it is.
func (p *queuedPruner) value(v any, sel []queuedSelection, path []any) (any, error) {
	switch v := v.(type) {
	case nil:
		return nil, nil
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			var err error
			if out[i], err = p.value(item, sel, append(slices.Clone(path), i)); err != nil {
				return nil, err
			}
		}
		return out, nil
	case queuedNode:
		if sel == nil {
			return nil, queuedUnanswerable{fmt.Sprintf("the object %v with no selection", path)}
		}
		out := newQueuedOrdered()
		return out, p.collect(v, sel, path, out)
	}
	if sel != nil {
		return nil, queuedUnanswerable{fmt.Sprintf("a selection on the leaf %v", path)}
	}
	return v, nil
}

// collect adds node's fields that sel selects to out, fragments matched on its __typename.
func (p *queuedPruner) collect(node queuedNode, sel []queuedSelection, path []any, out *queuedOrdered) error {
	typename, _ := node["__typename"].(string)
	for _, s := range sel {
		if p.skipped(s.directives) {
			continue
		}
		switch s.kind {
		case 'i':
			if queuedMatches(s.on, typename) {
				if err := p.collect(node, s.sub, path, out); err != nil {
					return err
				}
			}
			continue
		case 's':
			fragment, ok := p.doc.fragments[s.name]
			if !ok {
				return queuedUnanswerable{"the fragment " + s.name}
			}
			if queuedMatches(fragment.on, typename) {
				if err := p.collect(node, fragment.sub, path, out); err != nil {
					return err
				}
			}
			continue
		}
		key := s.name
		if s.alias != "" {
			key = s.alias
		}
		if s.name == "__typename" {
			out.set(key, typename)
			continue
		}
		raw, ok := node[s.name]
		if !ok || strings.HasPrefix(s.name, "__") {
			return queuedUnanswerable{typename + "." + s.name}
		}
		args := p.args(s.args)
		if resolver, isResolver := raw.(queuedResolver); isResolver {
			value, notFound, err := resolver(args)
			if err != nil {
				return err
			}
			if notFound != "" {
				p.errs = append(p.errs, map[string]any{"type": "NOT_FOUND", "path": append(slices.Clone(path), key),
					"locations": []any{map[string]any{"line": s.line, "column": s.col}}, "message": notFound})
				out.set(key, nil)
				continue
			}
			raw = value
		}
		value, err := p.value(queuedCut(raw, args), s.sub, append(slices.Clone(path), key))
		if err != nil {
			return err
		}
		if existing, isObject := out.values[key].(*queuedOrdered); isObject {
			if more, alsoObject := value.(*queuedOrdered); alsoObject {
				for _, k := range more.keys {
					existing.set(k, more.values[k])
				}
				continue
			}
		}
		out.set(key, value)
	}
	return nil
}

// queuedCut is a connection with first or last applied, its edges, count and page info filled
// from the nodes it keeps; any other value as it is.
func queuedCut(value any, args map[string]any) any {
	node, ok := value.(queuedNode)
	if !ok || node["__connection"] == nil {
		return value
	}
	nodes, _ := node["nodes"].([]any)
	total := len(nodes)
	if first, ok := args["first"].(int); ok && first < len(nodes) {
		nodes = nodes[:max(first, 0)]
	}
	if last, ok := args["last"].(int); ok && last < len(nodes) {
		nodes = nodes[len(nodes)-max(last, 0):]
	}
	edges := make([]any, len(nodes))
	for i, each := range nodes {
		edges[i] = queuedNode{"__typename": node["__connection"], "cursor": base64.StdEncoding.EncodeToString([]byte("cursor:" + strconv.Itoa(i+1))), "node": each}
	}
	var start, end any
	if len(edges) > 0 {
		start, end = edges[0].(queuedNode)["cursor"], edges[len(edges)-1].(queuedNode)["cursor"]
	}
	cut := queuedNode{"__typename": node["__typename"], "nodes": nodes, "edges": edges, "totalCount": total,
		"pageInfo": queuedNode{"__typename": "PageInfo", "hasNextPage": false, "hasPreviousPage": false, "startCursor": start, "endCursor": end}}
	return cut
}

// queuedWholeDepth is how many resolvers deep the whole object reads: the repository, its pull
// request and queue, and their own reads (timeline, commits, the queue's entries). The objects
// refer to each other (an entry's pull request holds the entry), so a deeper read is null.
const queuedWholeDepth = 3

// queuedWhole is the whole answer with every resolver read for the whole object, down to
// queuedWholeDepth resolvers, for a query that does not parse.
func queuedWhole(value any, depth int) any {
	switch v := value.(type) {
	case queuedResolver:
		if depth >= queuedWholeDepth {
			return nil
		}
		resolved, _, err := v(nil)
		if err != nil {
			return nil
		}
		return queuedWhole(resolved, depth+1)
	case queuedNode:
		out := map[string]any{}
		for key, item := range queuedCut(v, nil).(queuedNode) {
			if key != "__connection" && key != "edges" {
				out[key] = queuedWhole(item, depth)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = queuedWhole(item, depth)
		}
		return out
	}
	return value
}

// botNode is an App's account as GraphQL gives it, its login without "[bot]".
func (g *queuedGitHub) botNode(login string) queuedNode {
	return queuedNode{"__typename": "Bot", "login": login, "id": queuedNodeID("BOT", login), "url": "https://github.com/apps/" + login}
}

// commitNode is sha's commit; nil for none. Its fields read the commit from the origin once, at the
// first of them a query selects.
func (g *queuedGitHub) commitNode(sha string) any {
	if sha == "" {
		return nil
	}
	load := sync.OnceValues(func() (queuedCommit, bool) { return g.commit(sha) })
	read := func(field func(queuedCommit) any) queuedResolver {
		return func(map[string]any) (any, string, error) {
			c, ok := load()
			if !ok {
				return nil, "", queuedUnanswerable{"the commit " + sha}
			}
			return field(c), "", nil
		}
	}
	return queuedNode{"__typename": "Commit", "oid": sha, "abbreviatedOid": sha[:min(7, len(sha))], "id": queuedNodeID("C", sha),
		"url": g.web() + "/commit/" + sha, "status": nil,
		"message":         read(func(c queuedCommit) any { return c.message }),
		"messageHeadline": read(func(c queuedCommit) any { headline, _, _ := strings.Cut(c.message, "\n"); return headline }),
		"committedDate":   read(func(c queuedCommit) any { return c.committed }),
		"authoredDate":    read(func(c queuedCommit) any { return c.authored }),
		"statusCheckRollup": queuedResolver(func(map[string]any) (any, string, error) {
			return g.rollupNode(sha), "", nil
		}),
	}
}

// rollupNode is the check runs on sha rolled up as GraphQL gives them; nil where sha has none.
func (g *queuedGitHub) rollupNode(sha string) any {
	checks := g.rollup(sha)
	if len(checks) == 0 {
		return nil
	}
	state := "SUCCESS"
	contexts := make([]any, 0, len(checks))
	for _, check := range checks {
		switch {
		case check.conclusion == "failure":
			state = "FAILURE"
		case check.status != "completed" && state != "FAILURE":
			state = "PENDING"
		}
		contexts = append(contexts, g.checkNode(check))
	}
	return queuedNode{"__typename": "StatusCheckRollup", "state": state, "contexts": queuedConnection("StatusCheckRollupContext", contexts)}
}

// checkNode is a check run as GraphQL gives it.
func (g *queuedGitHub) checkNode(check *queuedCheckRun) queuedNode {
	run := g.runs[check.run]
	return queuedNode{"__typename": "CheckRun", "id": queuedNodeID("CR", strconv.FormatInt(check.id, 10)), "databaseId": check.id,
		"name": check.name, "status": strings.ToUpper(check.status),
		"conclusion": queuedResolver(func(map[string]any) (any, string, error) {
			g.checked = append(g.checked, queuedCheckRead{check: check.id, at: time.Now().UTC()})
			return queuedNull(strings.ToUpper(check.conclusion)), "", nil
		}),
		"startedAt": queuedTime(check.started), "completedAt": queuedTime(check.completed), "detailsUrl": g.details(check),
		"url": g.details(check), "title": queuedNull(check.title), "summary": queuedNull(check.summary), "text": nil,
		"isRequired": queuedResolver(func(map[string]any) (any, string, error) {
			return slices.Contains(g.f.required(), check.name), "", nil
		}),
		"checkSuite": queuedNode{"__typename": "CheckSuite", "id": queuedNodeID("CS", strconv.FormatInt(check.run, 10)),
			"app": queuedNode{"__typename": "App", "name": "GitHub Actions", "slug": "github-actions", "databaseId": queuedActionsApp},
			"workflowRun": queuedNode{"__typename": "WorkflowRun", "databaseId": check.run, "event": run.event,
				"url":      fmt.Sprintf("%s/actions/runs/%d", g.web(), check.run),
				"workflow": queuedNode{"__typename": "Workflow", "name": "CI"}}},
	}
}

// prID is pr's GraphQL node id.
func (g *queuedGitHub) prID(number int) string {
	return queuedNodeID("PR", fmt.Sprintf("%s/%s#%d", g.f.owner, g.f.name, number))
}

// prByID is the pull request a node id names; nil for none.
func (g *queuedGitHub) prByID(id, head string) *queuedPR {
	for _, number := range []int{g.f.number, g.f.ahead} {
		if id == g.prID(number) {
			return g.pullRequest(number, head)
		}
	}
	return nil
}

// entryNode is a merge queue entry of pr as GraphQL gives it.
func (g *queuedGitHub) entryNode(pr *queuedPR, entry *queuedEntry, head string) queuedNode {
	number := pr.number
	return queuedNode{"__typename": "MergeQueueEntry", "id": queuedNodeID("MQE", fmt.Sprintf("%d@%s", number, entry.enqueuedAt)),
		"state": entry.state, "position": entry.position, "headCommit": g.commitNode(entry.headCommit),
		"baseCommit": g.commitNode(entry.baseCommit), "enqueuedAt": queuedTime(entry.enqueuedAt),
		"enqueuer": g.botNode(queuedMergerLogin), "estimatedTimeToMerge": nil, "solo": false, "jump": false,
		"pullRequest": queuedResolver(func(map[string]any) (any, string, error) {
			return g.prNode(g.pullRequest(number, head), head), "", nil
		}),
		"mergeQueue": queuedResolver(func(map[string]any) (any, string, error) { return g.queueNode(head), "", nil }),
	}
}

// queueNode is main's merge queue: the entry ahead while it is queued and the pull request's own
// entry, by position.
func (g *queuedGitHub) queueNode(head string) queuedNode {
	var entries []any
	if g.aheadIn {
		entries = append(entries, g.entryNode(g.pullRequest(g.f.ahead, head), g.aheadEntry(), head))
	}
	if g.entry != nil {
		entries = append(entries, g.entryNode(g.pullRequest(g.f.number, head), g.entry, head))
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].(queuedNode)["position"].(int) < entries[j].(queuedNode)["position"].(int)
	})
	if entries == nil {
		entries = []any{}
	}
	return queuedNode{"__typename": "MergeQueue", "id": queuedNodeID("MQ", g.f.owner+"/"+g.f.name+"/main"),
		"url": g.web() + "/queue/main", "entries": queuedConnection("MergeQueueEntry", entries), "nextEntryEstimatedTimeToMerge": nil,
		"configuration": queuedNode{"__typename": "MergeQueueConfiguration", "mergeMethod": "SQUASH", "mergingStrategy": "ALLGREEN",
			"maximumEntriesToBuild": 10, "maximumEntriesToMerge": 10, "minimumEntriesToMerge": 1,
			"minimumEntriesToMergeWaitTime": 0, "checkResponseTimeout": 21600}}
}

// eventNode is an entry to or removal from the queue as the timeline gives it.
func (g *queuedGitHub) eventNode(event queuedEvent, head string) queuedNode {
	node := queuedNode{"__typename": event.typename, "id": event.nodeID(),
		"createdAt": queuedTime(event.at), "actor": g.botNode(event.actor), "enqueuer": g.botNode(queuedMergerLogin),
		"mergeQueue": queuedResolver(func(map[string]any) (any, string, error) { return g.queueNode(head), "", nil })}
	if event.typename == "RemovedFromMergeQueueEvent" {
		node["reason"], node["beforeCommit"], node["afterCommit"] = event.reason, g.commitNode(event.before), nil
	}
	return node
}

// queuedItemType is an itemTypes enum value as the __typename of its items:
// ADDED_TO_MERGE_QUEUE_EVENT is AddedToMergeQueueEvent.
func queuedItemType(value string) string {
	words := strings.Split(strings.ToLower(value), "_")
	for i, word := range words {
		if word != "" {
			words[i] = strings.ToUpper(word[:1]) + word[1:]
		}
	}
	return strings.Join(words, "")
}

// timelineItems is the pull request's timeline items of the types itemTypes names. The stand-in holds
// the queue's entries and removals alone, so a read of any other type, or of every type, has no
// answer.
func (g *queuedGitHub) timelineItems(pr *queuedPR, head string) queuedResolver {
	return func(args map[string]any) (any, string, error) {
		if !pr.own {
			return nil, "", queuedUnanswerable{fmt.Sprintf("the timeline of #%d", pr.number)}
		}
		wanted := []string{"AddedToMergeQueueEvent", "RemovedFromMergeQueueEvent"}
		if args != nil {
			types, ok := args["itemTypes"].([]any)
			if !ok {
				return nil, "", queuedUnanswerable{"timelineItems with no itemTypes"}
			}
			wanted = nil
			for _, each := range types {
				text, _ := each.(string)
				if name := queuedItemType(text); name == "AddedToMergeQueueEvent" || name == "RemovedFromMergeQueueEvent" {
					wanted = append(wanted, name)
					continue
				}
				return nil, "", queuedUnanswerable{"timelineItems of " + text}
			}
		}
		nodes := []any{}
		for _, event := range g.timeline {
			if slices.Contains(wanted, event.typename) {
				nodes = append(nodes, g.eventNode(event, head))
			}
		}
		return queuedConnection("PullRequestTimelineItems", nodes), "", nil
	}
}

// reviewNode is a review as GraphQL gives it.
func (g *queuedGitHub) reviewNode(pr *queuedPR, review *queuedReview) queuedNode {
	return queuedNode{"__typename": "PullRequestReview", "id": queuedNodeID("PRR", strconv.FormatInt(review.id, 10)),
		"databaseId": review.id, "state": review.state, "body": review.body, "submittedAt": queuedTime(review.submitted),
		"createdAt": queuedTime(review.submitted), "author": g.botNode(review.login), "commit": g.commitNode(review.commit),
		"authorAssociation": "NONE", "url": fmt.Sprintf("%s/pull/%d#pullrequestreview-%d", g.web(), pr.number, review.id)}
}

// prNode is pr as GraphQL gives it.
func (g *queuedGitHub) prNode(pr *queuedPR, head string) queuedNode {
	reviews := func(of []*queuedReview) queuedNode {
		nodes := []any{}
		for _, review := range of {
			nodes = append(nodes, g.reviewNode(pr, review))
		}
		return queuedConnection("PullRequestReview", nodes)
	}
	lazy := func(read func() any) queuedResolver {
		return func(map[string]any) (any, string, error) { return read(), "", nil }
	}
	var entry, mergeCommit, mergedBy any
	var closedAt time.Time
	if pr.entry != nil {
		entry = g.entryNode(pr, pr.entry, head)
	}
	if pr.merged {
		mergeCommit, mergedBy, closedAt = g.commitNode(pr.mergeCommit), g.botNode(queuedMergerLogin), pr.mergedAt
	}
	return queuedNode{
		"__typename": "PullRequest", "id": g.prID(pr.number), "number": pr.number, "title": pr.title, "body": pr.body,
		"url": fmt.Sprintf("%s/pull/%d", g.web(), pr.number), "state": pr.state(), "closed": pr.merged, "merged": pr.merged,
		"mergedAt": queuedTime(pr.mergedAt), "closedAt": queuedTime(closedAt), "createdAt": queuedTime(pr.created),
		"updatedAt": queuedTime(g.started), "isDraft": false, "isInMergeQueue": pr.entry != nil, "isMergeQueueEnabled": true,
		"mergeStateStatus": pr.mergeState, "mergeable": pr.mergeable, "headRefOid": pr.head, "headRefName": pr.branch,
		"baseRefName": "main", "baseRefOid": g.mainTip(), "reviewDecision": g.decision(pr), "autoMergeRequest": nil,
		"mergeCommit": mergeCommit, "author": g.botNode(queuedMergerLogin), "mergedBy": mergedBy, "mergeQueueEntry": entry,
		"timelineItems":  g.timelineItems(pr, head),
		"reviews":        reviews(pr.reviews),
		"latestReviews":  reviews(queuedLatestReviews(pr.reviews)),
		"reviewRequests": queuedConnection("ReviewRequest", []any{}),
		"labels":         queuedConnection("Label", []any{}),
		"assignees":      queuedConnection("User", []any{}),
		"headRef":        queuedNode{"__typename": "Ref", "name": pr.branch, "prefix": "refs/heads/", "target": g.commitNode(pr.head)},
		"baseRef":        queuedNode{"__typename": "Ref", "name": "main", "prefix": "refs/heads/", "target": g.commitNode(g.mainTip())},
		"repository":     lazy(func() any { return g.repoNode(head) }),
		"mergeQueue":     lazy(func() any { return g.queueNode(head) }),
		"commits": lazy(func() any {
			nodes := []any{}
			for _, sha := range g.prCommits(pr, g.prBase(pr)) {
				nodes = append(nodes, queuedNode{"__typename": "PullRequestCommit", "id": queuedNodeID("PRC", sha),
					"url": fmt.Sprintf("%s/pull/%d/commits/%s", g.web(), pr.number, sha), "commit": g.commitNode(sha)})
			}
			return queuedConnection("PullRequestCommit", nodes)
		}),
		"additions":    lazy(func() any { _, additions, _ := g.diffFiles(g.prBase(pr), pr.head); return additions }),
		"deletions":    lazy(func() any { _, _, deletions := g.diffFiles(g.prBase(pr), pr.head); return deletions }),
		"changedFiles": lazy(func() any { files, _, _ := g.diffFiles(g.prBase(pr), pr.head); return len(files) }),
		"files": lazy(func() any {
			files, _, _ := g.diffFiles(g.prBase(pr), pr.head)
			nodes := []any{}
			for _, file := range files {
				each := file.(map[string]any)
				nodes = append(nodes, queuedNode{"__typename": "PullRequestChangedFile", "path": each["filename"],
					"additions": each["additions"], "deletions": each["deletions"],
					"changeType": queuedChangeTypes[each["status"].(string)]})
			}
			return queuedConnection("PullRequestChangedFile", nodes)
		}),
	}
}

// repoNode is the repository as GraphQL gives it.
func (g *queuedGitHub) repoNode(head string) queuedNode {
	return queuedNode{
		"__typename": "Repository", "id": queuedNodeID("R", g.f.owner+"/"+g.f.name), "name": g.f.name,
		"nameWithOwner": g.f.owner + "/" + g.f.name, "url": g.web(), "isPrivate": false, "visibility": "PUBLIC",
		"owner":              queuedNode{"__typename": "Organization", "login": g.f.owner, "id": queuedNodeID("O", g.f.owner)},
		"defaultBranchRef":   queuedNode{"__typename": "Ref", "name": "main", "prefix": "refs/heads/", "target": g.commitNode(g.mainTip())},
		"mergeCommitAllowed": true, "squashMergeAllowed": true, "rebaseMergeAllowed": true, "autoMergeAllowed": false,
		"deleteBranchOnMerge": false, "squashMergeCommitTitle": "PR_TITLE", "squashMergeCommitMessage": "PR_BODY",
		"mergeCommitTitle": "MERGE_MESSAGE", "mergeCommitMessage": "PR_TITLE",
		"pullRequest": queuedResolver(func(args map[string]any) (any, string, error) {
			number := g.f.number
			if args != nil {
				n, ok := args["number"].(int)
				if !ok {
					return nil, "", queuedUnanswerable{"pullRequest with no number"}
				}
				number = n
			}
			pr := g.pullRequest(number, head)
			if pr == nil {
				return nil, fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", number), nil
			}
			return g.prNode(pr, head), "", nil
		}),
		"mergeQueue": queuedResolver(func(args map[string]any) (any, string, error) {
			if branch, given := args["branch"]; args != nil && given && branch != "main" {
				return nil, "", nil
			}
			return g.queueNode(head), "", nil
		}),
	}
}

// queryRoot is the whole answer to a query. Its viewer is the account the merger's token acts as,
// the implement App's bot, which GitHub's GraphQL names by its login with "[bot]" there, where an
// actor field names it without (botNode): `gh api graphql -f 'query={viewer{login}}'` on the
// implement App's installation token, in a Legion pod, answered
// {"data":{"viewer":{"login":"legion-implementer[bot]"}}}. It answers its login and __typename
// alone.
func (g *queuedGitHub) queryRoot(head string) queuedNode {
	return queuedNode{"__typename": "Query",
		"viewer": queuedNode{"__typename": "Bot", "login": queuedMergerLogin + "[bot]"},
		"repository": queuedResolver(func(args map[string]any) (any, string, error) {
			if args != nil {
				owner, _ := args["owner"].(string)
				name, _ := args["name"].(string)
				if !g.ours(owner, name) {
					return nil, fmt.Sprintf("Could not resolve to a Repository with the name '%s/%s'.", owner, name), nil
				}
			}
			return g.repoNode(head), "", nil
		}),
		"node": queuedResolver(func(args map[string]any) (any, string, error) {
			id, _ := args["id"].(string)
			if pr := g.prByID(id, head); pr != nil {
				return g.prNode(pr, head), "", nil
			}
			return nil, fmt.Sprintf("Could not resolve to a node with the global id of '%s'", id), nil
		}),
	}
}

// queuedSelects is whether sel, or a fragment it spreads, selects a field of one of names at any
// depth.
func queuedSelects(doc *queuedDocument, sel []queuedSelection, names ...string) bool {
	for _, s := range sel {
		switch {
		case s.kind == 'f' && slices.Contains(names, s.name):
			return true
		case s.kind == 's':
			if fragment, ok := doc.fragments[s.name]; ok && queuedSelects(doc, fragment.sub, names...) {
				return true
			}
		case queuedSelects(doc, s.sub, names...):
			return true
		}
	}
	return false
}

// queuedReadsPullRequest is whether a query reads a pull request itself: repository.pullRequest,
// or a node by id, in its own selection or in a fragment it spreads.
func queuedReadsPullRequest(doc *queuedDocument, sel []queuedSelection) bool {
	for _, s := range sel {
		switch {
		case s.kind == 'f' && s.name == "node":
			return true
		case s.kind == 'f' && s.name == "repository":
			for _, inner := range s.sub {
				if inner.kind == 'f' && inner.name == "pullRequest" {
					return true
				}
			}
		case s.kind == 'i' && queuedReadsPullRequest(doc, s.sub):
			return true
		case s.kind == 's':
			if fragment, ok := doc.fragments[s.name]; ok && queuedReadsPullRequest(doc, fragment.sub) {
				return true
			}
		}
	}
	return false
}

// queuedNumbers is a decoded JSON value with its integral numbers as ints, as -F gives them.
func queuedNumbers(value any) any {
	switch v := value.(type) {
	case float64:
		if math.Trunc(v) == v {
			return int(v)
		}
	case []any:
		for i := range v {
			v[i] = queuedNumbers(v[i])
		}
	case map[string]any:
		for key := range v {
			v[key] = queuedNumbers(v[key])
		}
	}
	return value
}

// queuedCoerce is the operation's variables as GitHub's GraphQL takes them: a default where one is
// missing, and GitHub's error for a missing non-null variable or a value its type does not
// take (a string for an Int, as -f gives it, say).
func queuedCoerce(op queuedOperation, given map[string]any) (map[string]any, map[string]any) {
	vars := map[string]any{}
	for _, def := range op.vars {
		value, present := given[def.name]
		if !present && def.hasDefault {
			value, present = def.def, true
		}
		base := strings.TrimSuffix(def.typ, "!")
		problem := ""
		switch {
		case !present || value == nil:
			if strings.HasSuffix(def.typ, "!") {
				problem = "Expected value to not be null"
			}
		case base == "Int":
			if _, ok := value.(int); !ok {
				problem = fmt.Sprintf("Could not coerce value %s to Int", queuedEncode(value))
			}
		case base == "Boolean":
			if _, ok := value.(bool); !ok {
				problem = fmt.Sprintf("Could not coerce value %s to Boolean", queuedEncode(value))
			}
		case base == "String" || base == "GitObjectID" || base == "URI" || base == "DateTime" || base == "GitRefname":
			if _, ok := value.(string); !ok {
				problem = fmt.Sprintf("Could not coerce value %s to %s", queuedEncode(value), base)
			}
		case base == "ID":
			if n, ok := value.(int); ok {
				value = strconv.Itoa(n)
			} else if _, ok := value.(string); !ok {
				problem = fmt.Sprintf("Could not coerce value %s to ID", queuedEncode(value))
			}
		}
		if problem != "" {
			return nil, map[string]any{"message": fmt.Sprintf("Variable $%s of type %s was provided invalid value", def.name, def.typ),
				"locations":  []any{map[string]any{"line": def.line, "column": def.col}},
				"extensions": map[string]any{"value": value, "problems": []any{map[string]any{"path": []any{}, "explanation": problem}}}}
		}
		vars[def.name] = value
	}
	return vars, nil
}

// graphqlCall answers `gh api graphql`: the whole answer pruned to the query's selection, or a
// mutation. A query that selects mergeQueueEntry or isInMergeQueue is a watch read, and one that
// reads the pull request a state read, both counted before the answer is read. A query that does
// not parse is answered with the whole object, and kept in g.whole.
func (g *queuedGitHub) graphqlCall(argv []string, fields *queuedFields, input []byte, head string) queuedHTTP {
	var request struct {
		Query         string         `json:"query"`
		Variables     map[string]any `json:"variables"`
		OperationName string         `json:"operationName"`
	}
	if input != nil {
		if json.Unmarshal(input, &request) != nil {
			return queuedJSONOf(http.StatusBadRequest, map[string]any{"message": "Problems parsing JSON"})
		}
		request.Variables, _ = queuedNumbers(request.Variables).(map[string]any)
	} else {
		request.Variables = map[string]any{}
		for _, key := range fields.order {
			switch key {
			case "query":
				request.Query, _ = fields.values[key].(string)
			case "operationName":
				request.OperationName, _ = fields.values[key].(string)
			default:
				request.Variables[key] = fields.values[key]
			}
		}
	}
	errorsOf := func(errs ...any) queuedHTTP { return queuedJSONOf(http.StatusOK, map[string]any{"errors": errs}) }
	doc, err := queuedParseGraphQL(request.Query)
	if err != nil {
		if strings.Contains(request.Query, "mutation") {
			m := g.snapshot("other", argv, head)
			m.Variables = queuedStrings(request.Variables)
			g.record(m, err.Error())
			return errorsOf(map[string]any{"message": err.Error()})
		}
		g.whole = append(g.whole, request.Query)
		if strings.Contains(request.Query, "mergeQueueEntry") || strings.Contains(request.Query, "isInMergeQueue") {
			g.watchRead(head)
		}
		if strings.Contains(request.Query, "pullRequest") {
			g.stateRead(head)
		}
		root := queuedWhole(g.queryRoot(head), 0).(map[string]any)
		return queuedJSONOf(http.StatusOK, map[string]any{"data": map[string]any{"repository": root["repository"]}})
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
		if op.kind == "mutation" {
			m := g.snapshot("other", argv, head)
			if len(op.sel) > 0 && op.sel[0].kind == 'f' && (op.sel[0].name == "enqueuePullRequest" || op.sel[0].name == "dequeuePullRequest") {
				m.Kind = op.sel[0].name
			}
			m.Variables = queuedStrings(request.Variables)
			g.record(m, invalid["message"].(string))
		}
		return errorsOf(invalid)
	}
	pruner := &queuedPruner{doc: doc, vars: vars}
	switch op.kind {
	case "mutation":
		return g.mutate(argv, pruner, op, request.Variables, head)
	case "query":
		if queuedSelects(doc, op.sel, "mergeQueueEntry", "isInMergeQueue") {
			g.watchRead(head)
		}
		if queuedReadsPullRequest(doc, op.sel) {
			g.stateRead(head)
		}
		data := newQueuedOrdered()
		if err := pruner.collect(g.queryRoot(head), op.sel, []any{}, data); err != nil {
			return queuedHTTP{none: true}
		}
		body := newQueuedOrdered()
		body.set("data", data)
		if len(pruner.errs) > 0 {
			body.set("errors", pruner.errs)
		}
		return queuedJSONOf(http.StatusOK, body)
	}
	return queuedHTTP{none: true}
}

// mutate answers a mutation: enqueuePullRequest and dequeuePullRequest change the queue, any other
// is answered with a GraphQL error. Each is recorded, with the case's state when it arrived.
func (g *queuedGitHub) mutate(argv []string, pruner *queuedPruner, op *queuedOperation, given map[string]any, head string) queuedHTTP {
	data := newQueuedOrdered()
	var errs []any
	for _, s := range op.sel {
		if s.kind != 'f' {
			return queuedHTTP{none: true}
		}
		key := s.name
		if s.alias != "" {
			key = s.alias
		}
		kind := "other"
		if s.name == "enqueuePullRequest" || s.name == "dequeuePullRequest" {
			kind = s.name
		}
		m := g.snapshot(kind, argv, head)
		m.Variables = queuedStrings(given)
		input, _ := pruner.args(s.args)["input"].(map[string]any)
		var result queuedNode
		kindOfError, refusal := "", ""
		switch s.name {
		case "enqueuePullRequest":
			result, kindOfError, refusal = g.enqueue(input, head)
		case "dequeuePullRequest":
			result, kindOfError, refusal = g.dequeue(input, head)
		default:
			kindOfError, refusal = "UNPROCESSABLE", "gh stand-in: no answer for the mutation "+s.name
		}
		g.record(m, refusal)
		if refusal != "" {
			data.set(key, nil)
			errs = append(errs, map[string]any{"type": kindOfError, "path": []any{key},
				"locations": []any{map[string]any{"line": s.line, "column": s.col}}, "message": refusal})
			continue
		}
		value, err := pruner.value(result, s.sub, []any{key})
		if err != nil {
			return queuedHTTP{none: true}
		}
		data.set(key, value)
	}
	body := newQueuedOrdered()
	body.set("data", data)
	if len(errs) > 0 {
		body.set("errors", errs)
	}
	return queuedJSONOf(http.StatusOK, body)
}

// enqueue is enqueuePullRequest: GitHub refuses a head other than expectedHeadOid, and a head the
// base's rules hold (no approval, or a required check that has not succeeded), and otherwise
// queues the pull request behind the entry ahead while that entry is queued. In queuedNoticeAgain
// scenarios, the first accepted re-entry of the unchanged head after failed_checks is held, with
// its acceptance's watch count saved and its timeline event withheld until advance lifts the hold.
func (g *queuedGitHub) enqueue(input map[string]any, head string) (queuedNode, string, string) {
	id, _ := input["pullRequestId"].(string)
	pr := g.prByID(id, head)
	switch {
	case pr == nil:
		return nil, "NOT_FOUND", fmt.Sprintf("Could not resolve to a node with the global id of '%s'", id)
	case pr.merged:
		return nil, "UNPROCESSABLE", "Pull request is already merged"
	case pr.entry != nil:
		return nil, "UNPROCESSABLE", "Pull request is already queued to merge"
	case !pr.own:
		return nil, "UNPROCESSABLE", fmt.Sprintf("gh stand-in: no answer for an enqueue of #%d", pr.number)
	}
	if expected, given := input["expectedHeadOid"].(string); given && expected != pr.head {
		return nil, "UNPROCESSABLE", "Head sha didn't match expected head sha"
	}
	var missing []string
	if !queuedApproves(pr.reviews, pr.head) {
		missing = append(missing, "At least 1 approving review is required by reviewers with write access.")
	}
	for _, name := range g.f.required() {
		switch check := g.latest(pr.head, name); {
		case check == nil:
			missing = append(missing, fmt.Sprintf("Required status check %q is expected.", name))
		case check.status != "completed":
			missing = append(missing, fmt.Sprintf("Required status check %q is in progress.", name))
		case check.conclusion != "success":
			missing = append(missing, fmt.Sprintf("Required status check %q has failed.", name))
		}
	}
	if len(missing) > 0 {
		return nil, "UNPROCESSABLE", "Pull request is not mergeable: " + strings.Join(missing, " ")
	}
	position := 1
	if g.aheadIn {
		position = 2
	}
	g.entry = &queuedEntry{state: "QUEUED", position: position, enqueuedAt: time.Now().UTC(), since: g.watches}
	event := queuedEvent{typename: "AddedToMergeQueueEvent", id: g.next(), at: g.entry.enqueuedAt, actor: queuedMergerLogin}
	if queuedNoticeAgain(g.f.scenario) && g.reentryAt < 0 && head == g.f.head && g.failedCount() > 0 {
		g.held, g.release, g.reentryAt = true, 0, g.watches
		g.withheld = event
	} else {
		g.timeline = append(g.timeline, event)
	}
	pr = g.pullRequest(pr.number, head)
	return queuedNode{"__typename": "EnqueuePullRequestPayload", "clientMutationId": input["clientMutationId"],
		"mergeQueueEntry": g.entryNode(pr, g.entry, head)}, "", ""
}

// dequeue is dequeuePullRequest: the pull request leaves the queue, and the timeline records the
// merger's App removing it by hand. It answers the entry as it stood.
func (g *queuedGitHub) dequeue(input map[string]any, head string) (queuedNode, string, string) {
	id, _ := input["id"].(string)
	pr := g.prByID(id, head)
	switch {
	case pr == nil:
		return nil, "NOT_FOUND", fmt.Sprintf("Could not resolve to a node with the global id of '%s'", id)
	case !pr.own:
		return nil, "UNPROCESSABLE", fmt.Sprintf("gh stand-in: no answer for a dequeue of #%d", pr.number)
	case pr.entry == nil:
		return nil, "UNPROCESSABLE", "Pull request is not in the merge queue"
	}
	entry := *pr.entry
	node := g.entryNode(pr, &entry, head)
	g.entry = nil
	g.timeline = append(g.timeline, queuedEvent{typename: "RemovedFromMergeQueueEvent", id: g.next(), at: time.Now().UTC(),
		actor: queuedMergerLogin, reason: "manual", before: head})
	return queuedNode{"__typename": "DequeuePullRequestPayload", "clientMutationId": input["clientMutationId"], "mergeQueueEntry": node}, "", ""
}
