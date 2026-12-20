package workspace

import (
	"context"
	"encoding/pem"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// originTipsToken is the token the origin of these tests takes, as the implement App's lease of
// acme/widgets would be.
const originTipsToken = "ghs_origin_tips"

// versionTwo is a protocol v2 capability advertisement that names no object format, as GitHub opens
// it: the smart HTTP service line and its flush, then version 2 and the capabilities.
var versionTwo = pktLine("# service=git-upload-pack\n") + "0000" + pktLine("version 2\n") + pktLine("ls-refs=unborn\n") + "0000"

// The read of origin's tips names every commit a branch or a tag of the repository names at origin
// now, made with the repository's token and trusting the origin's bundle: a branch's head, a
// lightweight tag's commit that no branch holds, and an annotated tag's commit as well as the tag.
// A ref that is neither a branch nor a tag, such as GitHub's refs/pull/<n>/head, names nothing the
// read counts. It reads an origin of either object format: git upload-pack refuses an ls-refs request
// that names no object format of a SHA-256 repository ("mismatched object format"), so the read
// takes the format from origin's capability advertisement.
func TestOriginTipsNameEveryBranchAndTagAtOrigin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		format string
		// digits is the length of a full commit id in the format.
		digits int
		// emptyTree is git's empty tree in the format, which git holds without an object, so the
		// origin needs no work tree: main is a root commit, and each other commit a child of it.
		emptyTree string
	}{
		{format: "sha1", digits: 40, emptyTree: "4b825dc642cb6eb9a060e54bf8d69288fbee4904"},
		{format: "sha256", digits: 64, emptyTree: "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"},
	} {
		t.Run(tc.format, func(t *testing.T) {
			t.Parallel()
			repo := ghrepo.MustParse("acme/widgets")
			root := t.TempDir()
			bare := filepath.Join(root, "remote.git")
			runSetup(t, root, append(fixturegit.InitBare(bare, "main"), "--object-format="+tc.format)...)
			git := func(argv ...string) string {
				t.Helper()
				return strings.TrimSpace(runSetup(t, bare, append([]string{"git", "--git-dir=" + bare}, argv...)...))
			}
			main := git("commit-tree", tc.emptyTree, "-m", "main")
			git("update-ref", "refs/heads/main", main)
			commit := func(message string) string {
				t.Helper()
				return git("commit-tree", tc.emptyTree, "-p", main, "-m", message)
			}
			branch, preserved, released, pulled := commit("a branch"), commit("preserved"), commit("released"), commit("a pull request")
			git("update-ref", "refs/heads/feature", branch)
			git("update-ref", "refs/tags/preserve/ACME-1/keep", preserved)
			git("tag", "-a", "-m", "a release", "v1", released)
			git("update-ref", "refs/pull/1/head", pulled)
			annotated := git("rev-parse", "refs/tags/v1")
			origin := fixturegit.NewHTTPOrigin(t, bare, repo.String(), originTipsToken)

			read, err := NewOriginTips(GitOrigin{Base: origin.Base}, origin.CA, func(_ context.Context, asked ghrepo.Repository) (string, error) {
				if asked != repo {
					t.Errorf("the token was asked for %s, want %s", asked, repo)
				}
				return originTipsToken, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			tips, err := read(context.Background(), repo)
			if err != nil {
				t.Fatalf("read origin's tips: %v", err)
			}
			want := map[string]bool{}
			for name, id := range map[string]string{"main": main, "the branch": branch, "the lightweight tag's commit": preserved,
				"the annotated tag's commit": released, "the annotated tag": annotated} {
				if len(id) != tc.digits {
					t.Fatalf("%s is %q, want a full %s id of %d digits", name, id, tc.format, tc.digits)
				}
				if !tips[id] {
					t.Errorf("origin's tips %v lack %s, %s", tips, name, id)
				}
				want[id] = true
			}
			if tips[pulled] {
				t.Errorf("origin's tips name %s, which only refs/pull/1/head holds", pulled)
			}
			if !maps.Equal(tips, want) {
				t.Errorf("origin's tips = %v, want exactly the ids of its branches and tags, %v", tips, want)
			}
			presented := origin.Presented()
			if len(presented) == 0 {
				t.Error("the read made no request that presented a token")
			}
			for _, token := range presented {
				if token != originTipsToken {
					t.Errorf("the read presented %q, want the repository's token on each request", presented)
					break
				}
			}
		})
	}
}

// A read of origin's tips that origin does not answer in full is an error, never an empty or partial
// set of tips: a token origin refuses, an origin whose certificate the read does not trust (the
// system's roots in place of the origin's bundle), a capability advertisement that is not protocol
// v2 or that names an object format Legion does not work, and an ls-refs answer with a status other
// than 200, that is not protocol v2, that holds an ERR line, or that is cut before its flush.
func TestOriginTipsNotAnsweredInFullAreAnError(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	origin := fixturegit.NewHTTPOrigin(t, localBareRemote(t), repo.String(), originTipsToken)
	token := func(value string) func(context.Context, ghrepo.Repository) (string, error) {
		return func(context.Context, ghrepo.Repository) (string, error) { return value, nil }
	}
	// advertised is an origin that answers the capability advertisement with advertisement and
	// ls-refs with status and body, its certificate the one every httptest TLS server presents,
	// trusted.
	advertised := func(advertisement string, status int, body string) (GitOrigin, []byte) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(advertisement))
				return
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(server.Close)
		return GitOrigin{Base: server.URL}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	}
	answered := func(status int, body string) (GitOrigin, []byte) { return advertised(versionTwo, status, body) }
	for _, tc := range []struct {
		name   string
		origin func() (GitOrigin, []byte)
		token  string
		says   string
	}{
		{name: "a token origin refuses", origin: func() (GitOrigin, []byte) { return GitOrigin{Base: origin.Base}, origin.CA }, token: "ghs_wrong", says: "401"},
		{name: "an origin the read does not trust", origin: func() (GitOrigin, []byte) { return GitOrigin{Base: origin.Base}, nil }, token: originTipsToken, says: "certificate"},
		{name: "an advertisement that is not protocol v2", origin: func() (GitOrigin, []byte) {
			return advertised(pktLine("# service=git-upload-pack\n")+"0000"+pktLine(strings.Repeat("a", 40)+" HEAD\x00multi_ack\n")+"0000", http.StatusOK, "0000")
		}, says: "version 2"},
		{name: "an advertisement of an object format Legion does not work", origin: func() (GitOrigin, []byte) {
			return advertised(pktLine("version 2\n")+pktLine("ls-refs=unborn\n")+pktLine("object-format=sha3\n")+"0000", http.StatusOK, "0000")
		}, says: "sha3"},
		{name: "a status other than 200", origin: func() (GitOrigin, []byte) { return answered(http.StatusInternalServerError, "") }, says: "500"},
		{name: "an answer that is not protocol v2", origin: func() (GitOrigin, []byte) {
			return answered(http.StatusOK, pktLine("# service=git-upload-pack\n")+"0000")
		}, says: "not a ref"},
		{name: "an ERR line", origin: func() (GitOrigin, []byte) { return answered(http.StatusOK, pktLine("ERR no access\n")) }, says: "no access"},
		{name: "an answer cut before its flush", origin: func() (GitOrigin, []byte) {
			return answered(http.StatusOK, pktLine(strings.Repeat("a", 40)+" refs/heads/main\n"))
		}, says: "flush"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base, ca := tc.origin()
			read, err := NewOriginTips(base, ca, token(tc.token))
			if err != nil {
				t.Fatal(err)
			}
			tips, err := read(context.Background(), repo)
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("read origin's tips = %v, %v; want an error saying %q", tips, err, tc.says)
			}
			if tips != nil {
				t.Fatalf("read origin's tips answered %v beside its error", tips)
			}
		})
	}
}

// A server may list refs outside the request's prefixes (gitprotocol-v2's ref-prefix: "clients
// should filter the result themselves"), and the read counts none of them: an origin that answers
// refs/pull/1/head and refs/keep-around/<id> beside a branch and a tag names the branch's and the
// tag's commits alone. git http-backend filters by the prefixes itself, so this origin is a stand-in
// that ignores them. It advertises no object format, as a SHA-1 server may, so the read's ls-refs
// request names none.
func TestOriginTipsPassOverRefsOutsideBranchesAndTags(t *testing.T) {
	t.Parallel()
	branch, tag, pulled, kept := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40), strings.Repeat("4", 40)
	request := pktLine("command=ls-refs\n") + "0001" + pktLine("peel\n") + pktLine("ref-prefix refs/heads/\n") + pktLine("ref-prefix refs/tags/\n") + "0000"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(versionTwo))
			return
		}
		if body, err := io.ReadAll(r.Body); err != nil || string(body) != request {
			t.Errorf("the ls-refs request = %q (%v), want %q, which names no object format", body, err, request)
		}
		_, _ = w.Write([]byte(pktLine(branch+" refs/heads/main\n") + pktLine(pulled+" refs/pull/1/head\n") +
			pktLine(kept+" refs/keep-around/"+kept+"\n") + pktLine(tag+" refs/tags/v1\n") + "0000"))
	}))
	t.Cleanup(server.Close)
	read, err := NewOriginTips(GitOrigin{Base: server.URL}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
		func(context.Context, ghrepo.Repository) (string, error) { return originTipsToken, nil })
	if err != nil {
		t.Fatal(err)
	}
	tips, err := read(context.Background(), ghrepo.MustParse("acme/widgets"))
	if err != nil {
		t.Fatalf("read origin's tips: %v", err)
	}
	if want := map[string]bool{branch: true, tag: true}; !maps.Equal(tips, want) {
		t.Fatalf("origin's tips = %v, want the branch's %s and the tag's %s alone", tips, branch, tag)
	}
}

// A bundle that holds no PEM certificate is refused when the read is made, before any request.
func TestOriginTipsRefuseABundleWithNoCertificate(t *testing.T) {
	t.Parallel()
	_, err := NewOriginTips(GitOrigin{Base: "https://git.example.test"}, []byte("not a certificate"), func(context.Context, ghrepo.Repository) (string, error) {
		return "", errors.New("no request is made")
	})
	if err == nil || !strings.Contains(err.Error(), "no PEM certificate") {
		t.Fatalf("NewOriginTips with a bundle of no certificate = %v, want it refused", err)
	}
}
