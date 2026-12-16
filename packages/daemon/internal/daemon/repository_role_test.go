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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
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
// /repos/acme/widgets/git/ref/heads/<branch> answers the head commit heads names for the branch, or
// 404 for a branch it holds none of; GET /repos/<owner>/<name>/contents/.legion/roles/<role>.md
// answers files[path@ref] where it holds one, else files[path] at any ref, raw, or 404 for a path
// it holds none of. refStatus and fileStatus stand in place of either answer while they are not
// 200. GET /repos/acme/widgets answers the repository with defaultBranch. GET
// /repos/acme/widgets/git/trees/<sha> answers trees[sha], or a tree holding nothing for a sha it
// holds no tree of, and GET /repos/acme/widgets/git/blobs/<sha> answers blobs[sha] raw, or 404;
// blobStatus stands in place of a blob's answer while it is not 200. It records every head read,
// every contents read, with its ref and how it was asked, every tree read and every blob read.
// duringHeadRead, where set, runs once, with mu held, as the next head read has its answer chosen
// and before GitHub sends it. unserved counts, for each commit, the contents reads at it GitHub
// still answers 404 for, as it may for a commit it has not stored yet.
type roleFileGitHub struct {
	url string

	mu                    sync.Mutex
	files                 map[string]string
	heads                 map[string]string
	trees, blobs          map[string]string
	refStatus, fileStatus int
	blobStatus            int
	defaultBranch         string
	headReads             []string
	reads                 []roleFileRead
	treeReads, blobReads  []string
	duringHeadRead        func()
	unserved              map[string]int
}

// roleFileRead is one contents read roleFileGitHub answered: its path, its ref, its Accept and its
// Authorization.
type roleFileRead struct{ path, ref, accept, authorization string }

func newRoleFileGitHub(t *testing.T, files map[string]string) *roleFileGitHub {
	t.Helper()
	g := &roleFileGitHub{files: files, refStatus: http.StatusOK, fileStatus: http.StatusOK, blobStatus: http.StatusOK, defaultBranch: "trunk",
		heads: map[string]string{"trunk": trunkHead, "release/v7.1": releaseHead, "main": mainHead}}
	const (
		headsPath = "/repos/acme/widgets/git/ref/heads/"
		treesPath = "/repos/acme/widgets/git/trees/"
		blobsPath = "/repos/acme/widgets/git/blobs/"
	)
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets":
			_, _ = io.WriteString(w, `{"full_name":"acme/widgets","default_branch":"`+g.defaultBranch+`"}`)
			return
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, headsPath):
			branch := strings.TrimPrefix(r.URL.Path, headsPath)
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
// Dispatch lists as defaultRepo answers, logging to logs.
func newTestRoleFiles(github *roleFileGitHub, defaultRepo func(context.Context, string) (string, error), logs *bytes.Buffer) *repositoryRoles {
	branches := newDefaultBranches(roleTokens{}, nil, github.url, time.Minute, time.Now)
	return newRepositoryRoles(roleTokens{}, nil, github.url, branches, "ACME", defaultRepo, time.Now, slog.New(slog.NewTextHandler(logs, nil)))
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

// readsRoleFile is a launch's read of role's file of acme/widgets at branch through files, held to
// the text want.
func readsRoleFile(t *testing.T, files *repositoryRoles, branch string, role claim.Role, want string) {
	t.Helper()
	if got, err := files.read(context.Background(), ghrepo.MustParse("acme/widgets"), branch, role); err != nil || got.Text != want {
		t.Fatalf("a launch's read of the %s's file = %q, %v; want %q", role, got.Text, err, want)
	}
}

// assertReads holds what GitHub was asked by step to heads reads of a branch's head and one read of
// a role file at each of refs, in order.
func (g *roleFileGitHub) assertReads(t *testing.T, step string, heads int, refs ...string) {
	t.Helper()
	var asked []string
	for _, read := range g.contentsReads() {
		asked = append(asked, read.ref)
	}
	if got := len(g.branchReads()); got != heads || !slices.Equal(asked, refs) {
		t.Fatalf("%s, GitHub was asked %d heads and the file at %q; want %d heads and the file at %q", step, got, asked, heads, refs)
	}
}

// whileReadingHead has fn run during the next head read GitHub answers (duringHeadRead).
func (g *roleFileGitHub) whileReadingHead(fn func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.duringHeadRead = fn
}

// serveLater has GitHub answer the next times contents reads at commit 404, as it may for a commit
// it has not stored yet (unserved).
func (g *roleFileGitHub) serveLater(commit string, times int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.unserved == nil {
		g.unserved = map[string]int{}
	}
	g.unserved[commit] = times
}

// A launch reads its repository's role file of GitHub only once a push has moved the default
// branch on from the commit the daemon last learned it stands at. Until a push to the branch has
// come since a launch first read it, nothing says the daemon hears the branch's pushes, so each
// launch reads the branch's head and the file at it. After one, a launch reads both once, and the
// launches after it read nothing while no push comes, but another role's launch, which reads only
// its own file at that commit. A push that moves the branch on from that commit names the commit
// the branch stands at, in any spelling of the repository's name, so the next launch reads only the
// file at it and never the branch's head, and the same push delivered again changes nothing.
func TestARoleFileIsReadOfGitHubOnlyAfterAPushMovesItsBranch(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/"
	const before, after, tester = "Rules before the merge.\n", "Rules after the merge.\n", "# Tester\n"
	github := newRoleFileGitHub(t, map[string]string{
		path + "implementer.md@" + mainHead: before, path + "implementer.md@" + movedHead: after, path + "tester.md": tester})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)

	readsRoleFile(t, files, "main", claim.RoleImplementer, before)
	readsRoleFile(t, files, "main", claim.RoleImplementer, before)
	github.assertReads(t, "before any push to main", 2, mainHead, mainHead)

	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, before)
	github.assertReads(t, "at the first launch after a push to main", 3, mainHead, mainHead, mainHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, before)
	readsRoleFile(t, files, "main", claim.RoleImplementer, before)
	readsRoleFile(t, files, "main", claim.RoleTester, tester)
	github.assertReads(t, "while no push moves main", 3, mainHead, mainHead, mainHead, mainHead)

	github.moveBranch("main", movedHead)
	files.pushed("Acme/Widgets", "main", mainHead, movedHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, after)
	files.pushed("acme/widgets", "main", mainHead, movedHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, after)
	github.assertReads(t, "after a push moved main on", 3, mainHead, mainHead, mainHead, mainHead, movedHead)

	implementer := func(commit string) roleFileLine { return roleFileLine{role: claim.RoleImplementer, commit: commit} }
	assertRoleFileLines(t, roleLogLines(&logs, "INFO"), implementer(mainHead), implementer(mainHead), implementer(mainHead), implementer(mainHead),
		implementer(mainHead), roleFileLine{role: claim.RoleTester, commit: mainHead}, implementer(movedHead), implementer(movedHead))
}

// A push names the commit the default branch stands at only where it moved the branch on from the
// commit the daemon holds for it. One that did not, such as a push delivered after a later one, as
// Dispatch's redelivery of a failed delivery can be, or the first after a push that never came,
// leaves the daemon holding no commit of the branch, so the next launch reads the branch's head and
// the file at it; so does a push that deleted the branch, after which a read of the head naming a
// commit is asked again. An hour after the daemon last learned the branch's commit, a launch reads
// the head again, so a push that never comes leaves a launch on an older file for at most that hour.
func TestALaunchReadsTheBranchsHeadAfterAPushThatDoesNotFollowItsCommitOrAnHour(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/merger.md"
	const atMain, atThird = "Merge at main's head.\n", "Merge at the third head.\n"
	github := newRoleFileGitHub(t, map[string]string{path + "@" + mainHead: atMain, path + "@" + thirdHead: atThird})
	files, _, _ := recordingRoleFiles(github)
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	files.now = func() time.Time { return now }
	readsRoleFile(t, files, "main", claim.RoleMerger, atMain)
	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	readsRoleFile(t, files, "main", claim.RoleMerger, atMain)
	github.assertReads(t, "once a push to main came", 2, mainHead, mainHead)

	github.moveBranch("main", thirdHead)
	files.pushed("acme/widgets", "main", movedHead, thirdHead)
	files.pushed("acme/widgets", "main", mainHead, movedHead)
	readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
	readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
	github.assertReads(t, "after main's pushes came out of order", 3, mainHead, mainHead, thirdHead)

	now = now.Add(time.Hour - time.Second)
	readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
	github.assertReads(t, "just under an hour after the daemon learned main's commit", 3, mainHead, mainHead, thirdHead)
	now = now.Add(time.Second)
	readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
	readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
	github.assertReads(t, "an hour after the daemon learned main's commit", 4, mainHead, mainHead, thirdHead, thirdHead)

	files.pushed("acme/widgets", "main", thirdHead, record.NoCommit)
	readsRoleFile(t, files, "main", claim.RoleMerger, atThird)
	github.assertReads(t, "after a push deleted main", 6, mainHead, mainHead, thirdHead, thirdHead, thirdHead)
}

// A push that comes while a launch reads the branch's head can move the branch past the commit
// GitHub answers that read with, which then names a commit other than the newest push the daemon
// heard: the daemon learns nothing from that answer, and the launch asks GitHub for the head again a
// few seconds later and takes the file at the commit GitHub names then, which the daemon learns,
// since it is the pushed one.
func TestAHeadReadAPushOvertakesIsAskedAgain(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/reviewer.md"
	const before, after = "Review before the merge.\n", "Review after the merge.\n"
	github := newRoleFileGitHub(t, map[string]string{path + "@" + mainHead: before, path + "@" + movedHead: after})
	files, _, waits := recordingRoleFiles(github)

	readsRoleFile(t, files, "main", claim.RoleReviewer, before)
	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	github.whileReadingHead(func() {
		github.heads["main"] = movedHead
		files.pushed("acme/widgets", "main", mainHead, movedHead)
	})
	readsRoleFile(t, files, "main", claim.RoleReviewer, after)
	readsRoleFile(t, files, "main", claim.RoleReviewer, after)
	github.assertReads(t, "after a push came during a read of main's head", 3, mainHead, movedHead)
	if len(*waits) != 1 {
		t.Fatalf("the launches waited %v, want the one wait before the launch read main's head again", *waits)
	}
}

// The controller's role file and its repository's skills are held as a worker's file is: once a
// push to the default branch has come, a launch of the controller reads them once, and the launches
// after it read nothing of GitHub while no push comes, and are given the skills that read held.
func TestTheControllerReadsNothingOfGitHubBetweenPushes(t *testing.T) {
	t.Parallel()
	const file, skill = "# Controller\n", "---\nname: filing\n---\n"
	github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/controller.md": file})
	github.hold(map[string]string{
		trunkHead:    `{"tree":[{"path":".omp","mode":"040000","type":"tree","sha":"omp"}]}`,
		"omp":        `{"tree":[{"path":"skills","mode":"040000","type":"tree","sha":"omp-skills"}]}`,
		"omp-skills": `{"tree":[{"path":"filing/SKILL.md","mode":"100644","type":"blob","sha":"filing-skill"}]}`,
	}, map[string]string{"filing-skill": skill})
	want := []api.RepositorySkillFile{{Path: ".omp/skills/filing/SKILL.md", Content: []byte(skill)}}
	var logs bytes.Buffer
	files := newTestRoleFiles(github, func(context.Context, string) (string, error) { return "acme/widgets", nil }, &logs)
	start := func(step string) {
		t.Helper()
		if read, err := files.controllerRepository(context.Background()); err != nil || read.Role != file || !reflect.DeepEqual(read.Skills, want) {
			t.Fatalf("%s, controllerRepository = %q, %+v, %v; want the file and %+v", step, read.Role, read.Skills, err, want)
		}
	}

	start("before any push to trunk")
	files.pushed("acme/widgets", "trunk", earlierHead, trunkHead)
	start("at the first launch after a push to trunk")
	trees, blobs := github.treesAndBlobsRead()
	start("while no push moves trunk")
	start("while no push moves trunk")
	github.assertReads(t, "while no push moves trunk", 2, trunkHead, trunkHead)
	if againTrees, againBlobs := github.treesAndBlobsRead(); len(againTrees) != len(trees) || len(againBlobs) != len(blobs) {
		t.Fatalf("while no push moves trunk, the controller's launches read the trees %q and the blobs %q, want none",
			againTrees[len(trees):], againBlobs[len(blobs):])
	}
}

// The daemon's own workflow tells its role files each push it applies to a base, once the push's
// fact commits: a push to a repository's default branch that follows the commit a launch's read of
// the branch's head learned names the commit the next launch reads the role file at, where GitHub's
// head would answer the commit before it.
func TestTheDaemonsWorkflowTellsItsRoleFilesThePushesItApplies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	w := bootedTickWorkflow(t, pool)
	widgets := ghrepo.MustParse("acme/widgets")
	launch := func() {
		t.Helper()
		if _, err := w.roleFiles.read(ctx, widgets, "main", claim.RoleImplementer); err != nil {
			t.Fatalf("a launch's read of the implementer's file: %v", err)
		}
	}

	launch()
	applyFact(t, pool, "github", "push-onto-main-1", intake.BasePush{Repo: "acme/widgets", Branch: "main", Before: earlierHead,
		After: repositoriesGitHubHead}, w.handlers...)
	launch()
	applyFact(t, pool, "github", "push-onto-main-2", intake.BasePush{Repo: "acme/widgets", Branch: "main", Before: repositoriesGitHubHead,
		After: movedHead}, w.handlers...)
	launch()

	if read := w.roleFiles.keptFile(roleFileKey(widgets, claim.RoleImplementer)); read.commit != movedHead {
		t.Fatalf("the launch after the second push read the role file at %s, want %s, the commit the push left main at", read.commit, movedHead)
	}
}

// pushedRolePath is acme/widgets' implementer file, which holds textBeforePush at mainHead and
// textAfterPush at movedHead where a test's GitHub holds both, and reviewerRolePath its reviewer's.
const (
	pushedRolePath   = "/repos/acme/widgets/contents/.legion/roles/implementer.md"
	reviewerRolePath = "/repos/acme/widgets/contents/.legion/roles/reviewer.md"
	textBeforePush   = "Rules before the push.\n"
	textAfterPush    = "Rules after the push.\n"
)

// recordingRoleFiles is a reader of role files over github whose logs it returns, and each wait
// of which before it asks GitHub again is recorded in waits and ends at once.
func recordingRoleFiles(github *roleFileGitHub) (files *repositoryRoles, logs *bytes.Buffer, waits *[]time.Duration) {
	logs, waits = &bytes.Buffer{}, &[]time.Duration{}
	files = newTestRoleFiles(github, nil, logs)
	files.wait = func(d time.Duration) <-chan time.Time {
		*waits = append(*waits, d)
		ended := make(chan time.Time, 1)
		ended <- time.Time{}
		return ended
	}
	return files, logs, waits
}

// pushedPastMain is a reader of acme/widgets' role files, over a GitHub holding held, whose
// launches of the implementer learned that main stands at mainHead and hold the copy read there,
// after which a push moved main on to movedHead, where GitHub's head of main stands too, so the
// next launch reads only the file at movedHead. GitHub has been asked main's head twice and the
// implementer's file at mainHead twice. Its waits are recordingRoleFiles'.
func pushedPastMain(t *testing.T, held map[string]string) (github *roleFileGitHub, files *repositoryRoles, logs *bytes.Buffer, waits *[]time.Duration) {
	t.Helper()
	github = newRoleFileGitHub(t, held)
	files, logs, waits = recordingRoleFiles(github)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.moveBranch("main", movedHead)
	files.pushed("acme/widgets", "main", mainHead, movedHead)
	return github, files, logs, waits
}

// atBothHeads is a GitHub's implementer file at mainHead and at movedHead.
func atBothHeads() map[string]string {
	return map[string]string{pushedRolePath + "@" + mainHead: textBeforePush, pushedRolePath + "@" + movedHead: textAfterPush}
}

// assertNoWaitNorWarning fails where the reads by step waited before asking GitHub again or logged
// a WARN.
func assertNoWaitNorWarning(t *testing.T, step string, logs *bytes.Buffer, waits *[]time.Duration) {
	t.Helper()
	if len(*waits) != 0 {
		t.Errorf("%s, the reads waited %v before asking GitHub again, want no wait", step, *waits)
	}
	if warned := roleLogLines(logs, "WARN"); len(warned) != 0 {
		t.Errorf("%s, the reads warned %q, want nothing", step, warned)
	}
}

// A 404 for the file at the commit a push named, which says GitHub knows no such commit, with no
// read of the branch's head before it, is no answer: GitHub can be sent a push before it serves the
// commit. The launch waits a few seconds, asks once more and takes the file GitHub answers then.
func TestALaunchAsksAgainForAFileGitHubAnswered404ForAtAPushedCommit(t *testing.T) {
	t.Parallel()
	github, files, _, waits := pushedPastMain(t, atBothHeads())
	github.serveLater(movedHead, 1)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)

	github.assertReads(t, "after a 404 at the pushed commit", 2, mainHead, mainHead, movedHead, movedHead)
	if len(*waits) != 1 || (*waits)[0] < time.Second || (*waits)[0] > 10*time.Second {
		t.Fatalf("the launch waited %v before it asked again, want one wait of a few seconds", *waits)
	}
}

// A second answer that GitHub knows no such commit leaves the file's absence at the pushed commit
// unknown, never read as no file: the launch is given the last good copy, and the daemon logs the
// WARN of a failed read, naming that copy's commit and the pushed one. The daemon no longer takes
// the pushed commit as the branch's, so the next launch reads the branch's head and the file at it.
func TestASecond404AtAPushedCommitKeepsTheLastCopyAndTheNextLaunchReadsTheHead(t *testing.T) {
	t.Parallel()
	github, files, logs, waits := pushedPastMain(t, atBothHeads())
	github.serveLater(movedHead, 2)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.assertReads(t, "after two 404s at the pushed commit", 2, mainHead, mainHead, movedHead, movedHead)
	assertRoleFileLines(t, roleLogLines(logs, "WARN"), roleFileLine{role: claim.RoleImplementer, commit: mainHead, also: []string{movedHead}})

	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	github.assertReads(t, "at the launch after it", 3, mainHead, mainHead, movedHead, movedHead, movedHead)
	if len(*waits) != 1 {
		t.Fatalf("the launches waited %v, want the one wait before the second read at the pushed commit", *waits)
	}
}

// A role with no copy whose file GitHub twice answers it knows no such commit for, at the commit a
// push named, reads the branch's head and the file at it in the same launch, which goes ahead, and
// the daemon no longer takes the pushed commit as the branch's: the next launch of another role
// reads the head and the file too.
func TestARoleWithNoCopyReadsTheHeadWhereGitHubTwiceKnowsNoPushedCommit(t *testing.T) {
	t.Parallel()
	const reviewer = "# Reviewer\n"
	held := atBothHeads()
	held[reviewerRolePath] = reviewer
	github, files, logs, waits := pushedPastMain(t, held)
	github.serveLater(movedHead, 2)

	readsRoleFile(t, files, "main", claim.RoleReviewer, reviewer)
	github.assertReads(t, "after two 404s at the pushed commit for a role with no copy", 3, mainHead, mainHead, movedHead, movedHead, movedHead)
	if len(*waits) != 1 {
		t.Fatalf("the launch waited %v, want the one wait before the second read at the pushed commit", *waits)
	}
	if warned := roleLogLines(logs, "WARN"); len(warned) != 0 {
		t.Fatalf("the launch warned %q, want nothing: it fell back to no copy", warned)
	}

	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	github.assertReads(t, "at the implementer's launch after it", 4, mainHead, mainHead, movedHead, movedHead, movedHead, movedHead)
}

// A plain 404 for a role's file at the commit the daemon holds is no file, whichever role's read of
// the branch's head taught the daemon that commit: a role with no file and no copy, launched once
// another role learned the commit, reads the file once, waits for nothing, logs no WARN, and goes
// ahead with no file.
func TestARoleWithNoFileGetsNoFileAtTheCommitAnotherRoleLearned(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, map[string]string{pushedRolePath: textBeforePush})
	files, logs, waits := recordingRoleFiles(github)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)

	readsRoleFile(t, files, "main", claim.RoleReviewer, "")

	github.assertReads(t, "after the reviewer's launch", 2, mainHead, mainHead, mainHead)
	assertNoWaitNorWarning(t, "at the reviewer's launch", logs, waits)
}

// A push that deletes a role file leaves no file at the commit it names: the next launch reads the
// file there once and goes ahead with no file, never with the text the deleted file held.
func TestAPushThatDeletesARoleFileGivesTheNextLaunchNoFile(t *testing.T) {
	t.Parallel()
	github, files, logs, waits := pushedPastMain(t, map[string]string{pushedRolePath + "@" + mainHead: textBeforePush})

	readsRoleFile(t, files, "main", claim.RoleImplementer, "")

	github.assertReads(t, "after the push that deleted the file", 2, mainHead, mainHead, movedHead)
	assertNoWaitNorWarning(t, "at the launch after the deletion", logs, waits)
}

// Two roles with no file, launched in turn after a push that follows the commit the daemon holds,
// each read the file at the pushed commit once, and their second launches read nothing.
func TestTwoRolesWithNoFileReadNothingAtTheirSecondLaunchesAfterAPush(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, map[string]string{})
	files, logs, waits := recordingRoleFiles(github)
	launchBoth := func() {
		t.Helper()
		readsRoleFile(t, files, "main", claim.RoleTester, "")
		readsRoleFile(t, files, "main", claim.RoleReviewer, "")
	}

	launchBoth()
	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	launchBoth()
	github.assertReads(t, "once a push to main came", 3, mainHead, mainHead, mainHead)

	github.moveBranch("main", movedHead)
	files.pushed("acme/widgets", "main", mainHead, movedHead)
	launchBoth()
	github.assertReads(t, "at each role's first launch after the push", 3, mainHead, mainHead, mainHead, movedHead, movedHead)
	launchBoth()
	github.assertReads(t, "at each role's second launch after the push", 3, mainHead, mainHead, mainHead, movedHead, movedHead)
	assertNoWaitNorWarning(t, "at the launches after the push", logs, waits)
}

// A read of the branch's head teaches the daemon the commit only where it names the commit of the
// newest push the daemon heard, since GitHub can answer a read just after a push from before it.
// After GitHub twice answers it knows no commit a push named, the next launch's read of the head can
// still name the commit before the push, as can the read it makes again a few seconds later: that
// launch takes the file there, and the daemon learns nothing, so the launch after GitHub serves the
// pushed commit reads the file the push left, here none, and never the deleted file's text.
func TestAHeadReadThatLagsAPushGitHubTwiceKnewNoCommitOfIsNotLearned(t *testing.T) {
	t.Parallel()
	github, files, _, _ := pushedPastMain(t, map[string]string{pushedRolePath + "@" + mainHead: textBeforePush})
	github.serveLater(movedHead, 2)
	github.moveBranch("main", mainHead)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.moveBranch("main", movedHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, "")
}

// The first push the daemon hears to a branch after a launch read it names the commit a read of the
// head teaches it: a read that names the commit before that push, as GitHub can answer just after
// it, and still names it when the launch asks again a few seconds later, gives that launch the file
// there and teaches the daemon nothing, so the launch after GitHub serves the pushed commit reads
// the file at it.
func TestAHeadReadThatLagsTheFirstPushHeardIsNotLearned(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, atBothHeads())
	files, _, _ := recordingRoleFiles(github)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	files.pushed("acme/widgets", "main", mainHead, movedHead)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.moveBranch("main", movedHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
}

// After a read of the branch's head, a 404 saying GitHub knows no such commit is no answer for the
// file, as at a commit a push named: GitHub can name a branch's new head before it serves the files
// at it. The launch asks once more a few seconds later, and a second such answer fails the read:
// the launch is given the last good copy with the WARN of a failed read, the daemon keeps no file at
// that commit and learns nothing from the read, and the next launch reads the head and the file
// again.
func TestNoSuchCommitForTheFileAtAHeadReadsCommitIsAFailedRead(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, atBothHeads())
	files, logs, waits := recordingRoleFiles(github)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	github.moveBranch("main", movedHead)
	files.pushed("acme/widgets", "main", mainHead, movedHead)
	github.serveLater(movedHead, 2)

	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	assertRoleFileLines(t, roleLogLines(logs, "WARN"), roleFileLine{role: claim.RoleImplementer, commit: mainHead, also: []string{movedHead}})
	if len(*waits) != 1 {
		t.Fatalf("the launch waited %v, want the one wait before the second read of the file at the head's commit", *waits)
	}
	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	github.assertReads(t, "at the launch after the failed read", 3, mainHead, movedHead, movedHead, movedHead)
}

// A 404 for a role file with a message GitHub gives neither for a file the commit does not hold
// ("Not Found") nor for a commit it does not serve yet ("No commit found for the ref") leaves the
// file unknown, never a missing file the daemon keeps: the launch goes ahead with no file, the
// daemon logs a WARN naming the commit, and it keeps no copy at that commit, so each launch reads
// the file again until GitHub answers it.
func TestA404WithAnUnknownMessageIsNoFileEachLaunchReadsAgain(t *testing.T) {
	t.Parallel()
	github, files, logs, waits := pushedPastMain(t, atBothHeads())
	github.answerFiles(http.StatusNotFound)

	readsRoleFile(t, files, "main", claim.RoleImplementer, "")
	readsRoleFile(t, files, "main", claim.RoleImplementer, "")
	unknown := roleFileLine{role: claim.RoleImplementer, commit: movedHead}
	assertRoleFileLines(t, roleLogLines(logs, "WARN"), unknown, unknown)
	github.answerFiles(http.StatusOK)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	github.assertReads(t, "once GitHub answers the file", 2, mainHead, mainHead, movedHead, movedHead, movedHead)
	if len(*waits) != 0 {
		t.Fatalf("the launches waited %v, want no wait: only a 404 saying GitHub knows no such commit is asked again", *waits)
	}
}

// An hour after the newest push the daemon heard to a branch, a read of the head that names another
// commit names a push the daemon never heard, not GitHub's lag of a few seconds after a push: the
// daemon learns that commit with no second read, and the launches after it read nothing of GitHub.
func TestAnHourAfterTheNewestPushAHeadReadNamingAnotherCommitIsLearned(t *testing.T) {
	t.Parallel()
	github := newRoleFileGitHub(t, atBothHeads())
	files, _, waits := recordingRoleFiles(github)
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	files.now = func() time.Time { return now }
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)
	files.pushed("acme/widgets", "main", earlierHead, mainHead)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textBeforePush)

	github.moveBranch("main", movedHead)
	now = now.Add(time.Hour)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	readsRoleFile(t, files, "main", claim.RoleImplementer, textAfterPush)
	github.assertReads(t, "an hour after the newest push the daemon heard", 3, mainHead, mainHead, movedHead)
	if len(*waits) != 0 {
		t.Fatalf("the launches waited %v, want no wait an hour after the newest push", *waits)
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
// controller's launch reads its mode. A blob read before is not read again. A read that fails is
// answered from the last good copy, skills and all, and with none kept fails, naming the
// repository and the role.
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
		movedHead:          `{"tree":[{"path":".omp","mode":"040000","type":"tree","sha":"omp-moved"}]}`,
		"omp-moved":        `{"tree":[{"path":"skills","mode":"040000","type":"tree","sha":"omp-skills-moved"}]}`,
		"omp-skills-moved": `{"tree":[{"path":"filing/SKILL.md","mode":"100644","type":"blob","sha":"filing-skill-moved"}]}`,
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
	if againTrees, again := github.treesAndBlobsRead(); len(againTrees) != len(trees) || len(again) != len(want) {
		t.Fatalf("a second read at the same commit asked GitHub the trees %q and the blobs %q, want no tree or blob it read before asked again",
			againTrees[len(trees):], again[len(want):])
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
}
