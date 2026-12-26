package daemon

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type unheardEnding struct {
	name      string
	lingers   bool
	claims    func(r *unheardRig) []supervise.Claim
	issue     string
	role      claim.Role
	ph        phase.Phase
	asTold    func(record.Notice) record.Notice
	answer    func(r *unheardRig)
	run       func(r *unheardRig, row record.OutboxRow, told record.Notice)
	diskToo   bool
	architect string
	why       string
}

func rootWorking(r *unheardRig) []supervise.Claim {
	return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateWorking, "")}
}

func rootRefusing(err error) func(r *unheardRig) {
	return func(r *unheardRig) { r.listener.refuse(architectTopic(r.t, "LEGION-1"), err) }
}

func rootUnheld(r *unheardRig) {
	topic := architectTopic(r.t, "LEGION-1")
	r.listener.refuse(topic, unheardNoHolder(topic))
}

func unheardEndings() []unheardEnding {
	const endedClaim = "its claim has failed, retired, or is not supervised"
	return []unheardEnding{
		{name: "L4f an owner the finished tree suspended", lingers: true, issue: "LEGION-1", role: claim.RoleTester, ph: phase.Verifying,
			claims: func(r *unheardRig) []supervise.Claim {
				return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByDaemon)}
			}, answer: rootUnheld, diskToo: true, architect: "LEGION-1", why: "the architect stopped with its finished tree"},
		{name: "L4g a root architect that failed", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing,
			claims: func(r *unheardRig) []supervise.Claim {
				return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateFailed, "")}
			}, answer: rootUnheld, diskToo: true, architect: "LEGION-1", why: endedClaim},
		{name: "L4g a root architect that retired", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing,
			claims: func(r *unheardRig) []supervise.Claim {
				return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateRetired, "")}
			}, answer: rootUnheld, diskToo: true, architect: "LEGION-1", why: endedClaim},
		{name: "L4g a root architect released in a tree that lingers past any retro's wake", lingers: true, issue: "LEGION-2",
			role: claim.RoleImplementer, ph: phase.Implementing,
			claims: func(r *unheardRig) []supervise.Claim {
				return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByReleased)}
			}, answer: rootUnheld, diskToo: true, architect: "LEGION-1", why: "its tree lingers or has closed"},
		{name: "L4h no architect for the issue", issue: "LEGION-9", role: claim.RoleImplementer, ph: phase.Implementing,
			why: "the issue has no architect the notice can reach"},
		{name: "L4i a holder that does not take the delivery mode", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing,
			claims: rootWorking, answer: rootRefusing(notify.ErrRefusedByHolder{Holder: "ses_architect_legion-1"}),
			architect: "LEGION-1", why: "its architect's session does not take the notice's delivery mode"},
		{name: "L4i a forward the listener's NATS grant denies", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing,
			claims: rootWorking, answer: rootRefusing(notify.ErrPublishDenied{
				Message: "envoy: the message bus denied the publish under this listener's own permissions: Permissions Violation for Publish"}),
			architect: "LEGION-1", why: "the listener's NATS grant denied the forward to its architect"},
		{name: "L4i copies spent", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing, claims: rootWorking,
			asTold: func(notice record.Notice) record.Notice {
				notice.Resends, notice.ResendOf = len(noticeReholdDelays), 77
				return notice
			},
			answer:    rootRefusing(notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_architect_legion-1"}),
			architect: "LEGION-1", why: "the notice was sent again the most times a notice is"},
		{name: "L4i a message the listener refuses", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing,
			claims: rootWorking, answer: rootRefusing(notify.ErrMessageRefused{Status: 413, Message: "nats: maximum payload exceeded"}),
			why: "the listener refused the message itself"},
		{name: "L4i the finished-tree check at a re-hold", lingers: true, issue: "LEGION-1", role: claim.RoleTester, ph: phase.Verifying,
			claims: rootWorking, diskToo: true, architect: "LEGION-1", why: "the architect stopped with its finished tree",
			run: func(r *unheardRig, row record.OutboxRow, told record.Notice) {
				if told.Kind == record.RefreshHeldNotice {
					r.listener.refuse(architectTopic(r.t, "LEGION-1"), errUnheardStoreRefused)
				}
				r.drain(1)
				r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByDaemon)})
				if told.Kind == record.RefreshHeldNotice {
					r.wantNoUnheard()
					if r.unheardMarked(record.OutboxKey(row.ID)) {
						r.t.Fatal("the failed initial publish left a fallback mark before its report")
					}
				}
				for _, event := range []string{"evt-failed", "evt-failed-again"} {
					report := laneReport{event, "delivery_failed", architectTopic(r.t, "LEGION-1"), noticeSummary(told.Kind, row.Issue), told,
						record.OutboxKey(row.ID), "ses_architect_legion-1"}
					if err := r.runner.rehold(r.ctx, report.envelope(r.t)); err != nil {
						r.t.Fatalf("rehold the notice on report %s: %v", event, err)
					}
					if told.Kind == record.RefreshHeldNotice {
						if messages, alerts := r.messages(), r.alerts(); len(messages) != 1 || len(alerts) != 1 {
							r.t.Fatalf("async re-hold queued message rows %v and alert rows %v, want one each before another attempt", messages, alerts)
						}
						if !r.unheardMarked(record.OutboxKey(row.ID)) {
							r.t.Fatal("async re-hold left no fallback mark under the original telling key")
						}
					}
				}
				r.drain(2)
			}},
	}
}

func (r *unheardRig) endAt(tc unheardEnding, told record.Notice) string {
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
	_, key := told.Published(row.ID)
	if tc.run != nil {
		tc.run(r, row, told)
		return key
	}
	r.runLost(row)
	r.drain(3)
	return key
}

// Wherever the delivery of a held role's refresh-held telling to its owner ends undelivered
// (unheardEndings), the telling is written on the held role's issue as one Dispatch message and
// alerted once, both with the telling's reason field by field, why its owner did not take it and
// the operator's commands that end the hold; the alert topic takes the alert with the summary that
// names the held role, its issue and the hold's start and the key of its row, and the owner's row
// ends after the write. Each row runs with a registered, live controller, under `controller:
// operator` and under `controller: daemon`, and the controller gets nothing. A run whose finish was
// lost runs the ending twice, and the message and the alert are still made once; later runs make
// none more. The once-only mark of the telling's key stands.
func TestAHeldRefreshTellsItsOwnerByAMessageAndAnAlertWhereItsDeliveryEndsUndelivered(t *testing.T) {
	t.Parallel()
	for _, tc := range unheardEndings() {
		for _, launched := range []bool{false, true} {
			name := tc.name + ", controller: operator"
			if launched {
				name = tc.name + ", controller: daemon"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newUnheardRig(t, unheardOptions{lingers: tc.lingers, launched: launched})
				told := unheardTelling(tc.role, tc.issue, tc.ph, "outbox:41")
				key := r.endAt(tc, told)

				r.wantUnheard(unheardWant{told: told, sentences: unheardSentences(tc.role, tc.issue, "outbox:41"), issue: tc.issue,
					architect: tc.architect, why: tc.why, commands: unheardCommands(mustClaimToken(t, tc.issue, tc.role), false)})
				if !r.unheardMarked(key) {
					t.Errorf("no once-only mark of the message and the alert of the telling under %s", key)
				}
				if left := r.tellings(); len(left) != 0 {
					t.Errorf("the owner's telling rows %v are still queued, want the row ended after the write", left)
				}
				owner := 0
				for _, issue := range []string{"LEGION-1", "LEGION-2", "LEGION-3"} {
					owner += len(r.listener.taken(architectTopic(t, issue), record.RefreshHeldNotice))
				}
				if owner != 0 {
					t.Errorf("architects were told %d times, want 0", owner)
				}
				r.wantNoControllerCopy()

				r.drain(2)
				if posts, alerts := r.dispatch.postsTo(tc.issue), r.alertsOn(tc.issue); len(posts) != 1 || len(alerts) != 1 {
					t.Errorf("after later runs, Dispatch took %d messages and the alert topic %d alerts of %s, want still one each", len(posts), len(alerts), tc.issue)
				}
			})
		}
	}
}

// The message and the alert of a telling its owner did not take name the operator's commands for
// the held role's kind, as each row writes them: the suspend and then the resume, and the stop for
// every role but a tree's root architect, whose stop the daemon refuses; a role that holds a claim
// other than its role's own is named by that claim. Each telling ends at a forward the listener's
// NATS grant denies, but the one of a root's architect on an issue no workflow record holds, as the
// operator spawns one, which ends with no architect the notice can reach: its commands leave out the
// stop too, since the daemon refuses that claim the stop by the claim it supervises, not by a record.
func TestAHeldRefreshTellsItsOwnerTheOperatorsCommandsForEachKindOfRole(t *testing.T) {
	t.Parallel()
	numbered, err := claim.AgentToken("legion", "LEGION-2", claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber))
	if err != nil {
		t.Fatalf("the numbered implementer's token: %v", err)
	}
	for _, tc := range []struct {
		name    string
		issue   string
		role    claim.Role
		held    claim.Token
		root    bool
		spawned bool
	}{
		{name: "a root's architect", issue: "LEGION-1", role: claim.RoleArchitect, root: true},
		{name: "L4h a root's architect on an issue no workflow record holds, as the operator spawns one", issue: "LEGION-9",
			role: claim.RoleArchitect, root: true, spawned: true},
		{name: "a child's architect", issue: "LEGION-2", role: claim.RoleArchitect},
		{name: "a numbered agent, whose claim is not its role's own", issue: "LEGION-2", role: claim.RoleImplementer, held: numbered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{})
			told := unheardTelling(tc.role, tc.issue, phase.Implementing, "outbox:41")
			held := mustClaimToken(t, tc.issue, tc.role)
			if tc.held != "" {
				told.Claim, held = tc.held, tc.held
			}
			claims, architect, why := rootWorking(r), "LEGION-1", "the listener's NATS grant denied the forward to its architect"
			if tc.spawned {
				claims = append(claims, supervise.Claim{Token: held, Tree: tc.issue, Issue: tc.issue, Role: tc.role, State: supervise.StateIdle,
					Session: "ses_architect_" + strings.ToLower(tc.issue)})
				architect, why = "", "the issue has no architect the notice can reach"
			}
			r.withClaims(claims)
			rootRefusing(notify.ErrPublishDenied{Message: "Permissions Violation for Publish"})(r)
			r.queue(tc.issue, told)
			r.drain(3)
			r.wantUnheard(unheardWant{told: told, sentences: unheardSentences(tc.role, tc.issue, "outbox:41"), issue: tc.issue,
				architect: architect, why: why, commands: unheardCommands(held, tc.root)})
		})
	}
}

// A notice of an issue pod's disk is handed to the controller where no architect will hold the
// owner's role again (a finished tree's suspended architect, a root architect that will not hold
// its role again and the finished-tree check at a re-hold), and at none of the other endings, where
// it ends with nobody told. No ending writes a disk notice on the issue or alerts it: the message
// and the alert are a held refresh's alone.
func TestADiskNoticeIsHandedToTheControllerOnlyWhereNoArchitectWillHoldTheRole(t *testing.T) {
	t.Parallel()
	for _, tc := range unheardEndings() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{lingers: tc.lingers})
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
			r.wantNoUnheard()
		})
	}
}

// Where the owner takes the telling, of whichever hold class, nothing is written on the issue and
// nothing is alerted.
func TestAHeldRefreshTellsItsOwnerNoMessageAndNoAlertWhereTheOwnerTakesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, reason string }{
		{name: "turn", reason: "Reason: the role is in a turn."},
		{name: "background", reason: "Reason: the process reported that its background work runs."},
		{name: "unreported", reason: "Reason: the daemon holds no accepted report of the process's work since its last turn started: the process sent none, or the daemon refused each report it sent (the daemon's `api: refused a session activity report` lines)."},
		{name: "read-failed", reason: "Reason: the daemon could not read the last report of the process: the store did not answer within its bound."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{})
			r.withClaims(rootWorking(r))
			sentences := unheardSentences(claim.RoleImplementer, "LEGION-2", "outbox:41")
			sentences[2] = tc.reason
			told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
			told.Reason = strings.Join(sentences, " ")
			r.queue("LEGION-2", told)
			r.drain(3)
			if taken := r.listener.taken(architectTopic(t, "LEGION-1"), record.RefreshHeldNotice); len(taken) != 1 || taken[0].Reason != told.Reason {
				t.Fatalf("LEGION-1's architect took %v, want the telling once", taken)
			}
			r.wantNoUnheard()
			r.wantNoControllerCopy()
		})
	}
}

func acceptedOwnerEndings() []unheardEnding {
	return []unheardEnding{
		{name: "stopped-with-finished-tree", lingers: true, claims: func(r *unheardRig) []supervise.Claim {
			return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByDaemon)}
		}},
		{name: "suspended-owner", claims: func(r *unheardRig) []supervise.Claim {
			return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByOperator)}
		}},
	}
}

func TestAnAcceptedHeldRefreshFinishesWithoutFallbackAfterARunnerRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range acceptedOwnerEndings() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{workerEvents: true})
			r.withClaims(rootWorking(r))
			told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
			row := r.queue("LEGION-2", told)
			r.acceptWithLostFinish(row, told)

			r.runner = r.newRunner(r.records)
			if tc.lingers {
				until := r.clock.Add(time.Hour)
				root := r.root
				root.Phase, root.Status, root.LingerUntil = phase.Done, "done", &until
				putOutboxIssue(t, r.pool, r.records, root)
			}
			r.withClaims(tc.claims(r))
			root := architectTopic(t, "LEGION-1")
			r.listener.refuse(root, unheardNoHolder(root))
			r.clock = r.clock.Add(outboxLease + time.Second)
			r.drain(3)

			r.wantNoUnheard()
			if r.unheardMarked(record.OutboxKey(row.ID)) {
				t.Errorf("accepted telling row %d has a fallback mark after the runner restarted", row.ID)
			}
			if left := r.tellings(); len(left) != 0 {
				t.Errorf("accepted telling rows %v still wait after the owner stopped, want the persisted receipt to finish the row", left)
			}
			if taken := r.listener.taken(root, record.RefreshHeldNotice); len(taken) != 1 || taken[0].Reason != told.Reason {
				t.Errorf("LEGION-1's architect took %v, want only the telling accepted before the restart", taken)
			}
			if attempts := r.listener.attemptsOf(root); attempts != 1 {
				t.Errorf("%d publishes to the owner, want no retry of the accepted telling", attempts)
			}
			r.wantNoControllerCopy()
		})
	}
}

func TestAStaleHeldRefreshAttemptCannotFallBackAfterACompetingOwnerAcceptance(t *testing.T) {
	t.Parallel()
	for _, tc := range acceptedOwnerEndings() {
		for _, finished := range []bool{false, true} {
			name := tc.name + "/accepted-row-retained"
			if finished {
				name = tc.name + "/accepted-row-finished"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newUnheardRig(t, unheardOptions{lingers: tc.lingers, workerEvents: true})
				r.withClaims(tc.claims(r))
				told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
				row := r.queue("LEGION-2", told)
				staleRow := r.leaseTelling(row)
				barrier := &unheardRouteBarrier{Store: r.records, row: row.ID, entered: make(chan struct{}), release: make(chan struct{})}
				defer barrier.unblock()
				stale := r.newRunner(barrier)
				executed := make(chan error, 1)
				go func() { executed <- stale.execute(r.ctx, staleRow) }()
				testwait.Receive(t, "the stale attempt to read its leased notice tree", barrier.entered)

				r.withClaims(rootWorking(r))
				r.clock = r.clock.Add(outboxLease + time.Second)
				accepted := r.acceptWithLostFinish(row, told)
				if accepted.LeaseToken == staleRow.LeaseToken {
					t.Fatal("the competing acceptance did not replace the stale attempt's lease")
				}
				if finished {
					if err := r.runner.finish(r.ctx, accepted); err != nil {
						t.Fatalf("finish the telling accepted under the competing lease: %v", err)
					}
					if left := r.tellings(); len(left) != 0 {
						t.Fatalf("telling rows %v remain after the competing settlement", left)
					}
				}
				barrier.unblock()
				_ = testwait.Receive(t, "the stale attempt to finish after the competing acceptance", executed)

				if !finished {
					var lease string
					var recorded bool
					if err := r.pool.QueryRow(r.ctx, `select lease_token, coalesce((first_publish->>'notice_recorded')::boolean, false)
						from outbox where id = $1`, row.ID).Scan(&lease, &recorded); err != nil {
						t.Fatalf("read the accepted row after the stale attempt, want its competing lease retained: %v", err)
					}
					if lease != accepted.LeaseToken || !recorded {
						t.Errorf("the stale attempt left lease %q and accepted receipt %t, want lease %q and its receipt unchanged", lease, recorded, accepted.LeaseToken)
					}
				}
				r.runner = r.newRunner(r.records)
				r.withClaims(tc.claims(r))
				root := architectTopic(t, "LEGION-1")
				r.listener.refuse(root, unheardNoHolder(root))
				r.clock = r.clock.Add(outboxLease + time.Second)
				r.drain(3)

				r.wantNoUnheard()
				if r.unheardMarked(record.OutboxKey(row.ID)) {
					t.Errorf("stale telling row %d wrote a fallback mark after the competing owner acceptance", row.ID)
				}
				if left := r.tellings(); len(left) != 0 {
					t.Errorf("accepted telling rows %v remain after the competing settlement", left)
				}
				if taken := r.listener.taken(root, record.RefreshHeldNotice); len(taken) != 1 || taken[0].Reason != told.Reason {
					t.Errorf("LEGION-1's architect took %v, want the competing acceptance alone", taken)
				}
				if attempts := r.listener.attemptsOf(root); attempts != 1 {
					t.Errorf("%d publishes to the owner, want only the competing acceptance", attempts)
				}
				r.wantNoControllerCopy()
			})
		}
	}
}

func TestAHeldRefreshAttemptThatLostItsLeaseCannotWriteFallbackOrFinishTheNewLease(t *testing.T) {
	t.Parallel()
	for _, tc := range acceptedOwnerEndings() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{lingers: tc.lingers, workerEvents: true})
			r.withClaims(tc.claims(r))
			told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
			row := r.queue("LEGION-2", told)
			stale := r.leaseTelling(row)
			barrier := &unheardRouteBarrier{Store: r.records, row: row.ID, entered: make(chan struct{}), release: make(chan struct{})}
			defer barrier.unblock()
			staleRunner := r.newRunner(barrier)
			executed := make(chan error, 1)
			go func() { executed <- staleRunner.execute(r.ctx, stale) }()
			testwait.Receive(t, "the old attempt to read its still-owned route", barrier.entered)
			r.clock = r.clock.Add(outboxLease + time.Second)
			current := r.leaseTelling(row)
			if stale.LeaseToken == current.LeaseToken {
				t.Fatal("the new attempt did not replace the old lease")
			}
			barrier.unblock()
			_ = testwait.Receive(t, "the old attempt after another run took its lease", executed)
			r.wantNoUnheard()
			if r.unheardMarked(record.OutboxKey(row.ID)) {
				t.Errorf("telling row %d wrote a fallback mark after losing its lease", row.ID)
			}
			var lease string
			if err := r.pool.QueryRow(r.ctx, "select lease_token from outbox where id = $1", row.ID).Scan(&lease); err != nil {
				t.Fatalf("read the telling after the stale attempt, want the current lease retained: %v", err)
			}
			if lease != current.LeaseToken {
				t.Errorf("the stale attempt left lease %q, want current lease %q unchanged", lease, current.LeaseToken)
			}
			if taken := r.listener.taken(architectTopic(t, "LEGION-1"), record.RefreshHeldNotice); len(taken) != 0 {
				t.Errorf("the owner took %v from the stale attempt, want no delivery", taken)
			}
			r.wantNoControllerCopy()
		})
	}
}

func TestAHeldRefreshTerminalFallbackFinishesItsRowBeforeTheLaneFinish(t *testing.T) {
	t.Parallel()
	r := newUnheardRig(t, unheardOptions{lingers: true, workerEvents: true})
	r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByDaemon)})
	told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
	row := r.leaseTelling(r.queue("LEGION-2", told))
	if err := r.runner.execute(r.ctx, row); err != nil {
		t.Fatalf("execute the telling whose owner stopped with its finished tree: %v", err)
	}
	r.note()
	if !r.unheardMarked(record.OutboxKey(row.ID)) {
		t.Errorf("telling row %d has no terminal fallback mark", row.ID)
	}
	if messages, alerts := r.messages(), r.alerts(); len(messages) != 1 || len(alerts) != 1 {
		t.Errorf("terminal fallback queued message rows %v and alert rows %v, want one each", messages, alerts)
	}
	if left := r.tellings(); len(left) != 0 {
		t.Errorf("telling rows %v remain after terminal fallback, want the source ended before the lane's finish", left)
	}
	root := architectTopic(t, "LEGION-1")
	if taken := r.listener.taken(root, record.RefreshHeldNotice); len(taken) != 0 {
		t.Fatalf("the stopped owner took %v, want no delivery before the terminal fallback", taken)
	}

	r.runner = r.newRunner(r.records)
	resumed := r.root
	resumed.Phase, resumed.Status, resumed.LingerUntil = phase.Implementing, "in_progress", nil
	putOutboxIssue(t, r.pool, r.records, resumed)
	r.withClaims(rootWorking(r))
	r.clock = r.clock.Add(outboxLease + time.Second)
	r.drain(3)
	r.wantUnheard(unheardWant{told: told, sentences: unheardSentences(claim.RoleImplementer, "LEGION-2", "outbox:41"), issue: "LEGION-2",
		architect: "LEGION-1", why: "the architect stopped with its finished tree",
		commands: unheardCommands(mustClaimToken(t, "LEGION-2", claim.RoleImplementer), false)})
	if taken := r.listener.taken(root, record.RefreshHeldNotice); len(taken) != 0 {
		t.Errorf("the resumed owner took %v, want no delivery after the terminal fallback ended the source", taken)
	}
	if left := r.tellings(); len(left) != 0 {
		t.Errorf("telling rows %v remain after the runner restarted", left)
	}
	r.wantNoControllerCopy()
}

func TestATerminalReceiptTimeoutEndsTheLeasedCopyRatherThanItsOriginal(t *testing.T) {
	t.Parallel()
	r := newUnheardRig(t, unheardOptions{workerEvents: true})
	r.withClaims(rootWorking(r))
	told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
	const originalID int64 = 77
	copy := told
	copy.ResendOf, copy.Resends = originalID, len(noticeReholdDelays)
	row := r.leaseTelling(r.queue("LEGION-2", copy))
	r.listener.refuse(architectTopic(t, "LEGION-1"), notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_architect_legion-1"})
	if err := r.runner.execute(r.ctx, row); err != nil {
		t.Fatalf("execute the terminal receipt-timeout copy: %v", err)
	}
	if left := r.tellings(); len(left) != 0 {
		t.Fatalf("telling rows = %v, want leased copy %d finished in the fallback transaction", left, row.ID)
	}
	if !r.unheardMarked(record.OutboxKey(originalID)) {
		t.Fatalf("the terminal copy wrote no fallback mark under original key %s", record.OutboxKey(originalID))
	}
	if messages, alerts := r.messages(), r.alerts(); len(messages) != 1 || len(alerts) != 1 {
		t.Fatalf("terminal copy queued message rows %v and alert rows %v, want one each", messages, alerts)
	}
}

func TestATerminalHeldRefreshSettlesEveryCopyAndFencesLaterReports(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"unaccepted", "accepted-row-retained-before-upgrade", "accepted-row-finished"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{workerEvents: true})
			r.withClaims(rootWorking(r))
			told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
			told.Resends = len(noticeReholdDelays) - 1
			original := r.leaseTelling(r.queue("LEGION-2", told))
			root := architectTopic(t, "LEGION-1")
			r.listener.refuse(root, notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_architect_legion-1"})
			if err := r.runner.execute(r.ctx, original); err != nil {
				t.Fatalf("the original's HTTP timeout to queue C: %v", err)
			}
			ids := r.tellings()
			if len(ids) != 2 {
				t.Fatalf("telling rows = %v, want original O and timeout copy C", ids)
			}
			copyC := record.OutboxRow{ID: ids[1]}
			earlier := told
			earlier.Resends = 0
			if err := r.runner.rehold(r.ctx, r.report(original, earlier, "evt-earlier-attempt")); err != nil {
				t.Fatalf("the delayed earlier attempt to queue distinct D: %v", err)
			}
			if ids := r.tellings(); len(ids) != 3 {
				t.Fatalf("telling rows = %v, want O, C and distinct delayed-report copy D", ids)
			}
			r.makeTellingsDue()
			copyC = r.leaseTelling(copyC)
			if outcome == "unaccepted" {
				if err := r.runner.finish(r.ctx, original); err != nil {
					t.Fatalf("finish O after its timeout created C: %v", err)
				}
			}
			if outcome != "unaccepted" {
				r.listener.refuse(root, nil)
				if err := r.runner.execute(r.ctx, original); err != nil {
					t.Fatalf("accept the still-owned original: %v", err)
				}
				if outcome == "accepted-row-finished" {
					if err := r.runner.finish(r.ctx, original); err != nil {
						t.Fatalf("finish the accepted original: %v", err)
					}
				} else {
					r.forgetFamilyAcceptance()
				}
			}
			r.listener.refuse(root, notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_architect_legion-1"})
			if err := r.runner.execute(r.ctx, copyC); err != nil {
				t.Fatalf("settle terminal copy C: %v", err)
			}
			if outcome != "unaccepted" {
				terminal := told
				terminal.Resends = len(noticeReholdDelays)
				if err := r.runner.rehold(r.ctx, r.report(original, terminal, "evt-terminal-after-acceptance")); err != nil {
					t.Fatalf("terminal report after the original acceptance: %v", err)
				}
			}
			if outcome == "unaccepted" {
				if messages, alerts := r.messages(), r.alerts(); len(messages) != 1 || len(alerts) != 1 {
					t.Fatalf("terminal family queued message rows %v and alert rows %v, want one each", messages, alerts)
				}
			} else {
				r.wantNoUnheard()
			}
			r.runner = r.newRunner(r.records)
			r.listener.refuse(root, nil)
			if err := r.runner.execute(r.ctx, original); err == nil && outcome == "accepted-row-finished" {
				t.Fatal("the deleted original unexpectedly retained its old lease")
			}
			earlier.Resends = 1
			for _, event := range []string{"evt-unused-report-mark", "evt-repeated-report"} {
				if err := r.runner.rehold(r.ctx, r.report(original, earlier, event)); err != nil {
					t.Fatalf("late report %s after family settlement: %v", event, err)
				}
				if ids := r.tellings(); len(ids) != 0 {
					t.Fatalf("late report %s recreated telling rows %v after settlement", event, ids)
				}
			}
			r.drain(3)
			if ids := r.tellings(); len(ids) != 0 {
				t.Errorf("telling rows = %v after settlement and replay, want no surviving or recreated copy", ids)
			}
			want := 0
			if outcome != "unaccepted" {
				want = 1
				r.wantNoUnheard()
			}
			if taken := r.listener.taken(root, record.RefreshHeldNotice); len(taken) != want {
				t.Errorf("owner took %v, want %d accepted telling and no post-settlement delivery", taken, want)
			}
			receipts := 0
			r.listener.mu.Lock()
			for _, published := range r.listener.delivered {
				worker, ok := published.payload.(record.WorkerEvent)
				if !ok || published.topic != notify.WorkerTopic(r.runner.project) {
					continue
				}
				for _, event := range worker.Events {
					if event.Kind == "notice" && event.Notice == "refresh-held" && event.Issue == original.Issue {
						receipts++
					}
				}
			}
			r.listener.mu.Unlock()
			if receipts != want {
				t.Errorf("published worker notice receipts = %d, want %d", receipts, want)
			}
		})
	}
}

func TestAnAsyncTerminalHeldRefreshReportSettlesAQueuedOrOwnedOriginal(t *testing.T) {
	t.Parallel()
	for _, queued := range []bool{true, false} {
		name := "owned-by-another-attempt"
		if queued {
			name = "queued-with-no-lease"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{workerEvents: true})
			r.withClaims(rootWorking(r))
			told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
			told.Resends = len(noticeReholdDelays)
			original := r.losePublishAnswer(told, queued)
			reporter := r.newRunner(r.records)
			if err := reporter.rehold(r.ctx, r.report(original, told, "evt-terminal-lost-answer")); err != nil {
				t.Fatalf("the async terminal report of O: %v", err)
			}
			if messages, alerts := r.messages(), r.alerts(); len(messages) != 1 || len(alerts) != 1 {
				t.Fatalf("async terminal fallback queued message rows %v and alert rows %v, want one each", messages, alerts)
			}
			r.listener.refuse(architectTopic(t, "LEGION-1"), nil)
			r.runner = r.newRunner(r.records)
			if !queued {
				if err := r.runner.execute(r.ctx, original); err != nil {
					t.Fatalf("the live owning attempt to observe terminal settlement: %v", err)
				}
			}
			if err := reporter.rehold(r.ctx, r.report(original, told, "evt-terminal-replayed")); err != nil {
				t.Fatalf("replay the terminal report: %v", err)
			}
			r.drain(3)
			if taken := r.listener.taken(architectTopic(t, "LEGION-1"), record.RefreshHeldNotice); len(taken) != 0 {
				t.Errorf("owner took %v after async terminal fallback, want none", taken)
			}
			if ids := r.tellings(); len(ids) != 0 {
				t.Errorf("telling rows = %v after the original observed terminal settlement, want none", ids)
			}
		})
	}
}

func TestAnAsyncTerminalHeldRefreshReportCannotOutrunThePublishReceipt(t *testing.T) {
	t.Parallel()
	r := newUnheardRig(t, unheardOptions{workerEvents: true})
	r.withClaims(rootWorking(r))
	told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
	told.Resends = len(noticeReholdDelays)
	original := r.losePublishAnswer(told, false)
	r.listener.refuse(architectTopic(t, "LEGION-1"), nil)
	barrier := &unheardPublishBarrier{unheardListener: r.listener, entered: make(chan struct{}), release: make(chan struct{})}
	defer barrier.unblock()
	r.runner.notices = barrier
	observer := &unheardFenceObserver{Store: r.records}
	r.runner.records = observer
	published := make(chan error, 1)
	go func() { published <- r.runner.execute(r.ctx, original) }()
	testwait.Receive(t, "the original's actual publish", barrier.entered)
	reporter := r.newRunner(r.records)
	reported := make(chan error, 1)
	go func() { reported <- reporter.rehold(r.ctx, r.report(original, told, "evt-during-publish")) }()
	testwait.Eventually(t, "the terminal report to wait on the actual publish's database fence", func() bool {
		select {
		case err := <-reported:
			t.Fatalf("the terminal report completed while the actual publish was in flight: %v", err)
		default:
		}
		return r.databaseBlockedBy(observer.holder.Load())
	})
	barrier.unblock()
	if err := testwait.Receive(t, "the successful publish and its receipt", published); err != nil {
		t.Fatalf("publish under the telling fence: %v", err)
	}
	if err := testwait.Receive(t, "the terminal report after acceptance", reported); err != nil {
		t.Fatalf("the terminal report after acceptance: %v", err)
	}
	r.wantNoUnheard()
	if receipts := eventsOfKind(workerLane(t, r.pool), "notice"); len(receipts) != 1 || receipts[0].Notice != "refresh-held" {
		t.Errorf("worker receipts = %+v, want the actual publish recorded once", receipts)
	}
	r.clock = r.clock.Add(outboxLease + time.Second)
	r.runner = r.newRunner(r.records)
	r.drain(2)
	r.wantNoUnheard()
	if taken := r.listener.taken(architectTopic(t, "LEGION-1"), record.RefreshHeldNotice); len(taken) != 1 {
		t.Errorf("owner took %v, want only the acceptance that won the fence", taken)
	}
}

func TestATerminalHeldRefreshFenceStopsAnAlreadyOwnedPublish(t *testing.T) {
	t.Parallel()
	r := newUnheardRig(t, unheardOptions{workerEvents: true})
	r.withClaims(rootWorking(r))
	told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
	told.Resends = len(noticeReholdDelays)
	original := r.losePublishAnswer(told, false)
	barrier := &unheardFallbackBarrier{Store: r.records, entered: make(chan struct{}), release: make(chan struct{})}
	defer barrier.unblock()
	reporter := r.newRunner(barrier)
	reported := make(chan error, 1)
	go func() { reported <- reporter.rehold(r.ctx, r.report(original, told, "evt-before-publish")) }()
	testwait.Receive(t, "the terminal fallback's transaction", barrier.entered)
	r.listener.refuse(architectTopic(t, "LEGION-1"), nil)
	published := make(chan error, 1)
	go func() { published <- r.runner.execute(r.ctx, original) }()
	testwait.Eventually(t, "the already-owned publish to wait for terminal settlement", func() bool {
		select {
		case err := <-published:
			t.Fatalf("the owning attempt completed before terminal settlement released its fence: %v", err)
		default:
		}
		return r.databaseBlockedBy(barrier.holder.Load())
	})
	barrier.unblock()
	if err := testwait.Receive(t, "the terminal fallback", reported); err != nil {
		t.Fatalf("terminal fallback: %v", err)
	}
	if err := testwait.Receive(t, "the owning attempt after terminal settlement", published); err != nil {
		t.Fatalf("the owning attempt after terminal settlement: %v", err)
	}
	if taken := r.listener.taken(architectTopic(t, "LEGION-1"), record.RefreshHeldNotice); len(taken) != 0 {
		t.Errorf("owner took %v after terminal fallback won the fence, want none", taken)
	}
	if ids := r.tellings(); len(ids) != 0 {
		t.Errorf("telling rows = %v, want the live owner to finish its own row", ids)
	}
	if messages, alerts := r.messages(), r.alerts(); len(messages) != 1 || len(alerts) != 1 {
		t.Errorf("terminal fallback queued message rows %v and alert rows %v, want one each", messages, alerts)
	}
}

func TestAStaleReceiptTimeoutCannotRecreateAnAcceptedHeldRefresh(t *testing.T) {
	t.Parallel()
	r := newUnheardRig(t, unheardOptions{workerEvents: true})
	r.withClaims(rootWorking(r))
	told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
	original := r.queue("LEGION-2", told)
	stale := r.leaseTelling(original)
	r.clock = r.clock.Add(outboxLease + time.Second)
	accepted := r.acceptWithLostFinish(original, told)
	if err := r.runner.finish(r.ctx, accepted); err != nil {
		t.Fatalf("finish the successor's accepted row: %v", err)
	}
	earlier, _ := told.Published(original.ID)
	err := r.runner.reholdNotice(r.ctx, reportedNotice{issue: original.Issue, notice: earlier, row: original.ID,
		createdAt: original.CreatedAt, architect: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), own: &tellingRow{row: stale}},
		notify.ReasonReceiptTimeout, "ses_architect_legion-1")
	if err == nil {
		t.Error("the stale timeout retained authority to create a copy")
	}
	if ids := r.tellings(); len(ids) != 0 {
		t.Errorf("telling rows = %v after the stale direct timeout, want no recreated copy", ids)
	}
	r.wantNoUnheard()
}

func TestAHeldRefreshWithAnOwedReceiptFinishesWithoutFallbackWhenItsOwnerIsSuspended(t *testing.T) {
	t.Parallel()
	r := newUnheardRig(t, unheardOptions{workerEvents: true})
	r.withClaims(rootWorking(r))
	heal := refuseWorkerNotices(t, r.pool, 0)
	told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
	row := r.queue("LEGION-2", told)
	var finishes int
	r.runner.failFinish = func(finishing record.OutboxRow) error {
		if finishing.ID != row.ID {
			return nil
		}
		finishes++
		return errUnheardStoreRefused
	}
	if err := r.runner.runRow(r.ctx, row); err != nil {
		t.Fatalf("publish the telling while the worker lane refuses its receipt: %v", err)
	}
	r.runner.failFinish = nil
	if finishes != 1 {
		t.Fatalf("telling row %d reached its failed finish %d times, want once", row.ID, finishes)
	}
	var accepted bool
	if err := r.pool.QueryRow(r.ctx, `select coalesce((first_publish->>'notice_recorded')::boolean, false)
		from outbox where id = $1`, row.ID).Scan(&accepted); err != nil {
		t.Fatalf("read the telling whose worker receipt was refused: %v", err)
	}
	if notices := eventsOfKind(workerLane(t, r.pool), "notice"); accepted || len(notices) != 0 {
		t.Fatalf("accepted receipt = %t and worker notices = %+v while the store refuses the receipt, want neither", accepted, notices)
	}
	root := architectTopic(t, "LEGION-1")
	if taken := r.listener.taken(root, record.RefreshHeldNotice); len(taken) != 1 || taken[0].Reason != told.Reason {
		t.Fatalf("the owner took %v, want one telling despite its refused worker receipt", taken)
	}
	r.wantNoUnheard()

	heal()
	r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByOperator)})
	r.listener.refuse(root, unheardNoHolder(root))
	r.clock = r.clock.Add(outboxLease + time.Second)
	if err := r.runner.runRow(r.ctx, row); err != nil {
		t.Fatalf("retry the telling with its owed receipt after the owner was suspended: %v", err)
	}
	r.wantNoUnheard()
	if r.unheardMarked(record.OutboxKey(row.ID)) {
		t.Errorf("telling row %d wrote a fallback mark despite its owed accepted receipt", row.ID)
	}
	if left := r.tellings(); len(left) != 0 {
		t.Errorf("telling rows %v still wait on the newly suspended owner, want the owed receipt to finish its source", left)
	}
	if notices := eventsOfKind(workerLane(t, r.pool), "notice"); len(notices) != 1 || notices[0].Issue != "LEGION-2" ||
		notices[0].Role != "architect" || notices[0].Notice != "refresh-held" {
		t.Errorf("worker notices = %+v, want the owed receipt recorded exactly once", notices)
	}
	if taken := r.listener.taken(root, record.RefreshHeldNotice); len(taken) != 1 || taken[0].Reason != told.Reason {
		t.Errorf("the owner took %v, want only the original accepted telling", taken)
	}
	if attempts := r.listener.attemptsOf(root); attempts != 1 {
		t.Errorf("%d publishes to the owner, want no retry while flushing the owed receipt", attempts)
	}
	r.wantNoControllerCopy()
}

// A held worker of a child whose own architect failed is told by the architect above that child,
// which the owner walk reaches past the failed one: the delivery ends delivered, and nothing is
// written on the issue or alerted.
func TestAHeldRefreshTellsItsOwnerAboveAChildArchitectThatFailed(t *testing.T) {
	t.Parallel()
	r := newUnheardRig(t, unheardOptions{})
	r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateWorking, ""), r.architectOf("LEGION-2", supervise.StateFailed, "")})
	child := architectTopic(t, "LEGION-2")
	r.listener.refuse(child, unheardNoHolder(child))
	told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
	r.queue("LEGION-2", told)
	r.drain(3)

	root := r.listener.taken(architectTopic(t, "LEGION-1"), record.RefreshHeldNotice)
	if len(root) != 1 || root[0].Reason != told.Reason {
		t.Fatalf("LEGION-1's architect took %v, want the telling once", root)
	}
	if attempts := r.listener.attemptsOf(child); attempts != 0 {
		t.Errorf("%d publishes to the failed child architect's topic, want none: the walk passes over it", attempts)
	}
	r.wantNoUnheard()
	r.wantNoControllerCopy()
	if left := r.tellings(); len(left) != 0 {
		t.Errorf("the telling rows %v are still queued, want the row finished", left)
	}
}

// A telling whose owner walk cannot read the tree at its delivery, the store failing the read, has
// met no ending: nothing is published, written or alerted, and its row stands with that failure as
// its last error. Its next attempt, with the read answered, tells the owning architect once.
func TestAHeldRefreshTellsItsOwnerOnTheAttemptAfterItsOwnerWalkFailed(t *testing.T) {
	t.Parallel()
	armed := &armedFailure{}
	r := newUnheardRig(t, unheardOptions{records: func(records record.Store) record.Store {
		return failingIssueRecords{Store: records, armed: armed}
	}})
	r.withClaims(rootWorking(r))
	root := architectTopic(t, "LEGION-1")
	told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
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
	r.wantNoUnheard()

	r.drain(1)
	if taken := r.listener.taken(root, record.RefreshHeldNotice); len(taken) != 1 || taken[0].Reason != told.Reason {
		t.Fatalf("LEGION-1's architect took %v, want the telling once", taken)
	}
	if left := r.tellings(); len(left) != 0 {
		t.Errorf("the telling rows %v are still queued, want the row finished", left)
	}
	r.wantNoUnheard()
	r.wantNoControllerCopy()
}

// The owner's claim is suspended, not by the idle release, in a tree that does not linger, with or
// without an earlier notice to that owner still waiting. Two tellings follow: each is written on
// its issue and alerted once, ahead of any fence that holds it behind the earlier notice, with the
// telling's own fields, why the owner did not take it and the operator's commands; the owner's rows
// keep waiting, and once its claim resumes, the owner is told the earlier notice where one waits and
// then each telling, in order. The controller is told nothing, and the resume writes and alerts
// nothing more.
func TestAHeldRefreshTellsItsOwnerWhoseClaimIsSuspendedByAMessageAndAnAlertAheadOfTheFence(t *testing.T) {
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
				r := newUnheardRig(t, unheardOptions{launched: launched})
				r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByOperator)})
				root := architectTopic(t, "LEGION-1")
				r.listener.refuse(root, unheardNoHolder(root))
				var want []string
				if earlierWaits {
					earlier := record.Notice{Kind: "worker-died", Role: claim.RolePlanner, Phase: phase.Planning,
						Reason: "The planner of LEGION-2 died."}
					r.queue("LEGION-2", earlier)
					want = append(want, string(earlier.Kind)+": "+earlier.Reason)
				}
				first := unheardTelling(claim.RoleTester, "LEGION-3", phase.Testing, "outbox:41")
				second := unheardTelling(claim.RolePlanner, "LEGION-2", phase.Planning, "outbox:52")
				firstRow, secondRow := r.queue("LEGION-3", first), r.queue("LEGION-2", second)
				want = append(want, string(first.Kind)+": "+first.Reason, string(second.Kind)+": "+second.Reason)
				r.drain(3)

				const why = "its architect's claim is suspended"
				r.wantUnheard(unheardWant{told: first, sentences: unheardSentences(claim.RoleTester, "LEGION-3", "outbox:41"), issue: "LEGION-3",
					architect: "LEGION-1", why: why, commands: unheardCommands(mustClaimToken(t, "LEGION-3", claim.RoleTester), false)})
				r.wantUnheard(unheardWant{told: second, sentences: unheardSentences(claim.RolePlanner, "LEGION-2", "outbox:52"), issue: "LEGION-2",
					architect: "LEGION-1", why: why, commands: unheardCommands(mustClaimToken(t, "LEGION-2", claim.RolePlanner), false)})
				for _, row := range []record.OutboxRow{firstRow, secondRow} {
					if !r.unheardMarked(record.OutboxKey(row.ID)) {
						t.Errorf("no once-only mark of the message and the alert of telling row %d", row.ID)
					}
				}
				if waiting := r.tellings(); len(waiting) != 2 {
					t.Fatalf("the owner's telling rows %v, want both still waiting for the owner", waiting)
				}
				if told := r.listener.takenBy(root); len(told) != 0 {
					t.Fatalf("the suspended owner took %v, want nothing", told)
				}
				r.wantNoControllerCopy()

				r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateWorking, "")})
				r.listener.refuse(root, nil)
				r.drain(6)
				if told := r.listener.takenBy(root); !slices.Equal(told, want) {
					t.Fatalf("the resumed owner took %q, want %q in that order", told, want)
				}
				if waiting := r.tellings(); len(waiting) != 0 {
					t.Errorf("the owner's telling rows %v are still queued, want them published", waiting)
				}
				if posts, alerts := len(r.dispatch.postsTo("LEGION-3"))+len(r.dispatch.postsTo("LEGION-2")), len(r.alertsTaken()); posts != 2 || alerts != 2 {
					t.Errorf("once the owner resumed, Dispatch took %d messages and the alert topic %d alerts, want still two each", posts, alerts)
				}
				r.wantNoControllerCopy()
			})
		}
	}
}

// The owner is the tree root's architect, suspended other than by the idle release, in a tree that
// does not linger. Whatever the telling's wake then does, the telling is written on its issue and
// alerted once with why, ahead of the wake, and the controller is told nothing. Where its own exit
// suspended it and a wake reaches its issue, that wake resumes it, and the woken owner takes the
// telling once. Everywhere else the claim stays suspended by its source and the owner's row keeps
// waiting for it: the same owner whose root left the workflow while the operator runs a tree under
// its key, a leave that takes no linger, so that no wake reaches the issue (wakeableIssue); the
// same owner while a project's pause holds its resume; the same owner whose recorded session
// another claim holds, so that the rule refuses the resume the wake asks (supervise's
// resumeRefusal), and the same again with a start of it queued, which that refusal keeps queued;
// and an owner the controller, the daemon or a project release suspended, which the delivery never
// resumes. The pause stands in the supervisor's Deps.Paused alone: a notice row does not run while
// an open pause names its project, so the attempt is one leased before the pause. The operator's
// suspension is
// TestAHeldRefreshTellsItsOwnerWhoseClaimIsSuspendedByAMessageAndAnAlertAheadOfTheFence's.
func TestAHeldRefreshTellsASuspendedRootByAMessageAndAnAlertWhateverItsWakeDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                            string
		by                                              supervise.SuspendSource
		leftWorkflow, paused, sessionTaken, startQueued bool
		resumed                                         bool
	}{
		{name: "its own exit, of an issue a wake reaches", by: supervise.SuspendedByExit, resumed: true},
		{name: "its own exit, its recorded session held by another claim", by: supervise.SuspendedByExit, sessionTaken: true},
		{name: "its own exit, its session held by another claim and a start of it queued", by: supervise.SuspendedByExit, sessionTaken: true, startQueued: true},
		{name: "its own exit, its root out of the workflow under the operator's tree", by: supervise.SuspendedByExit, leftWorkflow: true},
		{name: "its own exit, while the project is paused", by: supervise.SuspendedByExit, paused: true},
		{name: "the controller", by: supervise.SuspendedByController},
		{name: "the daemon", by: supervise.SuspendedByDaemon},
		{name: "a project release", by: supervise.SuspendedByProjectRelease},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{})
			if tc.leftWorkflow {
				r.leaveUnderOperator()
			}
			owner := r.architectOf("LEGION-1", supervise.StateSuspended, tc.by)
			r.withClaims([]supervise.Claim{owner})
			if tc.paused {
				r.runner.supervisor.deps.Paused = func() (int64, bool) { return 7, true }
			}
			if tc.sessionTaken {
				takeSessions(t, r.runner.supervisor, owner.Session)
			}
			if tc.startQueued {
				r.queueExitWakeStart(owner)
			}
			machine, found := r.runner.supervisor.Machine(owner.Token)
			if !found {
				t.Fatalf("no machine supervises %s", owner.Token)
			}
			root := architectTopic(t, "LEGION-1")
			r.listener.refuse(root, unheardNoHolder(root))
			told := unheardTelling(claim.RoleTester, "LEGION-3", phase.Testing, "outbox:41")
			row := r.queue("LEGION-3", told)
			r.drain(3)

			r.wantUnheard(unheardWant{told: told, sentences: unheardSentences(claim.RoleTester, "LEGION-3", "outbox:41"), issue: "LEGION-3",
				architect: "LEGION-1", why: "its architect's claim is suspended", commands: unheardCommands(mustClaimToken(t, "LEGION-3", claim.RoleTester), false)})
			if !r.unheardMarked(record.OutboxKey(row.ID)) {
				t.Errorf("no once-only mark of the message and the alert of telling row %d", row.ID)
			}
			held := machine.View()
			if !tc.resumed {
				if held.State != supervise.StateSuspended || held.SuspendedBy != tc.by {
					t.Fatalf("the owner's claim is %s by %q, want it still suspended by %q: the telling's wake resumes nothing", held.State, held.SuspendedBy, tc.by)
				}
				if waiting := r.tellings(); len(waiting) != 1 {
					t.Fatalf("the owner's telling rows %v, want the one still waiting for the owner", waiting)
				}
				if tc.startQueued {
					var lastError string
					if err := r.pool.QueryRow(r.ctx, "select last_error from outbox where id = $1", row.ID).Scan(&lastError); err != nil {
						t.Fatalf("read the last error of telling row %d: %v", row.ID, err)
					}
					if want := "waits for the start queued for LEGION-1's architect"; !strings.Contains(lastError, want) {
						t.Errorf("telling row %d's last error is %q, want the wait for the queued start (%q)", row.ID, lastError, want)
					}
				}
				if taken := r.listener.takenBy(root); len(taken) != 0 {
					t.Fatalf("the suspended owner took %v, want nothing", taken)
				}
				r.wantNoControllerCopy()
				return
			}
			if held.State == supervise.StateSuspended {
				t.Fatalf("after the telling's attempts the owner's claim is %s by %q, want it resumed by the telling's wake", held.State, held.SuspendedBy)
			}
			r.listener.refuse(root, nil)
			r.drain(3)
			if taken, want := r.listener.takenBy(root), []string{string(told.Kind) + ": " + told.Reason}; !slices.Equal(taken, want) {
				t.Fatalf("the woken owner took %q, want %q once", taken, want)
			}
			if waiting := r.tellings(); len(waiting) != 0 {
				t.Errorf("the owner's telling rows %v are still queued, want the one published", waiting)
			}
			if posts, alerts := len(r.dispatch.postsTo("LEGION-3")), len(r.alertsTaken()); posts != 1 || alerts != 1 {
				t.Errorf("once the owner resumed, Dispatch took %d messages and the alert topic %d alerts, want still one each", posts, alerts)
			}
			r.wantNoControllerCopy()
		})
	}
}

// The owner's claim was suspended by the idle release, so the telling wakes its pod and waits, and
// the woken owner is told; nothing is written on the issue, nothing is alerted and the controller
// is told nothing.
func TestAHeldRefreshTellsItsOwnerTheIdleReleaseStoppedByWakingIt(t *testing.T) {
	t.Parallel()
	r := newCloseWaitRig(t, claim.RoleTester)
	registerProjectControllerAs(t, r.pool.Config().ConnString(), "LEGION", "ses_controller")
	r.publisher.holds(legionController, "ses_controller")
	r.release()
	told := unheardTelling(claim.RoleTester, "LEGION-2", phase.Verifying, "outbox:41")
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
	var written int
	if err := r.pool.QueryRow(t.Context(), `select (select count(*) from outbox where kind = $1 or (kind = $2 and payload->>'kind' in ($3, $4)))
		+ (select count(*) from processed_events where source = 'refresh-held-unheard')`,
		string(record.OutboxKindDispatchMessage), string(record.OutboxKindControllerNotice),
		string(record.RefreshHeldNotice), string(record.RefreshHeldAlertNotice)).Scan(&written); err != nil {
		t.Fatalf("count the messages, alerts and controller copies: %v", err)
	}
	if written != 0 {
		t.Fatalf("%d message, alert, controller copy rows and marks of the telling, want none for an owner the idle release stopped", written)
	}
}
