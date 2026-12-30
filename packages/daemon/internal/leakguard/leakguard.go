package leakguard

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

type Visibility string

const (
	Public   Visibility = "public"
	Private  Visibility = "private"
	Internal Visibility = "internal"
)

type Options struct {
	Check                   string
	Visibility              func(ctx context.Context, slug string) (Visibility, error)
	GhRead                  func(slug string, environ []string) (GhReadChild, error)
	Clock                   Clock
	OnVisibility            func(VisibilitySource)
	OnStep                  func(Step)
	OnTLSTimeout            func(host string, event tlstimeout.Event)
	Env                     []string
	Curl                    string
	LsRemoteOrigin          string
	OnCurl                  func(path string, response CurlResponse)
	OnPossibleGitHubRequest func()
	Stderr                  io.Writer
	RoleState               string
	PrivateCopyBase         string
	// FreshVisibility asks Visibility at every check and keeps no answer. Set it where Visibility
	// returns answers that have already aged, since a kept answer counts from when it is kept.
	FreshVisibility bool
}

type Guard struct {
	opts                                                                       Options
	noAnswer                                                                   string
	curl                                                                       string
	privateBase, privateFallback                                               string
	waitDelay                                                                  time.Duration
	onWait                                                                     func(argv []string, waitErr error)
	heldReadBound, ghReadBound, curlReserve, lsRemoteBound, pushReadStallBound time.Duration
	processTempDir                                                             string
	ghReadDeadline                                                             func(parent context.Context, bound time.Duration) (context.Context, context.CancelFunc)
	blobBound                                                                  int64
	numstatBound                                                               int
	tipInventoryPacks                                                          int
	directTipReadBound                                                         time.Duration
	ghAssetScanBound                                                           time.Duration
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
	Masked    bool
}

func RefRecord(ref string) Record {
	return Record{Label: "the ref name", Text: ref}
}

func (g *Guard) rules(what string) (*RuleSet, error) {
	path := value(g.base(), RulesFileVar)
	if path == "" {
		return nil, nil
	}
	named := "the private-name rule file " + shownText(path) + ", which " + RulesFileVar + " names, "
	content, err := ReadRulesContent(path)
	if err != nil {
		return nil, &SetupFailure{What: what, Why: named + err.Error()}
	}
	rules, err := LoadRules(content)
	if err != nil {
		return nil, &SetupFailure{What: what, Why: named + "is no rule file the guard can run", Err: err}
	}
	return rules, nil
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
	if check.path != "" {
		if err := g.shared(ctx, what, child{
			argv:  modeArgv(check.path, "check-public-text", "-"),
			env:   check.env(),
			stdin: strings.NewReader(req.Text),
		}); err != nil {
			return err
		}
	}
	rules, err := g.rules(what)
	if err != nil {
		return err
	}
	if rules == nil {
		return nil
	}
	public, err := g.scanThrough(ctx, what, req.Repo)
	if err != nil {
		return err
	}
	if !public {
		return nil
	}
	title, body, _ := strings.Cut(req.Text, "\n")
	return rules.Check(ctx, what, Record{Label: "the title", Text: title}, Record{Label: "the body", Text: body})
}

func (g *Guard) scanThrough(ctx context.Context, what, slug string) (bool, error) {
	if slug == "" {
		return true, nil
	}
	if _, err := ghrepo.Parse("", slug); err != nil {
		return false, &SetupFailure{
			What: what,
			Why:  "the destination " + shownText(slug) + " is no repository GitHub serves, so no visibility can be read for it",
		}
	}
	visibility, err := g.Visibility(ctx, slug)
	switch {
	case errors.As(err, new(*notFoundError)):
		return false, &NotFound{What: what, Repo: shownText(slug)}
	case err != nil:
		return false, &SetupFailure{
			What: what,
			Why:  "the visibility of " + shownText(slug) + " could not be read",
			Err:  err,
		}
	}
	return visibility == Public, nil
}

func (g *Guard) possibleGitHubRequest() {
	if g.opts.OnPossibleGitHubRequest != nil {
		g.opts.OnPossibleGitHubRequest()
	}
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
