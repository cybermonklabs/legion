package workspace

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

const originTipsToken = "ghs_origin_tips"

func TestOriginTipsNameEveryBranchAndTagAtOrigin(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			repo := ghrepo.MustParse("acme/widgets")
			fixture := newFormatOrigin(t, format)
			git := func(argv ...string) string {
				t.Helper()
				return strings.TrimSpace(runSetup(t, fixture.remote, append([]string{"git", "--git-dir=" + fixture.remote}, argv...)...))
			}
			main := fixture.head
			tree := git("rev-parse", main+"^{tree}")
			commit := func(message string) string {
				t.Helper()
				return git("commit-tree", tree, "-p", main, "-m", message)
			}
			branch, preserved, released, pulled := commit("a branch"), commit("preserved"), commit("released"), commit("a pull request")
			git("update-ref", "refs/heads/feature", branch)
			git("update-ref", "refs/tags/preserve/ACME-1/keep", preserved)
			git("tag", "-a", "-m", "a release", "v1", released)
			git("update-ref", "refs/pull/1/head", pulled)
			annotated := git("rev-parse", "refs/tags/v1")
			origin := fixturegit.NewHTTPOrigin(t, fixture.remote, repo.String(), originTipsToken)

			read, err := NewOriginTips(procgroup.NoReaper, GitOrigin{Base: origin.Base}, origin.CA, func(_ context.Context, asked ghrepo.Repository) (string, error) {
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
			for name, id := range map[string]string{"main": main, "the branch": branch, "the lightweight tag's commit": preserved,
				"the annotated tag's commit": released, "the annotated tag": annotated} {
				if !tips[id] {
					t.Errorf("origin's tips %v lack %s, %s", tips, name, id)
				}
			}
			if tips[pulled] {
				t.Errorf("origin's tips name %s, which only refs/pull/1/head holds", pulled)
			}
			if presented := origin.Presented(); len(presented) == 0 || slices.ContainsFunc(presented, func(token string) bool { return token != originTipsToken }) {
				t.Errorf("the read presented %q, want the repository's token on every request", presented)
			}
		})
	}
}

func TestOriginTipsNotAnsweredInFullAreAnError(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	origin := fixturegit.NewHTTPOrigin(t, localBareRemote(t), repo.String(), originTipsToken)
	token := func(value string) func(context.Context, ghrepo.Repository) (string, error) {
		return func(context.Context, ghrepo.Repository) (string, error) { return value, nil }
	}
	answered := func(status int, body string) (GitOrigin, []byte) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_, _ = io.WriteString(w, pktLine("version 2\n")+pktLine("ls-refs=unborn\n")+"0000")
				return
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(server.Close)
		return GitOrigin{Base: server.URL}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	}
	for _, tc := range []struct {
		name   string
		origin func() (GitOrigin, []byte)
		token  string
		says   string
	}{
		{name: "a token origin refuses", origin: func() (GitOrigin, []byte) { return GitOrigin{Base: origin.Base}, origin.CA }, token: "ghs_wrong", says: "401"},
		{name: "an origin the read does not trust", origin: func() (GitOrigin, []byte) { return GitOrigin{Base: origin.Base}, nil }, token: originTipsToken, says: "certificate"},
		{name: "a status other than 200", origin: func() (GitOrigin, []byte) { return answered(http.StatusInternalServerError, "") }, says: "500"},
		{name: "an answer that is not protocol v2", origin: func() (GitOrigin, []byte) {
			return answered(http.StatusOK, pktLine("# service=git-upload-pack\n")+"0000")
		}, says: "not a ref"},
		{name: "an ERR line", origin: func() (GitOrigin, []byte) { return answered(http.StatusOK, pktLine("ERR no access\n")) }, says: "no access"},
		{name: "a branch in another object format", origin: func() (GitOrigin, []byte) {
			return answered(http.StatusOK, pktLine(strings.Repeat("a", 64)+" refs/heads/main\n")+"0000")
		}, says: "not a ref"},
		{name: "a peeled tag in another object format", origin: func() (GitOrigin, []byte) {
			return answered(http.StatusOK, pktLine(strings.Repeat("a", 40)+" refs/tags/v1 peeled:"+strings.Repeat("b", 64)+"\n")+"0000")
		}, says: "peeled tag is not an object id"},
		{name: "an answer cut before its flush", origin: func() (GitOrigin, []byte) {
			return answered(http.StatusOK, pktLine(strings.Repeat("a", 40)+" refs/heads/main\n"))
		}, says: "flush"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base, ca := tc.origin()
			read, err := NewOriginTips(procgroup.NoReaper, base, ca, token(tc.token))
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

func TestOriginTipsIgnorePullAndKeepAroundRefs(t *testing.T) {
	t.Parallel()
	branch, tag, pulled, kept := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40), strings.Repeat("4", 40)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, pktLine("version 2\n")+pktLine("ls-refs=unborn\n")+"0000")
			return
		}
		_, _ = w.Write([]byte(pktLine(branch+" refs/heads/main\n") + pktLine(pulled+" refs/pull/1/head\n") +
			pktLine(kept+" refs/keep-around/"+kept+"\n") + pktLine(tag+" refs/tags/v1\n") + "0000"))
	}))
	t.Cleanup(server.Close)
	read, err := NewOriginTips(procgroup.NoReaper, GitOrigin{Base: server.URL}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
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

func TestOriginTipsKeepVerifiedTipsWhenNotesFetchFails(t *testing.T) {
	t.Parallel()
	branch, tag, note := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	var discoveries atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && discoveries.Add(1) == 1 {
			_, _ = io.WriteString(w, pktLine("version 2\n")+pktLine("ls-refs=unborn\n")+"0000")
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "fetch refused", http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(pktLine(branch+" refs/heads/main\n") + pktLine(tag+" refs/tags/preserve\n") +
			pktLine(note+" refs/notes/progress\n") + "0000"))
	}))
	t.Cleanup(server.Close)
	read, err := NewOriginTips(procgroup.NoReaper, GitOrigin{Base: server.URL}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
		func(context.Context, ghrepo.Repository) (string, error) { return originTipsToken, nil })
	if err != nil {
		t.Fatal(err)
	}
	tips, err := read(context.Background(), ghrepo.MustParse("acme/widgets"))
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("read with a refused notes fetch: %v, want the fetch's 403", err)
	}
	if want := map[string]bool{branch: true, tag: true, note: true}; !maps.Equal(tips, want) {
		t.Fatalf("origin's tips = %v, want its verified refs %v despite the refused fetch", tips, want)
	}
}

func TestOriginTipsRefuseABundleWithNoCertificate(t *testing.T) {
	t.Parallel()
	_, err := NewOriginTips(procgroup.NoReaper, GitOrigin{Base: "https://git.example.test"}, []byte("not a certificate"), func(context.Context, ghrepo.Repository) (string, error) {
		return "", errors.New("no request is made")
	})
	if err == nil || !strings.Contains(err.Error(), "no PEM certificate") {
		t.Fatalf("NewOriginTips with a bundle of no certificate = %v, want it refused", err)
	}
}

func TestOriginNotesAreReadInTheirRepositoriesFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			git := func(args ...string) string {
				t.Helper()
				return strings.TrimSpace(runSetup(t, origin.work, append([]string{"git"}, args...)...))
			}
			tree := git("rev-parse", origin.head+"^{tree}")
			held := git("commit-tree", tree, "-m", "saved by origin notes")
			note := git("commit-tree", tree, "-p", held, "-m", "note tip")
			git("update-ref", "refs/notes/progress", note)
			git("push", "--quiet", "origin", "refs/notes/progress")
			repo := ghrepo.MustParse("acme/widgets")
			server := fixturegit.NewHTTPOrigin(t, origin.remote, repo.String(), originTipsToken)
			read, err := NewOriginTips(procgroup.NoReaper, GitOrigin{Base: server.Base}, server.CA,
				func(context.Context, ghrepo.Repository) (string, error) { return originTipsToken, nil })
			if err != nil {
				t.Fatal(err)
			}
			tips, err := read(t.Context(), repo)
			if err != nil || !tips[held] || !tips[note] || !tips[origin.head] {
				t.Fatalf("origin notes = %v, %v; want note history %s and %s beside main %s", tips, err, held, note, origin.head)
			}
		})
	}
}

func TestOriginTipsNeverReturnTheirCredentialInARefusal(t *testing.T) {
	t.Parallel()
	encoded := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + originTipsToken))
	for _, stage := range []string{"discovery", "ls-refs"} {
		for _, body := range []string{
			pktLine("ERR " + originTipsToken + "\n"),
			pktLine(originTipsToken + " refs/heads/main\n"),
			pktLine(strings.Repeat("a", 40) + " refs/tags/v1 peeled:" + originTipsToken + "\n"),
			pktLine("version 2\n") + pktLine("object-format="+originTipsToken+"\n") + "0000",
			pktLine("ERR Authorization: Basic " + encoded + "\n"),
			pktLine(encoded + " refs/heads/main\n"),
		} {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && stage != "discovery" {
					_, _ = io.WriteString(w, pktLine("version 2\n")+pktLine("ls-refs=unborn\n")+"0000")
					return
				}
				_, _ = io.WriteString(w, body)
			}))
			read, err := NewOriginTips(procgroup.NoReaper, GitOrigin{Base: server.URL},
				pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
				func(context.Context, ghrepo.Repository) (string, error) { return originTipsToken, nil })
			if err != nil {
				t.Fatal(err)
			}
			_, err = read(t.Context(), ghrepo.MustParse("acme/widgets"))
			server.Close()
			if err == nil || strings.Contains(err.Error(), originTipsToken) || strings.Contains(err.Error(), encoded) {
				t.Fatalf("%s credential-bearing refusal = %v; want a failure with no credential", stage, err)
			}
		}
	}
}

func TestOriginTipsNegotiateTheOriginsObjectFormat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, format, preamble string
		width                  int
	}{
		{name: "no advertised format defaults to SHA-1", width: 40},
		{name: "advertised SHA-1", format: "sha1", width: 40},
		{name: "advertised SHA-256", format: "sha256", width: 64},
		{name: "GitHub advertised SHA-1", format: "sha1", width: 40, preamble: pktLine("# service=git-upload-pack\n") + "0000"},
		{name: "GitHub advertised SHA-256", format: "sha256", width: 64, preamble: pktLine("# service=git-upload-pack\n") + "0000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			head, tag, peeled := strings.Repeat("a", tc.width), strings.Repeat("b", tc.width), strings.Repeat("c", tc.width)
			capability := ""
			if tc.format != "" {
				capability = pktLine("object-format=" + tc.format + "\n")
			}
			requests := make(chan string, 3)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user, token, ok := r.BasicAuth()
				if !ok || user != "x-access-token" || token != originTipsToken || r.Header.Get("Git-Protocol") != "version=2" {
					t.Error("protocol request lacked the repository credential or protocol-v2 header")
					http.Error(w, "request refused", http.StatusUnauthorized)
					return
				}
				requests <- r.Method + " " + r.URL.RequestURI()
				if r.Method == http.MethodGet && r.URL.RequestURI() == "/acme/widgets/info/refs?service=git-upload-pack" {
					_, _ = io.WriteString(w, tc.preamble+pktLine("version 2\n")+pktLine("agent=example\n")+pktLine("ls-refs=unborn\n")+capability+"0000")
					return
				}
				body, err := io.ReadAll(io.LimitReader(r.Body, 1024))
				want := pktLine("command=ls-refs\n") + capability + "0001" + pktLine("peel\n") +
					pktLine("ref-prefix refs/heads/\n") + pktLine("ref-prefix refs/tags/\n") +
					pktLine("ref-prefix refs/notes/\n") + "0000"
				if r.Method != http.MethodPost || r.URL.RequestURI() != "/acme/widgets/git-upload-pack" || err != nil || string(body) != want {
					t.Errorf("ls-refs request = %s %s, %q, %v; want the advertised format and scoped refs", r.Method, r.URL.RequestURI(), body, err)
					http.Error(w, "request refused", http.StatusBadRequest)
					return
				}
				_, _ = io.WriteString(w, pktLine(head+" refs/heads/main\n")+pktLine(tag+" refs/tags/v1 peeled:"+peeled+"\n")+"0000")
			}))
			t.Cleanup(server.Close)
			read, err := NewOriginTips(procgroup.NoReaper, GitOrigin{Base: server.URL},
				pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
				func(context.Context, ghrepo.Repository) (string, error) { return originTipsToken, nil })
			if err != nil {
				t.Fatal(err)
			}
			tips, err := read(t.Context(), ghrepo.MustParse("acme/widgets"))
			if err != nil || !maps.Equal(tips, map[string]bool{head: true, tag: true, peeled: true}) {
				t.Fatalf("negotiated origin tips = %v, %v; want branch, tag and peeled tag", tips, err)
			}
			if len(requests) != 2 {
				t.Fatalf("protocol sent %d requests; want discovery then ls-refs", len(requests))
			}
			if first, second := <-requests, <-requests; first != "GET /acme/widgets/info/refs?service=git-upload-pack" || second != "POST /acme/widgets/git-upload-pack" {
				t.Fatalf("protocol requests = %q then %q; want discovery then ls-refs", first, second)
			}
		})
	}
}

func TestOriginTipsRefuseUnsupportedOrIncompleteCapabilities(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body string }{
		{"protocol v0", pktLine("# service=git-upload-pack\n") + "0000"},
		{"protocol v0 with refs", pktLine("# service=git-upload-pack\n") + "0000" + pktLine(strings.Repeat("a", 40)+" refs/heads/main\n") + "0000"},
		{"protocol v0 without refs", pktLine("# service=git-upload-pack\n") + "00000000"},
		{"service without its flush", pktLine("# service=git-upload-pack\n") + pktLine("version 2\n") + pktLine("ls-refs\n") + "0000"},
		{"truncated capabilities", pktLine("version 2\n") + pktLine("ls-refs\n")},
		{"unsupported format", pktLine("version 2\n") + pktLine("ls-refs\n") + pktLine("object-format=sha512\n") + "0000"},
		{"empty format", pktLine("version 2\n") + pktLine("ls-refs\n") + pktLine("object-format=\n") + "0000"},
		{"conflicting formats", pktLine("version 2\n") + pktLine("ls-refs\n") + pktLine("object-format=sha1\n") + pktLine("object-format=sha256\n") + "0000"},
		{"no ls-refs command", pktLine("version 2\n") + pktLine("object-format=sha1\n") + "0000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var posts atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					posts.Add(1)
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(server.Close)
			read, err := NewOriginTips(procgroup.NoReaper, GitOrigin{Base: server.URL},
				pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
				func(context.Context, ghrepo.Repository) (string, error) { return originTipsToken, nil })
			if err != nil {
				t.Fatal(err)
			}
			tips, err := read(t.Context(), ghrepo.MustParse("acme/widgets"))
			if err == nil || tips != nil || posts.Load() != 0 {
				t.Fatalf("invalid discovery returned %v, %v and sent %d POST requests; want refusal before ls-refs", tips, err, posts.Load())
			}
		})
	}
}

func TestOriginTipsDoNotFollowEitherProtocolRequestsRedirect(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{http.MethodGet, http.MethodPost} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			var redirected atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				redirected.Add(1)
				_, _ = io.WriteString(w, "0000")
			}))
			defer target.Close()
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == stage {
					http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
					return
				}
				_, _ = io.WriteString(w, pktLine("version 2\n")+pktLine("ls-refs\n")+"0000")
			}))
			defer server.Close()
			read, err := NewOriginTips(procgroup.NoReaper, GitOrigin{Base: server.URL},
				pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
				func(context.Context, ghrepo.Repository) (string, error) { return originTipsToken, nil })
			if err != nil {
				t.Fatal(err)
			}
			tips, err := read(t.Context(), ghrepo.MustParse("acme/widgets"))
			if err == nil || tips != nil || redirected.Load() != 0 {
				t.Fatalf("redirected %s returned %v, %v and reached redirect target %d times; want refusal without following", stage, tips, err, redirected.Load())
			}
		})
	}
}

func TestOriginTipsRejectEitherProtocolRequestsHTTPFailure(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{http.MethodGet, http.MethodPost} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			var posts atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					posts.Add(1)
				}
				if r.Method == stage {
					http.Error(w, "access refused", http.StatusUnauthorized)
					return
				}
				_, _ = io.WriteString(w, pktLine("version 2\n")+pktLine("ls-refs\n")+"0000")
			}))
			defer server.Close()
			read, err := NewOriginTips(procgroup.NoReaper, GitOrigin{Base: server.URL},
				pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
				func(context.Context, ghrepo.Repository) (string, error) { return originTipsToken, nil })
			if err != nil {
				t.Fatal(err)
			}
			tips, err := read(t.Context(), ghrepo.MustParse("acme/widgets"))
			if err == nil || tips != nil || !strings.Contains(err.Error(), "401") || (stage == http.MethodGet && posts.Load() != 0) {
				t.Fatalf("refused %s returned %v, %v after %d POST requests; want HTTP failure without tips", stage, tips, err, posts.Load())
			}
		})
	}
}

func TestOriginTipsBoundBothProtocolResponseBodies(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{http.MethodGet, http.MethodPost} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != stage {
					_, _ = io.WriteString(w, pktLine("version 2\n")+pktLine("ls-refs\n")+"0000")
					return
				}
				payload := strings.Repeat("x", 65000)
				if stage == http.MethodGet {
					_, _ = io.WriteString(w, pktLine("version 2\n")+pktLine("ls-refs\n"))
				} else {
					payload = strings.Repeat("a", 40) + " refs/pull/1/head " + payload
				}
				packet := pktLine(payload + "\n")
				for range originTipsAnswerBytes/len(packet) + 1 {
					if _, err := io.WriteString(w, packet); err != nil {
						return
					}
				}
				_, _ = io.WriteString(w, "0000")
			}))
			defer server.Close()
			read, err := NewOriginTips(procgroup.NoReaper, GitOrigin{Base: server.URL},
				pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
				func(context.Context, ghrepo.Repository) (string, error) { return originTipsToken, nil })
			if err != nil {
				t.Fatal(err)
			}
			tips, err := read(t.Context(), ghrepo.MustParse("acme/widgets"))
			if err == nil || tips != nil || !strings.Contains(err.Error(), "flush") {
				t.Fatalf("oversized %s returned %v, %v; want refusal before the flush beyond the byte bound", stage, tips, err)
			}
		})
	}
}

func TestOriginTipsCancelBothProtocolResponseReads(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{http.MethodGet, http.MethodPost} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			bound, stop := context.WithTimeout(t.Context(), testTimeout)
			defer stop()
			ctx, cancel := context.WithCancel(bound)
			started := make(chan struct{})
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != stage {
					_, _ = io.WriteString(w, pktLine("version 2\n")+pktLine("ls-refs\n")+"0000")
					return
				}
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				close(started)
				<-r.Context().Done()
			}))
			defer server.Close()
			defer cancel()
			read, err := NewOriginTips(procgroup.NoReaper, GitOrigin{Base: server.URL},
				pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
				func(context.Context, ghrepo.Repository) (string, error) { return originTipsToken, nil })
			if err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() {
				tips, err := read(ctx, ghrepo.MustParse("acme/widgets"))
				if tips != nil {
					t.Errorf("cancelled %s returned tips %v", stage, tips)
				}
				finished <- err
			}()
			select {
			case <-started:
			case <-bound.Done():
				t.Fatal("protocol request did not reach origin")
			}
			cancel()
			select {
			case err := <-finished:
				if err == nil || ctx.Err() != context.Canceled {
					t.Fatalf("cancelled %s returned %v with context %v; want cancellation to end the response read", stage, err, ctx.Err())
				}
			case <-bound.Done():
				t.Fatal("cancelled protocol response read did not end")
			}
		})
	}
}
