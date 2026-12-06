package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// roleFileGitHub is GitHub's REST API holding role files of repositories: GET
// /repos/<owner>/<name>/contents/.legion/roles/<role>.md answers files[path] at any ref, raw, or 404
// for a path it holds none of, and status in place of either while status is not 200. GET
// /repos/acme/widgets answers the repository with defaultBranch. It records every contents read,
// with its ref and how it was asked.
type roleFileGitHub struct {
	url string

	mu            sync.Mutex
	files         map[string]string
	status        int
	defaultBranch string
	reads         []roleFileRead
}

// roleFileRead is one contents read roleFileGitHub answered: its path, its ref, its Accept and its
// Authorization.
type roleFileRead struct{ path, ref, accept, authorization string }

func newRoleFileGitHub(t *testing.T, files map[string]string) *roleFileGitHub {
	t.Helper()
	g := &roleFileGitHub{files: files, status: http.StatusOK, defaultBranch: "trunk"}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets" {
			_, _ = io.WriteString(w, `{"full_name":"acme/widgets","default_branch":"`+g.defaultBranch+`"}`)
			return
		}
		if r.Method != http.MethodGet || !strings.Contains(r.URL.Path, "/contents/.legion/roles/") {
			githubtest.Unexpected(t, w, r)
			return
		}
		g.reads = append(g.reads, roleFileRead{path: r.URL.Path, ref: r.URL.Query().Get("ref"), accept: r.Header.Get("Accept"), authorization: r.Header.Get("Authorization")})
		if g.status != http.StatusOK {
			w.WriteHeader(g.status)
			_, _ = io.WriteString(w, `{"message":"Server Error"}`)
			return
		}
		text, held := g.files[r.URL.Path]
		if !held {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		_, _ = io.WriteString(w, text)
	}})
	return g
}

func (g *roleFileGitHub) answer(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.status = status
}

func (g *roleFileGitHub) contentsReads() []roleFileRead {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]roleFileRead(nil), g.reads...)
}

// newTestRoleFiles is a repositoryRoles over github for project ACME, whose default repository
// Dispatch lists as defaultRepo answers, logging to logs.
func newTestRoleFiles(github *roleFileGitHub, defaultRepo func(context.Context, string) (string, error), logs *bytes.Buffer) *repositoryRoles {
	branches := newDefaultBranches(roleTokens{}, nil, github.url, time.Minute, time.Now)
	return newRepositoryRoles(roleTokens{}, nil, github.url, branches, "ACME", defaultRepo, slog.New(slog.NewTextHandler(logs, nil)))
}

// A worker's role file is read from its repository at the branch it is given, as the implement
// App with a read token for the repository's owner, under GitHub's raw media type, and its text is
// the file's own bytes. The file is named for the role alone. A repository that holds no file for
// the role answers 404, which is no file: the read answers "" and no error.
func TestARepositorysRoleFileIsReadAtTheBranchItIsGiven(t *testing.T) {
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
	reads := github.contentsReads()
	if len(reads) != 2 {
		t.Fatalf("GitHub answered %d contents reads, want one per read: %+v", len(reads), reads)
	}
	lease, err := roleTokens{}.ReadToken(context.Background(), appauth.Implement, "acme")
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range reads {
		if read.ref != "release/v7.1" || read.accept != "application/vnd.github.raw+json" || read.authorization != "Bearer "+lease.Token {
			t.Errorf("a read asked %+v, want ref release/v7.1, the raw media type and the implement App's read token for acme", read)
		}
	}
	if logs.Len() != 0 {
		t.Errorf("the reads logged %q, want nothing", logs.String())
	}
}

// A read that fails keeps the last good copy of that repository's file for that role: the launch
// gets the text GitHub last answered, and the daemon logs a WARN naming the repository, the role
// and the error. A missing file is a good copy too, so a failure after a 404 answers no text and
// no error. A file of which the daemon holds no earlier read fails the read, naming the
// repository and the role.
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
	for _, want := range []string{"level=WARN", "repo=acme/widgets", "role=merger", "502"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the fallback logged %q, want it to carry %q", logs.String(), want)
		}
	}
	if text, err := files.read(ctx, widgets, "main", claim.RolePlanner); err != nil || text != "" {
		t.Fatalf("read GitHub refused after a 404 = %q, %v; want the missing file it last answered", text, err)
	}
	_, err := files.read(ctx, widgets, "main", claim.RoleTester)
	if err == nil || !strings.Contains(err.Error(), "acme/widgets") || !strings.Contains(err.Error(), "tester") || !strings.Contains(err.Error(), "502") {
		t.Fatalf("read with no earlier copy = %v, want a failure naming the repository, the role and GitHub's answer", err)
	}
}

// The controller's role file is its project's default repository's, as Dispatch lists it, at that
// repository's default branch as GitHub names it. A project with no default repository reads no
// file and asks GitHub nothing. A failed read of Dispatch's list is answered from the controller's
// last answer, and with none fails naming the project and the role.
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
	if reads := github.contentsReads(); len(reads) != 1 || reads[0].path != "/repos/acme/widgets/contents/.legion/roles/controller.md" || reads[0].ref != "trunk" {
		t.Fatalf("GitHub answered %+v, want one read of controller.md at the default branch trunk", reads)
	}
	refusal = errors.New("the project list answered 503")
	if text, err := files.controller(ctx); err != nil || text != controller {
		t.Fatalf("controller while Dispatch refuses = %q, %v; want the last answer", text, err)
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "role=controller") {
		t.Errorf("the fallback logged %q, want a WARN naming the role", logs.String())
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
