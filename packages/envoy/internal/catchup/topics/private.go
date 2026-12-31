package topics

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/privatelist"
)

// Private keeps the list of private projects of each storage connection that it follows.
type Private struct {
	clock  clock.Clock
	logger *slog.Logger

	mu      sync.Mutex
	readers map[*nats.Conn]*privatelist.Reader
	said    string
}

// NewPrivate follows no connection yet. Where the stored header of synced or of a delete does not show that Dispatch wrote it,
// or nobody can read the value of a project, logger gets one line, and another only for another fault or after a whole list
// in between.
func NewPrivate(c clock.Clock, logger *slog.Logger) *Private {
	return &Private{clock: c, logger: logger, readers: map[*nats.Conn]*privatelist.Reader{}}
}

// Follow keeps the list that conn reads, as privatelist.Reader does, until stop is called. No call may go by that list
// after stop, so stop comes after the last call on conn.
func (p *Private) Follow(conn *nats.Conn) (stop func()) {
	reader := privatelist.New(conn, p.clock, p.ended, nil)
	p.mu.Lock()
	p.readers[conn] = reader
	p.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { reader.Run(ctx) })
	return func() {
		cancel()
		running.Wait()
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.readers, conn)
	}
}

// List returns the list of private projects that counts on conn at this moment, so a caller takes it after its last read
// of what it judges. It waits only while the first reading of a new connection is under way, and for at most half of the
// time that ctx has left: a store that does not answer holds up only what needs the list, and not the whole call. The list
// is unread for a connection that nobody follows.
func (p *Private) List(ctx context.Context, conn *nats.Conn) privatelist.List {
	p.mu.Lock()
	reader := p.readers[conn]
	p.mu.Unlock()
	if reader == nil {
		return privatelist.List{}
	}
	if deadline, limited := ctx.Deadline(); limited {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
		defer cancel()
	}
	return reader.Await(ctx)
}

func (p *Private) ended(err error) {
	if err != nil && !errors.Is(err, privatelist.ErrProvenance) && !errors.Is(err, privatelist.ErrUnknownValue) {
		return
	}
	why := ""
	if err != nil {
		why = err.Error()
	}
	p.mu.Lock()
	told := why == p.said
	p.said = why
	p.mu.Unlock()
	if !told && err != nil {
		p.logger.Warn("catch-up takes the list of private projects as unfinished, since one of its keys is not as Dispatch writes it: topics and mail that name a project wait until Dispatch has written the list", "error", err)
	}
}
