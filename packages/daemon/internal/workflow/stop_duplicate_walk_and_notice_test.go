package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const (
	stopProject     = "LEGION"
	stopProjectSlug = "legion"
	stopRoot        = "LEGION-208"
	stopDescendant  = "LEGION-300"
	stopRepo        = "sjawhar/legion"
	walkSeq         = 14
	noticeSeq       = 2
	resumeSeq       = 3
	laterNoticeSeq  = 4
	walkEvent       = 501
	noticeEvent     = 502
	resumeEvent     = 503
	freshReceipt    = 504
	rankEvent       = 505
	ownStopEvent    = 506
	laterEvent      = 507
)

// TestDuplicateWalkAndNotice takes one stop twice: R's backlog, which the daemon walks down to G,
// and G's own issue.stopped notice for the same stop. Each order, a replay after the intake
// restarts, and a readmission of G between the two must end G's work once, set stopped_by once,
// and leave a run started after the first stop running.
func TestDuplicateWalkAndNotice(t *testing.T) {
	for _, tc := range []struct {
		name        string
		noticeFirst bool
		replay      bool
		readmit     bool
	}{
		{name: "walk_then_notice"},
		{name: "notice_then_walk", noticeFirst: true},
		{name: "consumer_redelivery", noticeFirst: true, replay: true},
		{name: "readmit_after_walk", readmit: true},
		{name: "readmit_after_notice", noticeFirst: true, readmit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDuplicateStopRig(t, true)
			walk := intake.DispatchIssue{Key: stopRoot, Seq: walkSeq, Type: "issue.updated", Status: "backlog", StatusMoveSeq: walkSeq,
				TaskRootHistory: &intake.TaskRootHistoryRead{After: 1, Through: walkSeq},
				Title:           stopRoot, Rank: "A", ResolvedRepo: stopRepo, StatusChanged: true, HandedOver: true, PersonActor: "alice"}
			notice := r.stopNotice(noticeEvent, stopRoot)
			firstID, laterID := walkEvent, noticeEvent
			first, later := intake.Fact(walk), notice
			if tc.noticeFirst {
				firstID, laterID = noticeEvent, walkEvent
				first, later = notice, walk
			}

			r.deliver(firstID, first, false)
			r.admissionPass()
			firstFence := r.checkStop("first stop", stopRoot, true)

			if tc.readmit {
				if tc.noticeFirst {
					r.deliver(walkEvent, walk, false)
					r.admissionPass()
					r.checkDuplicate("backlog before readmission", firstFence)
				}
				r.drainEnds(0)
				r.checkReleases("original claim ended")
				r.readmit(noticeSeq)
				before := r.snapshot()
				var late intake.Result
				if tc.noticeFirst {
					r.restartIntake()
					r.deliver(noticeEvent, notice, true)
					r.checkSurvivor("same receipt", before)
					late = r.deliver(freshReceipt, r.stopNotice(freshReceipt, stopRoot), false)
				} else {
					late = r.deliver(noticeEvent, notice, false)
				}
				// The fence and the receipt's dedup would also keep G running; only this reading shows the
				// readmission refused the notice before either was consulted.
				if late.OutdatedBy != resumeSeq {
					t.Errorf("(a) the notice at %d after the readmission at %d was outdated by %d, want %d",
						noticeSeq, resumeSeq, late.OutdatedBy, resumeSeq)
				}
				r.admissionPass()
				if got := r.snapshot().fence; !maps.Equal(got, firstFence) {
					t.Errorf("(a) later notice changed the fence from %+v to %+v", firstFence, got)
				}
				r.drainEnds(before.lastEnd)
				r.checkSurvivor("later notice", before)
				r.checkReleases("later notice")
				return
			}

			r.deliver(laterID, later, false)
			r.admissionPass()
			r.checkDuplicate("second stop", firstFence)
			if tc.replay {
				r.restartIntake()
				r.deliver(noticeEvent, notice, true)
				r.checkDuplicate("replayed notice", firstFence)
				r.deliver(walkEvent, walk, true)
				r.checkDuplicate("replayed backlog", firstFence)
			}
			r.drainEnds(0)
			r.checkReleases("after draining end requests")
		})
	}
}

// TestALateNoticeCannotStopANewerRun is the receiver's ordering rule for issue.stopped, with R
// unrecorded and G a root of its own, so that no walk reaches G and each case holds G's notice
// alone. A readmission records the sequence of the status move that started G's newer run
// (ReadmittedSeq). A notice below that sequence was written before the move and must stop
// nothing; a notice above it is a later stop and must stop the new run. No other later event
// outdates a notice: a comment, a title change and a move that starts no run each leave the stop
// to apply.
func TestALateNoticeCannotStopANewerRun(t *testing.T) {
	ownBacklog := intake.DispatchIssue{Key: stopDescendant, Seq: 1, StatusMoveSeq: 1, Type: "issue.updated", Status: "backlog",
		Title: stopDescendant, Rank: "A", ResolvedRepo: stopRepo, StatusChanged: true, HandedOver: true, PersonActor: "alice"}
	// A status event that neither shows its own move nor carries a status-move sequence. The local
	// stop it takes knows no (by, seq), so it claims no issue_stops_seen row, and no fence stands
	// between the readmitted run and the late notice.
	unsequenced := ownBacklog
	unsequenced.StatusMoveSeq, unsequenced.StatusChanged = 0, false

	for _, tc := range []struct {
		name      string
		firstStop intake.DispatchIssue
	}{
		{name: "own_backlog_then_readmit", firstStop: ownBacklog},
		{name: "unsequenced_status_then_readmit", firstStop: unsequenced},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDuplicateStopRig(t, false)
			r.deliver(ownStopEvent, tc.firstStop, false)
			r.admissionPass()
			// An issue's own stop claims a fence row under its own key by design, so a replay of that
			// stop applies nothing; any other row would be a stop this test did not deliver.
			stopped := r.snapshot()
			_, own := stopped.fence[stopDescendant]
			if stopped.inWorkflow || stopped.flow != 0 || len(stopped.fence) > 1 || (len(stopped.fence) == 1 && !own) {
				t.Fatalf("premise: G's own status event did not stop it, with at most its own-key fence row: %+v", stopped)
			}
			r.drainEnds(0)
			r.checkReleases("G's own stop")
			r.readmit(tc.firstStop.Seq)
			before := r.snapshot()
			result := r.deliver(noticeEvent, r.stopNotice(noticeEvent, stopRoot), false)
			r.admissionPass()
			if result.OutdatedBy != resumeSeq {
				t.Errorf("the notice at %d after the readmission at %d was outdated by %d, want %d", noticeSeq, resumeSeq, result.OutdatedBy, resumeSeq)
			}
			r.drainEnds(before.lastEnd)
			r.checkSurvivor("late notice", before)
			r.checkReleases("late notice")
			got := maps.Clone(r.snapshot().fence)
			delete(got, stopDescendant) // G's own stop's row, written by design; any other row fails.
			if len(got) != 0 {
				t.Errorf("the late notice claimed the stop fence %+v, want no row but G's own: it applied nothing", r.snapshot().fence)
			}
		})
	}

	// The paired acceptances: each notice below must stop G once, as it did before the rule.
	for _, tc := range []struct {
		name   string
		before func(t *testing.T, r *duplicateStopRig)
	}{
		{name: "never_readmitted"},
		{name: "in_review_then_notice", before: func(t *testing.T, r *duplicateStopRig) {
			r.deliver(laterEvent, intake.DispatchIssue{Key: stopDescendant, Seq: resumeSeq, StatusMoveSeq: resumeSeq, Type: "issue.updated",
				Status: "in_review", Title: stopDescendant, Rank: "A", ResolvedRepo: stopRepo, StatusChanged: true, HandedOver: true,
				PersonActor: "alice"}, false)
		}},
		{name: "title_change_then_notice", before: func(t *testing.T, r *duplicateStopRig) {
			r.deliver(laterEvent, intake.DispatchIssue{Key: stopDescendant, Seq: resumeSeq, Type: "issue.updated", Status: "in_progress",
				Title: stopDescendant + " renamed", Rank: "A", ResolvedRepo: stopRepo, HandedOver: true}, false)
			if got := r.snapshot(); got.seq != resumeSeq {
				t.Fatalf("premise: the title change left G at sequence %d, want %d: it must be a later event G applied", got.seq, resumeSeq)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDuplicateStopRig(t, false)
			if tc.before != nil {
				tc.before(t, r)
				r.admissionPass()
			}
			if got := r.snapshot(); !got.inWorkflow || got.stoppedBy != "" || got.flow != r.originalFlow || got.readmittedSeq != 0 {
				t.Fatalf("premise: G must still run its first flow, never readmitted, before the notice: %+v", got)
			}
			result := r.deliver(noticeEvent, r.stopNotice(noticeEvent, stopRoot), false)
			r.admissionPass()
			if result.OutdatedBy != 0 {
				t.Errorf("the notice at %d was outdated by %d, want 0: G was never readmitted", noticeSeq, result.OutdatedBy)
			}
			r.checkStop("notice", stopRoot, true)
			r.drainEnds(0)
			r.checkReleases("notice")
		})
	}

	t.Run("later_stop_after_readmit", func(t *testing.T) {
		r := newDuplicateStopRig(t, false)
		r.deliver(ownStopEvent, ownBacklog, false)
		r.admissionPass()
		r.drainEnds(0)
		r.checkReleases("G's own stop")
		r.readmit(ownBacklog.Seq)
		before := r.snapshot()
		later := r.stopNoticeAt(noticeEvent, stopRoot, laterNoticeSeq)
		result := r.deliver(noticeEvent, later, false)
		r.admissionPass()
		if result.OutdatedBy != 0 {
			t.Errorf("the notice at %d after the readmission at %d was outdated by %d, want 0: it is a later stop", laterNoticeSeq, resumeSeq, result.OutdatedBy)
		}
		fence := r.checkStop("later notice", stopRoot, true)
		r.drainEnds(before.lastEnd)
		r.checkReleaseCounts("later notice", 1, 2, 1, 1)
		stopped := r.snapshot()
		r.deliver(noticeEvent, later, true)
		r.deliver(freshReceipt, r.stopNoticeAt(freshReceipt, stopRoot, laterNoticeSeq), false)
		r.admissionPass()
		r.drainEnds(stopped.lastEnd)
		if got := r.snapshot(); !maps.Equal(got.fence, fence) || got.lastEnd != stopped.lastEnd || got.stoppedBy != stopRoot {
			t.Errorf("a redelivered and a fresh receipt of the later stop changed G from %+v to %+v; want it stopped once", stopped, got)
		}
		r.checkReleaseCounts("redelivered later notice", 1, 2, 1, 1)
	})

	// The fresh receipt above arrives while G stands stopped by that stop. Here it arrives after a
	// further readmission at furtherSeq. The stop's fence row would also keep it from stopping G
	// again; the OutdatedBy reading shows the readmission refused it before the fence was read.
	t.Run("later_stop_then_a_further_readmission", func(t *testing.T) {
		const furtherSeq = laterNoticeSeq + 1
		r := newDuplicateStopRig(t, false)
		r.deliver(ownStopEvent, ownBacklog, false)
		r.admissionPass()
		r.drainEnds(0)
		r.checkReleases("G's own stop")
		r.readmit(ownBacklog.Seq)
		running := r.snapshot()
		r.deliver(noticeEvent, r.stopNoticeAt(noticeEvent, stopRoot, laterNoticeSeq), false)
		r.admissionPass()
		r.checkStop("later notice", stopRoot, true)
		r.drainEnds(running.lastEnd)
		before := r.readmitAt(laterEvent, laterEvent+10, furtherSeq, 2, laterNoticeSeq)
		result := r.deliver(freshReceipt, r.stopNoticeAt(freshReceipt, stopRoot, laterNoticeSeq), false)
		r.admissionPass()
		if result.OutdatedBy != furtherSeq {
			t.Errorf("a fresh receipt of the stop at %d after the further readmission at %d was outdated by %d, want %d",
				laterNoticeSeq, furtherSeq, result.OutdatedBy, furtherSeq)
		}
		r.drainEnds(before.lastEnd)
		r.checkSurvivor("fresh receipt after a further readmission", before)
	})
}

// TestAListingReadmissionOutdatesOnlyAStopBeforeTheReopeningMove covers the readmission a reconcile
// makes when the consumer missed the person's move of G back to todo at resumeSeq (m) and a later
// listing shows G at todo at listingSeq (L), after a rename. A notice at G's sequence s is outdated
// by the move that reopened G, not by the listing:
//   - m < s < L: Dispatch wrote the stop after G reopened, so it stops the new run. This needs E6's
//     listing readmission: the listing proves the move through TodoMoveSeq (intake.ReadmissionSeq),
//     and a listing that recorded its own sequence as ReadmittedSeq would take the stop at s for an
//     outdated one.
//   - s < m: Dispatch wrote the stop before G reopened, so it applies nothing (the control).
func TestAListingReadmissionOutdatesOnlyAStopBeforeTheReopeningMove(t *testing.T) {
	const listingSeq = laterNoticeSeq + 1
	ownBacklog := intake.DispatchIssue{Key: stopDescendant, Seq: 1, StatusMoveSeq: 1, Type: "issue.updated", Status: "backlog",
		Title: stopDescendant, Rank: "A", ResolvedRepo: stopRepo, StatusChanged: true, HandedOver: true, PersonActor: "alice"}
	for _, tc := range []struct {
		name     string
		event    int
		seq      int64
		wantStop bool
	}{
		{name: "stop_after_the_reopening_move_stops_the_new_run", event: laterEvent, seq: laterNoticeSeq, wantStop: true},
		{name: "stop_before_the_reopening_move_applies_nothing", event: noticeEvent, seq: noticeSeq},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDuplicateStopRig(t, false)
			r.deliver(ownStopEvent, ownBacklog, false)
			r.admissionPass()
			r.drainEnds(0)
			r.checkReleases("G's own stop")
			before := r.readmitFromListing(listingSeq, ownBacklog.Seq)
			result := r.deliver(tc.event, r.stopNoticeAt(tc.event, stopRoot, tc.seq), false)
			r.admissionPass()
			if !tc.wantStop {
				if result.OutdatedBy == 0 {
					t.Errorf("the notice at %d, before G's move back to todo at %d, was not outdated", tc.seq, resumeSeq)
				}
				r.drainEnds(before.lastEnd)
				r.checkSurvivor("notice before the reopening move", before)
				return
			}
			// Pinned here, in the arm that is red until E6's change, so a stamp between the move and
			// the stop (4 for a move at 3) cannot pass both arms.
			if before.readmittedSeq != resumeSeq {
				t.Errorf("the listing at %d readmitted G with readmitted_seq %d, "+
					"want the sequence of the move back to todo, %d", listingSeq, before.readmittedSeq, resumeSeq)
			}
			if result.OutdatedBy != 0 {
				t.Errorf("the notice at %d, after G's move back to todo at %d, "+
					"was outdated by %d; the listing at %d readmitted G with readmitted_seq %d, want the move's %d",
					tc.seq, resumeSeq, result.OutdatedBy, listingSeq, before.readmittedSeq, resumeSeq)
			}
			r.checkStop("notice after the reopening move", stopRoot, true)
		})
	}
}

// TestAStopWithNoSequenceStillStopsAReadmittedRun shows the readmission rule refuses only a stop it
// can order. A label removal seen through a listing, a stop G takes itself with no sequence to
// compare, stops the readmitted run as before; so does a notice with no sequence of G's own
// (settleStopReached's Seq == 0 branch). A status event with no move sequence of its own ends the
// readmitted run too, as G leaves the workflow at the parked status it carries, but it marks no stop:
// Dispatch stops work only at the move into a park, and this event shows no move.
func TestAStopWithNoSequenceStillStopsAReadmittedRun(t *testing.T) {
	ownBacklog := intake.DispatchIssue{Key: stopDescendant, Seq: 1, StatusMoveSeq: 1, Type: "issue.updated", Status: "backlog",
		Title: stopDescendant, Rank: "A", ResolvedRepo: stopRepo, StatusChanged: true, HandedOver: true, PersonActor: "alice"}
	for _, tc := range []struct {
		name     string
		unmarked bool
		stop     func(t *testing.T, r *duplicateStopRig)
	}{
		{name: "status_event_without_a_move_sequence", unmarked: true, stop: func(t *testing.T, r *duplicateStopRig) {
			r.deliver(laterEvent, intake.DispatchIssue{Key: stopDescendant, Seq: laterNoticeSeq, Type: "issue.updated", Status: "backlog",
				TaskRootHistory: &intake.TaskRootHistoryRead{After: resumeSeq, Through: laterNoticeSeq},
				Title:           stopDescendant, Rank: "B", ResolvedRepo: stopRepo, HandedOver: true, PersonActor: "alice"}, false)
		}},
		// Dispatch's wire always names G's sequence, so this fact is the decoded notice with Seq cleared.
		{name: "a_notice_with_no_sequence", stop: func(t *testing.T, r *duplicateStopRig) {
			notice, ok := r.stopNoticeAt(laterEvent, stopRoot, laterNoticeSeq).(intake.StopReached)
			if !ok {
				t.Fatal("the decoded notice is not an intake.StopReached")
			}
			notice.Seq = 0
			if result := r.deliver(laterEvent, notice, false); result.OutdatedBy != 0 {
				t.Errorf("the notice with no sequence was outdated by %d, want 0: it cannot be ordered against the readmission", result.OutdatedBy)
			}
		}},
		{name: "label_removal_seen_through_a_listing", stop: func(t *testing.T, r *duplicateStopRig) {
			admission, ok := r.handlers[2].(*admit.Admission)
			if !ok {
				t.Fatalf("the rig's third handler is %T, want *admit.Admission", r.handlers[2])
			}
			r.transact(func(ctx context.Context, tx pgx.Tx) error {
				stored, err := r.records.Issue(ctx, tx, stopDescendant)
				if err != nil || stored == nil {
					return fmt.Errorf("read G before the listing: %v %v", stored, err)
				}
				// As the daemon lists it (daemon/workflow.go listedWrite): no legion label, and the
				// newest status change in the event log, the person's move back to todo, as its move.
				// E6 3130c451: a listing proves its readmission only through TodoMoveSeq. This listing
				// re-admits nothing (no legion label), so the daemon fills no TodoMoveSeq.
				summary := intake.DispatchIssue{Key: stopDescendant, Title: stopDescendant, Rank: "B", ResolvedRepo: stopRepo,
					TaskRootHistory: &intake.TaskRootHistoryRead{After: stored.LastDispatchSeq, Through: laterNoticeSeq},
					Seq:             laterNoticeSeq, Status: stored.DispatchStatus, StatusMoveSeq: resumeSeq, PersonActor: "alice", Listed: true}
				_, err = admission.Reconcile(ctx, tx, []intake.DispatchIssue{summary}, intake.NoBarrier(), intake.DispatchConsumerPosition{})
				return err
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDuplicateStopRig(t, false)
			r.deliver(ownStopEvent, ownBacklog, false)
			r.admissionPass()
			r.drainEnds(0)
			r.checkReleases("G's own stop")
			r.readmit(ownBacklog.Seq)
			before := r.snapshot()
			tc.stop(t, r)
			r.admissionPass()
			r.drainEnds(before.lastEnd)
			got := r.snapshot()
			if got.inWorkflow || got.flow != 0 || got.generation != before.generation {
				t.Errorf("after the stop with no sequence, G stands %+v; want the readmitted generation %d out of the workflow with no open flow",
					got, before.generation)
			}
			if tc.unmarked && got.stoppedBy != "" {
				t.Errorf("after a status event that shows no move, G is stopped by %q; want no stop: the event carries the park, it does not make it",
					got.stoppedBy)
			}
		})
	}
}

type stopRepositories struct{}

func (stopRepositories) ResolveRepository(repo string) (workflow.Resolution, error) {
	return workflow.Resolution{Repo: repo, DefaultBranch: "main", GitHubRepo: repo}, nil
}

type duplicateStopRig struct {
	t            *testing.T
	store        *store.Store
	records      *record.Postgres
	handlers     []intake.Handler
	log          *slog.Logger
	now          time.Time
	pass         int
	originalFlow int64
	ancestor     bool
}

// newDuplicateStopRig seeds G running with an open flow, a working implementer, a slot and a
// binding. With ancestor, R is recorded too and G is its child, so R's backlog walks down to G.
// Without it, R is unrecorded and G is a root of its own, so nothing but G's own notice reaches G,
// as for a descendant in another project or beneath a row this daemon never recorded.
func newDuplicateStopRig(t *testing.T, ancestor bool) *duplicateStopRig {
	t.Helper()
	r := &duplicateStopRig{t: t, store: testpg.CloneStore(t, "duplicate_stop"), records: record.NewStore(),
		log: slog.New(slog.NewTextHandler(io.Discard, nil)), now: time.Now().UTC().Truncate(time.Microsecond), ancestor: ancestor}
	r.restartIntake()
	keys, lastSeq := []string{stopDescendant}, int64(0)
	if ancestor {
		keys, lastSeq = []string{stopRoot, stopDescendant}, 1
	}
	for index, key := range keys {
		issue := record.Issue{Key: key, Tree: key, Project: stopProject, Repo: stopRepo, GitHubRepo: stopRepo, DefaultBranch: "main",
			Title: key, Rank: string(rune('A' + index)), Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true,
			Generation: 1, LastDispatchSeq: lastSeq}
		if key == stopDescendant && ancestor {
			issue.Parent = record.ParentOf(stopRoot)
			issue.Ancestry = []string{stopRoot}
		}
		r.transact(func(ctx context.Context, tx pgx.Tx) error {
			seeded, err := recordtest.SeedAt(ctx, tx, r.records, issue, phase.Implementing)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`, stopProjectSlug, key); err != nil {
				return err
			}
			if err := r.records.OpenFlowRun(ctx, tx, seeded, r.now, "resume", false); err != nil {
				return err
			}
			if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: r.now}); err != nil {
				return err
			}
			if key != stopDescendant {
				return nil
			}
			return r.records.BindSlot(ctx, tx, key, record.SlotBinding{Tree: key, Generation: 1, Task: "change",
				PullRequest: 42, ReviewEntry: 1, Head: "1111111111111111111111111111111111111111", ApprovedAt: r.now})
		})
	}
	r.seedWorkingClaim(claim.RoleImplementer, 1, 0)
	r.watchReleases()
	before := r.snapshot()
	if !before.inWorkflow || before.stoppedBy != "" || len(before.fence) != 0 || before.flow == 0 ||
		!before.binding || !before.slot || before.implementer != supervise.StateWorking || before.lastEnd != 0 || before.readmittedSeq != 0 {
		t.Fatalf("premise: descendant starts running, never readmitted, with an open flow, working implementer, occupied slot and binding: %+v", before)
	}
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		root, err := r.records.Issue(ctx, tx, stopRoot)
		if err != nil {
			return err
		}
		issue, err := r.records.Issue(ctx, tx, stopDescendant)
		if err != nil {
			return err
		}
		if (root != nil) != ancestor || (issue.Parent != nil) != ancestor {
			return fmt.Errorf("premise: %s recorded %t and %s's parent %v; want both %t", stopRoot, root != nil, stopDescendant, issue.Parent, ancestor)
		}
		return nil
	})
	r.originalFlow = before.flow
	return r
}

func (r *duplicateStopRig) restartIntake() {
	engine := workflow.New(r.records, workflow.Config{Project: stopProject, Repositories: stopRepositories{},
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return r.now }}, r.log, workflowtest.Core)
	admission := admit.New(r.records, engine, 2, stopProject, r.log)
	admission.UseClock(func() time.Time { return r.now })
	r.handlers = []intake.Handler{blockers.NewMirror(r.records, stopProject), engine, admission}
}

func (r *duplicateStopRig) stopNotice(id int, by string) intake.Fact {
	r.t.Helper()
	return r.stopNoticeAt(id, by, noticeSeq)
}

// stopNoticeAt is the issue.stopped event Dispatch writes on G for the stop of by, at G's own
// sequence seq, decoded from its wire bytes as the consumer decodes it.
func (r *duplicateStopRig) stopNoticeAt(id int, by string, seq int64) intake.Fact {
	r.t.Helper()
	wire := fmt.Appendf(nil, `{"id":%d,"issue_key":%q,"seq":%d,"type":"issue.stopped","notify":true,
		"created_at":%q,"actor":{"kind":"user","id":"alice"},"payload":{"by":%q,"by_seq":%d,"cause":"backlog"}}`,
		id, stopDescendant, seq, r.now.Format(time.RFC3339Nano), by, walkSeq)
	fact, _, err := intake.DecodeDispatchEvent(stopProject, stopDescendant, wire)
	if _, ok := fact.(intake.StopReached); err != nil || !ok {
		r.t.Fatalf("decode stop notice: fact=%+v err=%v", fact, err)
	}
	return fact
}

func (r *duplicateStopRig) deliver(id int, fact intake.Fact, duplicate bool, before ...intake.Handler) intake.Result {
	r.t.Helper()
	r.now = r.now.Add(time.Second)
	result, err := intake.ApplyFact(r.t.Context(), r.store.Pool(), "dispatch", intake.DispatchEventID(int64(id)), fact, append(before, r.handlers...)...)
	if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate != duplicate {
		r.t.Fatalf("dispatch event %d (%T): duplicate=%t, outdatedBy=%d, refusal=%v, unspent=%t, err=%v; want duplicate=%t and no refusal",
			id, fact, result.Duplicate, result.OutdatedBy, result.Refusal, result.Unspent, err, duplicate)
	}
	r.t.Logf("dispatch event %d (%T): duplicate=%t outdatedBy=%d", id, fact, result.Duplicate, result.OutdatedBy)
	return result
}

func (r *duplicateStopRig) admissionPass() {
	r.t.Helper()
	r.pass++
	_, err := intake.ApplyFact(r.t.Context(), r.store.Pool(), "daemon", fmt.Sprintf("owed-pass-%d", r.pass), intake.OwedPass{Since: r.now}, r.handlers...)
	if err != nil {
		r.t.Fatalf("run admission pass: %v", err)
	}
}

func (r *duplicateStopRig) transact(fn func(context.Context, pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(r.t.Context(), r.store.Pool(), fn); err != nil {
		r.t.Fatal(err)
	}
}

func (r *duplicateStopRig) seedWorkingClaim(role claim.Role, generation uint64, startRow int64) {
	r.t.Helper()
	token, err := claim.NewToken(stopProjectSlug, stopDescendant, role)
	if err != nil {
		r.t.Fatal(err)
	}
	session := fmt.Sprintf("stop-session-%d", generation)
	_, err = r.store.PutClaim(r.t.Context(), supervise.Claim{Token: token, Project: stopProjectSlug, Tree: stopDescendant,
		Issue: stopDescendant, Role: role, Generation: generation, ServingGeneration: generation, State: supervise.StateWorking,
		Session: session, SessionFile: "/sessions/" + session + ".jsonl", LastStartRow: startRow})
	if err != nil {
		r.t.Fatalf("seed working %s: %v", role, err)
	}
}

func (r *duplicateStopRig) watchReleases() {
	r.t.Helper()
	_, err := r.store.Pool().Exec(r.t.Context(), `
		create table duplicate_stop_releases (issue text not null, kind text not null);
		create function count_duplicate_stop_release() returns trigger language plpgsql as $$
		begin
			case tg_table_name
			when 'issues' then insert into duplicate_stop_releases values (old.key, 'binding');
			when 'slots' then insert into duplicate_stop_releases values (old.issue, 'slot');
			when 'claims' then insert into duplicate_stop_releases values (old.issue, old.role);
			end case;
			return null;
		end $$;
		create trigger duplicate_stop_binding after update on issues for each row
			when (old.slot_binding_tree is not null and new.slot_binding_tree is null) execute function count_duplicate_stop_release();
		create trigger duplicate_stop_slot after delete on slots for each row execute function count_duplicate_stop_release();
		create trigger duplicate_stop_claim after update on claims for each row
			when (old.state = 'working' and new.state = 'queued') execute function count_duplicate_stop_release();`, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		r.t.Fatalf("install release counters: %v", err)
	}
}

type duplicateStopSnapshot struct {
	inWorkflow             bool
	stoppedBy              string
	generation             uint64
	seq                    int64
	readmittedSeq          int64
	fence                  map[string]record.StopSeen
	flow                   int64
	binding, slot          bool
	implementer, architect supervise.ClaimState
	lastEnd                int64
}

func (r *duplicateStopRig) snapshot() duplicateStopSnapshot {
	r.t.Helper()
	var got duplicateStopSnapshot
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, stopDescendant)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("no issue record for %s", stopDescendant)
		}
		got.inWorkflow, got.stoppedBy, got.generation, got.seq = record.InWorkflow(*issue), issue.StoppedBy, issue.Generation, issue.LastDispatchSeq
		got.readmittedSeq = issue.ReadmittedSeq
		got.binding = issue.SlotBinding != nil
		got.fence, err = r.records.StopsSeen(ctx, tx, stopDescendant)
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select exists (select from slots where issue = $1),
			coalesce((select id from flow_runs where issue = $1 and ended_at is null), 0),
			coalesce((select state from claims where issue = $1 and role = 'implementer'), ''),
			coalesce((select state from claims where issue = $1 and role = 'architect'), ''),
			coalesce((select max(id) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session'), 0)`,
			stopDescendant).Scan(&got.slot, &got.flow, &got.implementer, &got.architect, &got.lastEnd)
	})
	return got
}

func (r *duplicateStopRig) checkStop(stage, by string, wantFence bool) map[string]record.StopSeen {
	got := r.snapshot()
	r.t.Logf("%s: %+v", stage, got)
	if got.inWorkflow || got.flow != 0 || got.stoppedBy != by {
		r.t.Errorf("(a) %s: in workflow=%t, open flow=%d, stopped_by=%q; want stopped by %q", stage, got.inWorkflow, got.flow, got.stoppedBy, by)
	}
	seen, found := got.fence[by]
	others := len(got.fence)
	if _, own := got.fence[stopDescendant]; own && by != stopDescendant {
		others-- // G's own earlier stop's row, written by design; any other row still counts.
	}
	if wantFence && (others != 1 || !found || seen.BySeq != walkSeq) {
		r.t.Errorf("(a) %s: stop fence=%+v; want one row with by_key=%s and by_seq=%d", stage, got.fence, by, walkSeq)
	}
	return got.fence
}

func (r *duplicateStopRig) checkDuplicate(stage string, firstFence map[string]record.StopSeen) {
	if got := r.checkStop(stage, stopRoot, false); !maps.Equal(got, firstFence) {
		r.t.Errorf("(a) %s: stop fence changed from %+v to %+v", stage, firstFence, got)
	}
}

func (r *duplicateStopRig) checkReleases(stage string) {
	got := r.snapshot()
	r.checkReleaseCounts(stage, 1, 1, 1, 0)
	if got.binding || (got.slot && got.generation == 1) || got.implementer != supervise.StateQueued {
		r.t.Errorf("(b) %s: binding=%t slot=%t generation=%d implementer=%s; want original binding and slot gone and any ended claim queued",
			stage, got.binding, got.slot, got.generation, got.implementer)
	}
}

// checkReleaseCounts reads the persisted releases of G since the rig started: bindings cleared,
// slots deleted, and claims moved from working to queued, per role.
func (r *duplicateStopRig) checkReleaseCounts(stage string, bindings, slots, implementers, architects int) {
	r.t.Helper()
	var gotBindings, gotSlots, gotImplementers, gotArchitects int
	err := r.store.Pool().QueryRow(r.t.Context(), `select count(*) filter (where kind = 'binding'), count(*) filter (where kind = 'slot'),
		count(*) filter (where kind = 'implementer'), count(*) filter (where kind = 'architect')
		from duplicate_stop_releases where issue = $1`, stopDescendant).Scan(&gotBindings, &gotSlots, &gotImplementers, &gotArchitects)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Logf("%s: persisted releases binding=%d slot=%d implementer=%d architect=%d", stage, gotBindings, gotSlots, gotImplementers, gotArchitects)
	if gotBindings != bindings || gotSlots != slots || gotImplementers != implementers || gotArchitects != architects {
		r.t.Errorf("(b) %s: persisted releases binding=%d slot=%d implementer=%d architect=%d; want %d, %d, %d, %d",
			stage, gotBindings, gotSlots, gotImplementers, gotArchitects, bindings, slots, implementers, architects)
	}
}

type stopHistory struct {
	records record.Store
	seq     int64
}

func (history stopHistory) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	move := fact.(intake.DispatchIssue)
	issue, err := history.records.Issue(ctx, tx, move.Key)
	if err != nil || issue == nil || issue.StoppedBy == "" || !workflow.TodoMoveClearsStop(*issue, move) {
		return intake.Result{}, err
	}
	if _, err := history.records.HoldStopSeq(ctx, tx, issue.Key, issue.StoppedBy, history.seq); err != nil {
		return intake.Result{}, err
	}
	issue.StopSeq = max(issue.StopSeq, history.seq)
	if !issue.TodoClearsHold(move.Seq) {
		return intake.Result{}, nil
	}
	_, err = history.records.ResumeStopped(ctx, tx, issue.Key)
	return intake.Result{}, err
}

func (r *duplicateStopRig) readmit(stoppedAt int64) {
	r.t.Helper()
	r.readmitAt(resumeEvent, rankEvent, resumeSeq, 1, stoppedAt)
}

// readmitAt delivers a person's move of G back to todo at G's sequence seq as Dispatch event id,
// ranks G with rank event rankID at revision, and checks G back in the workflow one generation on,
// readmitted at seq, before starting its architect.
func (r *duplicateStopRig) readmitAt(id, rankID int, seq, revision, stoppedAt int64) duplicateStopSnapshot {
	r.t.Helper()
	previous := r.snapshot()
	todo := intake.DispatchIssue{Key: stopDescendant, Title: stopDescendant, Rank: "B", ResolvedRepo: stopRepo,
		Seq: seq, Type: "issue.updated", Status: "todo", StatusMoveSeq: seq, TodoMoveSeq: seq, HandedOver: true, StatusChanged: true, PersonActor: "alice",
		TaskRootHistory: &intake.TaskRootHistoryRead{After: previous.seq, Through: seq}}
	if r.ancestor {
		todo.Parent = stopRoot
	}
	r.deliver(id, todo, false, stopHistory{r.records, stoppedAt})
	r.deliver(rankID, intake.RankOrder{Project: stopProject, Seq: revision, Revision: revision, Keys: []string{stopDescendant}}, false)
	r.admissionPass()
	got := r.snapshot()
	want := previous.generation + 1
	if !got.inWorkflow || got.generation != want || got.seq != seq || got.flow == 0 || got.flow == r.originalFlow || got.stoppedBy != "" ||
		got.readmittedSeq != seq {
		r.t.Fatalf("(c) after authorized todo: %+v; want generation %d back in the workflow at sequence %d, readmitted at %d, with a new flow and no stopped_by",
			got, want, seq, seq)
	}
	return r.startReadmittedRun()
}

// readmitFromListing readmits G as a reconcile does when the consumer missed the person's move of G
// back to todo at resumeSeq: the listing shows G at todo, renamed, with listed as its newest
// sequence. The listing itself carries no status-move sequence; the daemon adds the newest status
// change it reads from the event log (daemon/workflow.go listedWrite), the person's move, so the
// summary carries StatusMoveSeq resumeSeq and the person as its actor, and the move is not delivered.
func (r *duplicateStopRig) readmitFromListing(listed, stoppedAt int64) duplicateStopSnapshot {
	r.t.Helper()
	admission, ok := r.handlers[2].(*admit.Admission)
	if !ok {
		r.t.Fatalf("the rig's third handler is %T, want *admit.Admission", r.handlers[2])
	}
	// E6 3130c451: a listing proves its readmission only through TodoMoveSeq.
	summary := intake.DispatchIssue{Key: stopDescendant, Title: stopDescendant + " renamed", Rank: "B", ResolvedRepo: stopRepo,
		Seq: listed, Status: "todo", HandedOver: true, StatusMoveSeq: resumeSeq, PersonActor: "alice", Listed: true, TodoMoveSeq: resumeSeq}
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		move := intake.DispatchIssue{Key: summary.Key, Seq: summary.TodoMoveSeq, Status: "todo", PersonActor: summary.PersonActor, StatusChanged: true}
		if _, err := (stopHistory{r.records, stoppedAt}).Apply(ctx, tx, move); err != nil {
			return err
		}
		_, err := admission.Reconcile(ctx, tx, []intake.DispatchIssue{summary}, intake.NoBarrier(), intake.DispatchConsumerPosition{})
		return err
	})
	r.deliver(rankEvent, intake.RankOrder{Project: stopProject, Seq: 1, Revision: 1, Keys: []string{stopDescendant}}, false)
	r.admissionPass()
	got := r.snapshot()
	if !got.inWorkflow || got.generation != 2 || got.flow == 0 || got.flow == r.originalFlow || got.stoppedBy != "" {
		r.t.Fatalf("premise: the listing at %d did not readmit G: %+v; want generation 2 back in the workflow with a new flow. "+
			"A listing readmission that proves the move back to todo (at %d) from the event log needs that read in this rig",
			listed, got, resumeSeq)
	}
	r.t.Logf("G readmitted from the listing at %d records readmitted_seq %d; the move back to todo is at %d", listed, got.readmittedSeq, resumeSeq)
	return r.startReadmittedRun()
}

// startReadmittedRun starts the architect of G's readmitted generation, as the supervisor would.
func (r *duplicateStopRig) startReadmittedRun() duplicateStopSnapshot {
	r.t.Helper()
	got := r.snapshot()
	var startRow int64
	err := r.store.Pool().QueryRow(r.t.Context(), `select id from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect' and payload->>'generation' = $2
		order by id desc limit 1`, stopDescendant, fmt.Sprint(got.generation)).Scan(&startRow)
	if err != nil {
		r.t.Fatalf("read the architect start of readmitted generation %d: %v", got.generation, err)
	}
	r.seedWorkingClaim(claim.RoleArchitect, got.generation, startRow)
	running := r.snapshot()
	if running.architect != supervise.StateWorking {
		r.t.Fatalf("new architect claim: state=%q; want working", running.architect)
	}
	r.t.Logf("after readmission and claim start: %+v", running)
	return running
}

func (r *duplicateStopRig) checkSurvivor(stage string, before duplicateStopSnapshot) {
	got := r.snapshot()
	r.t.Logf("%s: %+v", stage, got)
	if !got.inWorkflow || got.generation != before.generation || got.flow != before.flow || got.stoppedBy != "" ||
		got.architect != supervise.StateWorking || got.lastEnd > before.lastEnd {
		r.t.Errorf("(c) %s: flow %d became %d, generation %d became %d, in workflow=%t, stopped_by=%q, architect claim=%q, last end request %d became %d; want the resumed run and working claim unchanged",
			stage, before.flow, got.flow, before.generation, got.generation, got.inWorkflow, got.stoppedBy, got.architect, before.lastEnd, got.lastEnd)
	}
}

func (r *duplicateStopRig) drainEnds(after int64) {
	r.t.Helper()
	ctx := r.t.Context()
	rows, err := r.store.Pool().Query(ctx, `select id, payload from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'end_session' and id > $2 order by id`, stopDescendant, after)
	if err != nil {
		r.t.Fatal(err)
	}
	type queuedEnd struct {
		ID      int64
		Payload json.RawMessage
	}
	ends, err := pgx.CollectRows(rows, pgx.RowToStructByPos[queuedEnd])
	if err != nil {
		r.t.Fatal(err)
	}
	counts := map[claim.Role]int{}
	for _, end := range ends {
		var request record.SuperviseRequest
		if err := json.Unmarshal(end.Payload, &request); err != nil {
			r.t.Fatal(err)
		}
		counts[request.Role]++
		token, err := request.ClaimOf(stopProjectSlug, stopDescendant)
		if err != nil {
			r.t.Fatal(err)
		}
		c, found, err := r.store.ReadClaim(ctx, token)
		if err != nil {
			r.t.Fatalf("read queued end's claim %s: %v", token, err)
		}
		if !found || c.RunsNothing() || !workflow.StopActs(end.ID, request, c.LastStartRow, nil) {
			continue
		}
		machine, err := supervise.NewMachine(ctx, supervise.Deps{Runtime: fake.NewRuntime(), Conns: fake.NewConns(), Store: r.store,
			Clock: supervise.RealClock{}, Log: r.log, Limits: supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
			Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
			PluginContract: 1}, c)
		if err != nil {
			r.t.Fatal(err)
		}
		if err := machine.Handle(ctx, supervise.RequestEnd{Claim: token, Reason: request.Reason, CutsTurn: request.CutsTurn}); err != nil {
			r.t.Fatalf("apply end request %d to %s: %v", end.ID, token, err)
		}
		machine.Wait()
	}
	r.t.Logf("end_session requests per role after row %d: %v", after, counts)
}
