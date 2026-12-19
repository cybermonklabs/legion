package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The head commits roleFileGitHub's branches stand at, each of its own: trunk is acme/widgets'
// default branch, release/v7.1 a branch named with a slash, and main a branch the tests move from
// mainHead to movedHead and on to thirdHead. earlierHead is a commit main stood at before mainHead,
// which a push names as the commit it moved main from.
const (
	trunkHead   = "7a1c0de57a1c0de57a1c0de57a1c0de57a1c0de5"
	releaseHead = "8b2d1ef68b2d1ef68b2d1ef68b2d1ef68b2d1ef6"
	mainHead    = "9c3e2f079c3e2f079c3e2f079c3e2f079c3e2f07"
	movedHead   = "0d4f30180d4f30180d4f30180d4f30180d4f3018"
	thirdHead   = "1e5a41291e5a41291e5a41291e5a41291e5a4129"
	earlierHead = "2f6b523a2f6b523a2f6b523a2f6b523a2f6b523a"
)

// roleFileGitHub is GitHub's REST API holding role files of repositories: GET
// /repos/acme/widgets/git/ref/heads/<branch> answers the head commit heads names for the branch,
// under an ETag naming that commit, and 304 to a read whose If-None-Match names that ETag, as
// GitHub answers a conditional read of a branch that has not moved, or 404 for a branch it holds
// none of, and so does the same read of octo/widgets, a fork whose branches stand where
// acme/widgets' do; GET /repos/<owner>/<name>/contents/.legion/roles/<role>.md answers
// files[path@ref] where it holds one, else files[path] at any ref, raw, or 404 for a path it holds
// none of, a read of the path holdFile names once its release lets it through. refStatus and
// fileStatus stand in place of either answer while they are not 200. GET /repos/acme/widgets
// answers the repository with defaultBranch. GET /repos/acme/widgets/git/trees/<sha> answers
// trees[sha], or a tree holding nothing for a sha it holds no tree of, and GET
// /repos/acme/widgets/git/blobs/<sha> answers blobs[sha] raw, or 404; blobStatus stands in place of
// a blob's answer while it is not 200. It records the branch of every head read and the commit of
// every head it answered whole, every contents read, with its ref and how it was asked, every tree
// read and every blob read. duringHeadRead, where set, runs once, with mu held, as the next head
// read has its answer chosen and before GitHub sends it. unserved counts, for each commit, the
// contents reads at it GitHub still answers 404 for, as it may for a commit it has not stored yet.
type roleFileGitHub struct {
	url string

	mu                    sync.Mutex
	files                 map[string]string
	heads                 map[string]string
	trees, blobs          map[string]string
	refStatus, fileStatus int
	blobStatus            int
	defaultBranch         string
	headReads, wholeHeads []string
	reads                 []roleFileRead
	treeReads, blobReads  []string
	duringHeadRead        func()
	unserved              map[string]int
	heldPath, heldRef     string
	heldUntil             chan struct{}
}

// roleFileRead is one contents read roleFileGitHub answered: its path, its ref, its Accept and its
// Authorization.
type roleFileRead struct{ path, ref, accept, authorization string }

func newRoleFileGitHub(t *testing.T, files map[string]string) *roleFileGitHub {
	t.Helper()
	g := &roleFileGitHub{files: files, refStatus: http.StatusOK, fileStatus: http.StatusOK, blobStatus: http.StatusOK, defaultBranch: "trunk",
		heads: map[string]string{"trunk": trunkHead, "release/v7.1": releaseHead, "main": mainHead}}
	const (
		headsPath     = "/repos/acme/widgets/git/ref/heads/"
		forkHeadsPath = "/repos/octo/widgets/git/ref/heads/"
		treesPath     = "/repos/acme/widgets/git/trees/"
		blobsPath     = "/repos/acme/widgets/git/blobs/"
	)
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets":
			_, _ = io.WriteString(w, `{"full_name":"acme/widgets","default_branch":"`+g.defaultBranch+`"}`)
			return
		case r.Method == http.MethodGet && (strings.HasPrefix(r.URL.Path, headsPath) || strings.HasPrefix(r.URL.Path, forkHeadsPath)):
			_, branch, _ := strings.Cut(r.URL.Path, "/git/ref/heads/")
			g.headReads = append(g.headReads, branch)
			head, held := g.heads[branch]
			if during := g.duringHeadRead; during != nil {
				g.duringHeadRead = nil
				during()
			}
			switch {
			case g.refStatus != http.StatusOK:
				w.WriteHeader(g.refStatus)
				_, _ = io.WriteString(w, `{"message":"Server Error"}`)
			case !held:
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			default:
				w.Header().Set("ETag", `"`+head+`"`)
				if r.Header.Get("If-None-Match") == `"`+head+`"` {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				g.wholeHeads = append(g.wholeHeads, head)
				_, _ = io.WriteString(w, `{"ref":"refs/heads/`+branch+`","object":{"sha":"`+head+`","type":"commit"}}`)
			}
			return
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, treesPath):
			sha := strings.TrimPrefix(r.URL.Path, treesPath)
			g.treeReads = append(g.treeReads, sha)
			tree, held := g.trees[sha]
			if !held {
				tree = `{"sha":"` + sha + `","tree":[],"truncated":false}`
			}
			_, _ = io.WriteString(w, tree)
			return
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, blobsPath):
			sha := strings.TrimPrefix(r.URL.Path, blobsPath)
			g.blobReads = append(g.blobReads, sha)
			blob, held := g.blobs[sha]
			switch {
			case g.blobStatus != http.StatusOK:
				w.WriteHeader(g.blobStatus)
				_, _ = io.WriteString(w, `{"message":"Server Error"}`)
			case !held:
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			default:
				_, _ = io.WriteString(w, blob)
			}
			return
		case r.Method != http.MethodGet || !strings.Contains(r.URL.Path, "/contents/.legion/roles/"):
			githubtest.Unexpected(t, w, r)
			return
		}
		ref := r.URL.Query().Get("ref")
		g.reads = append(g.reads, roleFileRead{path: r.URL.Path, ref: ref, accept: r.Header.Get("Accept"), authorization: r.Header.Get("Authorization")})
		if r.URL.Path == g.heldPath && (g.heldRef == "" || ref == g.heldRef) {
			held := g.heldUntil
			g.mu.Unlock()
			select {
			case <-held:
			case <-r.Context().Done():
			}
			g.mu.Lock()
		}
		if g.fileStatus != http.StatusOK {
			w.WriteHeader(g.fileStatus)
			_, _ = io.WriteString(w, `{"message":"Server Error"}`)
			return
		}
		if g.unserved[ref] > 0 {
			g.unserved[ref]--
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"No commit found for the ref `+ref+`"}`)
			return
		}
		text, held := g.files[r.URL.Path+"@"+ref]
		if !held {
			text, held = g.files[r.URL.Path]
		}
		if !held {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		_, _ = io.WriteString(w, text)
	}})
	return g
}

// answer has GitHub answer status to every head read and contents read that follows.
func (g *roleFileGitHub) answer(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refStatus, g.fileStatus = status, status
}

// holdFile has GitHub hold its answer to every contents read of path until release is called.
func (g *roleFileGitHub) holdFile(path string) (release func()) {
	return g.holdFileAt(path, "")
}

// holdFileAt has GitHub hold its answer to every contents read of path at ref, or at any ref where
// ref is "", until release is called.
func (g *roleFileGitHub) holdFileAt(path, ref string) (release func()) {
	start, release := g.fileHold(path, ref)
	g.mu.Lock()
	defer g.mu.Unlock()
	start()
	return release
}

// fileHold is holdFileAt's hold, begun only by start, which runs with mu held, as a function run
// during a head read does (whileReadingHead).
func (g *roleFileGitHub) fileHold(path, ref string) (start, release func()) {
	held := make(chan struct{})
	return func() { g.heldPath, g.heldRef, g.heldUntil = path, ref, held }, sync.OnceFunc(func() { close(held) })
}

// answerFiles has GitHub answer status to every contents read that follows, and its head reads as
// before.
func (g *roleFileGitHub) answerFiles(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fileStatus = status
}

// moveBranch moves branch to the head commit head, as a merge into it does.
func (g *roleFileGitHub) moveBranch(branch, head string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.heads[branch] = head
}

func (g *roleFileGitHub) contentsReads() []roleFileRead {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]roleFileRead(nil), g.reads...)
}

func (g *roleFileGitHub) branchReads() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.headReads...)
}

// headsAnsweredWhole are the commits of every head read GitHub answered whole, not 304, in order.
func (g *roleFileGitHub) headsAnsweredWhole() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.wholeHeads...)
}

// answerBlobs has GitHub answer status to every blob read that follows.
func (g *roleFileGitHub) answerBlobs(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.blobStatus = status
}

// treesAndBlobsRead are the shas of every tree read and every blob read GitHub answered, in order.
func (g *roleFileGitHub) treesAndBlobsRead() (trees, blobs []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.treeReads...), append([]string(nil), g.blobReads...)
}

// newTestRoleFiles is a repositoryRoles over github for project ACME, whose default repository
// Dispatch lists as defaultRepo answers, logging to logs, its reads of branches' heads conditional
// on an ETags of its own.
func newTestRoleFiles(github *roleFileGitHub, defaultRepo func(context.Context, string) (string, error), logs *bytes.Buffer) *repositoryRoles {
	branches := newDefaultBranches(roleTokens{}, nil, github.url, time.Minute, time.Now)
	return newRepositoryRoles(roleTokens{}, nil, github.url, branches, "ACME", defaultRepo, githubrest.NewETags(etagBytes), time.Now,
		slog.New(slog.NewTextHandler(logs, nil)))
}

// roleLogLines is each line of logs at level (`INFO`, `WARN`), in the order it was logged.
func roleLogLines(logs *bytes.Buffer, level string) []string {
	var lines []string
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, "level="+level+" ") {
			lines = append(lines, line)
		}
	}
	return lines
}

// assertRoleFileLines holds lines to one line for each of want, in order, each naming the
// repository acme/widgets, the role, the role file's path and the commit it was read at, and
// anything else that row names.
func assertRoleFileLines(t *testing.T, lines []string, want ...roleFileLine) {
	t.Helper()
	if len(lines) != len(want) {
		t.Fatalf("logged %d lines %q, want %d", len(lines), lines, len(want))
	}
	for i, row := range want {
		names := append([]string{"repo=acme/widgets", "role=" + string(row.role), "path=" + repositoryRolePath(row.role), "commit=" + row.commit}, row.also...)
		for _, name := range names {
			if !strings.Contains(lines[i], name) {
				t.Errorf("logged line %d %q, want it to carry %q", i+1, lines[i], name)
			}
		}
	}
}

// roleFileLine is one line a role file's read logs: its role, the commit the file was read at, and
// what else it carries.
type roleFileLine struct {
	role   claim.Role
	commit string
	also   []string
}

// A worker's role file is read from its repository at the head commit of the branch it is given:
// GitHub names that commit first (/git/ref/heads/<branch>), and the file is read at the commit,
// never at the branch, as the implement App with a read token for the repository's owner, under
// GitHub's raw media type, and its text is the file's own bytes. The file is named for the role
// alone. A repository that holds no file for the role answers 404, which is no file: the read
// answers "" and no error. Each read logs one INFO line naming the repository, the role, the path
// and the commit.
func TestARepositorysRoleFileIsReadAtItsBranchsHeadCommit(t *testing.T) {
	t.Parallel()
	const tester = "# Tester rules\n\nRun the slow suite.\n"
	github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/tester.md": tester})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	widgets := ghrepo.MustParse("acme/widgets")

	if role, err := files.read(context.Background(), widgets, "release/v7.1", claim.RoleTester); err != nil || role.Text != tester {
		t.Fatalf("read of the tester's file = %q, %v; want the file's text", role.Text, err)
	}
	if role, err := files.read(context.Background(), widgets, "release/v7.1", claim.RoleReviewer); err != nil || role.Text != "" {
		t.Fatalf("read of a file the repository does not hold = %q, %v; want no text and no error", role.Text, err)
	}
	if heads := github.branchReads(); !slices.Equal(heads, []string{"release/v7.1", "release/v7.1"}) {
		t.Fatalf("GitHub was asked the head of %q, want release/v7.1 before each read", heads)
	}
	reads := github.contentsReads()
	if len(reads) != 2 {
		t.Fatalf("GitHub answered %d contents reads, want one per read: %+v", len(reads), reads)
	}
	lease, err := roleTokens{}.ReadToken(context.Background(), appauth.Implement, "acme", []string{"legion"})
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range reads {
		if read.ref != releaseHead || read.accept != "application/vnd.github.raw+json" || read.authorization != "Bearer "+lease.Token {
			t.Errorf("a read asked %+v, want ref %s, the head commit of release/v7.1, the raw media type and the implement App's read token for acme", read, releaseHead)
		}
	}
	assertRoleFileLines(t, roleLogLines(&logs, "INFO"), roleFileLine{role: claim.RoleTester, commit: releaseHead}, roleFileLine{role: claim.RoleReviewer, commit: releaseHead})
	if warned := roleLogLines(&logs, "WARN"); len(warned) != 0 {
		t.Errorf("the reads warned %q, want nothing", warned)
	}
}

// A branch that moves between two launches gives two commits: each launch reads the file at the
// commit the branch stood at then, gets that commit's text, and logs that commit.
func TestABranchMovedBetweenTwoLaunchesIsReadAtEachCommit(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/implementer.md"
	github := newRoleFileGitHub(t, map[string]string{path + "@" + mainHead: "Rules before the merge.\n", path + "@" + movedHead: "Rules after the merge.\n"})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	widgets := ghrepo.MustParse("acme/widgets")

	if role, err := files.read(context.Background(), widgets, "main", claim.RoleImplementer); err != nil || role.Text != "Rules before the merge.\n" {
		t.Fatalf("the first launch's read = %q, %v; want the text at %s", role.Text, err, mainHead)
	}
	github.moveBranch("main", movedHead)
	if role, err := files.read(context.Background(), widgets, "main", claim.RoleImplementer); err != nil || role.Text != "Rules after the merge.\n" {
		t.Fatalf("the second launch's read = %q, %v; want the text at %s", role.Text, err, movedHead)
	}
	var refs []string
	for _, read := range github.contentsReads() {
		refs = append(refs, read.ref)
	}
	if want := []string{mainHead, movedHead}; !slices.Equal(refs, want) {
		t.Fatalf("the two launches read the file at %q, want each at the commit main stood at then: %q", refs, want)
	}
	assertRoleFileLines(t, roleLogLines(&logs, "INFO"), roleFileLine{role: claim.RoleImplementer, commit: mainHead}, roleFileLine{role: claim.RoleImplementer, commit: movedHead})
}

// Launches at one commit read each role's file of GitHub once, though no push to the branch has
// been heard: each launch reads the branch's head, on condition of GitHub's last answer for it, so
// GitHub answers it whole again only once the branch has moved, and a role whose copy was read at
// the commit the head names, or answered missing there, asks GitHub for no file. Each role's file is
// a read of its own. Once the branch moves, the launch after the move reads each role's file at the
// new commit, a file the merge added among them. Each launch logs the commit it was given, and says
// whether it read the file or carried its copy.
func TestLaunchesAtOneCommitReadEachRoleFileOnceAndAMovedBranchReadsItAgain(t *testing.T) {
	t.Parallel()
	const (
		implementer = "/repos/acme/widgets/contents/.legion/roles/implementer.md"
		reviewer    = "/repos/acme/widgets/contents/.legion/roles/reviewer.md"
	)
	github := newRoleFileGitHub(t, map[string]string{
		implementer + "@" + mainHead:  "Rules before the merge.\n",
		implementer + "@" + movedHead: "Rules after the merge.\n",
		reviewer + "@" + movedHead:    "Review what the merge added.\n",
	})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)

	for range 2 {
		readsRoleFile(t, files, "main", claim.RoleImplementer, "Rules before the merge.\n")
		readsRoleFile(t, files, "main", claim.RoleReviewer, "")
	}
	github.moveBranch("main", movedHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, "Rules after the merge.\n")
	readsRoleFile(t, files, "main", claim.RoleReviewer, "Review what the merge added.\n")

	var asked []string
	for _, read := range github.contentsReads() {
		asked = append(asked, read.path+"@"+read.ref)
	}
	want := []string{implementer + "@" + mainHead, reviewer + "@" + mainHead, implementer + "@" + movedHead, reviewer + "@" + movedHead}
	if !slices.Equal(asked, want) {
		t.Fatalf("the launches asked GitHub for %q, want each role's file once at each commit main stood at: %q", asked, want)
	}
	if heads := len(github.branchReads()); heads != 6 {
		t.Fatalf("the launches asked main's head %d times, want once each, no push having been heard", heads)
	}
	if whole, want := github.headsAnsweredWhole(), []string{mainHead, movedHead}; !slices.Equal(whole, want) {
		t.Fatalf("GitHub answered the head of main whole at %q, want it answered whole only where it had moved, %q", whole, want)
	}
	lines := roleLogLines(&logs, "INFO")
	implementer1, reviewer1 := roleFileLine{role: claim.RoleImplementer, commit: mainHead}, roleFileLine{role: claim.RoleReviewer, commit: mainHead}
	implementer2, reviewer2 := roleFileLine{role: claim.RoleImplementer, commit: movedHead}, roleFileLine{role: claim.RoleReviewer, commit: movedHead}
	assertRoleFileLines(t, lines, implementer1, reviewer1, implementer1, reviewer1, implementer2, reviewer2)
	for i, carried := range []bool{false, false, true, true, false, false} {
		if got := strings.Contains(lines[i], "carries the repository role file it holds"); got != carried {
			t.Errorf("launch %d logged %q, want it to say it carried its copy: %t", i+1, lines[i], carried)
		}
	}
}

// Launches that overlap at one commit share one read of their role's file: while GitHub has not
// answered it, a launch that asks for the same file at that commit waits for that answer rather
// than asking again, and each launch gets the file's text. The launch that asked logs that it read
// the file, and each that waited that it took another launch's read. A launch of another role at
// that commit reads its own file meanwhile, waiting on none of theirs.
func TestOverlappingLaunchesAtOneCommitShareOneRead(t *testing.T) {
	t.Parallel()
	const (
		path   = "/repos/acme/widgets/contents/.legion/roles/tester.md"
		tester = "# Tester rules\n"
	)
	github := newRoleFileGitHub(t, map[string]string{path: tester})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	release := github.holdFile(path)
	t.Cleanup(release)
	first := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	testwait.Eventually(t, "the first tester's launch to ask GitHub for tester.md", func() bool { return len(github.contentsReads()) == 1 })
	second, third := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester), launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	waitsWithin(t, "the second and third testers' launches to wait for the first's read", func() bool { return second.waiting() && third.waiting() })
	if text := testwait.Receive(t, "the reviewer's launch", launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleReviewer).text); text != "" {
		t.Fatalf("the reviewer's launch beside the testers' held read gave %q, want no text, its file being missing", text)
	}
	release()
	for _, launch := range []roleLaunch{first, second, third} {
		if got := testwait.Receive(t, "a tester's launch", launch.text); got != tester {
			t.Fatalf("a tester's launch gave %q, want %q", got, tester)
		}
	}
	var asked int
	for _, read := range github.contentsReads() {
		if read.path == path {
			asked++
		}
	}
	if asked != 1 {
		t.Fatalf("3 overlapping launches asked GitHub for tester.md %d times, want once", asked)
	}
	// The log's own words, not the constants that hold them, so the words a launch logs are what is
	// checked.
	var reads, shared int
	for _, line := range roleLogLines(&logs, "INFO") {
		switch {
		case !strings.Contains(line, "role=tester"):
		case strings.Contains(line, "legion launch reads the repository role file at the commit its default branch stands at"):
			reads++
		case strings.Contains(line, "legion launch takes the repository role file another launch's read gave at the commit its default branch stands at"):
			shared++
		}
	}
	if reads != 1 || shared != 2 {
		t.Fatalf("the testers' launches logged %d reads and %d shared reads of tester.md, want one read and two that took it", reads, shared)
	}
}

// A launch whose context ends while the read of its role file it made is in flight stops with that
// end, and leaves the file to the launch that waited for that read, which reads it again itself and
// gets it.
func TestAnOverlappingLaunchWhoseContextEndsLeavesTheReadToTheOthers(t *testing.T) {
	t.Parallel()
	const (
		path   = "/repos/acme/widgets/contents/.legion/roles/tester.md"
		tester = "# Tester rules\n"
	)
	github := newRoleFileGitHub(t, map[string]string{path: tester})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	release := github.holdFile(path)
	t.Cleanup(release)

	ctx, cancel := context.WithCancel(context.Background())
	ending := launchRead(ctx, files, widgetsRepo, "release/v7.1", claim.RoleTester)
	testwait.Eventually(t, "the first launch to ask GitHub for tester.md", func() bool { return len(github.contentsReads()) >= 1 })
	beside := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	waitsWithin(t, "the second launch to wait for the first's read", beside.waiting)
	cancel()
	if text := testwait.Receive(t, "the launch whose context ended", ending.text); !strings.Contains(text, context.Canceled.Error()) {
		t.Fatalf("the launch whose context ended gave %q, want its context's end", text)
	}
	testwait.Eventually(t, "the launch beside it to ask GitHub for tester.md itself", func() bool { return len(github.contentsReads()) >= 2 })
	release()
	if text := testwait.Receive(t, "the launch beside it", beside.text); text != tester {
		t.Fatalf("the launch beside one whose context ended gave %q, want %q", text, tester)
	}
	if reads := len(github.contentsReads()); reads != 2 {
		t.Fatalf("GitHub was asked for tester.md %d times, want twice: the read whose launch ended, and the one beside it", reads)
	}
}

// A launch whose own context ends while it waits for another launch's read of its role file stops
// waiting at once, with that end, and the read it waited for goes on and answers its own launch.
func TestALaunchWhoseContextEndsWhileItWaitsStopsWaiting(t *testing.T) {
	t.Parallel()
	const (
		path   = "/repos/acme/widgets/contents/.legion/roles/tester.md"
		tester = "# Tester rules\n"
	)
	github := newRoleFileGitHub(t, map[string]string{path: tester})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	release := github.holdFile(path)
	t.Cleanup(release)

	reading := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	testwait.Eventually(t, "the first launch to ask GitHub for tester.md", func() bool { return len(github.contentsReads()) >= 1 })
	ctx, cancel := context.WithCancel(context.Background())
	waiting := launchRead(ctx, files, widgetsRepo, "release/v7.1", claim.RoleTester)
	waitsWithin(t, "the second launch to wait for the first's read", waiting.waiting)
	cancel()
	if text := testwait.ReceiveWithin(t, 10*time.Second, "the waiting launch whose context ended",
		"a waiting launch stops with its context's end, not with the read it waited for", waiting.text); !strings.Contains(text, context.Canceled.Error()) {
		t.Fatalf("the waiting launch whose context ended gave %q, want its context's end", text)
	}
	release()
	if text := testwait.Receive(t, "the launch that read", reading.text); text != tester {
		t.Fatalf("the launch that read gave %q, want %q", text, tester)
	}
	if reads := len(github.contentsReads()); reads != 1 {
		t.Fatalf("GitHub was asked for tester.md %d times, want once", reads)
	}
}

// A read that fails for a reason of GitHub's, here a 502, answers each launch that waited for it as
// it answers its own: none asks GitHub again, and each with no copy fails as that launch does.
func TestLaunchesThatWaitForAFailedReadShareItsFailure(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	github := newRoleFileGitHub(t, map[string]string{path: "# Tester rules\n"})
	github.answerFiles(http.StatusBadGateway)
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	release := github.holdFile(path)
	t.Cleanup(release)

	first := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	testwait.Eventually(t, "the first launch to ask GitHub for tester.md", func() bool { return len(github.contentsReads()) >= 1 })
	second, third := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester), launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	waitsWithin(t, "the second and third launches to wait for the first's read", func() bool { return second.waiting() && third.waiting() })
	release()
	for _, launch := range []roleLaunch{first, second, third} {
		if text := testwait.Receive(t, "a tester's launch", launch.text); !strings.Contains(text, "502") {
			t.Fatalf("a launch with no copy beside a read GitHub answered 502 gave %q, want that failure", text)
		}
	}
	if reads := len(github.contentsReads()); reads != 1 {
		t.Fatalf("three overlapping launches asked GitHub for tester.md %d times after its 502, want once", reads)
	}
}

// widgetsRepo is acme/widgets, the repository whose role files the launches below read.
var widgetsRepo = ghrepo.MustParse("acme/widgets")

// roleLaunch is a launch's read started by launchRead: text is the text it gets, or what failed it,
// and waiting says whether its goroutine waits now for another launch's read of the file.
type roleLaunch struct {
	text    <-chan string
	waiting func() bool
}

// launchRead starts a launch's read under ctx of repo's role file for role at branch.
func launchRead(ctx context.Context, files *repositoryRoles, repo ghrepo.Repository, branch string, role claim.Role) roleLaunch {
	text, header := make(chan string, 1), make(chan string, 1)
	go func() {
		header <- goroutineHeader()
		read, err := files.read(ctx, repo, branch, role)
		if err != nil {
			text <- "the read failed: " + err.Error()
			return
		}
		text <- read.Text
	}()
	name := <-header
	return roleLaunch{text: text, waiting: func() bool { return waitsForARead(name) }}
}

// waitsWithin waits up to ten seconds for launches to wait for another launch's read, as what says,
// so a launch that never waits fails its test in seconds rather than at the test binary's deadline.
func waitsWithin(t *testing.T, what string, waiting func() bool) {
	t.Helper()
	testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, what, waiting)
}

// The frames a goroutine dump writes for a launch inside atCommit and inside readAt (frameOf).
var (
	atCommitFrame = frameOf((*repositoryRoles).atCommit)
	readAtFrame   = frameOf((*repositoryRoles).readAt)
)

// waitsForARead is whether the goroutine whose dump starts with header (goroutineStack) waits for
// another launch's read of a role file: blocked in a select (atCommit's wait for the read's end)
// inside atCommit, and not inside readAt, whose HTTP calls block in selects of their own.
func waitsForARead(header string) bool {
	g, found := goroutineStack(header)
	return found && strings.HasPrefix(strings.TrimPrefix(g, header), "select") && strings.Contains(g, atCommitFrame) &&
		!strings.Contains(g, readAtFrame)
}

// A read of a role file that ends after a read of the same file that started later keeps nothing:
// while GitHub holds its answer to a launch's read at the commit the branch stood at, the branch
// moves, and the next launch reads the file at the new commit and keeps it; the held read's answer,
// once GitHub gives it, answers its own launch and leaves the newer copy kept, so the launch after
// both, at the new commit, asks GitHub for no file.
func TestASlowReadOfAnOlderCommitNeverReplacesANewerCopy(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	github := newRoleFileGitHub(t, map[string]string{path + "@" + releaseHead: "# Before\n", path + "@" + movedHead: "# After\n"})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	release := github.holdFileAt(path, releaseHead)
	t.Cleanup(release)

	slow := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	testwait.Eventually(t, "the first launch to ask GitHub for tester.md at the commit release/v7.1 stands at", func() bool { return len(github.contentsReads()) >= 1 })
	github.moveBranch("release/v7.1", movedHead)
	if text := testwait.Receive(t, "the launch after the branch moved", launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester).text); text != "# After\n" {
		t.Fatalf("the launch after release/v7.1 moved gave %q, want the file at the new commit", text)
	}
	release()
	if text := testwait.Receive(t, "the held launch", slow.text); text != "# Before\n" {
		t.Fatalf("the launch whose read GitHub held gave %q, want the file at the commit it read", text)
	}
	if kept := files.keptFile(roleFileKey(widgetsRepo, claim.RoleTester)); kept.commit != movedHead {
		t.Fatalf("after a held read of %s ended, the copy kept is at %s, want the newer copy at %s", releaseHead, kept.commit, movedHead)
	}
	if text := testwait.Receive(t, "the launch after both", launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester).text); text != "# After\n" {
		t.Fatalf("the launch after both gave %q, want the file at the new commit", text)
	}
	if reads := len(github.contentsReads()); reads != 2 {
		t.Fatalf("GitHub was asked for tester.md %d times, want twice: once at each commit", reads)
	}
}

// A read of a role file that GitHub stalls ends at its bound: the launch that asked and the launch
// waiting on its read both get the read's failure, that it ran past its bound, well before GitHub
// would answer, and GitHub is asked for the file once.
func TestAStalledSharedReadEndsAtItsBoundForEveryLaunchOnIt(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	github := newRoleFileGitHub(t, map[string]string{path: "# Tester rules\n"})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	files.readBound = 2 * time.Second
	release := github.holdFile(path)
	t.Cleanup(release)

	first := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	testwait.Eventually(t, "the first launch to ask GitHub for tester.md", func() bool { return len(github.contentsReads()) >= 1 })
	beside := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	waitsWithin(t, "the second launch to wait for the first's read", beside.waiting)
	for _, launch := range []roleLaunch{first, beside} {
		text := testwait.ReceiveWithin(t, 10*time.Second, "a launch on the stalled read",
			"a read GitHub stalls ends at its bound for every launch on it", launch.text)
		if !strings.Contains(text, errRoleReadBound.Error()) {
			t.Fatalf("a launch on a read GitHub stalled gave %q, want the read's failure: %v", text, errRoleReadBound)
		}
	}
	if reads := len(github.contentsReads()); reads != 1 {
		t.Fatalf("GitHub was asked for tester.md %d times, want once", reads)
	}
}

// The bound on a read of a role file is on each of its requests, never on the whole read: a
// controller's walk of its repository's skills whose requests are each answered well within the
// bound, but whose total is past it, gives the controller every skill.
func TestAControllerWalkOfManyHealthyRequestsIsNeverCutByTheBound(t *testing.T) {
	t.Parallel()
	const skills = 6
	var blobs atomic.Int64
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/git/ref/heads/main"):
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+mainHead+`","type":"commit"}}`)
		case strings.Contains(r.URL.Path, "/contents/"):
			_, _ = io.WriteString(w, "# Controller rules\n")
		case strings.HasSuffix(r.URL.Path, "/git/trees/"+mainHead):
			_, _ = io.WriteString(w, `{"tree":[{"path":".omp","mode":"040000","type":"tree","sha":"omp"}]}`)
		case strings.HasSuffix(r.URL.Path, "/git/trees/omp"):
			_, _ = io.WriteString(w, `{"tree":[{"path":"skills","mode":"040000","type":"tree","sha":"skills"}]}`)
		case strings.HasSuffix(r.URL.Path, "/git/trees/skills"):
			var entries []string
			for n := range skills {
				entries = append(entries, `{"path":"skill-`+strconv.Itoa(n)+`/SKILL.md","mode":"100644","type":"blob","sha":"blob-`+strconv.Itoa(n)+`"}`)
			}
			_, _ = io.WriteString(w, `{"tree":[`+strings.Join(entries, ",")+`]}`)
		case strings.Contains(r.URL.Path, "/git/blobs/"):
			blobs.Add(1)
			select {
			case <-time.After(55 * time.Millisecond):
				_, _ = io.WriteString(w, "# A skill\n")
			case <-r.Context().Done():
			}
		default:
			http.NotFound(w, r)
		}
	}})
	files := newTestRoleFiles(&roleFileGitHub{url: url}, nil, &bytes.Buffer{})
	files.readBound = 240 * time.Millisecond
	file, err := files.readFile(context.Background(), widgetsRepo, "main", claim.RoleController)
	if err != nil || len(file.skills) != skills {
		t.Fatalf("a controller walk of %d skills, each answered in 55 ms against a bound of 240 ms, gave %d skills after %d blob reads, %v; want every skill: the bound is on each request, not on the whole walk",
			skills, len(file.skills), blobs.Load(), err)
	}
}

// The controller's answer is guarded as the copy of its repository's controller file is: a read of
// the controller's file at an older commit, which GitHub answers after a read at the commit the
// default branch moved to, leaves both the copy and the controller's answer at the newer commit, so
// a controller is never given skills older than the file its repository's copy holds.
func TestAnOlderControllerReadNeverReplacesTheControllersNewerAnswer(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/controller.md"
	github := newRoleFileGitHub(t, map[string]string{path + "@" + trunkHead: "# Before\n", path + "@" + movedHead: "# After\n"})
	files := newTestRoleFiles(github, func(context.Context, string) (string, error) { return "acme/widgets", nil }, &bytes.Buffer{})
	release := github.holdFileAt(path, trunkHead)
	t.Cleanup(release)

	older := make(chan error, 1)
	go func() {
		_, err := files.controllerRepository(context.Background())
		older <- err
	}()
	testwait.Eventually(t, "the older controller read to ask GitHub for controller.md", func() bool { return len(github.contentsReads()) >= 1 })
	github.moveBranch("trunk", movedHead)
	if newer, err := files.controllerRepository(context.Background()); err != nil || newer.Role != "# After\n" {
		t.Fatalf("the controller read after trunk moved gave %q, %v; want the file at the new commit", newer.Role, err)
	}
	release()
	if err := testwait.Receive(t, "the older controller read", older); err != nil {
		t.Fatalf("the older controller read failed: %v", err)
	}
	copied, answer := files.keptFile(roleFileKey(widgetsRepo, claim.RoleController)), files.keptFile(controllerRoleKey)
	if copied.commit != movedHead || answer.commit != movedHead {
		t.Fatalf("after an older controller read ended, the repository's copy is at %s and the controller's answer at %s, want both at %s",
			copied.commit, answer.commit, movedHead)
	}
}

// A launch of a fork waits for no read of another repository's role file: while GitHub holds its
// answer to a read of acme/widgets' tester.md at a commit, a launch of octo/widgets, whose branch
// stands at the same commit, asks GitHub for its own tester.md and gets its own text.
func TestAForksLaunchWaitsForNoReadOfAnotherRepository(t *testing.T) {
	t.Parallel()
	const acmePath = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	github := newRoleFileGitHub(t, map[string]string{acmePath: "# Acme's tester\n", "/repos/octo/widgets/contents/.legion/roles/tester.md": "# Octo's tester\n"})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	release := github.holdFile(acmePath)
	t.Cleanup(release)

	acme := launchRead(context.Background(), files, widgetsRepo, "release/v7.1", claim.RoleTester)
	testwait.Eventually(t, "acme/widgets' launch to ask GitHub for its tester.md", func() bool { return len(github.contentsReads()) >= 1 })
	octo := launchRead(context.Background(), files, ghrepo.MustParse("octo/widgets"), "release/v7.1", claim.RoleTester)
	if text := testwait.ReceiveWithin(t, 10*time.Second, "octo/widgets' launch",
		"a fork's launch reads its own file and waits for no read of another repository's", octo.text); text != "# Octo's tester\n" {
		t.Fatalf("octo/widgets' launch gave %q, want its own tester.md", text)
	}
	release()
	if text := testwait.Receive(t, "acme/widgets' launch", acme.text); text != "# Acme's tester\n" {
		t.Fatalf("acme/widgets' launch gave %q, want its own tester.md", text)
	}
}

// A role file read at a commit is its repository's alone: a fork whose branch stands at the same
// commit reads its own file, from its own repository with the read token for its own owner, and
// each repository's file at that commit is asked of GitHub once, however many launches read it.
func TestAForkAtTheSameCommitReadsItsOwnRoleFile(t *testing.T) {
	t.Parallel()
	const tester = "# Tester rules\n\nRun the slow suite.\n"
	github := newRoleFileGitHub(t, map[string]string{
		"/repos/acme/widgets/contents/.legion/roles/tester.md": tester,
		"/repos/octo/widgets/contents/.legion/roles/tester.md": tester,
	})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	ctx := context.Background()
	repos := []ghrepo.Repository{ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("octo/widgets")}
	var want []roleFileRead
	for _, repo := range repos {
		lease, err := roleTokens{}.ReadToken(ctx, appauth.Implement, repo.Owner(), []string{repo.Name()})
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, roleFileRead{path: "/repos/" + repo.String() + "/contents/.legion/roles/tester.md", ref: mainHead,
			accept: "application/vnd.github.raw+json", authorization: "Bearer " + lease.Token})
	}

	for range 2 {
		for _, repo := range repos {
			if role, err := files.read(ctx, repo, "main", claim.RoleTester); err != nil || role.Text != tester {
				t.Fatalf("read of %s's tester file = %q, %v; want the file's text", repo, role.Text, err)
			}
		}
	}
	if reads := github.contentsReads(); !slices.Equal(reads, want) {
		t.Fatalf("GitHub answered the contents reads %+v, want one read of each repository's file at %s, the commit main stands at in both, with its own owner's read token: %+v",
			reads, mainHead, want)
	}
}

// A read that fails keeps the last good copy of that repository's file for that role, with the
// commit it was read at: the launch gets the text GitHub last answered, and the daemon logs a WARN
// naming the repository, the role, the path, that copy's commit and the error, whether the read of
// the branch's head failed or the read of the file at a newer head did. A missing file is a good
// copy too, kept with its commit, so a failure after a 404 answers no text and no error. A file of
// which the daemon holds no earlier read fails the read, naming the repository and the role.
func TestAFailedRoleFileReadKeepsTheLastGoodCopy(t *testing.T) {
	t.Parallel()
	const merger = "Merge with a merge commit.\n"
	github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/merger.md": merger})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	widgets := ghrepo.MustParse("acme/widgets")
	ctx := context.Background()

	if role, err := files.read(ctx, widgets, "main", claim.RoleMerger); err != nil || role.Text != merger {
		t.Fatalf("first read = %q, %v; want the file's text", role.Text, err)
	}
	if role, err := files.read(ctx, widgets, "main", claim.RolePlanner); err != nil || role.Text != "" {
		t.Fatalf("first read of a missing file = %q, %v; want no text", role.Text, err)
	}
	github.answer(http.StatusBadGateway)
	if role, err := files.read(ctx, widgets, "main", claim.RoleMerger); err != nil || role.Text != merger {
		t.Fatalf("read GitHub refused = %q, %v; want the last good copy", role.Text, err)
	}
	if role, err := files.read(ctx, widgets, "main", claim.RolePlanner); err != nil || role.Text != "" {
		t.Fatalf("read GitHub refused after a 404 = %q, %v; want the missing file it last answered", role.Text, err)
	}
	github.answer(http.StatusOK)
	github.moveBranch("main", movedHead)
	github.answerFiles(http.StatusBadGateway)
	if role, err := files.read(ctx, widgets, "main", claim.RoleMerger); err != nil || role.Text != merger {
		t.Fatalf("read of the file at a newer head GitHub refused = %q, %v; want the last good copy", role.Text, err)
	}
	assertRoleFileLines(t, roleLogLines(&logs, "WARN"),
		roleFileLine{role: claim.RoleMerger, commit: mainHead, also: []string{"502"}},
		roleFileLine{role: claim.RolePlanner, commit: mainHead, also: []string{"502"}},
		roleFileLine{role: claim.RoleMerger, commit: mainHead, also: []string{"502"}})
	if warned := roleLogLines(&logs, "WARN"); strings.Contains(warned[2], "commit="+movedHead) {
		t.Errorf("the fallback logged %q, which names as its copy's commit the head it could not read the file at, want the kept copy's commit", warned[2])
	}
	_, err := files.read(ctx, widgets, "main", claim.RoleTester)
	if err == nil || !strings.Contains(err.Error(), "acme/widgets") || !strings.Contains(err.Error(), "tester") || !strings.Contains(err.Error(), "502") {
		t.Fatalf("read with no earlier copy = %v, want a failure naming the repository, the role and GitHub's answer", err)
	}
}

// The controller's role file is its project's default repository's, as Dispatch lists it, at the
// head commit of that repository's default branch as GitHub names it. A project with no default
// repository reads no file and asks GitHub nothing. A failed read of Dispatch's list is answered
// from the controller's last answer, logged with the commit it was read at, and with none fails
// naming the project and the role.
func TestTheControllersRoleFileIsItsProjectsDefaultRepositorys(t *testing.T) {
	t.Parallel()
	const controller = "Answer requests in the thread.\n"
	github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/controller.md": controller})
	var logs bytes.Buffer
	var asked []string
	defaultRepo, refusal := "acme/widgets", error(nil)
	files := newTestRoleFiles(github, func(_ context.Context, project string) (string, error) {
		asked = append(asked, project)
		return defaultRepo, refusal
	}, &logs)
	ctx := context.Background()

	if role, err := files.controller(ctx); err != nil || role.Text != controller {
		t.Fatalf("controller = %q, %v; want the default repository's file", role.Text, err)
	}
	if reads := github.contentsReads(); len(reads) != 1 || reads[0].path != "/repos/acme/widgets/contents/.legion/roles/controller.md" || reads[0].ref != trunkHead {
		t.Fatalf("GitHub answered %+v, want one read of controller.md at %s, the head commit of the default branch trunk", reads, trunkHead)
	}
	assertRoleFileLines(t, roleLogLines(&logs, "INFO"), roleFileLine{role: claim.RoleController, commit: trunkHead})
	refusal = errors.New("the project list answered 503")
	if role, err := files.controller(ctx); err != nil || role.Text != controller {
		t.Fatalf("controller while Dispatch refuses = %q, %v; want the last answer", role.Text, err)
	}
	warned := roleLogLines(&logs, "WARN")
	if len(warned) != 1 || !strings.Contains(warned[0], "role=controller") || !strings.Contains(warned[0], "commit="+trunkHead) {
		t.Errorf("the fallback logged %q, want one WARN naming the role and the commit of the copy it kept", warned)
	}

	defaultRepo, refusal = "", nil
	if role, err := files.controller(ctx); err != nil || role.Text != "" {
		t.Fatalf("controller of a project with no default repository = %q, %v; want none", role.Text, err)
	}
	if reads := github.contentsReads(); len(reads) != 1 {
		t.Fatalf("a project with no default repository read %d files, want none past the first", len(reads)-1)
	}
	if len(asked) != 3 || asked[0] != "ACME" {
		t.Fatalf("Dispatch was asked for %v, want the project ACME at each read", asked)
	}

	fresh := newTestRoleFiles(github, func(context.Context, string) (string, error) { return "", errors.New("the project list answered 503") }, &logs)
	if _, err := fresh.controller(ctx); err == nil || !strings.Contains(err.Error(), "ACME") || !strings.Contains(err.Error(), "controller") {
		t.Fatalf("controller with no earlier answer while Dispatch refuses = %v, want a failure naming the project and the role", err)
	}
}

// A role file's front matter is read as the file is loaded: the role a launch composes carries the
// mode the front matter names and the text after it, never the front matter itself. A file whose
// front matter names a mode other than overlay or replace is refused as a read that fails is: the
// launch is given the last good copy, and the daemon logs a WARN naming the refusal and that copy's
// commit; with no copy kept the read fails, naming the repository, the role and the mode.
func TestARoleFilesModeIsReadAtLoadAndAnUnknownOneIsRefused(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	github := newRoleFileGitHub(t, map[string]string{
		path + "@" + mainHead:  "---\nmode: replace\n---\n# Tester\n",
		path + "@" + movedHead: "---\nmode: merge\n---\n# Tester, merged\n",
	})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	widgets := ghrepo.MustParse("acme/widgets")
	ctx := context.Background()
	replaced := prompts.RepositoryRole{Mode: prompts.Replace, Text: "# Tester\n"}

	if role, err := files.read(ctx, widgets, "main", claim.RoleTester); err != nil || role != replaced {
		t.Fatalf("read of a file whose mode is replace = %+v, %v; want %+v", role, err, replaced)
	}
	github.moveBranch("main", movedHead)
	if role, err := files.read(ctx, widgets, "main", claim.RoleTester); err != nil || role != replaced {
		t.Fatalf("read of a file whose mode is merge = %+v, %v; want the last good copy, %+v", role, err, replaced)
	}
	assertRoleFileLines(t, roleLogLines(&logs, "WARN"), roleFileLine{role: claim.RoleTester, commit: mainHead, also: []string{"merge"}})

	fresh := newTestRoleFiles(github, nil, &logs)
	role, err := fresh.read(ctx, widgets, "main", claim.RoleTester)
	if err == nil || !strings.Contains(err.Error(), "acme/widgets") || !strings.Contains(err.Error(), "tester") || !strings.Contains(err.Error(), "merge") {
		t.Fatalf("read of a file whose mode is merge, with no earlier copy = %+v, %v; want a failure naming the repository, the role and the mode", role, err)
	}
}

// hold has GitHub hold trees and blobs (roleFileGitHub's trees and blobs).
func (g *roleFileGitHub) hold(trees, blobs map[string]string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.trees, g.blobs = trees, blobs
}

// The controller is given, beside its role file, every file of the skills its project's default
// repository keeps in `.omp/skills/` and `.claude/skills/`, read at the commit its role file was
// read at: the commit's tree first, then each directory's, then each `skills/` tree whole and each
// of its files' blobs, so each skill's SKILL.md comes with the reference files it names, and a
// script git holds executable stays so. Nothing outside those two directories is read. The role
// file reaches `legion controller start` as GitHub holds it, front matter included, and the
// controller's launch reads its mode. A later read at that commit asks GitHub for neither the role
// file nor any tree or blob, though no push to the branch has been heard, and is given the same
// role file and skills. A blob read before is not read again. A read that fails is answered from
// the last good copy, skills and all, and with none kept fails, naming the repository and the role.
func TestTheControllerIsGivenItsDefaultRepositorysSkills(t *testing.T) {
	t.Parallel()
	const file = "---\nmode: replace\n---\n# Controller\n"
	github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/controller.md": file})
	blobs := map[string]string{
		"filing-skill":       "---\nname: filing\n---\nFollow references/procedure.md.\n",
		"procedure":          "The procedure's marker.\n",
		"script":             "#!/bin/sh\n",
		"review-skill":       "---\nname: review\n---\nFollow references/checklist.md.\n",
		"checklist":          "The checklist's marker.\n",
		"filing-skill-moved": "---\nname: filing\n---\nThe moved skill.\n",
	}
	github.hold(map[string]string{
		trunkHead: `{"tree":[{"path":".claude","mode":"040000","type":"tree","sha":"claude"},` +
			`{"path":".omp","mode":"040000","type":"tree","sha":"omp"},{"path":"README.md","mode":"100644","type":"blob","sha":"readme"}]}`,
		"omp": `{"tree":[{"path":"settings.json","mode":"100644","type":"blob","sha":"settings"},` +
			`{"path":"skills","mode":"040000","type":"tree","sha":"omp-skills"}]}`,
		"omp-skills": `{"tree":[{"path":"filing","mode":"040000","type":"tree","sha":"filing"},` +
			`{"path":"filing/SKILL.md","mode":"100644","type":"blob","sha":"filing-skill"},` +
			`{"path":"filing/references","mode":"040000","type":"tree","sha":"filing-references"},` +
			`{"path":"filing/references/procedure.md","mode":"100644","type":"blob","sha":"procedure"},` +
			`{"path":"filing/scripts/file.sh","mode":"100755","type":"blob","sha":"script"}]}`,
		"claude": `{"tree":[{"path":"skills","mode":"040000","type":"tree","sha":"claude-skills"}]}`,
		"claude-skills": `{"tree":[{"path":"review/SKILL.md","mode":"100644","type":"blob","sha":"review-skill"},` +
			`{"path":"review/references/checklist.md","mode":"100644","type":"blob","sha":"checklist"}]}`,
		movedHead:   `{"tree":[{"path":".omp","mode":"040000","type":"tree","sha":"omp-moved"}]}`,
		"omp-moved": `{"tree":[{"path":"skills","mode":"040000","type":"tree","sha":"omp-skills-moved"}]}`,
		"omp-skills-moved": `{"tree":[{"path":"filing/SKILL.md","mode":"100644","type":"blob","sha":"filing-skill-moved"},` +
			`{"path":"filing/references/procedure.md","mode":"100644","type":"blob","sha":"procedure"}]}`,
	}, blobs)
	want := []api.RepositorySkillFile{
		{Path: ".omp/skills/filing/SKILL.md", Content: []byte(blobs["filing-skill"])},
		{Path: ".omp/skills/filing/references/procedure.md", Content: []byte(blobs["procedure"])},
		{Path: ".omp/skills/filing/scripts/file.sh", Content: []byte(blobs["script"]), Executable: true},
		{Path: ".claude/skills/review/SKILL.md", Content: []byte(blobs["review-skill"])},
		{Path: ".claude/skills/review/references/checklist.md", Content: []byte(blobs["checklist"])},
	}
	defaultRepo := func(context.Context, string) (string, error) { return "acme/widgets", nil }
	var logs bytes.Buffer
	files := newTestRoleFiles(github, defaultRepo, &logs)
	ctx := context.Background()

	read, err := files.controllerRepository(ctx)
	if err != nil || read.Role != file || !reflect.DeepEqual(read.Skills, want) {
		t.Fatalf("controllerRepository = %q, %+v, %v; want the file as GitHub holds it and %+v", read.Role, read.Skills, err, want)
	}
	trees, blobsRead := github.treesAndBlobsRead()
	if len(trees) == 0 || trees[0] != trunkHead || len(blobsRead) != len(want) {
		t.Fatalf("GitHub was asked the trees %q and the blobs %q; want first the tree of %s, the commit controller.md was read at, and one blob for each file of a skill",
			trees, blobsRead, trunkHead)
	}
	if skills := files.controllerSkills(); !reflect.DeepEqual(skills, want) {
		t.Fatalf("controllerSkills = %+v, want the skills of the last read", skills)
	}
	if role, err := files.controller(ctx); err != nil || role != (prompts.RepositoryRole{Mode: prompts.Replace, Text: "# Controller\n"}) {
		t.Fatalf("controller = %+v, %v; want the file's mode and its text after the front matter", role, err)
	}
	if read, err := files.controllerRepository(ctx); err != nil || read.Role != file || !reflect.DeepEqual(read.Skills, want) {
		t.Fatalf("controllerRepository again at the same commit = %q, %+v, %v; want the file and the skills of the first read", read.Role, read.Skills, err)
	}
	if againTrees, again := github.treesAndBlobsRead(); len(againTrees) != len(trees) || len(again) != len(want) {
		t.Fatalf("later reads at the same commit asked GitHub the trees %q and the blobs %q, want no tree or blob it read before asked again",
			againTrees[len(trees):], again[len(want):])
	}
	if reads := github.contentsReads(); len(reads) != 1 || reads[0].ref != trunkHead {
		t.Fatalf("three reads at %s, the commit trunk stood at, asked GitHub for controller.md %+v; want it asked once", trunkHead, reads)
	}

	github.moveBranch("trunk", movedHead)
	github.answerBlobs(http.StatusBadGateway)
	if read, err := files.controllerRepository(ctx); err != nil || read.Role != file || !reflect.DeepEqual(read.Skills, want) {
		t.Fatalf("controllerRepository while GitHub refuses a blob = %q, %+v, %v; want the last good copy", read.Role, read.Skills, err)
	}
	assertRoleFileLines(t, roleLogLines(&logs, "WARN"), roleFileLine{role: claim.RoleController, commit: trunkHead, also: []string{"502"}})
	fresh := newTestRoleFiles(github, defaultRepo, &logs)
	if _, err := fresh.controllerRepository(ctx); err == nil || !strings.Contains(err.Error(), "acme/widgets") ||
		!strings.Contains(err.Error(), "controller") || !strings.Contains(err.Error(), "502") {
		t.Fatalf("controllerRepository with no earlier copy while GitHub refuses a blob = %v, want a failure naming the repository, the role and GitHub's answer", err)
	}

	github.answerBlobs(http.StatusOK)
	_, before := github.treesAndBlobsRead()
	moved := []api.RepositorySkillFile{
		{Path: ".omp/skills/filing/SKILL.md", Content: []byte(blobs["filing-skill-moved"])},
		{Path: ".omp/skills/filing/references/procedure.md", Content: []byte(blobs["procedure"])},
	}
	if read, err := files.controllerRepository(ctx); err != nil || read.Role != file || !reflect.DeepEqual(read.Skills, moved) {
		t.Fatalf("controllerRepository at %s once GitHub answers blobs again = %q, %+v, %v; want the file and %+v", movedHead, read.Role, read.Skills, err, moved)
	}
	if _, after := github.treesAndBlobsRead(); !slices.Equal(after[len(before):], []string{"filing-skill-moved"}) {
		t.Fatalf("the read at %s asked GitHub for the blobs %q, want filing-skill-moved alone: procedure's blob is the one the copy at %s holds",
			movedHead, after[len(before):], trunkHead)
	}
}
