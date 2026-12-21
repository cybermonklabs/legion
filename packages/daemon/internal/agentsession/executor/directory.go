package executor

import (
	"context"
	"errors"
	"net/http"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// Directory keeps an HTTP client per executor ID until the transport fails or the executor refuses its token.
type Directory struct {
	lookup func(context.Context, string) (sessionlog.Executor, error)
	http   *http.Client

	mu      sync.Mutex
	clients map[string]*keptClient
}

func NewDirectory(lookup func(context.Context, string) (sessionlog.Executor, error), hc *http.Client) *Directory {
	return &Directory{lookup: lookup, http: hc, clients: make(map[string]*keptClient)}
}

// Cached resolves id only if it has no kept client.
func (d *Directory) Cached(ctx context.Context, id string) (Commander, error) {
	return d.resolve(ctx, id, false)
}

// Current resolves id now, replacing the kept client if the registry changed its URL or token.
func (d *Directory) Current(ctx context.Context, id string) (Commander, error) {
	return d.resolve(ctx, id, true)
}

func (d *Directory) resolve(ctx context.Context, id string, current bool) (Commander, error) {
	for {
		d.mu.Lock()
		before := d.clients[id]
		d.mu.Unlock()
		if before != nil && !current {
			return before, nil
		}
		row, err := d.lookup(ctx, id)
		if err != nil && !errors.Is(err, sessionlog.ErrNoExecutor) {
			return nil, err
		}
		d.mu.Lock()
		if d.clients[id] != before {
			d.mu.Unlock()
			// Another lookup or command changed the entry while this lookup was in flight.
			continue
		}
		if err != nil {
			delete(d.clients, id)
			d.mu.Unlock()
			return nil, err
		}
		if before == nil || before.url != row.URL || before.token != row.Token {
			before = &keptClient{d: d, id: id, url: row.URL, token: row.Token, client: NewClient(row.URL, row.Token, d.http)}
			d.clients[id] = before
		}
		d.mu.Unlock()
		return before, nil
	}
}

type keptClient struct {
	d              *Directory
	id, url, token string
	client         *Client
}

func (c *keptClient) Run(ctx context.Context, r Run) error {
	return c.invalidate(c.client.Run(ctx, r))
}

func (c *keptClient) Kill(ctx context.Context, k Kill) error {
	return c.invalidate(c.client.Kill(ctx, k))
}

func (c *keptClient) Reconcile(ctx context.Context, r Reconcile) (Reconciliation, error) {
	out, err := c.client.Reconcile(ctx, r)
	return out, c.invalidate(err)
}

func (c *keptClient) invalidate(err error) error {
	if errors.Is(err, ErrUnreachable) || errors.Is(err, ErrUnauthorized) {
		c.d.mu.Lock()
		if c.d.clients[c.id] == c {
			delete(c.d.clients, c.id)
		}
		c.d.mu.Unlock()
	}
	return err
}
