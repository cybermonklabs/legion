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

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

const leakCheckReadBound = 2 * time.Minute

const refusalBodyBytes = 64 << 10

const CheckCaller = "leak_check"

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

type Served struct {
	Tag            string
	Body           []byte
	ManifestSHA256 string
	Frames         []shimwire.LauncherLeakCheck
}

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
	ctx = githubrate.WithCaller(ctx, CheckCaller)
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
	body, manifest, err := PackTarballManifest(tag, in)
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
