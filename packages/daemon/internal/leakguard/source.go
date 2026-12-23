package leakguard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const leakCheckReadBound = 2 * time.Minute

const refusalBodyBytes = 64 << 10

const leakCheckCaller = "leak_check"

// Source is the daemon's reader of the shared public leak check: it reads the check's repository
// (Repository, the deployment's Setting.Repository) at the tag a pod's launcher names, with a
// read-only token of the daemon's own, and answers the leak-check directory alone, packed
// (PackTarballManifest), for the daemon to serve to that launcher. It runs no gh and reads no gh
// configuration. The daemon builds one only for a deployment that names a check
// (Setting.Configured).
//
// It keeps one copy per tag. Launchers that ask at once wait on the one read the first of them
// started; a read that succeeded is kept for the life of the process, so every later ask at that
// tag is answered from memory, and a daemon that restarts reads again. A read that failed is not
// kept: the next ask at that tag reads again. A tag is trusted not to move. No ruleset protects a
// tag of the check's repository, so a tag force-moved there is served from the copy read before
// the move until the daemon restarts.
//
// A Source is used through a pointer and never copied once it has been asked.
type Source struct {
	Repository ghrepo.Repository
	Token      func(context.Context) (string, error)
	API        string
	Client     *http.Client
	ReadBound  time.Duration
	Forget     func()

	mu    sync.Mutex
	reads map[string]*tagRead
}

type tagRead struct {
	done   chan struct{}
	served Served
	err    error
}

// Served is the check at Tag as the daemon serves it: Body is the packed leak-check directory
// (PackTarballManifest), ManifestSHA256 is the manifest of the files in that exact body, and
// Frames the launcher_leak_check sequence that carries it, each frame declaring the body's digest.
// Body and Frames are shared by every caller served the same read, so no caller writes to them.
type Served struct {
	Tag            string
	Body           []byte
	ManifestSHA256 string
	Frames         []shimwire.LauncherLeakCheck
}

// Get answers the check at tag, read once for every caller (Source). Every error's text is one
// cause sentence (Cause), and every error wraps what is underneath it where there is something:
// the mint's own error (Token), the transport's, the caller's context's end, and the tarball's
// own failure. A refusal GitHub's trouble caused answers TransientRead, so a caller tells a
// refusal a later ask may pass from one it cannot by that and by the mint's own error, with
// errors.Is and errors.As, never from the sentence.
//
// A tag not of the published shape (shimwire.ValidLeakCheckTag) is refused before any token is
// minted or any request made, since a tag becomes a path of a GitHub API endpoint. Otherwise Get
// waits for the read at tag, starting one where none is kept or running. The read runs detached
// from ctx, under its own bound (ReadBound): a caller whose ctx ends stops waiting and is refused,
// and the read goes on for every other caller waiting on it.
func (s *Source) Get(ctx context.Context, tag string) (Served, error) {
	if !shimwire.ValidLeakCheckTag(tag) {
		return Served{}, refused(Cause(fmt.Sprintf("the pod asked for the tag %q, which is not of the published shape leak-check-v<n>", tag), nil), nil)
	}
	r := s.reading(ctx, tag)
	select {
	case <-r.done:
		return r.served, r.err
	case <-ctx.Done():
		return Served{}, refused(Cause(fmt.Sprintf("the start stopped waiting for the daemon's read of %s at %s", s.Repository, tag), ctx.Err()), ctx.Err())
	}
}

// TransientRead reports a refusal of Get that GitHub's trouble caused, which the same read may
// pass when it is made again: no answer at all or a body that stops arriving (the transport
// failing), the read's bound passing, an HTTP 5xx answer, GitHub's rate limit (a 429, or a 403
// that carries it, githubrest.RateLimited), and a 401 where the Source forgets the token (Forget),
// since the next read mints a fresh one. Every other refusal of Get is GitHub's answer or the
// daemon's own, and reading again changes nothing: a tag not of the published shape, a 404 (the
// tag is missing), a 401 the Source cannot forget, a 403 that is no rate limit, a tarball that
// arrives whole and does not pack, and a mint that failed, whose own error underneath says
// whether it was GitHub's trouble (Token). This package imports nothing of the App's, so a caller
// that tells the App's trouble apart reads the mint's own error beside this answer.
func TransientRead(err error) bool {
	var refusal *readRefusal
	return errors.As(err, &refusal) && refusal.transient
}

type readRefusal struct {
	sentence  string
	under     error
	transient bool
}

func (r *readRefusal) Error() string { return r.sentence }

func (r *readRefusal) Unwrap() error { return r.under }

func refused(sentence string, under error) error {
	return &readRefusal{sentence: sentence, under: under}
}

func troubled(sentence string, under error) error {
	return &readRefusal{sentence: sentence, under: under, transient: true}
}

func (s *Source) reading(ctx context.Context, tag string) *tagRead {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, kept := s.reads[tag]; kept {
		return r
	}
	if s.reads == nil {
		s.reads = map[string]*tagRead{}
	}
	r := &tagRead{done: make(chan struct{})}
	s.reads[tag] = r
	go s.fill(context.WithoutCancel(ctx), tag, r)
	return r
}

func (s *Source) fill(ctx context.Context, tag string, r *tagRead) {
	bound := s.ReadBound
	if bound <= 0 {
		bound = leakCheckReadBound
	}
	bounded, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	r.served, r.err = s.read(bounded, tag, bound)
	if r.err != nil {
		s.mu.Lock()
		delete(s.reads, tag)
		s.mu.Unlock()
	}
	close(r.done)
}

func (s *Source) read(ctx context.Context, tag string, bound time.Duration) (Served, error) {
	ctx = githubrate.WithCaller(ctx, leakCheckCaller)
	token, err := s.Token(ctx)
	if err != nil {
		return Served{}, refused(Cause(err.Error(), nil), err)
	}
	target := githubrest.RepositoryAPI(s.API, s.Repository) + "/tarball/" + tag
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return Served{}, refused(Cause(fmt.Sprintf("the daemon could not ask GitHub for %s at %s", s.Repository, tag), err), err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	client := s.Client
	if client == nil {
		client = githubrest.HTTPClient()
	}
	response, err := client.Do(request)
	if err != nil {
		return Served{}, s.readFailure(ctx, tag, bound, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		forgot := response.StatusCode == http.StatusUnauthorized && s.Forget != nil
		if forgot {
			s.Forget()
		}
		read, cut, _ := redact.ReadBounded(response.Body, refusalBodyBytes)
		body := redact.Read(string(read), cut)
		what := fmt.Sprintf("GitHub answered the read of %s at %s with HTTP %d", s.Repository, tag, response.StatusCode)
		if strings.TrimSpace(body) != "" {
			what += ": " + firstLine(body)
		}
		if forgot || response.StatusCode >= http.StatusInternalServerError || githubrest.RateLimited(response, read) {
			return Served{}, troubled(Cause(what, nil), nil)
		}
		return Served{}, refused(Cause(what, nil), nil)
	}
	in := &bodyRead{r: response.Body}
	body, manifest, err := PackTarballManifest(in)
	if err != nil {
		if ctx.Err() != nil {
			return Served{}, s.readFailure(ctx, tag, bound, err)
		}
		cause := Cause(fmt.Sprintf("the tarball of %s at %s %s", s.Repository, tag, err), nil)
		if in.err != nil {
			return Served{}, troubled(cause, err)
		}
		return Served{}, refused(cause, err)
	}
	frames, err := shimwire.SplitLeakCheck(tag, body)
	if err != nil {
		return Served{}, refused(Cause(fmt.Sprintf("the daemon could not slice the check it read at %s", tag), err), err)
	}
	return Served{Tag: tag, Body: body, ManifestSHA256: manifest, Frames: frames}, nil
}

type bodyRead struct {
	r   io.Reader
	err error
}

func (b *bodyRead) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && b.err == nil {
		b.err = err
	}
	return n, err
}

func (s *Source) readFailure(ctx context.Context, tag string, bound time.Duration, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return troubled(Cause(fmt.Sprintf("the daemon's read of %s at %s did not finish within %s", s.Repository, tag, bound), nil), err)
	}
	return troubled(Cause(fmt.Sprintf("the daemon could not read %s at %s", s.Repository, tag), err), err)
}
