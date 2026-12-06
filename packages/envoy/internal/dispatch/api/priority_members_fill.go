package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// priorityMembersFillRetry is how long a process waits before retrying after a transient failure
// of store.FillPriorityMembers, jittered so processes booting together do not retry in lockstep.
const priorityMembersFillRetry = 30 * time.Second

// RunPriorityMembersFill runs store.FillPriorityMembers at boot in the background until the fill
// records itself done, its progress row is gone, or ctx ends.
//
// Why it takes no lease and reserves no connection of store.LeasePoolSize: a session lease exists
// to keep a second process from walking the same range for hours behind the first (as the
// embeddings and search items fills do). Here, each batch is a short transaction on the shared
// pool that acquires the same advisory transaction lock the triggers take
// (`priority_members_lock()`, migration 20261203101732) and locks the singleton
// cursor row (`priority_members_fill for update`), holding no connection between batches. Two
// processes running at boot therefore serialize batch by batch, share the remaining cursor range
// without repeating work, and both exit as soon as `done` reads true.
//
// It is the server's own work, so it marks ctx as such (store.WithSystemWork): the request store's
// statements under it run on the system pool whatever context its caller hands it (plan D3), so
// the fill reads every issue and writes the whole projection as the owner.
func RunPriorityMembersFill(ctx context.Context, database *store.Store) {
	runPriorityMembersFillOn(store.WithSystemWork(ctx), clock.Real(), database)
}

// runPriorityMembersFillOn is RunPriorityMembersFill with its retry wait on c, so a test can
// advance a fake clock without waiting wall time.
func runPriorityMembersFillOn(ctx context.Context, c clock.Clock, database *store.Store) {
	// gone answers whether err is the fill's progress row not being there to read, and writes the
	// line that says so when it is, as leasedFill.progressRowGone does for the leased fills.
	gone := func(err error) bool {
		if !errors.Is(err, store.ErrPriorityMembersProgressGone) {
			return false
		}
		slog.Error("dispatch: the priority_members fill has no progress row to record its place in, so this process will not try to fill again",
			"error", err, "table", "priority_members_fill")
		return true
	}
	for {
		issues, err := database.FillPriorityMembers(ctx)
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			return
		}
		if gone(err) {
			return
		}
		slog.Error("dispatch: the priority_members fill failed", "error", err, "issues", issues)
		if c.Sleep(ctx, duty.Jittered(priorityMembersFillRetry)) != nil {
			return
		}
		done, err := database.PriorityMembersFillDone(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if gone(err) {
				return
			}
			slog.Error("dispatch: reading whether the priority_members fill is finished failed", "error", err)
			continue
		}
		if done {
			return
		}
	}
}
