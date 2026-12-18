package githubtest

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// App is a GitHub App of the World, and the owners it is installed on.
type App struct {
	Slug  string
	ID    int64
	Login string // its bot login, "legion-implementer[bot]"
	// Role is the Legion App role it serves, "implement" or "review" (appauth.AppRole).
	Role string
	// Owners holds, for each owner account the App is installed on, what its installation may do
	// there: "write" or "read".
	Owners map[string]string
}

// Repo is a repository of the World.
type Repo struct {
	Owner, Name   string
	Private       bool
	DefaultBranch string
	// Files holds, for each ref (a branch or a commit), the content of each path at it.
	Files  map[string]map[string]string
	Pulls  []Pull
	Issues []int // the numbers of its issues that are no pull request
}

// Pull is a pull request of a Repo.
type Pull struct {
	Number  int
	Title   string
	Head    string // the head commit
	HeadRef string // the head branch
	Base    string // the base branch
	State   string // "open" or "closed"
}

// WorldSpec is what a World starts with.
type WorldSpec struct {
	Apps  []App
	Repos []Repo
	// AllowAll makes no write refused: set only by a planted fault.
	AllowAll bool
}

// Grant is an installation token the World minted, and what it may do.
type Grant struct {
	Token        string
	App          string // the App's slug
	Owner        string
	Access       string // "write" or "read"
	Installation int64
}

// Comment is an issue or pull request comment the World holds.
type Comment struct {
	ID     int64
	Body   string
	Author string // the login of its author
}

// Review is a pull request review the World holds.
type Review struct {
	ID       int64
	Body     string
	Author   string
	State    string // APPROVED, CHANGES_REQUESTED, COMMENTED or PENDING
	CommitID string
}

// Recorded is one request the World was sent, and its answer's status.
type Recorded struct {
	Method, Path, Query string
	Body                []byte
	Via                 string // "tcp" (URL) or "socket" (Socket)
	Host                string
	Token               string // the token the request carried, "" for none
	App, Owner, Access  string // the Grant of that token, "" for one the World did not mint
	Status              int
}

// World is a stateful stand-in GitHub: repositories with files, pull requests, reviews and issue
// comments, and Apps whose installation tokens may write one owner and only read another.
type World struct {
	t      testing.TB
	spec   WorldSpec
	server *httptest.Server
	socket string
}

// NewWorld starts the World on a TCP port (URL) and a unix socket (Socket); both close when the
// test ends.
func NewWorld(t testing.TB, spec WorldSpec) *World {
	t.Helper()
	w := &World{t: t, spec: spec}
	handler := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.WriteHeader(http.StatusNotImplemented)
	})
	w.server = httptest.NewServer(handler)
	t.Cleanup(w.server.Close)
	dir, err := os.MkdirTemp("", "world")
	if err != nil {
		t.Fatalf("make the World's socket directory: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	w.socket = filepath.Join(dir, "github.sock")
	listener, err := net.Listen("unix", w.socket)
	if err != nil {
		t.Fatalf("listen on %s: %v", w.socket, err)
	}
	socketServer := &http.Server{Handler: handler}
	go socketServer.Serve(listener)
	t.Cleanup(func() { socketServer.Close() })
	return w
}

// URL is the World's address over TCP: the daemon's GitHub API base.
func (w *World) URL() string { return w.server.URL }

// Socket is the World's unix socket, which gh reaches as its http_unix_socket.
func (w *World) Socket() string { return w.socket }

// Token mints an installation token of the App slug on owner.
func (w *World) Token(slug, owner string, read bool) (Grant, bool) { return Grant{}, false }

// Comments are the comments of issue or pull request number.
func (w *World) Comments(owner, repo string, number int) []Comment { return nil }

// Reviews are the reviews of pull request number.
func (w *World) Reviews(owner, repo string, number int) []Review { return nil }

// MoveHead moves pull request number's head to sha.
func (w *World) MoveHead(owner, repo string, number int, sha string) {}

// OnWrite sets the hook run after a write is stored, before its answer is sent.
func (w *World) OnWrite(hook func(Recorded)) {}

// Requests are the requests the World was sent, in order.
func (w *World) Requests() []Recorded { return nil }
