package kubernetes

import (
	"context"
	"crypto"
	"errors"
	"log/slog"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
)

// The lines issuerReads writes about an issuer: the boot's line of it, and the lines after it.
// Each line after the boot's says that the issuer was found other than its line before it said,
// so an issuer whose key set cannot be read for a day writes one line, not one for each token.
const (
	// issuerBootMessage is logged, at INFO, once for each issuer at boot, followed by name= (none
	// for one bare URL), url= and read=, whether the boot read the issuer's discovery document.
	issuerBootMessage = "broker: kubernetes issuer"
	// issuerUnreadableMessage is logged, at WARN, when a key of an issuer is answered
	// oidc.ErrIssuerUnavailable and the issuer's last line, if it has one, did not say that it
	// could not be read, followed by name= (none for one bare URL), url= and error=, which names
	// the discovery document or the key set that could not be read.
	issuerUnreadableMessage = "broker: kubernetes issuer cannot be read"
	// issuerReadableMessage is logged, at INFO, once when an issuer whose last line said that it
	// could not be read (the boot's, with read=false, or issuerUnreadableMessage) is found
	// readable, followed by name= and url=. Whichever finds it first writes the line: a key of the
	// issuer read for a token, as every verifier and the token exchange read them, or the
	// background read of an issuer the boot could not read.
	issuerReadableMessage = "broker: kubernetes issuer can be read again"
)

// issuerAttrs names an issuer on a log line: its name, which one bare BROKER_K8S_OIDC_ISSUER URL
// does not give it, and its URL.
func issuerAttrs(issuer oidc.NamedIssuer) []any {
	if issuer.Name == "" {
		return []any{"url", redact.URL(issuer.URL)}
	}
	return []any{"name", issuer.Name, "url", redact.URL(issuer.URL)}
}

// issuerReads is the provider's issuers as one oidc.IssuerSet reads them: once at boot, all at
// the same time (boot), then in the background each one the boot could not read (run), and for
// each key a token's check needs (keys). It logs each change of an issuer between read and not
// read once: issuerUnreadableMessage when a key of it is answered oidc.ErrIssuerUnavailable, and
// issuerReadableMessage when, after that or after a boot that could not read it, a key of it is
// read or the background read of it succeeds. Every route answers a token of such an issuer and
// logs nothing, and package oidc reads an issuer and logs nothing, since the Dispatch server and
// the Envoy listener read their issuers through it too; so these lines, with the boot's, are the
// log of an issuer the broker cannot read.
type issuerReads struct {
	set *oidc.IssuerSet
	// unreadable is, for the URL of each issuer of set, whether its last line said that it could
	// not be read: the boot's, with read=false, or issuerUnreadableMessage. Only newIssuerReads
	// writes the map, so a read takes no lock.
	unreadable map[string]*atomic.Bool
}

// newIssuerReads is set, whose issuers are issuers, logging their changes.
func newIssuerReads(set *oidc.IssuerSet, issuers []oidc.NamedIssuer) *issuerReads {
	unreadable := make(map[string]*atomic.Bool, len(issuers))
	for _, issuer := range issuers {
		unreadable[issuer.URL] = new(atomic.Bool)
	}
	return &issuerReads{set: set, unreadable: unreadable}
}

// boot tries each issuer of the set once, all at the same time (IssuerSet.Boot, each try bounded
// at 10 seconds), and logs a line for each, naming it and whether it was read. It marks each one it
// could not read as unreadable, so that a key of it answered oidc.ErrIssuerUnavailable writes
// nothing more, and the issuer's next line is the one issuerReadableMessage its recovery writes.
func (r *issuerReads) boot(ctx context.Context) {
	for _, read := range r.set.Boot(ctx) {
		slog.Info(issuerBootMessage, append(issuerAttrs(read.Issuer), "read", read.Read)...)
		if !read.Read {
			r.unreadable[read.Issuer.URL].Store(true)
		}
	}
}

// run reads in the background each issuer of the set that boot could not read (IssuerSet.Run),
// until each is read or ctx ends, and notes each read as a key of the issuer that is read notes it
// (readable).
func (r *issuerReads) run(ctx context.Context) { r.set.Run(ctx, r.readable) }

// keys is the key source of issuer, an issuer of the set: IssuerSet.Key, which reads that issuer
// through the set's own verifier of it, logging the change each read finds in the issuer (note).
func (r *issuerReads) keys(issuer oidc.NamedIssuer) identity.KeySource {
	return issuerKeys{reads: r, issuer: issuer}
}

// issuerKeys is issuerReads.keys' answer.
type issuerKeys struct {
	reads  *issuerReads
	issuer oidc.NamedIssuer
}

// Key is IssuerSet.Key for the issuer's URL, logging the change it finds in the issuer.
func (k issuerKeys) Key(ctx context.Context, kid, alg string) (crypto.PublicKey, error) {
	key, err := k.reads.set.Key(ctx, k.issuer.URL, kid, alg)
	k.reads.note(ctx, k.issuer, err)
	return key, err
}

// note logs the change err, an answer about a key of issuer, finds in issuer: the issuer cannot be
// read where err is oidc.ErrIssuerUnavailable, and can be read where err is nil. An issuer not of
// the set says nothing of an issuer, and neither does an answer whose caller's context ended, which
// a discovery read still in flight answers ErrIssuerUnavailable: neither logs.
func (r *issuerReads) note(ctx context.Context, issuer oidc.NamedIssuer, err error) {
	unreadable := r.unreadable[issuer.URL]
	switch {
	case unreadable == nil || ctx.Err() != nil:
	case errors.Is(err, oidc.ErrIssuerUnavailable):
		// Of the tokens a burst answers at once, one alone swaps false for true, so the burst
		// writes one line.
		if !unreadable.Swap(true) {
			slog.Warn(issuerUnreadableMessage, append(issuerAttrs(issuer), "error", err)...)
		}
	case err == nil:
		markReadable(issuer, unreadable)
	}
}

// readable notes that issuer, an issuer of the set, can be read (markReadable).
func (r *issuerReads) readable(issuer oidc.NamedIssuer) {
	if unreadable := r.unreadable[issuer.URL]; unreadable != nil {
		markReadable(issuer, unreadable)
	}
}

// markReadable notes that issuer, whose mark is unreadable, can be read: it clears the mark, and
// where the mark was set, logs issuerReadableMessage. Of the tokens of a burst, the exchange's key
// reads and the background read, which can find one recovery at once, one alone swaps true for
// false, so the recovery writes one line.
func markReadable(issuer oidc.NamedIssuer, unreadable *atomic.Bool) {
	// Loaded before it is swapped, so a key of an issuer that can be read writes nothing.
	if unreadable.Load() && unreadable.Swap(false) {
		slog.Info(issuerReadableMessage, issuerAttrs(issuer)...)
	}
}
