package topics

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/privatelist"
	"github.com/sjawhar/envoy/internal/visible"
)

// Private keeps a list of private projects for each pair of storage connections that it follows. It reads that list on the
// connection to the log's servers, where it stands, and a loss of the other connection leaves it as it is.
type Private struct {
	logger *slog.Logger

	mu      sync.Mutex
	readers map[stores.Conns]*privatelist.Reader
	said    string
}

// NewPrivate follows no connection yet. Where synced or a delete is none that Dispatch writes, as privatelist.ErrProvenance
// says, logger gets one line, and another only for another fault or after a whole list in between.
func NewPrivate(logger *slog.Logger) *Private {
	return &Private{logger: logger, readers: map[stores.Conns]*privatelist.Reader{}}
}

// Follow keeps the list for conns, as privatelist.Reader does by c, until stop is called. No call may go by that list after
// stop, so stop comes after the last call on conns.
func (p *Private) Follow(conns stores.Conns, c clock.Clock) (stop func()) {
	reader := privatelist.New(conns.Log, c, p.ended, nil)
	p.mu.Lock()
	p.readers[conns] = reader
	p.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { reader.Run(ctx) })
	return func() {
		cancel()
		running.Wait()
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.readers, conns)
	}
}

// List returns the list of private projects that counts for conns at this moment, so a caller takes it after its last read
// of what it judges. It waits only while the first reading of a new connection is under way, and for at most half of the
// time that ctx has left: a store that does not answer holds up only what needs the list, and not the whole call. The list
// is unread for connections that nobody follows.
func (p *Private) List(ctx context.Context, conns stores.Conns) visible.PrivateList {
	list, _ := p.Await(ctx, conns)
	return list
}

// Await is List, and reports whether its time ended while that first reading was under way.
func (p *Private) Await(ctx context.Context, conns stores.Conns) (list visible.PrivateList, late bool) {
	p.mu.Lock()
	reader := p.readers[conns]
	p.mu.Unlock()
	if reader == nil {
		return visible.PrivateList{}, false
	}
	if deadline, limited := ctx.Deadline(); limited {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
		defer cancel()
	}
	list = reader.Await(ctx)
	return list, ctx.Err() != nil
}

func (p *Private) ended(err error) {
	if err != nil && !errors.Is(err, privatelist.ErrProvenance) {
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
