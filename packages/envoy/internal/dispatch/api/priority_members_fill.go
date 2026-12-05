package api

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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

// priorityMembersReread is how long a server keeps an answer that a fill of priority_members has
// not recorded itself done before it reads the fill's record again (priorityMembersFilled,
// priorityMembersFieldsFilled).
const priorityMembersReread = time.Second

// priorityMembersRead is what a server has read of one of the fills of priority_members
// (store.FillPriorityMembers, store.FillPriorityMembersFields): whether the fill's record reads
// done, which it keeps once read for the life of the process, since nothing sets a finished fill's
// record back; and the moment, on the server's clock in nanoseconds, before which it reads the
// record no more after it read it not done.
type priorityMembersRead struct {
	filled   atomic.Bool
	rereadAt atomic.Int64
}

// priorityMembersFilled answers whether readPriorities reads the stored membership: whether the
// fill of priority_members has recorded itself done (store.PriorityMembersFillDone) and the read is
// of the present. A read at a cut keeps the walk, since priority_members holds the membership now
// and no shadow gives it at a cut (asof). The server reads the fill's record once and keeps a true
// answer for the life of the process, so a filled deployment pays no read of it per request. A
// false answer it reads again at most once a priorityMembersReread, on the first request after
// that, so a process started before the fill finished turns to the stored membership within a
// second of the finish. A read of the record that fails answers false, since the walk answers right
// on any store, and the next read after priorityMembersReread tries again.
func (s *server) priorityMembersFilled(ctx context.Context) bool {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return false
	}
	return s.priorityFillRead(ctx, &s.priorityMembers, s.deps.Store.PriorityMembersFillDone,
		"dispatch: read whether the priority_members fill is finished; the priorities read walks the issues until a read answers")
}

// priorityMembersFieldsFilled answers whether readPriorities, where it reads the stored membership,
// reads the issue fields that priority_members stores too (priorityReadQuery,
// prioritySummaryQuery): whether the fill of those fields has recorded itself done
// (store.PriorityMembersFieldsFillDone). It reads and keeps the fill's record as
// priorityMembersFilled reads and keeps its own, so a process turns to the stored fields within a
// second of the fill's finish, and a read of the record that fails answers false, since the read
// that takes the fields from issues answers right before the fill and after it.
func (s *server) priorityMembersFieldsFilled(ctx context.Context) bool {
	return s.priorityFillRead(ctx, &s.priorityMembersFields, s.deps.Store.PriorityMembersFieldsFillDone,
		"dispatch: read whether the priority_members fields fill is finished; the priorities read takes the fields from issues until a read answers")
}

// priorityFillRead answers whether the fill whose record done reads has recorded itself done, as
// read keeps what this process has read of it (priorityMembersRead); failed is the line a failed
// read of the record writes.
func (s *server) priorityFillRead(ctx context.Context, read *priorityMembersRead, done func(context.Context) (bool, error), failed string) bool {
	if read.filled.Load() {
		return true
	}
	now := s.clock().Now().UnixNano()
	at := read.rereadAt.Load()
	if now < at || !read.rereadAt.CompareAndSwap(at, now+int64(priorityMembersReread)) {
		return false
	}
	finished, err := done(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn(failed, "error", err)
		}
		return false
	}
	if finished {
		read.filled.Store(true)
	}
	return finished
}
