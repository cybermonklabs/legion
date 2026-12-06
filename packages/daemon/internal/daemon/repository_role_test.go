package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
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
// /repos/acme/widgets/git/ref/heads/<branch> answers the head commit heads names for the branch, or
// 404 for a branch it holds none of; GET /repos/<owner>/<name>/contents/.legion/roles/<role>.md
// answers files[path@ref] where it holds one, else files[path] at any ref, raw, or 404 for a path
// it holds none of. refStatus and fileStatus stand in place of either answer while they are not
// 200. GET /repos/acme/widgets answers the repository with defaultBranch. It records every head
// read and every contents read, with its ref and how it was asked.
type roleFileGitHub struct {
	url string

	mu                    sync.Mutex
	files                 map[string]string
	heads                 map[string]string
	refStatus, fileStatus int
	defaultBranch         string
	headReads             []string
	reads                 []roleFileRead
}

// roleFileRead is one contents read roleFileGitHub answered: its path, its ref, its Accept and its
// Authorization.
type roleFileRead struct{ path, ref, accept, authorization string }

func newRoleFileGitHub(t *testing.T, files map[string]string) *roleFileGitHub {
	t.Helper()
	g := &roleFileGitHub{files: files, refStatus: http.StatusOK, fileStatus: http.StatusOK, defaultBranch: "trunk",
		heads: map[string]string{"trunk": trunkHead, "release/v7.1": releaseHead, "main": mainHead}}
	const headsPath = "/repos/acme/widgets/git/ref/heads/"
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

	if text, err := files.read(context.Background(), widgets, "release/v7.1", claim.RoleTester); err != nil || text != tester {
		t.Fatalf("read of the tester's file = %q, %v; want the file's text", text, err)
	}
	if text, err := files.read(context.Background(), widgets, "release/v7.1", claim.RoleReviewer); err != nil || text != "" {
		t.Fatalf("read of a file the repository does not hold = %q, %v; want no text and no error", text, err)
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

	if text, err := files.read(context.Background(), widgets, "main", claim.RoleImplementer); err != nil || text != "Rules before the merge.\n" {
		t.Fatalf("the first launch's read = %q, %v; want the text at %s", text, err, mainHead)
	}
	github.moveBranch("main", movedHead)
	if text, err := files.read(context.Background(), widgets, "main", claim.RoleImplementer); err != nil || text != "Rules after the merge.\n" {
		t.Fatalf("the second launch's read = %q, %v; want the text at %s", text, err, movedHead)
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

	if text, err := files.read(ctx, widgets, "main", claim.RoleMerger); err != nil || text != merger {
		t.Fatalf("first read = %q, %v; want the file's text", text, err)
	}
	if text, err := files.read(ctx, widgets, "main", claim.RolePlanner); err != nil || text != "" {
		t.Fatalf("first read of a missing file = %q, %v; want no text", text, err)
	}
	github.answer(http.StatusBadGateway)
	if text, err := files.read(ctx, widgets, "main", claim.RoleMerger); err != nil || text != merger {
		t.Fatalf("read GitHub refused = %q, %v; want the last good copy", text, err)
	}
	if text, err := files.read(ctx, widgets, "main", claim.RolePlanner); err != nil || text != "" {
		t.Fatalf("read GitHub refused after a 404 = %q, %v; want the missing file it last answered", text, err)
	}
	github.answer(http.StatusOK)
	github.moveBranch("main", movedHead)
	github.answerFiles(http.StatusBadGateway)
	if text, err := files.read(ctx, widgets, "main", claim.RoleMerger); err != nil || text != merger {
		t.Fatalf("read of the file at a newer head GitHub refused = %q, %v; want the last good copy", text, err)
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

	if text, err := files.controller(ctx); err != nil || text != controller {
		t.Fatalf("controller = %q, %v; want the default repository's file", text, err)
	}
	if reads := github.contentsReads(); len(reads) != 1 || reads[0].path != "/repos/acme/widgets/contents/.legion/roles/controller.md" || reads[0].ref != trunkHead {
		t.Fatalf("GitHub answered %+v, want one read of controller.md at %s, the head commit of the default branch trunk", reads, trunkHead)
	}
	assertRoleFileLines(t, roleLogLines(&logs, "INFO"), roleFileLine{role: claim.RoleController, commit: trunkHead})
	refusal = errors.New("the project list answered 503")
	if text, err := files.controller(ctx); err != nil || text != controller {
		t.Fatalf("controller while Dispatch refuses = %q, %v; want the last answer", text, err)
	}
	warned := roleLogLines(&logs, "WARN")
	if len(warned) != 1 || !strings.Contains(warned[0], "role=controller") || !strings.Contains(warned[0], "commit="+trunkHead) {
		t.Errorf("the fallback logged %q, want one WARN naming the role and the commit of the copy it kept", warned)
	}

	defaultRepo, refusal = "", nil
	if text, err := files.controller(ctx); err != nil || text != "" {
		t.Fatalf("controller of a project with no default repository = %q, %v; want none", text, err)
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
