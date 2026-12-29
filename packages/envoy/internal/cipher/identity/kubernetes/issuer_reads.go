package kubernetes

import (
	"context"
	"crypto"
	"errors"
	"log/slog"
	"sync/atomic"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

const (
	issuerBootMessage       = "broker: kubernetes issuer"
	issuerUnreadableMessage = "broker: kubernetes issuer cannot be read"
	issuerReadableMessage   = "broker: kubernetes issuer can be read again"
)

func issuerAttrs(issuer oidc.NamedIssuer) []any {
	if issuer.Name == "" {
		return []any{"url", redact.URL(issuer.URL)}
	}
	return []any{"name", issuer.Name, "url", redact.URL(issuer.URL)}
}

type issuerReads struct {
	set        *oidc.IssuerSet
	unreadable map[string]*atomic.Bool
}

func newIssuerReads(set *oidc.IssuerSet, issuers []oidc.NamedIssuer) *issuerReads {
	unreadable := make(map[string]*atomic.Bool, len(issuers))
	for _, issuer := range issuers {
		unreadable[issuer.URL] = new(atomic.Bool)
	}
	return &issuerReads{set: set, unreadable: unreadable}
}

func (r *issuerReads) boot(ctx context.Context) {
	for _, read := range r.set.Boot(ctx) {
		slog.Info(issuerBootMessage, append(issuerAttrs(read.Issuer), "read", read.Read)...)
		if !read.Read {
			r.unreadable[read.Issuer.URL].Store(true)
		}
	}
}

func (r *issuerReads) run(ctx context.Context) { r.set.Run(ctx, r.readable) }

func (r *issuerReads) keys(issuer oidc.NamedIssuer) identity.KeySource {
	return issuerKeys{reads: r, issuer: issuer}
}

type issuerKeys struct {
	reads  *issuerReads
	issuer oidc.NamedIssuer
}

func (k issuerKeys) Key(ctx context.Context, kid, alg string) (crypto.PublicKey, error) {
	key, err := k.reads.set.Key(ctx, k.issuer.URL, kid, alg)
	k.reads.note(ctx, k.issuer, err)
	return key, err
}

func (r *issuerReads) note(ctx context.Context, issuer oidc.NamedIssuer, err error) {
	unreadable := r.unreadable[issuer.URL]
	switch {
	case unreadable == nil || ctx.Err() != nil:
	case errors.Is(err, oidc.ErrIssuerUnavailable):
		if unreadable.CompareAndSwap(false, true) {
			slog.Warn(issuerUnreadableMessage, append(issuerAttrs(issuer), "error", err)...)
		}
	case err == nil:
		markReadable(issuer, unreadable)
	}
}

func (r *issuerReads) readable(issuer oidc.NamedIssuer) {
	if unreadable := r.unreadable[issuer.URL]; unreadable != nil {
		markReadable(issuer, unreadable)
	}
}

func markReadable(issuer oidc.NamedIssuer, unreadable *atomic.Bool) {
	if unreadable.CompareAndSwap(true, false) {
		slog.Info(issuerReadableMessage, issuerAttrs(issuer)...)
	}
}
