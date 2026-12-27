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
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

const originTipsToken = "ghs_origin_tips"

var versionTwo = pktLine("# service=git-upload-pack\n") + "0000" + pktLine("version 2\n") + pktLine("ls-refs=unborn\n") + "0000"

func TestOriginTipsNameEveryBranchAndTagAtOrigin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		format    string
		digits    int
		emptyTree string
		requests  int
	}{
		{format: "sha1", digits: 40, emptyTree: "4b825dc642cb6eb9a060e54bf8d69288fbee4904", requests: 1},
		{format: "sha256", digits: 64, emptyTree: "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321", requests: 3},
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
			want := map[string]bool{}
			for name, id := range map[string]string{"main": main, "the branch": branch, "the lightweight tag's commit": preserved,
				"the annotated tag's commit": released, "the annotated tag": annotated} {
				if len(id) != tc.digits {
					t.Fatalf("%s is %q, want a full %s id of %d digits", name, id, tc.format, tc.digits)
				}
				want[id] = true
			}
			if !maps.Equal(tips, want) {
				t.Errorf("origin's tips = %v, want exactly the ids of its branches and tags %v, and not refs/pull/1/head's %s", tips, want, pulled)
			}
			if presented := origin.Presented(); !slices.Equal(presented, slices.Repeat([]string{originTipsToken}, tc.requests)) {
				t.Errorf("the read presented %q, want the repository's token on each of its %d requests", presented, tc.requests)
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
		return tipsServer(t, func(w http.ResponseWriter) { _, _ = w.Write([]byte(versionTwo)) }, func(w http.ResponseWriter, _ string) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		})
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

func tipsServer(t *testing.T, advertise func(http.ResponseWriter), lsRefs func(w http.ResponseWriter, request string)) (GitOrigin, []byte) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			advertise(w)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the ls-refs request: %v", err)
		}
		lsRefs(w, string(body))
	}))
	t.Cleanup(server.Close)
	return GitOrigin{Base: server.URL}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
}

var versionZero = pktLine("# service=git-upload-pack\n") + "0000" + pktLine(strings.Repeat("a", 40)+" HEAD\x00multi_ack\n") + "0000"

func TestOriginTipsOfASHA1OriginNeedNoAdvertisement(t *testing.T) {
	t.Parallel()
	branch := strings.Repeat("1", 40)
	for name, advertise := range map[string]func(http.ResponseWriter){
		"it answers an error":   func(w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) },
		"it is in version zero": func(w http.ResponseWriter) { _, _ = w.Write([]byte(versionZero)) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base, ca := tipsServer(t, advertise, func(w http.ResponseWriter, _ string) {
				_, _ = w.Write([]byte(pktLine(branch+" refs/heads/main\n") + "0000"))
			})
			read, err := NewOriginTips(procgroup.NoReaper, base, ca, func(context.Context, ghrepo.Repository) (string, error) { return originTipsToken, nil })
			if err != nil {
				t.Fatal(err)
			}
			if tips, err := read(context.Background(), ghrepo.MustParse("acme/widgets")); err != nil || !maps.Equal(tips, map[string]bool{branch: true}) {
				t.Fatalf("read origin's tips = %v, %v; want its branch's %s", tips, err, branch)
			}
		})
	}
}

func TestOriginTipsOfASHA256OriginThatNamesNoFormatAreAnError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		advertise func(http.ResponseWriter)
		says      string
	}{
		{"an advertisement that answers an error", func(w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) }, "502"},
		{"an advertisement that is not protocol v2", func(w http.ResponseWriter) { _, _ = w.Write([]byte(versionZero)) }, "version 2"},
		{"an advertisement of an object format Legion does not work", func(w http.ResponseWriter) {
			_, _ = w.Write([]byte(pktLine("version 2\n") + pktLine("ls-refs=unborn\n") + pktLine("object-format=sha3\n") + "0000"))
		}, "sha3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base, ca := tipsServer(t, tc.advertise, func(w http.ResponseWriter, request string) {
				if strings.Contains(request, "object-format=sha256") {
					_, _ = w.Write([]byte(pktLine(strings.Repeat("1", 64)+" refs/heads/main\n") + "0000"))
				}
			})
			read, err := NewOriginTips(procgroup.NoReaper, base, ca, func(context.Context, ghrepo.Repository) (string, error) { return originTipsToken, nil })
			if err != nil {
				t.Fatal(err)
			}
			tips, err := read(context.Background(), ghrepo.MustParse("acme/widgets"))
			if err == nil || !strings.Contains(err.Error(), "ended before its flush") || !strings.Contains(err.Error(), tc.says) || tips != nil {
				t.Fatalf("read origin's tips = %v, %v; want no tips and an error that names the empty answer and %q", tips, err, tc.says)
			}
		})
	}
}

func TestOriginTipsIgnorePullAndKeepAroundRefs(t *testing.T) {
	t.Parallel()
	branch, tag, pulled, kept := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40), strings.Repeat("4", 40)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(versionTwo))
			return
		}
		if body, err := io.ReadAll(r.Body); err != nil || strings.Contains(string(body), "object-format=") {
			t.Errorf("the ls-refs request = %q (%v), want one that names no object format", body, err)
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
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.UserAgent(), "git/") {
			http.Error(w, "fetch refused", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(versionTwo))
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

func TestOriginTipsHoldTheCommitsOfOriginsNotesInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ format, emptyTree string }{
		{format: "sha1", emptyTree: "4b825dc642cb6eb9a060e54bf8d69288fbee4904"},
		{format: "sha256", emptyTree: "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"},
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
			noted := git("commit-tree", tc.emptyTree, "-m", "work a note keeps")
			notes := git("commit-tree", tc.emptyTree, "-p", noted, "-m", "the notes")
			git("update-ref", "refs/notes/progress", notes)
			origin := fixturegit.NewHTTPOrigin(t, bare, repo.String(), originTipsToken)
			read, err := NewOriginTips(procgroup.NoReaper, GitOrigin{Base: origin.Base}, origin.CA,
				func(context.Context, ghrepo.Repository) (string, error) { return originTipsToken, nil })
			if err != nil {
				t.Fatal(err)
			}
			tips, err := read(context.Background(), repo)
			if err != nil {
				t.Fatalf("read a %s origin that holds notes: %v", tc.format, err)
			}
			if want := map[string]bool{main: true, notes: true, noted: true}; !maps.Equal(tips, want) {
				t.Errorf("origin's tips = %v, want main, the notes ref and the commit only the notes reach %v", tips, want)
			}
		})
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
