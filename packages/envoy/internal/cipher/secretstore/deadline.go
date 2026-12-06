package secretstore

import (
	"context"
	"strconv"
	"time"
)

// DefaultCallDeadline bounds each store call a secret form makes, and so how long a create holds
// the prompt or a signal waits on it, where the writer options set no CallDeadline, as main's do
// not. It is 60 s, Secret Manager's Go client's own default on each of those calls (CreateSecret,
// AddSecretVersion, ListSecretVersions and DeleteSecret: defaultCallOptions in
// cloud.google.com/go/secretmanager/apiv1), which that client applies only to a call whose context
// carries no deadline of its own. The AWS SDK puts none on a call - its defaults bound the dial, at
// 30 s, and the TLS handshake, at 10 s, not the wait for an answer - so AWS's one CreateSecret
// takes the same 60 s.
const DefaultCallDeadline = 60 * time.Second

// CallDeadline is the bound a writer puts on each store call it makes (WriterOptions.CallDeadline):
// DefaultCallDeadline where it is not positive. Tests shorten it.
type CallDeadline time.Duration

// length is d, or DefaultCallDeadline where d is not positive.
func (d CallDeadline) length() time.Duration {
	if d > 0 {
		return time.Duration(d)
	}
	return DefaultCallDeadline
}

// Bound is ctx bounded by d, for one store call.
func (d CallDeadline) Bound(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d.length())
}

// String is d as a line says it: whole seconds as such ("60s"), any other length as Go writes it.
func (d CallDeadline) String() string {
	if t := d.length(); t >= time.Second && t%time.Second == 0 {
		return strconv.FormatInt(int64(t/time.Second), 10) + "s"
	}
	return d.length().String()
}
