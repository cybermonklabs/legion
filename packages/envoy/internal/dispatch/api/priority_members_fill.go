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
// of store.FillPriorityMembers or store.FillPriorityMembersFields, jittered so processes booting
// together do not retry in lockstep.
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
func RunPriorityMembersFill(ctx context.Context, database *store.Store) {
	runPriorityMembersFillOn(ctx, clock.Real(), database)
}

// RunPriorityMembersFieldsFill runs store.FillPriorityMembersFields at boot in the background, as
// RunPriorityMembersFill runs the fill of the membership and for its reasons, until the fill of the
// fields priority_members stores records itself done in `priority_members_fields_fill`
// (migration 20261205102002), its progress row is gone, or ctx ends.
func RunPriorityMembersFieldsFill(ctx context.Context, database *store.Store) {
	runPriorityMembersFieldsFillOn(ctx, clock.Real(), database)
}

// priorityMembersFillLoop is what the boot loop runs of one of the two fills of priority_members:
// the fill, the read of whether it is done, the sentinel its missing progress row answers, and
// the table that row is in, which its lines name.
type priorityMembersFillLoop struct {
	fill  func(context.Context) (int64, error)
	done  func(context.Context) (bool, error)
	gone  error
	table string
	name  string
}

// runPriorityMembersFillOn is RunPriorityMembersFill with its retry wait on c, so a test can
// advance a fake clock without waiting wall time; runPriorityMembersFieldsFillOn is
// RunPriorityMembersFieldsFill so.
func runPriorityMembersFillOn(ctx context.Context, c clock.Clock, database *store.Store) {
	runPriorityMembersFillLoop(ctx, c, priorityMembersFillLoop{
		fill: database.FillPriorityMembers, done: database.PriorityMembersFillDone,
		gone: store.ErrPriorityMembersProgressGone, table: "priority_members_fill", name: "priority_members fill",
	})
}

func runPriorityMembersFieldsFillOn(ctx context.Context, c clock.Clock, database *store.Store) {
	runPriorityMembersFillLoop(ctx, c, priorityMembersFillLoop{
		fill: database.FillPriorityMembersFields, done: database.PriorityMembersFieldsFillDone,
		gone: store.ErrPriorityMembersFieldsProgressGone, table: "priority_members_fields_fill", name: "priority_members fields fill",
	})
}

func runPriorityMembersFillLoop(ctx context.Context, c clock.Clock, loop priorityMembersFillLoop) {
	// gone answers whether err is the fill's progress row not being there to read, and writes the
	// line that says so when it is, as leasedFill.progressRowGone does for the leased fills.
	gone := func(err error) bool {
		if !errors.Is(err, loop.gone) {
			return false
		}
		slog.Error("dispatch: the "+loop.name+" has no progress row to record its place in, so this process will not try to fill again",
			"error", err, "table", loop.table)
		return true
	}
	for {
		issues, err := loop.fill(ctx)
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			return
		}
		if gone(err) {
			return
		}
		slog.Error("dispatch: the "+loop.name+" failed", "error", err, "issues", issues)
		if c.Sleep(ctx, duty.Jittered(priorityMembersFillRetry)) != nil {
			return
		}
		done, err := loop.done(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if gone(err) {
				return
			}
			slog.Error("dispatch: reading whether the "+loop.name+" is finished failed", "error", err)
			continue
		}
		if done {
			return
		}
	}
}
