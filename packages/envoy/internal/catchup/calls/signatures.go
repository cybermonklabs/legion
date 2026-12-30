// Package calls answers what a session asks about its mail. It knows no subject, no login and no metric.
package calls

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The waits of an answer unavailable are drawn at random between Min and Max. The shorter ones are for a sign-in
// that waited behind others.
const (
	RetryMin       = 5 * time.Second
	RetryMax       = 30 * time.Second
	SignInRetryMin = 2 * time.Second
	SignInRetryMax = 10 * time.Second
)

// MoveUnknown is counted beside the cases of lists.
const MoveUnknown lists.Case = "move_unknown"

type Settings struct {
	Clock   clock.Clock
	Places  *stores.Places
	Keeper  *lists.Keeper
	Private *topics.Private
	// MayFollow holds the patterns of what a program may follow.
	MayFollow []string
	Found     func(c lists.Case, session string)
}

type Calls struct{}

func New(s Settings) *Calls {
	panic("signature only")
}

// Caller is a session whose stated rights fit the subject of its call.
type Caller struct {
	Session   string
	ContextID string
	Scope     native.CanonicalScope
}

// Refused is a refusal of the whole call that is no wait.
type Refused struct{ Code string }

func (e *Refused) Error() string {
	panic("signature only")
}

// List answers one request. writePresence stores the presence of a sign-in, and is called at most once, right before
// the first write that this request makes for its list.
func (c *Calls) List(ctx context.Context, conn *nats.Conn, caller Caller, request native.SessionListRequest, writePresence func(context.Context) error) (native.SessionListResult, error) {
	panic("signature only")
}

// MailStands answers the mail part of a heartbeat.
func (c *Calls) MailStands(ctx context.Context, conn *nats.Conn, session string) (native.HeartbeatMail, error) {
	panic("signature only")
}

// Wait is when the caller of a failed call may ask again, and whether the record has no room for a gap.
func Wait(err error) (after time.Duration, gapsFull bool) {
	panic("signature only")
}
