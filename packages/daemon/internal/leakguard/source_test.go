package leakguard

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// sourceToken is the read-only token the tests' Source mints, and the bearer the fake GitHub
// requires of every read.
const sourceToken = "ghs_leak_check_read"

// checkRepository is the repository these tests' Source reads the check from, a stand-in for the
// one a deployment names (Setting.Repository): every cause sentence names it.
var checkRepository = ghrepo.MustParse("example-org/deployment")

// tarballRoute is the path GitHub serves the check's repository's tarball under, a tag after it.
var tarballRoute = "/repos/" + checkRepository.String() + "/tarball/"

// checkGitHub is a fake GitHub serving the tarball route of the check's repository, with a count
// of the reads made at each tag. answer serves a read at tag; any other route fails the test.
type checkGitHub struct {
	url string

	mu    sync.Mutex
	reads map[string]int
}

func serveCheck(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, tag string)) *checkGitHub {
	t.Helper()
	fake := &checkGitHub{reads: map[string]int{}}
	fake.url = githubtest.Server(t, githubtest.Spec{Token: sourceToken, Handle: func(w http.ResponseWriter, r *http.Request) {
		tag, routed := strings.CutPrefix(r.URL.Path, tarballRoute)
		if !routed || r.Method != http.MethodGet {
			githubtest.Unexpected(t, w, r)
			return
		}
		fake.mu.Lock()
		fake.reads[tag]++
		fake.mu.Unlock()
		answer(w, r, tag)
	}})
	return fake
}

// readsOf is how many reads the fake was asked at tag.
func (f *checkGitHub) readsOf(tag string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[tag]
}

// total is a fake's whole read count, every tag together.
func (f *checkGitHub) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	total := 0
	for _, n := range f.reads {
		total += n
	}
	return total
}

// sourceOver is a Source reading checkRepository at url, whose every mint is counted in mints.
func sourceOver(url string, mints *atomic.Int32) *Source {
	return &Source{Repository: checkRepository, API: url, Token: func(context.Context) (string, error) {
		mints.Add(1)
		return sourceToken, nil
	}}
}

// answerCheck answers every read with a tarball of a check that runs, its launcher marked with
// the tag read, so two tags serve two bodies.
func answerCheck(t *testing.T) func(w http.ResponseWriter, r *http.Request, tag string) {
	return func(w http.ResponseWriter, _ *http.Request, tag string) {
		_, _ = w.Write(wholeCheck(t, marked(tag)))
	}
}

func TestSourceUsesTagManifest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		tag        string
		config     bool
		wantConfig bool
	}{
		{"leak-check-v68", true, false},
		{"leak-check-v69", true, true},
		{"leak-check-v70", true, true},
		{"leak-check-v69", false, true},
	} {
		t.Run(fmt.Sprintf("%s/config=%t", tc.tag, tc.config), func(t *testing.T) {
			files := theCheck(answersItsHelp)
			if tc.config {
				files["gitleaks.toml"] = leakguardtest.Member{Body: "title = 'test'\n", Mode: 0o644}
			}
			raw := leakguardtest.GitHubTarball(t, files)
			fake := serveCheck(t, func(w http.ResponseWriter, _ *http.Request, _ string) { _, _ = w.Write(raw) })
			var mints atomic.Int32
			got, err := sourceOver(fake.url, &mints).Get(bound(t), tc.tag)
			if tc.wantConfig && !tc.config {
				if err == nil || !strings.Contains(err.Error(), "gitleaks.toml") {
					t.Fatalf("Source.Get without gitleaks.toml: %v, want a missing config error", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if _, err := unpackServed(got.Body, dir); err != nil {
				t.Fatal(err)
			}
			names := []string{"public-leak-check.sh", "public_leak_check.py", "README.md", "must-pass-lines.txt"}
			if tc.wantConfig {
				names = append(names, "gitleaks.toml")
			}
			want := sha256sumLineDigest(t, dir, names)
			if got.ManifestSHA256 != want {
				t.Fatalf("Source.Get manifest = %s, want %s for %v", got.ManifestSHA256, want, names)
			}
			if err := os.WriteFile(filepath.Join(dir, tagFile), []byte(tc.tag+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			env := []string{TagVariable + "=" + tc.tag, CheckerVar + "=" + want}
			check, err := Installed(env, dir)
			if err != nil {
				t.Fatalf("Installed: %v", err)
			}
			g := New(Options{Check: check, Env: env, PrivateCopyBase: t.TempDir()})
			run, err := g.sharedCheck("verify the copied scanner config")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(run.remove)
			config, err := os.ReadFile(filepath.Join(run.dir, "gitleaks.toml"))
			if tc.wantConfig {
				if err != nil || string(config) != files["gitleaks.toml"].Body {
					t.Fatalf("private config = %q, %v; want the verified config", config, err)
				}
				if err := os.WriteFile(filepath.Join(dir, "gitleaks.toml"), []byte("changed\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if _, err := Installed(env, dir); err == nil {
					t.Fatal("Installed accepted an altered config")
				}
			} else if !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("private config for old tag = %q, %v; want no config", config, err)
			}
		})
	}
}

// Launchers that ask at once share one read: eight goroutines released together from a barrier
// are served one body from one request. A second ask at that tag reads nothing, an ask at a
// second tag reads that tag once, and a fresh Source — a daemon that restarted — reads again.
func TestOneReadServesEveryLauncherThatAsksForATag(t *testing.T) {
	t.Parallel()
	fake := serveCheck(t, answerCheck(t))
	var mints atomic.Int32
	source := sourceOver(fake.url, &mints)

	const launchers = 8
	ctx := bound(t)
	var ready, finished sync.WaitGroup
	ready.Add(launchers)
	start := make(chan struct{})
	served := make([]Served, launchers)
	errs := make([]error, launchers)
	for i := range launchers {
		finished.Go(func() {
			ready.Done()
			<-start
			served[i], errs[i] = source.Get(ctx, theTag)
		})
	}
	ready.Wait()
	close(start)
	finished.Wait()
	for i := range launchers {
		if errs[i] != nil {
			t.Fatalf("launcher %d was refused: %v", i, errs[i])
		}
		if served[i].Frames[0].SHA256 != served[0].Frames[0].SHA256 || string(served[i].Body) != string(served[0].Body) {
			t.Fatalf("launcher %d was served %s, launcher 0 %s: want one body", i, served[i].Frames[0].SHA256, served[0].Frames[0].SHA256)
		}
	}
	if reads, minted := fake.readsOf(theTag), mints.Load(); reads != 1 || minted != 1 {
		t.Fatalf("%d launchers asking together made %d reads and %d mints, want one of each", launchers, reads, minted)
	}

	if _, err := source.Get(bound(t), theTag); err != nil {
		t.Fatalf("a second ask at %s: %v", theTag, err)
	}
	if reads, minted := fake.readsOf(theTag), mints.Load(); reads != 1 || minted != 1 {
		t.Fatalf("a second ask at %s made the reads %d and the mints %d, want the kept copy and no read", theTag, reads, minted)
	}

	const second = "leak-check-v16"
	other, err := source.Get(bound(t), second)
	if err != nil {
		t.Fatalf("an ask at %s: %v", second, err)
	}
	if other.Tag != second || other.Frames[0].SHA256 == served[0].Frames[0].SHA256 {
		t.Fatalf("the ask at %s was served %s at %s, want its own body", second, other.Frames[0].SHA256, other.Tag)
	}
	if reads := fake.readsOf(second); reads != 1 || fake.total() != 2 {
		t.Fatalf("an ask at %s made %d reads of it and %d in all, want one more read", second, reads, fake.total())
	}

	restarted := sourceOver(fake.url, &mints)
	again, err := restarted.Get(bound(t), theTag)
	if err != nil {
		t.Fatalf("a fresh Source's ask at %s: %v", theTag, err)
	}
	if again.Frames[0].SHA256 != served[0].Frames[0].SHA256 {
		t.Fatalf("a fresh Source was served %s, want the body at %s, %s", again.Frames[0].SHA256, theTag, served[0].Frames[0].SHA256)
	}
	if reads := fake.readsOf(theTag); reads != 2 {
		t.Fatalf("a fresh Source's ask made %d reads at %s, want it to read again: 2", reads, theTag)
	}
}

// The body the source serves is the leak-check directory alone, the paths its own with no
// repository prefix, and the digest its frames declare is the body's SHA-256.
func TestTheServedBodyIsTheDirectoryAloneWithItsDigest(t *testing.T) {
	t.Parallel()
	files := theCheck(answersItsHelp)
	raw := leakguardtest.GitHubTarball(t, files)
	fake := serveCheck(t, func(w http.ResponseWriter, _ *http.Request, _ string) { _, _ = w.Write(raw) })
	var mints atomic.Int32
	got, err := sourceOver(fake.url, &mints).Get(bound(t), theTag)
	if err != nil {
		t.Fatalf("the read: %v", err)
	}
	sum := sha256.Sum256(got.Body)
	if got.Tag != theTag || got.Frames[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("served frames declaring %s at %s, want %s at the body's SHA-256 %x", got.Frames[0].SHA256, got.Tag, theTag, sum)
	}
	manifest, err := Manifest(theTag, func(name string) ([]byte, error) {
		member, found := files[name]
		if !found {
			return nil, fs.ErrNotExist
		}
		return []byte(member.Body), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ManifestSHA256 != manifest {
		t.Fatalf("served manifest = %s, want %s from the files in its body", got.ManifestSHA256, manifest)
	}
	members := membersOf(t, got.Body)
	names := slices.Sorted(maps.Keys(members))
	if want := slices.Sorted(maps.Keys(files)); !slices.Equal(names, want) {
		t.Fatalf("the served body holds %q, want the directory's own files alone, %q", names, want)
	}
	for name, m := range files {
		if member := members[name]; member.typeflag != tar.TypeReg || member.body != m.Body || member.mode != m.Mode {
			t.Errorf("the served body holds %s as (type %q, mode %o, %q), want a regular file of mode %o holding %q",
				name, member.typeflag, member.mode, member.body, m.Mode, m.Body)
		}
	}
}

// A tag not of the published shape is refused before anything is minted or asked of GitHub: it
// would otherwise become a path of a GitHub API endpoint. The refusal is no TransientRead: no
// read at that tag is ever made, however often it is asked for.
func TestABadTagIsRefusedBeforeAnyMintOrRequest(t *testing.T) {
	t.Parallel()
	fake := serveCheck(t, func(w http.ResponseWriter, r *http.Request, _ string) { githubtest.Unexpected(t, w, r) })
	var mints atomic.Int32
	source := sourceOver(fake.url, &mints)
	for _, tag := range []string{"", "v15", "leak-check-v0", "leak-check-v015", "leak-check-v15/../../../user", "leak-check-v15\n", "LEAK-CHECK-V15"} {
		_, err := source.Get(bound(t), tag)
		want := RefusalPrefix + fmt.Sprintf("the pod asked for the tag %q, which is not of the published shape leak-check-v<n>", tag)
		if err == nil || err.Error() != want || TransientRead(err) {
			t.Errorf("the tag %q = %v, want %q, no TransientRead", tag, err, want)
		}
	}
	if minted := mints.Load(); minted != 0 || fake.total() != 0 {
		t.Fatalf("bad tags made %d mints and %d reads, want none", minted, fake.total())
	}
}

// GitHub refusing the read is refused with its status and the first line of its answer, and a
// refused read is not kept: the next ask reads again.
func TestARefusedReadIsRefusedWithGitHubsAnswerAndNotKept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		answer string
	}{
		{"a tag the repository does not hold", http.StatusNotFound,
			`{"message":"Not Found","documentation_url":"https://docs.github.com/rest/repos/contents#download-a-repository-archive-tar","status":"404"}`},
		{"a token the repository does not admit", http.StatusForbidden,
			`{"message":"Resource not accessible by integration","status":"403"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refuse atomic.Bool
			refuse.Store(true)
			fake := serveCheck(t, func(w http.ResponseWriter, _ *http.Request, tag string) {
				if refuse.Load() {
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprintln(w, tc.answer)
					_, _ = fmt.Fprintln(w, "a second line the cause does not carry")
					return
				}
				_, _ = w.Write(wholeCheck(t, marked(tag)))
			})
			var mints atomic.Int32
			source := sourceOver(fake.url, &mints)
			_, err := source.Get(bound(t), theTag)
			want := fmt.Sprintf("%sGitHub answered the read of example-org/deployment at %s with HTTP %d: %s", RefusalPrefix, theTag, tc.status, tc.answer)
			if err == nil || err.Error() != want {
				t.Fatalf("the refused read = %v, want %q", err, want)
			}

			refuse.Store(false)
			if _, err := source.Get(bound(t), theTag); err != nil {
				t.Fatalf("the ask after a refused read: %v", err)
			}
			if reads, minted := fake.readsOf(theTag), mints.Load(); reads != 2 || minted != 2 {
				t.Fatalf("the ask after a refused read made the reads %d and the mints %d, want it read again: 2 and 2", reads, minted)
			}
		})
	}
}

// A refusal of GitHub's longer than refusalBodyBytes whose bound falls inside a URL's user name,
// before its "@", is refused with a cause that holds no part of that user name: the read knows its
// bound cut the body and drops the run it stopped inside before the URL rule reads it. A cut made
// first leaves the user name's start where the rule reads it as the URL's host.
func TestARefusalCutInsideAURLsUserNameIsRefusedWithNoPartOfIt(t *testing.T) {
	t.Parallel()
	cutAt := "https://" + plantedToken[:8]
	answer := strings.Repeat(" ", refusalBodyBytes-len(cutAt)) + "https://" + plantedToken + "@codeload.example/legacy.tar.gz"
	if !strings.HasSuffix(answer[:refusalBodyBytes], cutAt) {
		t.Fatalf("the answer's first %d bytes end %q, not inside the user name", refusalBodyBytes, answer[refusalBodyBytes-len(cutAt):refusalBodyBytes])
	}
	fake := serveCheck(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(answer))
	})
	var mints atomic.Int32
	_, err := sourceOver(fake.url, &mints).Get(bound(t), theTag)
	want := fmt.Sprintf("%sGitHub answered the read of %s at %s with HTTP %d", RefusalPrefix, checkRepository, theTag, http.StatusForbidden)
	if err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("the refused read = %v, want a cause beginning %q", err, want)
	}
	if part := partOf(err.Error(), plantedToken); part != "" {
		t.Fatalf("the cause %q holds %q of the URL's user name", err, part)
	}
}

// A 401 is GitHub no longer taking the token the read was made with: the read calls Forget once,
// so the next mint is a new token, and the read is not kept. Any other refusal forgets nothing.
func TestAReadAnswered401ForgetsTheTokenAndIsNotKept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		answer string
		forget int32
	}{
		{"a read answered 401", http.StatusUnauthorized, `{"message":"Bad credentials","status":"401"}`, 1},
		{"a read answered 404", http.StatusNotFound, `{"message":"Not Found","status":"404"}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refuse atomic.Bool
			refuse.Store(true)
			fake := serveCheck(t, func(w http.ResponseWriter, _ *http.Request, tag string) {
				if refuse.Load() {
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprintln(w, tc.answer)
					return
				}
				_, _ = w.Write(wholeCheck(t, marked(tag)))
			})
			var mints, forgets atomic.Int32
			source := sourceOver(fake.url, &mints)
			source.Forget = func() { forgets.Add(1) }
			_, err := source.Get(bound(t), theTag)
			want := fmt.Sprintf("%sGitHub answered the read of example-org/deployment at %s with HTTP %d: %s", RefusalPrefix, theTag, tc.status, tc.answer)
			if err == nil || err.Error() != want {
				t.Fatalf("the refused read = %v, want %q", err, want)
			}
			if got := forgets.Load(); got != tc.forget {
				t.Fatalf("the refused read forgot the token %d times, want %d", got, tc.forget)
			}

			refuse.Store(false)
			if _, err := source.Get(bound(t), theTag); err != nil {
				t.Fatalf("the ask after the refused read: %v", err)
			}
			if reads, minted := fake.readsOf(theTag), mints.Load(); reads != 2 || minted != 2 {
				t.Fatalf("the ask after the refused read made the reads %d and the mints %d, want it read again: 2 and 2", reads, minted)
			}
			if got := forgets.Load(); got != tc.forget {
				t.Fatalf("the read that succeeded forgot the token, %d forgets in all, want %d", got, tc.forget)
			}
		})
	}
}

// A tarball with no leak-check directory, and one whose directory holds no file, are each
// refused naming the tarball and the tag, and neither is kept: the next ask reads again.
func TestATarballWithoutTheCheckIsRefusedAndNotKept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		raw  func(t *testing.T) []byte
		want string
	}{
		{"no leak-check directory", func(t *testing.T) []byte {
			return leakguardtest.Tarball(t, map[string]leakguardtest.Member{
				leakguardtest.TarballPrefix + "README.md": {Body: "the rest of the repository\n", Mode: 0o644},
			})
		}, "holds no leak-check directory"},
		{"a leak-check directory with no file", func(t *testing.T) []byte {
			return leakguardtest.GitHubTarball(t, nil)
		}, "holds a leak-check directory with no file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var empty atomic.Bool
			empty.Store(true)
			raw := tc.raw(t)
			fake := serveCheck(t, func(w http.ResponseWriter, _ *http.Request, tag string) {
				if empty.Load() {
					_, _ = w.Write(raw)
					return
				}
				_, _ = w.Write(wholeCheck(t, marked(tag)))
			})
			var mints atomic.Int32
			source := sourceOver(fake.url, &mints)
			_, err := source.Get(bound(t), theTag)
			want := RefusalPrefix + "the tarball of example-org/deployment at " + theTag + " " + tc.want
			if err == nil || err.Error() != want {
				t.Fatalf("the tarball = %v, want %q", err, want)
			}

			empty.Store(false)
			if _, err := source.Get(bound(t), theTag); err != nil {
				t.Fatalf("the ask after the refused tarball: %v", err)
			}
			if reads := fake.readsOf(theTag); reads != 2 {
				t.Fatalf("the ask after the refused tarball made %d reads, want it read again: 2", reads)
			}
		})
	}
}

// A mint that fails is refused with the sentence the token function wrote, wrapping the token
// function's own error, asks GitHub nothing, and is not kept.
func TestAFailedMintIsRefusedWithItsSentenceAndNotKept(t *testing.T) {
	t.Parallel()
	fake := serveCheck(t, answerCheck(t))
	var mints atomic.Int32
	const sentence = "the daemon could not mint its read-only token for example-org/deployment: the App has no installation on example-org"
	mintFailure := errors.New(sentence)
	source := &Source{Repository: checkRepository, API: fake.url, Token: func(context.Context) (string, error) {
		if mints.Add(1) == 1 {
			return "", mintFailure
		}
		return sourceToken, nil
	}}
	if _, err := source.Get(bound(t), theTag); err == nil || err.Error() != RefusalPrefix+sentence || !errors.Is(err, mintFailure) || TransientRead(err) {
		t.Fatalf("a failed mint = %v, want %q wrapping the mint's own error", err, RefusalPrefix+sentence)
	}
	if fake.total() != 0 {
		t.Fatalf("a failed mint made %d reads, want none", fake.total())
	}
	if _, err := source.Get(bound(t), theTag); err != nil {
		t.Fatalf("the ask after a failed mint: %v", err)
	}
	if minted, reads := mints.Load(), fake.readsOf(theTag); minted != 2 || reads != 1 {
		t.Fatalf("the ask after a failed mint made %d mints and %d reads, want the mint again and the read: 2 and 1", minted, reads)
	}
}

// A read GitHub never answers ends at the read's bound, with a sentence naming the bound.
func TestAReadThatDoesNotAnswerEndsAtItsBound(t *testing.T) {
	t.Parallel()
	fake := serveCheck(t, func(_ http.ResponseWriter, r *http.Request, _ string) { <-r.Context().Done() })
	var mints atomic.Int32
	source := sourceOver(fake.url, &mints)
	source.ReadBound = 50 * time.Millisecond
	_, err := source.Get(bound(t), theTag)
	want := RefusalPrefix + "the daemon's read of example-org/deployment at " + theTag + " did not finish within 50ms"
	if err == nil || err.Error() != want {
		t.Fatalf("a read that does not answer = %v, want %q", err, want)
	}
}

// failingTransport fails every request with err before it reaches anything, as a connection
// GitHub never answers does.
type failingTransport struct{ err error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

// A refusal of Get is a TransientRead exactly where GitHub's trouble caused it, so the same read
// may pass when it is made again: the transport failing, the body included, the read's bound
// passing, an HTTP 5xx answer, GitHub's rate limit (a 429, or a 403 carrying it), and a 401 to a
// Source that forgets the token, whose next read mints a fresh one. GitHub's answer about the read
// (a 404 for a tag the repository does not hold, a 401 to a Source that cannot forget its token, a
// 403 that is no rate limit), a tarball that arrives whole and does not pack, a failed mint and a
// tag not of the published shape are not, and neither is a caller that stopped waiting, whose own
// context's end it wraps.
func TestOnlyGitHubsTroubleIsATransientRead(t *testing.T) {
	t.Parallel()
	answered := func(status int) func(t *testing.T) (*Source, context.Context) {
		return func(t *testing.T) (*Source, context.Context) {
			fake := serveCheck(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
				w.WriteHeader(status)
				_, _ = fmt.Fprintf(w, `{"message":"%s"}`+"\n", http.StatusText(status))
			})
			var mints atomic.Int32
			return sourceOver(fake.url, &mints), bound(t)
		}
	}
	for _, tc := range []struct {
		name      string
		source    func(t *testing.T) (*Source, context.Context)
		tag       string
		transient bool
	}{
		{"HTTP 500", answered(http.StatusInternalServerError), theTag, true},
		{"HTTP 502", answered(http.StatusBadGateway), theTag, true},
		{"HTTP 503", answered(http.StatusServiceUnavailable), theTag, true},
		{"HTTP 429", answered(http.StatusTooManyRequests), theTag, true},
		{"the transport fails", func(t *testing.T) (*Source, context.Context) {
			var mints atomic.Int32
			source := sourceOver("https://api.invalid", &mints)
			source.Client = &http.Client{Transport: failingTransport{err: errors.New("connection reset by peer")}}
			return source, bound(t)
		}, theTag, true},
		{"the read's bound passes", func(t *testing.T) (*Source, context.Context) {
			fake := serveCheck(t, func(_ http.ResponseWriter, r *http.Request, _ string) { <-r.Context().Done() })
			var mints atomic.Int32
			source := sourceOver(fake.url, &mints)
			source.ReadBound = 50 * time.Millisecond
			return source, bound(t)
		}, theTag, true},
		{"HTTP 404, a tag the repository does not hold", answered(http.StatusNotFound), theTag, false},
		{"HTTP 401 to a Source that forgets the token", func(t *testing.T) (*Source, context.Context) {
			source, ctx := answered(http.StatusUnauthorized)(t)
			source.Forget = func() {}
			return source, ctx
		}, theTag, true},
		{"HTTP 401 to a Source that cannot forget its token", answered(http.StatusUnauthorized), theTag, false},
		{"HTTP 403 that is no rate limit", answered(http.StatusForbidden), theTag, false},
		{"HTTP 403 carrying GitHub's rate limit", func(t *testing.T) (*Source, context.Context) {
			fake := serveCheck(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.WriteHeader(http.StatusForbidden)
				_, _ = fmt.Fprintln(w, `{"message":"API rate limit exceeded"}`)
			})
			var mints atomic.Int32
			return sourceOver(fake.url, &mints), bound(t)
		}, theTag, true},
		{"a tarball whose body stops arriving", func(t *testing.T) (*Source, context.Context) {
			whole := wholeCheck(t, marked(theTag))
			fake := serveCheck(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
				w.Header().Set("Content-Length", strconv.Itoa(len(whole)))
				_, _ = w.Write(whole[:len(whole)/2])
			})
			var mints atomic.Int32
			return sourceOver(fake.url, &mints), bound(t)
		}, theTag, true},
		{"a tarball with no leak-check directory", func(t *testing.T) (*Source, context.Context) {
			raw := leakguardtest.Tarball(t, map[string]leakguardtest.Member{
				leakguardtest.TarballPrefix + "README.md": {Body: "the rest of the repository\n", Mode: 0o644},
			})
			fake := serveCheck(t, func(w http.ResponseWriter, _ *http.Request, _ string) { _, _ = w.Write(raw) })
			var mints atomic.Int32
			return sourceOver(fake.url, &mints), bound(t)
		}, theTag, false},
		{"a failed mint", func(t *testing.T) (*Source, context.Context) {
			return &Source{Repository: checkRepository, API: "https://api.invalid", Token: func(context.Context) (string, error) {
				return "", errors.New("the daemon could not mint its read-only token for " + checkRepository.String())
			}}, bound(t)
		}, theTag, false},
		{"a tag not of the published shape", answered(http.StatusBadGateway), "leak-check-v015", false},
		{"a caller that stopped waiting", func(t *testing.T) (*Source, context.Context) {
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			source := &Source{Repository: checkRepository, API: "https://api.invalid", Token: func(context.Context) (string, error) {
				<-release
				return "", errors.New("the mint the caller stopped waiting on")
			}}
			ctx, cancel := context.WithCancel(bound(t))
			cancel()
			return source, ctx
		}, theTag, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, ctx := tc.source(t)
			_, err := source.Get(ctx, tc.tag)
			if err == nil || !strings.HasPrefix(err.Error(), RefusalPrefix) {
				t.Fatalf("the read = %v, want a refusal in its cause sentence", err)
			}
			if got := TransientRead(err); got != tc.transient {
				t.Fatalf("the refusal %q is a TransientRead %v, want %v", err, got, tc.transient)
			}
		})
	}
}

// A caller that stops waiting is refused alone: the read it started goes on, and another caller
// waiting on it is served the body, from that one read.
func TestACallerThatGivesUpDoesNotEndTheReadOthersWaitOn(t *testing.T) {
	t.Parallel()
	arrived, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fake := serveCheck(t, func(w http.ResponseWriter, r *http.Request, tag string) {
		once.Do(func() { close(arrived) })
		<-release
		if err := r.Context().Err(); err != nil {
			t.Errorf("the read ended with its first caller: %v", err)
		}
		_, _ = w.Write(wholeCheck(t, marked(tag)))
	})
	var mints atomic.Int32
	source := sourceOver(fake.url, &mints)

	waiting := bound(t)
	gaveUp, giveUp := context.WithCancel(waiting)
	first := make(chan error, 1)
	go func() {
		_, err := source.Get(gaveUp, theTag)
		first <- err
	}()
	testwait.Receive(t, "the first read to reach the fake", arrived)
	type answer struct {
		served Served
		err    error
	}
	second := make(chan answer, 1)
	go func() {
		served, err := source.Get(waiting, theTag)
		second <- answer{served, err}
	}()
	giveUp()
	err := <-first
	want := RefusalPrefix + "the start stopped waiting for the daemon's read of example-org/deployment at " + theTag + ": context canceled"
	if err == nil || err.Error() != want {
		t.Fatalf("the caller that gave up = %v, want %q", err, want)
	}
	close(release)
	got := <-second
	if got.err != nil || len(got.served.Body) == 0 {
		t.Fatalf("the caller still waiting = %d bytes, %v; want the body", len(got.served.Body), got.err)
	}
	if reads := fake.readsOf(theTag); reads != 1 {
		t.Fatalf("%d reads, want the one both callers waited on", reads)
	}
}

// GitHub answers the tarball route with a redirect to its download host. The read asks with the
// token and GitHub's headers, follows the redirect, and hands the download host no token.
func TestTheReadFollowsGitHubsRedirectAndHandsTheDownloadHostNoToken(t *testing.T) {
	t.Parallel()
	const downloads = "codeload.leak-check.test"
	raw := leakguardtest.GitHubTarball(t, theCheck(answersItsHelp))
	var downloadAuth atomic.Value
	download := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		downloadAuth.Store(r.Header.Get("Authorization"))
		_, _ = w.Write(raw)
	}})
	var asked atomic.Value
	api := githubtest.Server(t, githubtest.Spec{Token: sourceToken,
		Record: func(r *http.Request) { asked.Store(r.Header.Clone()) },
		Handle: func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != tarballRoute+theTag {
				githubtest.Unexpected(t, w, r)
				return
			}
			http.Redirect(w, r, "http://"+downloads+"/example-org/deployment/legacy.tar.gz/refs/tags/"+theTag, http.StatusFound)
		}})
	dialer := &net.Dialer{}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == downloads+":80" {
			addr = download.Listener.Addr().String()
		}
		return dialer.DialContext(ctx, network, addr)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	var mints atomic.Int32
	source := sourceOver(api, &mints)
	source.Client = &http.Client{Transport: transport}

	got, err := source.Get(bound(t), theTag)
	if err != nil {
		t.Fatalf("the read through the redirect: %v", err)
	}
	if string(got.Body) != string(served(t, raw)) {
		t.Fatalf("the read served %d bytes, want the download host's tarball packed", len(got.Body))
	}
	headers, _ := asked.Load().(http.Header)
	for name, want := range map[string]string{
		"Authorization": "Bearer " + sourceToken, "Accept": "application/vnd.github+json", "X-Github-Api-Version": "2022-11-28",
	} {
		if headers.Get(name) != want {
			t.Errorf("the read asked GitHub with %s %q, want %q", name, headers.Get(name), want)
		}
	}
	if auth, _ := downloadAuth.Load().(string); auth != "" {
		t.Fatalf("the download host was handed Authorization %q, want none", auth)
	}
}

// GitHub answers a tarball read with a redirect to its download host, whose URL carries a token
// of its own in its query, and a redirect can name a userinfo too. A read whose redirect leads to
// a port nothing listens on fails, and Go's client writes the URL it last asked into that error:
// its query whole, and its user name (it masks only a password). The read is refused with a cause
// that names the failure and the URL's path, its host too where it carries no userinfo (the mark
// of a URL with credentials stands for an authority that does), and holds no part of the
// credential. The port is one the test holds bound and never listening (testport.Refused), so no
// other program on the machine can take it and answer the redirect, as one can take a port a test
// lets go of.
func TestAReadRedirectedWithAURLCredentialIsRefusedWithACauseThatHoldsNoneOfIt(t *testing.T) {
	t.Parallel()
	dead := testport.Refused(t)
	const download = "/example-org/deployment/legacy.tar.gz/refs/tags/" + theTag
	for _, tc := range []struct {
		name, redirect string
		// transport is what Go's client writes of the credential into the read's own error, and
		// authority what the cause names in the URL's authority's place.
		transport, authority string
	}{
		{"a token in the redirect's query", "http://" + dead + download + "?token=" + plantedToken, "?token=" + plantedToken, dead},
		{"a token as the redirect's user name", "http://" + plantedToken + "@" + dead + download, plantedToken + "@", redact.URLWithCredentials},
		{"a token as the redirect's password", "http://" + plantedUserinfo + "@" + dead + download, "user:***@", redact.URLWithCredentials},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := githubtest.Server(t, githubtest.Spec{Token: sourceToken, Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tarballRoute+theTag {
					githubtest.Unexpected(t, w, r)
					return
				}
				http.Redirect(w, r, tc.redirect, http.StatusFound)
			}})
			// The control: the same read made with the client the Source uses fails with an error
			// that holds the credential.
			request, err := http.NewRequestWithContext(bound(t), http.MethodGet, api+tarballRoute+theTag, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+sourceToken)
			response, transportErr := http.DefaultClient.Do(request)
			if transportErr == nil {
				response.Body.Close()
				t.Fatalf("the read through the redirect to %s was answered %d, want it refused at the dial", dead, response.StatusCode)
			}
			if !strings.Contains(transportErr.Error(), tc.transport) {
				t.Fatalf("the transport's error %q does not hold %q: the control reads nothing", transportErr, tc.transport)
			}

			var mints atomic.Int32
			_, err = sourceOver(api, &mints).Get(bound(t), theTag)
			if err == nil {
				t.Fatalf("the read through the redirect to %s was served, want it refused", dead)
			}
			cause := err.Error()
			if want := RefusalPrefix + "the daemon could not read " + checkRepository.String() + " at " + theTag + `: Get "http://` + tc.authority + download + `": `; !strings.HasPrefix(cause, want) {
				t.Errorf("the cause is %q, want it to begin %q: the URL's host and path, and nothing of its credential", cause, want)
			}
			if part := partOf(cause, plantedToken); part != "" {
				t.Errorf("the cause %q holds %q of the planted token", cause, part)
			}
		})
	}
}
