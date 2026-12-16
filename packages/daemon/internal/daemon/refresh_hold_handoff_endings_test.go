package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// heldCopyEnding is one place where the delivery of a held role's telling to its owner ends
// undelivered: the tree it is in (lingers), the architects' claims, the telling (of role on issue
// in ph, as the teller queues it, then as asTold makes it), what the listener answers before the
// run (answer), how the row is driven to its ending (run, which by default runs it once with its
// finish lost and then drains the outbox), how many times the owner was told before that ending
// (told), and whether no architect will hold the owner's role there (diskToo), which hands a
// notice of the issue pod's disk over as well.
type heldCopyEnding struct {
	name    string
	lingers bool
	claims  func(r *heldCopyRig) []supervise.Claim
	issue   string
	role    claim.Role
	ph      phase.Phase
	asTold  func(record.Notice) record.Notice
	answer  func(r *heldCopyRig)
	run     func(r *heldCopyRig, row record.OutboxRow, told record.Notice)
	told    int
	diskToo bool
}

// rootWorking is the architect of the tree's root, working on its session; rootRefusing is the
// listener answering every publish to that architect's topic with err, and rootUnheld its answer
// that no live session holds that topic.
func rootWorking(r *heldCopyRig) []supervise.Claim {
	return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateWorking, "")}
}

func rootRefusing(err error) func(r *heldCopyRig) {
	return func(r *heldCopyRig) { r.listener.refuse(architectTopic(r.t, "LEGION-1"), err) }
}

func rootUnheld(r *heldCopyRig) {
	topic := architectTopic(r.t, "LEGION-1")
	r.listener.refuse(topic, heldCopyNoHolder(topic))
}

// heldCopyEndings is each undelivered ending: an owner walk that reaches the architect a finished
// tree suspended, a root architect that will not hold its role again, no architect for the issue,
// and each failure ending of the shared delivery: a holder that does not take the delivery mode, a
// forward the listener's NATS grant denies, copies spent, a message the listener refuses (to the
// owner's topic alone) and the finished-tree check at a re-hold.
func heldCopyEndings() []heldCopyEnding {
	return []heldCopyEnding{
		{name: "L4f an owner the finished tree suspended", lingers: true, issue: "LEGION-1", role: claim.RoleTester, ph: phase.Verifying,
			claims: func(r *heldCopyRig) []supervise.Claim {
				return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByDaemon)}
			}, answer: rootUnheld, diskToo: true},
		{name: "L4g a root architect that failed", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing,
			claims: func(r *heldCopyRig) []supervise.Claim {
				return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateFailed, "")}
			}, answer: rootUnheld, diskToo: true},
		{name: "L4g a root architect that retired", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing,
			claims: func(r *heldCopyRig) []supervise.Claim {
				return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateRetired, "")}
			}, answer: rootUnheld, diskToo: true},
		{name: "L4h no architect for the issue", issue: "LEGION-9", role: claim.RoleImplementer, ph: phase.Implementing},
		{name: "L4i a holder that does not take the delivery mode", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing,
			claims: rootWorking, answer: rootRefusing(notify.ErrRefusedByHolder{Holder: "ses_architect_legion-1"})},
		{name: "L4i a forward the listener's NATS grant denies", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing,
			claims: rootWorking, answer: rootRefusing(notify.ErrPublishDenied{
				Message: "envoy: the message bus denied the publish under this listener's own permissions: Permissions Violation for Publish"})},
		{name: "L4i copies spent", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing, claims: rootWorking,
			asTold: func(notice record.Notice) record.Notice {
				notice.Resends, notice.ResendOf = len(noticeReholdDelays), 77
				return notice
			},
			answer: rootRefusing(notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_architect_legion-1"})},
		{name: "L4i a message the listener refuses", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing,
			claims: rootWorking, answer: rootRefusing(notify.ErrMessageRefused{Status: 413, Message: "nats: maximum payload exceeded"})},
		{name: "L4i the finished-tree check at a re-hold", lingers: true, issue: "LEGION-1", role: claim.RoleTester, ph: phase.Verifying,
			claims: rootWorking, told: 1, diskToo: true,
			run: func(r *heldCopyRig, row record.OutboxRow, told record.Notice) {
				r.drain(1)
				r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByDaemon)})
				for _, event := range []string{"evt-failed", "evt-failed-again"} {
					report := laneReport{event, "delivery_failed", architectTopic(r.t, "LEGION-1"), noticeSummary(told.Kind, row.Issue), told,
						record.OutboxKey(row.ID), "ses_architect_legion-1"}
					if err := r.runner.rehold(r.ctx, report.envelope(r.t)); err != nil {
						r.t.Fatalf("rehold the notice on report %s: %v", event, err)
					}
				}
				r.drain(2)
			}},
	}
}

// endAt builds tc's tree, claims and listener on the rig, queues told on tc's issue and drives
// its row to tc's ending.
func (r *heldCopyRig) endAt(tc heldCopyEnding, told record.Notice) {
	r.t.Helper()
	if tc.claims != nil {
		r.withClaims(tc.claims(r))
	}
	if tc.answer != nil {
		tc.answer(r)
	}
	if tc.asTold != nil {
		told = tc.asTold(told)
	}
	row := r.queue(tc.issue, told)
	if tc.run != nil {
		tc.run(r, row, told)
		return
	}
	r.runLost(row)
	r.drain(3)
}

// Wherever the delivery of a held role's refresh-held telling to its owner ends undelivered
// (heldCopyEndings), the telling reaches the controller's role topic as a refresh-held controller
// notice, once, with the telling's own fields, and the owner's row ends after it; in the
// refused-message row the listener refuses the owner's message alone, and the controller's copy
// reaches the controller once. Each row runs with a registered, live controller, under
// `controller: operator` and under `controller: daemon`, and no refresh-held-alert is queued. A run
// whose finish was lost runs the ending twice, and the controller is still told once.
func TestAHeldRefreshTellsItsOwnerThroughTheControllerWhereItsDeliveryEndsUndelivered(t *testing.T) {
	t.Parallel()
	for _, tc := range heldCopyEndings() {
		for _, launched := range []bool{false, true} {
			name := tc.name + ", controller: operator"
			if launched {
				name = tc.name + ", controller: daemon"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newHeldCopyRig(t, heldCopyOptions{lingers: tc.lingers, launched: launched})
				sentences := heldCopySentences(tc.role, tc.issue, "outbox:41")
				told := heldCopyTelling(tc.role, tc.issue, tc.ph, "outbox:41")
				r.endAt(tc, told)

				copies := r.copiesTaken()
				if len(copies) != 1 {
					t.Fatalf("the controller's role topic took %d copies of the telling, want one", len(copies))
				}
				wantHeldCopy(t, copies[0], told, sentences)
				if attempts := r.listener.attemptsOf(controllerRoleTopic); attempts != 1 {
					t.Errorf("%d publishes to the controller's role topic, want the one that took the copy", attempts)
				}
				if left := r.tellings(); len(left) != 0 {
					t.Errorf("the owner's telling rows %v are still queued, want the row ended after the hand-off", left)
				}
				if left := r.copies(); len(left) != 0 {
					t.Errorf("the controller's copy rows %v are still queued, want them published", left)
				}
				owner := 0
				for _, issue := range []string{"LEGION-1", "LEGION-2", "LEGION-3"} {
					owner += len(r.listener.taken(architectTopic(t, issue), record.RefreshHeldNotice))
				}
				if owner != tc.told {
					t.Errorf("architects were told %d times, want %d", owner, tc.told)
				}
				r.wantNoAlert()

				r.drain(2)
				if copies := r.copiesTaken(); len(copies) != 1 {
					t.Errorf("the controller's role topic took %d copies after later runs, want still one", len(copies))
				}
			})
		}
	}
}

// The kind gate of the hand-off: a notice of an issue pod's disk is handed to the controller where
// no architect will hold the owner's role again (a finished tree's suspended architect, a root
// architect that will not hold its role again and the finished-tree check at a re-hold), and at
// none of the endings that hand over the telling of a held refresh alone, where it ends with
// nobody told.
func TestADiskNoticeIsHandedToTheControllerOnlyWhereNoArchitectWillHoldTheRole(t *testing.T) {
	t.Parallel()
	for _, tc := range heldCopyEndings() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldCopyRig(t, heldCopyOptions{lingers: tc.lingers})
			kept := record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect,
				Reason: "The daemon did not delete the pod of " + tc.issue + " (pod pod-a)."}
			r.endAt(tc, kept)
			want := 0
			if tc.diskToo {
				want = 1
			}
			taken := r.listener.taken(controllerRoleTopic, record.WorkspaceKeptNotice)
			if len(taken) != want {
				t.Fatalf("the controller's role topic took %d copies of the workspace-kept notice, want %d", len(taken), want)
			}
			if want == 1 && taken[0].Reason != kept.Reason {
				t.Errorf("the controller's copy says %q, want the notice's words %q", taken[0].Reason, kept.Reason)
			}
		})
	}
}

// A held worker of a child whose own architect failed is told by the architect above
// that child, which the owner walk reaches past the failed one, and the controller is told
// nothing: the delivery ends delivered.
func TestAHeldRefreshTellsItsOwnerAboveAChildArchitectThatFailed(t *testing.T) {
	t.Parallel()
	r := newHeldCopyRig(t, heldCopyOptions{})
	r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateWorking, ""), r.architectOf("LEGION-2", supervise.StateFailed, "")})
	child := architectTopic(t, "LEGION-2")
	r.listener.refuse(child, heldCopyNoHolder(child))
	told := heldCopyTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
	r.queue("LEGION-2", told)
	r.drain(3)

	root := r.listener.taken(architectTopic(t, "LEGION-1"), record.RefreshHeldNotice)
	if len(root) != 1 || root[0].Reason != told.Reason {
		t.Fatalf("LEGION-1's architect took %v, want the telling once", root)
	}
	if attempts := r.listener.attemptsOf(child); attempts != 0 {
		t.Errorf("%d publishes to the failed child architect's topic, want none: the walk passes over it", attempts)
	}
	if copies, taken := r.copies(), r.copiesTaken(); len(copies) != 0 || len(taken) != 0 {
		t.Errorf("controller copy rows %v and copies taken %v, want none: the telling reached an architect", copies, taken)
	}
	if left := r.tellings(); len(left) != 0 {
		t.Errorf("the telling rows %v are still queued, want the row finished", left)
	}
}

// A telling whose owner walk cannot read the tree at its delivery, the store failing the read, has
// met no ending: nothing is published, nothing is handed to the controller, and its row stands with
// that failure as its last error. Its next attempt, with the read answered, tells the owning
// architect once.
func TestAHeldRefreshTellsItsOwnerOnTheAttemptAfterItsOwnerWalkFailed(t *testing.T) {
	t.Parallel()
	armed := &armedFailure{}
	r := newHeldCopyRig(t, heldCopyOptions{records: func(records record.Store) record.Store {
		return failingIssueRecords{Store: records, armed: armed}
	}})
	r.withClaims(rootWorking(r))
	root := architectTopic(t, "LEGION-1")
	told := heldCopyTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
	row := r.queue("LEGION-2", told)
	armed.on.Store(true)
	r.drain(1)

	if armed.on.Load() {
		t.Fatalf("the delivery read no issue, want the walk's read failed")
	}
	var attempts int
	var lastError string
	if err := r.pool.QueryRow(r.ctx, "select attempts, last_error from outbox where id = $1", row.ID).Scan(&attempts, &lastError); err != nil {
		t.Fatalf("read the telling's row after the failed read, want it standing: %v", err)
	}
	if attempts != 1 || !strings.Contains(lastError, "read the tree of notice row") || !strings.Contains(lastError, "the database closed the connection") {
		t.Fatalf("the telling's row stands after %d attempts with the last error %q, want one attempt failed at the walk's read", attempts, lastError)
	}
	if published := r.listener.attemptsOf(root) + r.listener.attemptsOf(controllerRoleTopic); published != 0 {
		t.Fatalf("%d publishes after the failed read, want none", published)
	}
	if copies := r.copies(); len(copies) != 0 {
		t.Fatalf("controller copy rows %v after the failed read, want none: the read's failure is no ending", copies)
	}

	r.drain(1)
	if taken := r.listener.taken(root, record.RefreshHeldNotice); len(taken) != 1 || taken[0].Reason != told.Reason {
		t.Fatalf("LEGION-1's architect took %v, want the telling once", taken)
	}
	if left := r.tellings(); len(left) != 0 {
		t.Errorf("the telling rows %v are still queued, want the row finished", left)
	}
	if copies, taken := r.copies(), r.copiesTaken(); len(copies) != 0 || len(taken) != 0 {
		t.Errorf("controller copy rows %v and copies taken %v, want none: the telling reached its owner", copies, taken)
	}
}

// The owner's claim is suspended, not by the idle release, in a tree that does not linger, with or
// without an earlier notice to that owner still waiting. Two tellings follow: each reaches the
// controller once, with the telling's own fields, ahead of any fence that holds it behind the
// earlier notice; the owner's rows keep waiting, and once its claim resumes, the owner is told the
// earlier notice where one waits and then each telling, in order, and the controller nothing more.
// No refresh-held-alert is queued.
func TestAHeldRefreshTellsItsOwnerWhoseClaimIsSuspendedThroughTheControllerAheadOfTheFence(t *testing.T) {
	t.Parallel()
	for _, earlierWaits := range []bool{true, false} {
		for _, launched := range []bool{false, true} {
			name := "no earlier notice waits"
			if earlierWaits {
				name = "an earlier notice waits"
			}
			if launched {
				name += ", controller: daemon"
			} else {
				name += ", controller: operator"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newHeldCopyRig(t, heldCopyOptions{launched: launched})
				r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByOperator)})
				root := architectTopic(t, "LEGION-1")
				r.listener.refuse(root, heldCopyNoHolder(root))
				var want []string
				if earlierWaits {
					earlier := record.Notice{Kind: record.WorkerBackgroundStalledNotice, Role: claim.RolePlanner, Phase: phase.Planning,
						Reason: "The planner of LEGION-2 reports background work that runs past 4h0m0s."}
					r.queue("LEGION-2", earlier)
					want = append(want, string(earlier.Kind)+": "+earlier.Reason)
				}
				first := heldCopyTelling(claim.RoleTester, "LEGION-3", phase.Testing, "outbox:41")
				second := heldCopyTelling(claim.RolePlanner, "LEGION-2", phase.Planning, "outbox:52")
				r.queue("LEGION-3", first)
				r.queue("LEGION-2", second)
				want = append(want, string(first.Kind)+": "+first.Reason, string(second.Kind)+": "+second.Reason)
				r.drain(3)

				copies := r.copiesTaken()
				if len(copies) != 2 {
					t.Fatalf("the controller's role topic took %d copies, want one for each telling", len(copies))
				}
				wantHeldCopy(t, copies[0], first, heldCopySentences(claim.RoleTester, "LEGION-3", "outbox:41"))
				wantHeldCopy(t, copies[1], second, heldCopySentences(claim.RolePlanner, "LEGION-2", "outbox:52"))
				if waiting := r.tellings(); len(waiting) != 2 {
					t.Fatalf("the owner's telling rows %v, want both still waiting for the owner", waiting)
				}
				if told := r.listener.takenBy(root); len(told) != 0 {
					t.Fatalf("the suspended owner took %v, want nothing", told)
				}
				r.wantNoAlert()

				r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateWorking, "")})
				r.listener.refuse(root, nil)
				r.drain(6)
				if told := r.listener.takenBy(root); !slices.Equal(told, want) {
					t.Fatalf("the resumed owner took %q, want %q in that order", told, want)
				}
				if copies := r.copiesTaken(); len(copies) != 2 {
					t.Errorf("the controller's role topic took %d copies once the owner resumed, want still two", len(copies))
				}
				if waiting := r.tellings(); len(waiting) != 0 {
					t.Errorf("the owner's telling rows %v are still queued, want them published", waiting)
				}
			})
		}
	}
}

// The owner's claim was suspended by the idle release, so the telling wakes its pod and
// waits, and the woken owner is told; the controller is told nothing.
func TestAHeldRefreshTellsItsOwnerTheIdleReleaseStoppedByWakingIt(t *testing.T) {
	t.Parallel()
	r := newCloseWaitRig(t, claim.RoleTester)
	registerProjectControllerAs(t, r.pool.Config().ConnString(), "LEGION", "ses_controller")
	r.publisher.holds(legionController, "ses_controller")
	r.release()
	told := heldCopyTelling(claim.RoleTester, "LEGION-2", phase.Verifying, "outbox:41")
	row := r.enqueue("LEGION-2", told)
	r.attempt(row)
	if resumes := podResumes(t, r.pool, "LEGION-1"); resumes != 1 {
		t.Fatalf("recorded resumes of LEGION-1 = %d, want the one wake the telling took", resumes)
	}
	r.publisher.setAbsent()
	for range 4 {
		if !r.stands(row.ID) {
			break
		}
		r.attempt(row)
	}
	_, delivered := r.publisher.snapshot()
	var toOwner, toController int
	for _, published := range delivered {
		notice, ok := published.payload.(record.Notice)
		if !ok || notice.Kind != record.RefreshHeldNotice {
			continue
		}
		switch published.topic {
		case architectTopic(t, "LEGION-1"):
			if notice.Reason != told.Reason {
				t.Errorf("the woken owner took %q, want the telling's words", notice.Reason)
			}
			toOwner++
		case controllerRoleTopic:
			toController++
		}
	}
	if toOwner != 1 || toController != 0 || r.stands(row.ID) {
		t.Fatalf("the woken owner was told %d times and the controller %d times, row %d still queued: %t; want the owner told once and the controller never",
			toOwner, toController, row.ID, r.stands(row.ID))
	}
	var copies int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'controller_notice' and payload->>'kind' = 'refresh-held'`).Scan(&copies); err != nil {
		t.Fatalf("count the controller's copies: %v", err)
	}
	if copies != 0 {
		t.Fatalf("%d controller copy rows queued, want none for an owner the idle release stopped", copies)
	}
}
