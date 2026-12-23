package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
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
// 404 for a branch it holds none of; GET /repos/<owner>/<name>/contents/.legion/roles/<role>.md, and
// the directory /contents/.legion/roles itself, answers files[path@ref] where it holds one, else
// files[path] at any ref, raw, or 404 for a path it holds none of. refStatus and fileStatus stand in place of either answer while they are not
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
	unservedPath          string
	truncatedPath         string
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
		case r.Method != http.MethodGet || !strings.Contains(r.URL.Path, "/contents/.legion/roles/") && !strings.HasSuffix(r.URL.Path, "/contents/.legion/roles"):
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
		if (g.unservedPath == "" || g.unservedPath == r.URL.Path) && g.unserved[ref] > 0 {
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
		if g.truncatedPath == r.URL.Path {
			w.Header().Set("Content-Length", fmt.Sprint(len(text)+1))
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

// A role file for a name none of Legion's defines the role register_plan adds to a plan
// (repositoryRoles.definitions): every file of one read is read at one commit, the head of the
// branch given, read once before any file, so a push during the read cannot mix two commits in one
// plan; and read as the role it defines (prompts.ParseRepositoryRoleDefinition): its type, its
// model and its prompt. The directory `.legion/roles` is listed once at that commit, and only a
// name the listing holds is read, so the files a repository holds bound the reads however many
// names a plan gives: a name the listing lacks defines nothing and costs no read, and a file the
// listing gives more than prompts.MostRoleFileBytes is refused unread. A file that
// defines no role — text that is not UTF-8, no type, or a mode — is a refusal keyed by its name,
// naming the file, the repository, the commit and what is wrong, and no role at all: never a role
// of its file, never a role of no type, and never a read that fails. A read that fails is the
// error, naming the file and the repository, whether or not an earlier read of the file is kept:
// the plan records the role, so a copy GitHub did not answer for this read would pin the plan to a
// file the repository may have changed since. The control is the mode: a read that judged the file
// as an overlay of one of Legion's roles (prompts.ParseRepositoryRole) would refuse `mode: merge` as
// a read that fails, so the second read would answer an error rather than three refusals.
func TestARoleFileForANameOfItsOwnDefinesARole(t *testing.T) {
	t.Parallel()
	const roles = "/repos/acme/widgets/contents/.legion/roles/"
	huge := "---\ntype: testing\n---\n" + strings.Repeat("p", 70000)
	github := newRoleFileGitHub(t, map[string]string{
		strings.TrimSuffix(roles, "/"): `[{"name":"fuzzer.md","type":"file","size":63},{"name":"binary.md","type":"file","size":31},` +
			`{"name":"untyped.md","type":"file","size":33},{"name":"merged.md","type":"file","size":42},{"name":"huge.md","type":"file","size":70022}]`,
		roles + "fuzzer.md":  "---\ntype: testing\nmodel: fuzz-model\n---\n\n# Fuzzer\n\nFuzz the parser.\n",
		roles + "binary.md":  "---\ntype: testing\n---\n# Binary \xff\n",
		roles + "untyped.md": "---\nmodel: fuzz-model\n---\n# Untyped\n",
		roles + "merged.md":  "---\nmode: merge\ntype: testing\n---\n# Merged\n",
		roles + "huge.md":    huge,
	})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	widgets := ghrepo.MustParse("acme/widgets")
	ctx := context.Background()

	defined, refused, err := files.definitions(ctx, widgets, "release/v7.1", []string{"fuzzer", "absent", "ghost", "huge"})
	want := []stepplan.PlanRole{{Name: "fuzzer", Type: stepplan.TypeTesting, Model: "fuzz-model", Prompt: "# Fuzzer\n\nFuzz the parser.\n"}}
	if err != nil || len(refused) != 1 || !reflect.DeepEqual(defined, want) {
		t.Fatalf("definitions of fuzzer, absent, ghost and huge = %+v, %+v, %v; want %+v and huge's refusal", defined, refused, err, want)
	}
	if reason := refused["huge"].Reason; !strings.Contains(reason, ".legion/roles/huge.md") || !strings.Contains(reason, "70022") || !strings.Contains(reason, "65536") {
		t.Errorf("huge's refusal = %q, want it to name the file, its 70022 bytes and the 65536 a role file may hold", reason)
	}
	var paths []string
	for _, read := range github.contentsReads() {
		paths = append(paths, read.path)
		if read.ref != releaseHead {
			t.Errorf("a read asked %+v, want ref %s, the head commit of release/v7.1", read, releaseHead)
		}
	}
	if wantPaths := []string{strings.TrimSuffix(roles, "/"), roles + "fuzzer.md"}; !reflect.DeepEqual(paths, wantPaths) {
		t.Fatalf("definitions of four names read %v, want the listing and fuzzer's file alone: %v", paths, wantPaths)
	}
	if heads := github.branchReads(); len(heads) != 1 {
		t.Fatalf("definitions of four names read the head of release/v7.1 %d times (%v), want once for all", len(heads), heads)
	}

	defined, refused, err = files.definitions(ctx, widgets, "release/v7.1", []string{"binary", "untyped", "merged"})
	if err != nil || len(defined) != 0 || len(refused) != 3 {
		t.Fatalf("definitions of binary, untyped and merged = %+v, %+v, %v; want three refusals and no role", defined, refused, err)
	}
	for name, words := range map[string][]string{
		"binary":  {".legion/roles/binary.md", "UTF-8"},
		"untyped": {".legion/roles/untyped.md", "no type"},
		"merged":  {".legion/roles/merged.md", "mode"},
	} {
		reason, ok := refused[name]
		if !ok || reason.Task != "" || !strings.HasSuffix(reason.Reason, ".") {
			t.Errorf("refusal of %s = %+v (%t), want a reason of the whole plan that ends its sentence", name, reason, ok)
		}
		for _, word := range append(words, "acme/widgets", releaseHead) {
			if !strings.Contains(reason.Reason, word) {
				t.Errorf("refusal of %s = %q, want it to name %q", name, reason.Reason, word)
			}
		}
	}

	github.answer(http.StatusBadGateway)
	for what, roleFiles := range map[string]*repositoryRoles{"with the copy kept": files, "with no copy kept": newTestRoleFiles(github, nil, &logs)} {
		defined, refused, err := roleFiles.definitions(ctx, widgets, "release/v7.1", []string{"fuzzer"})
		if err == nil || !strings.Contains(err.Error(), ".legion/roles/fuzzer.md") || !strings.Contains(err.Error(), "acme/widgets") {
			t.Fatalf("definitions while GitHub refuses, %s = %+v, %+v, %v; want a failure naming the file and the repository", what, defined, refused, err)
		}
	}
}

// The roles an owner's launch is told of its repository (repositoryRoles.definedRoles) are the
// files `.legion/roles/<name>.md` at the head commit of the branch it is given whose name is none of
// Legion's, listed from that directory at the commit and read as the roles they define, in name
// order: a file of one of Legion's names, a file that is no .md, a directory and a file that defines
// no role are left out. A commit that holds no `.legion/roles` defines none. While GitHub refuses,
// the listing and the files last read answer; a reader that holds none fails, naming the repository.
func TestAnOwnerIsToldTheRolesItsRepositorysFilesDefine(t *testing.T) {
	t.Parallel()
	const dir = "/repos/acme/widgets/contents/.legion/roles"
	file := func(name, typ string) string { return `{"name":"` + name + `","type":"` + typ + `"}` }
	github := newRoleFileGitHub(t, map[string]string{
		dir + "@" + releaseHead: "[" + strings.Join([]string{file("fuzzer.md", "file"), file("auditor.md", "file"), file("untyped.md", "file"),
			file("tester.md", "file"), file("notes.txt", "file"), file("drafts.md", "dir")}, ",") + "]",
		dir + "/fuzzer.md":  "---\ntype: testing\nmodel: fuzz-model\n---\n# Fuzzer\n",
		dir + "/auditor.md": "---\ntype: review\n---\n# Auditor\n",
		dir + "/untyped.md": "---\nmodel: fuzz-model\n---\n# Untyped\n",
		dir + "/tester.md":  "# The tester's own words\n",
	})
	var logs bytes.Buffer
	files := newTestRoleFiles(github, nil, &logs)
	widgets := ghrepo.MustParse("acme/widgets")
	ctx := context.Background()
	want := []stepplan.PlanRole{
		{Name: "auditor", Type: stepplan.TypeReview, Prompt: "# Auditor\n"},
		{Name: "fuzzer", Type: stepplan.TypeTesting, Model: "fuzz-model", Prompt: "# Fuzzer\n"},
	}

	got, err := files.definedRoles(ctx, widgets, "release/v7.1")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("definedRoles of release/v7.1 = %+v, %v; want %+v", got, err, want)
	}
	if !strings.Contains(logs.String(), ".legion/roles/untyped.md") {
		t.Errorf("the log = %q, want the file that defines no role named", logs.String())
	}
	if got, err := files.definedRoles(ctx, widgets, "main"); err != nil || len(got) != 0 {
		t.Errorf("definedRoles of main, whose commit holds no .legion/roles = %+v, %v; want none", got, err)
	}

	github.answer(http.StatusBadGateway)
	if got, err := files.definedRoles(ctx, widgets, "release/v7.1"); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("definedRoles while GitHub refuses = %+v, %v; want the roles last read, %+v", got, err, want)
	}
	if got, err := newTestRoleFiles(github, nil, &logs).definedRoles(ctx, widgets, "release/v7.1"); err == nil || !strings.Contains(err.Error(), "acme/widgets") {
		t.Errorf("definedRoles of a reader that holds no listing while GitHub refuses = %+v, %v; want a failure naming the repository", got, err)
	}
}

// The listing of `.legion/roles` that bounds the role-file reads keeps every file a direct read
// would find (repositoryRoles.listRoleFilesAt): an entry GitHub lists as a symlink is read as a
// file, as GitHub's read of the path follows it; a `.legion/roles` that is a file, which GitHub
// answers as one object rather than a list, lists no role and fails nothing; and where GitHub
// lists 1,000 entries, the most it lists of a directory, a name the listing lacks is read directly.
// The owner's list of the repository's roles (definedRoles) reads no file the listing sizes over
// prompts.MostRoleFileBytes, and logs it.
func TestTheRoleFileListingKeepsEveryFileADirectReadFinds(t *testing.T) {
	t.Parallel()
	const dir = "/repos/acme/widgets/contents/.legion/roles"
	widgets := ghrepo.MustParse("acme/widgets")
	ctx := context.Background()
	fuzzer := "---\ntype: testing\n---\n# Fuzzer\n"
	wantFuzzer := []stepplan.PlanRole{{Name: "fuzzer", Type: stepplan.TypeTesting, Prompt: "# Fuzzer\n"}}
	t.Run("a symlink is read as a file", func(t *testing.T) {
		github := newRoleFileGitHub(t, map[string]string{dir: `[{"name":"fuzzer.md","type":"symlink","size":24}]`, dir + "/fuzzer.md": fuzzer})
		defined, refused, err := newTestRoleFiles(github, nil, &bytes.Buffer{}).definitions(ctx, widgets, "release/v7.1", []string{"fuzzer"})
		if err != nil || len(refused) != 0 || !reflect.DeepEqual(defined, wantFuzzer) {
			t.Fatalf("definitions of fuzzer, a listed symlink = %+v, %+v, %v; want %+v", defined, refused, err, wantFuzzer)
		}
	})
	t.Run("a .legion/roles that is a file lists no role", func(t *testing.T) {
		github := newRoleFileGitHub(t, map[string]string{dir: `{"name":"roles","type":"file","size":7}`})
		defined, refused, err := newTestRoleFiles(github, nil, &bytes.Buffer{}).definitions(ctx, widgets, "release/v7.1", []string{"fuzzer"})
		if err != nil || len(refused) != 0 || len(defined) != 0 {
			t.Fatalf("definitions of fuzzer where .legion/roles is a file = %+v, %+v, %v; want no role and no failure", defined, refused, err)
		}
	})
	t.Run("a name a full listing lacks is read directly", func(t *testing.T) {
		entries := make([]string, 1000)
		for i := range entries {
			entries[i] = fmt.Sprintf(`{"name":"other%04d.md","type":"file","size":30}`, i)
		}
		github := newRoleFileGitHub(t, map[string]string{dir: "[" + strings.Join(entries, ",") + "]", dir + "/fuzzer.md": fuzzer})
		defined, refused, err := newTestRoleFiles(github, nil, &bytes.Buffer{}).definitions(ctx, widgets, "release/v7.1", []string{"fuzzer", "absent"})
		if err != nil || len(refused) != 0 || !reflect.DeepEqual(defined, wantFuzzer) {
			t.Fatalf("definitions of fuzzer and absent over a listing of 1,000 others = %+v, %+v, %v; want %+v", defined, refused, err, wantFuzzer)
		}
	})
	t.Run("the owner's list reads no file listed over the bound", func(t *testing.T) {
		github := newRoleFileGitHub(t, map[string]string{
			dir:                `[{"name":"fuzzer.md","type":"file","size":32},{"name":"huge.md","type":"file","size":70000}]`,
			dir + "/fuzzer.md": fuzzer,
			dir + "/huge.md":   "---\ntype: testing\n---\n" + strings.Repeat("p", 70000),
		})
		var logs bytes.Buffer
		got, err := newTestRoleFiles(github, nil, &logs).definedRoles(ctx, widgets, "release/v7.1")
		if err != nil || !reflect.DeepEqual(got, wantFuzzer) {
			t.Fatalf("definedRoles = %+v, %v; want %+v", got, err, wantFuzzer)
		}
		for _, read := range github.contentsReads() {
			if read.path == dir+"/huge.md" {
				t.Fatalf("definedRoles read %s, which the listing sizes at 70000 bytes", read.path)
			}
		}
		if !strings.Contains(logs.String(), ".legion/roles/huge.md") {
			t.Errorf("the log = %q, want the file over the bound named", logs.String())
		}
	})
}

func TestCustomRoleFileReadsStopAtTheSizeLimit(t *testing.T) {
	t.Parallel()
	const dir = "/repos/acme/widgets/contents/.legion/roles"
	const front = "---\ntype: testing\n---\n"
	exactPrompt := strings.Repeat("p", 65536-len(front))
	oversized := front + exactPrompt + "x"
	overlay := "---\nmode: overlay\n---\n" + exactPrompt + "This overlay is longer than 64 KiB.\n"
	symlink := `[{"name":"large.md","type":"symlink","size":8},{"name":"fuzzer.md","type":"file","size":65536}]`
	entry := `{"name":"ignored","type":"dir","size":0}`
	full := "[" + strings.Repeat(entry+",", 999) + entry + "]"
	for _, tc := range []struct {
		name, listing string
		owner         bool
	}{
		{"symlink target", symlink, true},
		{"name omitted from a full listing", full, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newRoleFileGitHub(t, map[string]string{
				dir:                     tc.listing,
				dir + "/large.md":       oversized,
				dir + "/fuzzer.md":      front + exactPrompt,
				dir + "/implementer.md": overlay,
			})
			// Reading past the overflow byte encounters a broken response, not EOF.
			github.mu.Lock()
			github.truncatedPath = dir + "/large.md"
			github.mu.Unlock()
			files, logs, _ := recordingRoleFiles(github)
			ctx := context.Background()
			widgets := ghrepo.MustParse("acme/widgets")
			const reason = "it is at least 65537 bytes, more than the 65536 a role file may hold"

			defined, refused, err := files.definitions(ctx, widgets, "main", []string{"large", "fuzzer"})
			if err != nil || len(defined) != 1 || defined[0].Name != "fuzzer" || defined[0].Prompt != exactPrompt {
				t.Fatalf("definitions returned %d roles, %v; want only fuzzer with its full prompt at the size limit", len(defined), err)
			}
			if got := refused["large"].Reason; len(refused) != 1 || !strings.Contains(got, ".legion/roles/large.md") || !strings.Contains(got, reason) {
				t.Fatalf("definitions refusals = %v; want only a size refusal naming large.md", refused)
			}

			if tc.owner {
				files.pushed(widgets.String(), "main", earlierHead, mainHead)
				if _, err := files.definedRoleListing(ctx, widgets, "main"); err != nil {
					t.Fatalf("owner's first directory read: %v", err)
				}
				github.moveBranch("main", movedHead)
				github.mu.Lock()
				github.unservedPath = dir + "/large.md"
				github.mu.Unlock()
				github.serveLater(mainHead, 2)
				roles, err := files.definedRoles(ctx, widgets, "main")
				if err != nil || len(roles) != 1 || roles[0].Name != "fuzzer" || roles[0].Prompt != exactPrompt {
					t.Fatalf("owner's roles = %d roles, %v; want only fuzzer with its full prompt at the size limit", len(roles), err)
				}
				warned := roleLogLines(logs, "WARN")
				if len(warned) != 1 || !strings.Contains(warned[0], movedHead) || !strings.Contains(warned[0], "/large.md") || !strings.Contains(warned[0], reason) {
					t.Fatalf("owner's role warning = %q; want the size refusal naming large.md", warned)
				}
				builtIn, err := files.read(ctx, widgets, "main", claim.RoleImplementer)
				if err != nil || builtIn.Mode != prompts.Overlay || builtIn.Text != strings.TrimPrefix(overlay, "---\nmode: overlay\n---\n") {
					t.Fatalf("built-in overlay returned %d bytes, mode %v, err %v; want all overlay text", len(builtIn.Text), builtIn.Mode, err)
				}
			}
		})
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
