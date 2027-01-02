package searchkit

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/versions"
	"github.com/cybermonklabs/legion/dispatch/poolguard"
)

func (s *Server) searchRead(ctx context.Context, reads store.Queryer) (store.SearchRead, error) {
	if settled := s.SearchReadSettled.Load(); settled != nil {
		return *settled, nil
	}
	read, err := s.Deps.Store.SearchRead(ctx, reads)
	if err != nil {
		return store.SearchRead{}, err
	}
	if read.Missing == 0 {
		s.SearchReadSettled.Store(&read)
	}
	return read, nil
}

func (s *Server) DrainSearchItemsBeforeSearch(ctx context.Context) error {
	if s.Deps.SearchItemsWorkerRuns {
		return nil
	}
	worker, stop := searchItemsWorkerContext(ctx)
	defer stop()
	_, err := s.Deps.Store.DrainSearchItemsQueue(worker, versions.HeadForm)
	if ended := ctx.Err(); err != nil && ended != nil {
		return fmt.Errorf("%w: %v", ended, err)
	}
	return err
}

func searchItemsWorkerContext(ctx context.Context) (worker context.Context, stop context.CancelFunc) {
	worker, cancel := context.WithCancel(poolguard.WithTransactionTracking(context.Background()))
	unlink := context.AfterFunc(ctx, cancel)
	return worker, func() {
		unlink()
		cancel()
	}
}
