//go:build e2e

package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestAClosedChildThatIsATreeOfItsOwnMovedToInProgressKeepsItsParentLive(t *testing.T) {
	r := newClosedRootChildLive(t)
	r.arch = r.register(claim.RoleArchitect, "ses_architect")
	r.arch.ready()
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.imp.startTurn("")
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "done", Seq: r.seq})
	before := r.parentWork()
	if before.phase != phase.Implementing || before.slot < 0 || before.entry != parentWaitsEntry {
		t.Fatalf("the parent is not working in its slot on its implementer's entry %d: %+v", parentWaitsEntry, before)
	}
	var mark int64
	if err := r.st.Pool().QueryRow(t.Context(), "select coalesce(max(id), 0) from outbox_written").Scan(&mark); err != nil {
		t.Fatal(err)
	}
	moved := r.seq + 1
	r.board.feed(r.child, r.seq)
	r.board.place(r.child, "in_progress", r.key, false)
	r.board.sequence(r.child, "U", moved)
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "in_progress", Seq: moved})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Status != "done" || child.DispatchStatus != "done" || mirror.Status != "in_progress" || mirror.Seq != moved {
		t.Fatalf("the move-before-event ordering was not established: child %+v, mirror %+v", child, mirror)
	}
	if got := r.parentWork(); got != before {
		t.Fatalf("moving the closed child that is a tree of its own to in_progress interrupted its parent before the event: got %+v, want %+v", got, before)
	}
	r.noParentEffects(mark)
	r.board.startCountingReads()
	r.publishIssue(r.child, "in_progress", r.key, false)
	r.eventHandled("notifications.dispatch.issue." + r.child + ".issue.updated")
	events := "/api/v2/issues/" + r.child + "/events"
	if reads := r.board.stopCountingReads()[events]; reads == 0 {
		t.Fatalf("the daemon acknowledged the move's envelope without a read of %s: the issue worker did not take the event", events)
	}
	child, _ = r.childAndMirror(r.child)
	r.note("after the move's event: record phase %s, status %s, tree %s, in the workflow %t", child.Phase, child.Status, child.Tree, record.InWorkflow(*child))
	r.parentKeeps(before, mark, "moving the closed child that is a tree of its own to in_progress interrupted its parent after the event")
}

func newClosedRootChildLive(t *testing.T) *parentWaitsCloseLive {
	t.Helper()
	p := &parentWaitsLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/parent-waits.sh", parentWaitsBase, "the parent of a closed child that ran as a tree of its own")}
	p.child, p.childPR, p.seq = p.cfg.Project+"-2", p.number+1, 1
	p.serveGitHub(&liveGitHub{sha: parentWaitsHead})
	p.seed()
	ctx := context.Background()
	p.board.place(p.child, "done", p.key, false)
	p.write("the closed child that ran as a tree of its own", func(tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, p.records, record.Issue{
			Key: p.child, Repo: liveRepo, DefaultBranch: parentWaitsBase, GitHubRepo: liveRepo,
			Tree: p.child, Parent: record.ParentOf(p.key), Project: p.cfg.Project, Title: p.child,
			Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "V", LastDispatchSeq: 1,
		}, phase.Done)
		return err
	})
	p.note("seeded: %s done as the root of its own tree, under %s, done in Dispatch at sequence 1", p.child, p.key)
	r := &parentWaitsCloseLive{parentWaitsLive: p, closeBlocked: make(chan struct{}, 1), releaseClose: func() {}}
	r.appliers = make(chan func(context.Context, string, string, intake.Fact) (intake.Result, error), 1)
	recordOutboxWrites(t, r.st.Pool())
	r.tune = func(o *overrides) {
		o.controllerTicks = make(chan time.Time)
		o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			r.appliers <- apply
		}
	}
	r.boot(r.tune)
	r.apply = <-r.appliers
	return r
}

func (r *parentWaitsCloseLive) eventHandled(subject string) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 20*time.Second)
	defer cancel()
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatalf("read the notification stream: %v", err)
	}
	message, err := stream.GetLastMsgForSubject(ctx, subject)
	if err != nil {
		r.t.Fatalf("read the last envelope on %s: %v", subject, err)
	}
	name := "legion-go-" + r.cfg.Project + "-dispatch"
	var info *jetstream.ConsumerInfo
	if !testwait.Holds(20*time.Second, 100*time.Millisecond, func() bool {
		consumer, err := r.js.Consumer(ctx, "ENVOY_NOTIFICATIONS", name)
		if err != nil {
			return false
		}
		if info, err = consumer.Info(ctx); err != nil {
			return false
		}
		return info.AckFloor.Stream >= message.Sequence
	}) {
		r.t.Fatalf("the Dispatch consumer %s did not acknowledge stream message %d, the envelope on %s, within 20s: %+v",
			name, message.Sequence, subject, info)
	}
	r.note("the daemon's Dispatch consumer acknowledged stream message %d, the envelope on %s", message.Sequence, subject)
}

//nolint:paralleltest // this proof owns the stream and daemon log supplied by its runner.
func TestAnEqualSequenceTodoListingOfAClosedOwnTreeChildKeepsItsParentLive(t *testing.T) {
	r := newClosedRootChildLive(t)
	r.arch = r.register(claim.RoleArchitect, "ses_architect")
	r.arch.ready()
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.imp.startTurn("")
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "done", Seq: r.seq})
	before := r.parentWork()
	if before.phase != phase.Implementing || before.slot < 0 || before.entry != parentWaitsEntry {
		t.Fatalf("the parent is not working in its slot on its implementer's entry %d: %+v", parentWaitsEntry, before)
	}
	var mark int64
	if err := r.st.Pool().QueryRow(t.Context(), "select coalesce(max(id), 0) from outbox_written").Scan(&mark); err != nil {
		t.Fatal(err)
	}
	var owedPasses int
	r.restart(func() {
		r.write("the closed own-tree child whose last applied observation is still todo", func(tx pgx.Tx) error {
			child, err := r.records.Issue(context.Background(), tx, r.child)
			if err != nil {
				return err
			}
			if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.LastDispatchSeq != 1 {
				t.Fatalf("invalid closed own-tree fixture before boot: %+v", child)
			}
			child.DispatchStatus, child.HandedOver = "todo", true
			return recordtest.WriteIssue(context.Background(), tx, r.records, *child)
		})
		if err := r.st.Pool().QueryRow(t.Context(), "select count(*) from processed_events where source = $1", owedPassSource).Scan(&owedPasses); err != nil {
			t.Fatal(err)
		}
		r.board.place(r.child, "todo", r.key, true)
		r.board.listing()
		r.dispatchCaughtUp()
	})
	testwait.Eventually(t, "an owed admission pass of the new boot, which applies the retained todo listing of the child", func() bool {
		var passes int
		if err := r.st.Pool().QueryRow(t.Context(), "select count(*) from processed_events where source = $1", owedPassSource).Scan(&passes); err != nil {
			t.Fatal(err)
		}
		return passes > owedPasses
	})
	r.note("the new boot ran an owed admission pass, which applies the retained todo listing of %s, after its boot listing kept that listing for it", r.child)
	child, _ := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 || child.LastDispatchSeq != 1 {
		t.Fatalf("equal-sequence todo listing re-admitted the committed close of own-tree child %s: got %+v", r.child, child)
	}
	r.parentKeeps(before, mark, "equal-sequence todo listing of closed own-tree child interrupted the parent")
}
