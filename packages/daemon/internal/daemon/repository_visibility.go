package daemon

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/programbound"
)

var visibilityFetchBound = 20 * time.Second

func init() {
	programbound.Register(&visibilityFetchBound)
}

type projectVisibility struct {
	tokens    appauth.Tokens
	githubAPI string
	now       func() time.Time
	mu        sync.Mutex
	kept      map[string]visibilityRead
	pending   map[string]chan struct{}
}

type visibilityRead struct {
	visibility string
	readAt     time.Time
	err        error
}

func newProjectVisibility(tokens appauth.Tokens, githubAPI string, now func() time.Time) *projectVisibility {
	return &projectVisibility{tokens: tokens, githubAPI: githubAPI, now: now, kept: make(map[string]visibilityRead), pending: make(map[string]chan struct{})}
}

func (v *projectVisibility) read(ctx context.Context, repo ghrepo.Repository) (string, time.Time, error) {
	if err := ctx.Err(); err != nil {
		return "", time.Time{}, err
	}
	key := strings.ToLower(repo.String())
	for {
		v.mu.Lock()
		if entry, ok := v.kept[key]; ok {
			age := v.now().Sub(entry.readAt)
			ttl := time.Hour
			if entry.err != nil {
				ttl = 30 * time.Second
			} else if entry.visibility != string(leakguard.Public) {
				ttl = leakguard.PrivateVisibilityBound
			}
			if age >= 0 && age < ttl {
				v.mu.Unlock()
				return entry.visibility, entry.readAt, entry.err
			}
			delete(v.kept, key)
		}
		if pending := v.pending[key]; pending != nil {
			v.mu.Unlock()
			select {
			case <-pending:
				continue
			case <-ctx.Done():
				return "", time.Time{}, ctx.Err()
			}
		}
		pending := make(chan struct{})
		v.pending[key] = pending
		v.mu.Unlock()

		at := v.now()
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), programbound.Of(&visibilityFetchBound))
		visibility, err := v.fetch(fetchCtx, repo)
		cancel()
		v.mu.Lock()
		if err == nil {
			v.kept[key] = visibilityRead{visibility: visibility, readAt: at}
		} else {
			v.kept[key] = visibilityRead{readAt: v.now(), err: err}
		}
		delete(v.pending, key)
		close(pending)
		v.mu.Unlock()
		return visibility, at, err
	}
}

func (v *projectVisibility) fetch(ctx context.Context, repo ghrepo.Repository) (string, error) {
	if v.tokens == nil {
		return "", fmt.Errorf("GitHub credentials are unavailable")
	}
	ctx = githubrate.WithCaller(ctx, callerProjectVisibility)
	lease, err := v.tokens.ReadToken(ctx, appauth.Implement, repo.Owner())
	if err != nil {
		return "", err
	}
	var answer struct {
		Visibility string `json:"visibility"`
	}
	client := githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(v.githubAPI, repo)}
	if err := client.Get(ctx, "", &answer); err != nil {
		return "", err
	}
	switch answer.Visibility {
	case string(leakguard.Public), string(leakguard.Private), string(leakguard.Internal):
		return answer.Visibility, nil
	default:
		return "", fmt.Errorf("GitHub returned an invalid repository visibility")
	}
}
