package delivery

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func (r *WindowReconcile) Pass(ctx context.Context) error {
	_, err := r.sweep(ctx, true)
	return err
}

func (r *WindowReconcile) Repair(ctx context.Context) error {
	_, err := r.Sweep(ctx)
	return err
}

func (r *WindowReconcile) readDirect(ctx context.Context, repo windowRepo, numbers []int, cost *windowPassCost) error {
	return r.readDirectWithRepairs(ctx, repo, numbers, cost, nil)
}

func parkWindowEvent(ctx context.Context, pool *store.Pool, repo string, number int, reason string, cause error, move *windowBaseMoveOwed) (alreadyRecorded bool, err error) {
	return parkWindowEvents(ctx, pool, []string{repo}, number, reason, cause, move)
}

func readWindowOf(ctx context.Context, q store.Queryer, repo string) (WindowRead, error) {
	return readWindow(ctx, q, windowPullRequests, repo, false)
}
