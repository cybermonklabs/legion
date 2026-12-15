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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The head commits roleFileGitHub's branches stand at, each of its own: trunk is acme/widgets'
// default branch, release/v7.1 a branch named with a slash, and main a branch the tests move from
// mainHead to movedHead.
const (
	trunkHead   = "7a1c0de57a1c0de57a1c0de57a1c0de57a1c0de5"
	releaseHead = "8b2d1ef68b2d1ef68b2d1ef68b2d1ef68b2d1ef6"
	mainHead    = "9c3e2f079c3e2f079c3e2f079c3e2f079c3e2f07"
	movedHead   = "0d4f30180d4f30180d4f30180d4f30180d4f3018"
)

// roleFileGitHub is GitHub's REST API holding role files of repositories: GET
// /repos/acme/widgets/git/ref/heads/<branch> answers the head commit heads names for the branch,
// under an ETag naming that commit, and 304 to a read whose If-None-Match names that ETag, as
// GitHub answers a conditional read of a branch that has not moved, or 404 for a branch it holds
// none of, and so does the same read of octo/widgets, a fork whose branches stand where
// acme/widgets' do; GET /repos/<owner>/<name>/contents/.legion/roles/<role>.md
// answers files[path@ref] where it holds one, else files[path] at any ref, raw, or 404 for a path
// it holds none of, a read of the path holdFile names once its release lets it through. refStatus
// and fileStatus stand in place of either answer while they are not 200. GET /repos/acme/widgets
// answers the repository with defaultBranch. GET
// /repos/acme/widgets/git/trees/<sha> answers trees[sha], or a tree holding nothing for a sha it
// holds no tree of, and GET /repos/acme/widgets/git/blobs/<sha> answers blobs[sha] raw, or 404;
// blobStatus[sha] stands in place of that blob's answer while it holds one. It records the branch
// of every head read and the commit of every head it answered whole, every contents read, with its
// ref and how it was asked, every tree read and every blob read.
type roleFileGitHub struct {
	url string

	mu                    sync.Mutex
	files                 map[string]string
	heads                 map[string]string
	trees, blobs          map[string]string
	refStatus, fileStatus int
	blobStatus            map[string]int
	defaultBranch         string
	headReads, wholeHeads []string
	reads                 []roleFileRead
	treeReads, blobReads  []string
	heldPath              string
	heldUntil             chan struct{}
}

// roleFileRead is one contents read roleFileGitHub answered: its path, its ref, its Accept and its
// Authorization.
type roleFileRead struct{ path, ref, accept, authorization string }

func newRoleFileGitHub(t *testing.T, files map[string]string) *roleFileGitHub {
	t.Helper()
	g := &roleFileGitHub{files: files, refStatus: http.StatusOK, fileStatus: http.StatusOK, blobStatus: map[string]int{}, defaultBranch: "trunk",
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
			case g.blobStatus[sha] != 0:
				w.WriteHeader(g.blobStatus[sha])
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
		if r.URL.Path == g.heldPath {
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
	g.mu.Lock()
	defer g.mu.Unlock()
	held := make(chan struct{})
	g.heldPath, g.heldUntil = path, held
	return sync.OnceFunc(func() { close(held) })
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

// answerBlob has GitHub answer status to every read of the blob sha that follows.
func (g *roleFileGitHub) answerBlob(sha string, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if status == http.StatusOK {
		delete(g.blobStatus, sha)
		return
	}
	g.blobStatus[sha] = status
}

// treesAndBlobsRead are the shas of every tree read and every blob read GitHub answered, in order.
func (g *roleFileGitHub) treesAndBlobsRead() (trees, blobs []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.treeReads...), append([]string(nil), g.blobReads...)
}

// newTestRoleFiles is a repositoryRoles over github for project ACME, whose default repository
// Dispatch lists as defaultRepo answers, logging to logs.
func newTestRoleFiles(github *roleFileGitHub, defaultRepo func(context.Context, string) (string, error), logs *bytes.Buffer) *repositoryRoles {
	branches := newDefaultBranches(roleTokens{}, nil, github.url, time.Minute, time.Now)
	return newRepositoryRoles(roleTokens{}, nil, github.url, branches, "ACME", defaultRepo, slog.New(slog.NewTextHandler(logs, nil)))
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
	if heads := github.branchReads(); len(heads) == 0 || slices.ContainsFunc(heads, func(branch string) bool { return branch != "release/v7.1" }) {
		t.Fatalf("GitHub was asked the head of %q, want release/v7.1's alone", heads)
	}
	reads := github.contentsReads()
	if len(reads) != 2 {
		t.Fatalf("GitHub answered %d contents reads, want one per read: %+v", len(reads), reads)
	}
	lease, err := roleTokens{}.ReadToken(context.Background(), appauth.Implement, "acme")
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

// Launches at one commit share each role file's read: a role's file read at that commit, or
// answered missing there, is not asked of GitHub again, and the branch's head is asked
// conditionally, so GitHub answers it whole again only once the branch has moved. Each role's file
// is a read of its own. A branch that moves between two launches gives a new commit, though no push
// was heard, and the launch after the move reads each role's file at it, a file the merge added
// among them; one moved back to a commit it stood at reads its files from the reads made there.
// Each launch logs the commit it was given.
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
	widgets := ghrepo.MustParse("acme/widgets")
	launch := func(role claim.Role, want string) {
		t.Helper()
		if got, err := files.read(context.Background(), widgets, "main", role); err != nil || got.Text != want {
			t.Fatalf("a launch's read of the %s's file = %q, %v; want %q", role, got.Text, err, want)
		}
	}

	for range 2 {
		launch(claim.RoleImplementer, "Rules before the merge.\n")
		launch(claim.RoleReviewer, "")
	}
	github.moveBranch("main", movedHead)
	launch(claim.RoleImplementer, "Rules after the merge.\n")
	launch(claim.RoleReviewer, "Review what the merge added.\n")
	github.moveBranch("main", mainHead)
	launch(claim.RoleImplementer, "Rules before the merge.\n")
	var asked []string
	for _, read := range github.contentsReads() {
		asked = append(asked, read.path+"@"+read.ref)
	}
	want := []string{implementer + "@" + mainHead, reviewer + "@" + mainHead, implementer + "@" + movedHead, reviewer + "@" + movedHead}
	if !slices.Equal(asked, want) {
		t.Fatalf("the launches asked GitHub for %q, want each role's file once at each commit main stood at: %q", asked, want)
	}
	if whole, want := github.headsAnsweredWhole(), []string{mainHead, movedHead, mainHead}; !slices.Equal(whole, want) {
		t.Fatalf("GitHub answered the head of main whole at %q, want it answered whole only where it had moved, %q", whole, want)
	}
	var lines []roleFileLine
	for _, commit := range []string{mainHead, mainHead, movedHead} {
		lines = append(lines, roleFileLine{role: claim.RoleImplementer, commit: commit}, roleFileLine{role: claim.RoleReviewer, commit: commit})
	}
	assertRoleFileLines(t, roleLogLines(&logs, "INFO"), append(lines, roleFileLine{role: claim.RoleImplementer, commit: mainHead})...)
}

// Launches that overlap at one commit share one read of their role's file: while GitHub has not
// answered it, a launch that asks for the same file at that commit waits for that answer rather
// than asking again, and each launch gets the file's text. A launch of another role at that commit
// reads its own file meanwhile, waiting on none of theirs.
func TestOverlappingLaunchesAtOneCommitShareOneRead(t *testing.T) {
	t.Parallel()
	const (
		path     = "/repos/acme/widgets/contents/.legion/roles/tester.md"
		tester   = "# Tester rules\n"
		launches = 3
	)
	github := newRoleFileGitHub(t, map[string]string{path: tester})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	release := github.holdFile(path)
	t.Cleanup(release)
	var testers []<-chan string
	for range launches {
		testers = append(testers, launchRead(context.Background(), files, claim.RoleTester))
	}
	testwait.Eventually(t, "each tester's launch to ask the head of release/v7.1", func() bool { return len(github.branchReads()) >= launches })
	if text := testwait.Receive(t, "the reviewer's launch", launchRead(context.Background(), files, claim.RoleReviewer)); text != "" {
		t.Fatalf("the reviewer's launch beside the testers' held read gave %q, want no text, its file being missing", text)
	}
	release()
	for _, text := range testers {
		if got := testwait.Receive(t, "a tester's launch", text); got != tester {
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
		t.Fatalf("%d overlapping launches asked GitHub for tester.md %d times, want once", launches, asked)
	}
}

// A launch whose context ends while the read of its role file it overlaps is in flight stops with
// that end, and leaves that read to the launches beside it, which still get the file, whichever of
// them asked GitHub first.
func TestAnOverlappingLaunchWhoseContextEndsLeavesTheReadToTheOthers(t *testing.T) {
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

	ctx, cancel := context.WithCancel(context.Background())
	ending := launchRead(ctx, files, claim.RoleTester)
	testwait.Eventually(t, "the first launch to ask GitHub for tester.md", func() bool { return len(github.contentsReads()) == 1 })
	beside := launchRead(context.Background(), files, claim.RoleTester)
	testwait.Eventually(t, "the second launch to ask the head of release/v7.1", func() bool { return len(github.branchReads()) == 2 })
	cancel()
	if text := testwait.Receive(t, "the launch whose context ended", ending); !strings.Contains(text, context.Canceled.Error()) {
		t.Fatalf("the launch whose context ended gave %q, want its context's end", text)
	}
	release()
	if text := testwait.Receive(t, "the launch beside it", beside); text != tester {
		t.Fatalf("the launch beside one whose context ended gave %q, want %q", text, tester)
	}
}

// launchRead starts a launch's read under ctx of acme/widgets' role file for role at release/v7.1,
// and is the text it gets, or what failed it.
func launchRead(ctx context.Context, files *repositoryRoles, role claim.Role) <-chan string {
	text := make(chan string, 1)
	go func() {
		read, err := files.read(ctx, ghrepo.MustParse("acme/widgets"), "release/v7.1", role)
		if err != nil {
			text <- "the read failed: " + err.Error()
			return
		}
		text <- read.Text
	}()
	return text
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
		lease, err := roleTokens{}.ReadToken(ctx, appauth.Implement, repo.Owner())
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
// file nor any tree or blob, and is given the same role file and skills. A blob read before is not
// read again. A read that fails is answered from the last good copy, skills and all, and with none
// kept fails, naming the repository and the role; a read at a commit whose skills GitHub refused
// asks again for the skills alone, its role file being the one read there, and of their blobs for
// the one whose read failed alone, those GitHub answered before it being in hand.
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
		"steps-moved":        "The moved steps.\n",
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
			`{"path":"filing/references/steps.md","mode":"100644","type":"blob","sha":"steps-moved"}]}`,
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
	github.answerBlob("steps-moved", http.StatusBadGateway)
	if read, err := files.controllerRepository(ctx); err != nil || read.Role != file || !reflect.DeepEqual(read.Skills, want) {
		t.Fatalf("controllerRepository while GitHub refuses a blob = %q, %+v, %v; want the last good copy", read.Role, read.Skills, err)
	}
	assertRoleFileLines(t, roleLogLines(&logs, "WARN"), roleFileLine{role: claim.RoleController, commit: trunkHead, also: []string{"502"}})
	fresh := newTestRoleFiles(github, defaultRepo, &logs)
	if _, err := fresh.controllerRepository(ctx); err == nil || !strings.Contains(err.Error(), "acme/widgets") ||
		!strings.Contains(err.Error(), "controller") || !strings.Contains(err.Error(), "502") {
		t.Fatalf("controllerRepository with no earlier copy while GitHub refuses a blob = %v, want a failure naming the repository, the role and GitHub's answer", err)
	}
	github.answerBlob("steps-moved", http.StatusOK)
	moved := []api.RepositorySkillFile{
		{Path: ".omp/skills/filing/SKILL.md", Content: []byte(blobs["filing-skill-moved"])},
		{Path: ".omp/skills/filing/references/steps.md", Content: []byte(blobs["steps-moved"])},
	}
	asked := len(github.contentsReads())
	_, before := github.treesAndBlobsRead()
	if read, err := files.controllerRepository(ctx); err != nil || read.Role != file || !reflect.DeepEqual(read.Skills, moved) {
		t.Fatalf("controllerRepository once GitHub answers blobs again = %q, %+v, %v; want the file and the skills at %s", read.Role, read.Skills, err, movedHead)
	}
	if again := github.contentsReads()[asked:]; len(again) != 0 {
		t.Fatalf("the read after a failed skill read at %s asked GitHub for controller.md again, %+v; want the answer read there", movedHead, again)
	}
	if _, after := github.treesAndBlobsRead(); !slices.Equal(after[len(before):], []string{"steps-moved"}) {
		t.Fatalf("the read after a failed skill read at %s asked GitHub for the blobs %q, want only steps-moved, whose read failed", movedHead, after[len(before):])
	}
}
