package calls

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Mail answers the call mail.
func (c *Calls) Mail(ctx context.Context, conn *nats.Conn, caller Caller, request native.SessionMailRequest) (native.SessionMailPage, error) {
	panic("signature only")
}

// replaced is one session of the caller's unfinished ones, as its last finished entry has it.
type replaced struct {
	Session string
	At      lists.Reading
	Entry   mailrules.ListEntry
	End     mailrules.ChainEnd
	Passed  bool
}

func (c *Calls) readReplaced(ctx context.Context, store *stores.Store, own lists.State, session string) (replaced, error) {
	panic("signature only")
}

func (r replaced) finished() bool { panic("signature only") }

// takenAt is the time at which the log took the first writing of entry.
func (c *Calls) takenAt(ctx context.Context, store *stores.Store, log stores.Identity, entry mailrules.ListEntry) (int64, error) {
	panic("signature only")
}

// finished gives those of names that stay in unfinished.
func finished(names []string, read []replaced) []string { panic("signature only") }
