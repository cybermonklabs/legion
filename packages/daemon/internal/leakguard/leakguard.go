package leakguard

import (
	"context"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/tlstimeout"
)

type Visibility string

const (
	Public   Visibility = "public"
	Private  Visibility = "private"
	Internal Visibility = "internal"
)

type Options struct {
	Check           string
	Visibility      func(ctx context.Context, slug string) (Visibility, error)
	GhRead          func(slug string, environ []string) (GhReadChild, error)
	Clock           Clock
	OnVisibility    func(VisibilitySource)
	OnStep          func(Step)
	OnTLSTimeout    func(host string, event tlstimeout.Event)
	Env             []string
	Curl            string
	LsRemoteOrigin  string
	OnCurl          func(path string, response CurlResponse)
	Stderr          io.Writer
	PrivateCopyBase string
}

type Guard struct {
	opts                                    Options
	noAnswer                                string
	curl                                    string
	privateBase, privateFallback            string
	waitDelay                               time.Duration
	onWait                                  func(argv []string, waitErr error)
	ghReadBound, curlReserve, lsRemoteBound time.Duration

	ghReadDeadline func(parent context.Context, bound time.Duration) (context.Context, context.CancelFunc)
	blobBound      int64
	numstatBound   int
}

func New(opts Options) *Guard {
	g := &Guard{opts: opts, curl: curlProgram, privateBase: PrivateCopyBase, privateFallback: privateCopyFallback, blobBound: 32 << 20, numstatBound: 64 << 10}
	if opts.Curl != "" {
		g.curl = opts.Curl
	}
	if opts.PrivateCopyBase != "" {
		g.privateBase, g.privateFallback = opts.PrivateCopyBase, opts.PrivateCopyBase
	}
	g.noAnswer = noAnswer(g.base())
	return g
}

func (g *Guard) base() []string {
	if g.opts.Env != nil {
		return g.opts.Env
	}
	return os.Environ()
}

const RunByRealGhVar = "LEGION_GH_RUN_BY_REAL_GH"

func (g *Guard) env(base []string, inherit func(base []string) func(name, value string) bool, extra ...string) []string {
	out := make([]string, 0, len(base)+5+len(extra))
	if inherit == nil {
		out = append(out, base...)
	} else {
		keeps := inherit(base)
		for _, entry := range base {
			if name, value, _ := strings.Cut(entry, "="); keeps(name, value) {
				out = append(out, entry)
			}
		}
	}
	out = append(out, promptsNothing(g.noAnswer)...)
	out = append(out, RunByRealGhVar+"=")
	return append(out, extra...)
}

type Record struct {
	Label     string
	Text      string
	Path      string
	FirstLine int
}

type TextRequest struct {
	Repo string
	Text string
}

func (g *Guard) Text(ctx context.Context, req TextRequest) error {
	const what = "the text"
	check, err := g.sharedCheck(what)
	if err != nil {
		return err
	}
	defer check.remove()
	if check.path == "" {
		return nil
	}
	return g.shared(ctx, what, child{
		argv:  modeArgv(check.path, "check-public-text", "-"),
		stdin: strings.NewReader(req.Text),
	})
}

func value(env []string, key string) string {
	v, _ := lookup(env, key)
	return v
}

func lookup(env []string, key string) (string, bool) {
	for _, entry := range slices.Backward(env) {
		if name, v, ok := strings.Cut(entry, "="); ok && name == key {
			return v, true
		}
	}
	return "", false
}
