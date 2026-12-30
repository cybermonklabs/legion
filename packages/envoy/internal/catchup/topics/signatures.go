// Package topics judges what a session may follow, by its rights and the list of private projects.
package topics

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// EveryTopic is what a program may follow.
const EveryTopic = "notifications.>"

// PrivateFor is how long one reading of the private projects may count.
const PrivateFor = 60 * time.Second

// Private holds the last reading of the private projects. It counts only on the connection that made it.
type Private struct{}

func NewPrivate(c clock.Clock) *Private {
	panic("signature only")
}

// List reads the private projects if the last reading is too old or of another connection. An unread list has the
// state visible.ListUnread, and one without its key synced visible.ListPartial.
func (p *Private) List(ctx context.Context, conn *nats.Conn, store *stores.Store) visible.PrivateList {
	panic("signature only")
}

// Rights is what the rights let a session get, in the form of the list rules.
func Rights(session string, scope native.CanonicalScope) mailrules.ListRights {
	panic("signature only")
}

// Judge returns one verdict for each topic of named, in their order. allowed holds the patterns of what the caller
// may follow. A topic that cannot be judged now has the verdict Later.
func Judge(session string, scope native.CanonicalScope, allowed []string, private visible.PrivateList, named []string) []mailrules.TopicVerdict {
	panic("signature only")
}
