package daemon

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// heldAlertIssue is the issue of the held role whose telling every alert test hands to the
// controller: no architect is found for it, which is a hand-off ending.
const heldAlertIssue = "LEGION-9"

// heldAlertTelling is the telling of the implementer of heldAlertIssue every alert test queues.
func heldAlertTelling() record.Notice {
	return heldCopyTelling(claim.RoleImplementer, heldAlertIssue, phase.Implementing, "outbox:41")
}

// handOver queues told on heldAlertIssue and drains the outbox once, which hands it to the
// controller: it fails the test unless the controller's copy is queued and the owner's row ended.
func (r *heldCopyRig) handOver(told record.Notice) {
	r.t.Helper()
	r.queue(heldAlertIssue, told)
	r.drain(1)
	if copies, tellings := r.copies(), r.tellings(); len(copies) != 1 || len(tellings) != 0 {
		r.t.Fatalf("after the owner's row ran, controller copy rows %v and telling rows %v; want one copy and the telling ended", copies, tellings)
	}
}

// refuseAlerts has the alert topic refuse every publish from now on, or take them again.
func (r *heldCopyRig) refuseAlerts(refusing bool) {
	r.topic.mu.Lock()
	defer r.topic.mu.Unlock()
	r.topic.refusing = refusing
}

// oneAlert fails the test unless exactly one refresh-held-alert row is queued, and answers its id.
func (r *heldCopyRig) oneAlert() int64 {
	r.t.Helper()
	alerts := r.alerts()
	if len(alerts) != 1 {
		r.t.Fatalf("refresh-held-alert rows %v, want one", alerts)
	}
	return alerts[0]
}

// wantAlertLines fails the test unless the route wrote lines alert lines of row id, each naming
// the held role and its issue and carrying told's words.
func (r *heldCopyRig) wantAlertLines(told record.Notice, id int64, lines int) {
	r.t.Helper()
	written := r.alertLines()
	if len(written) != lines {
		r.t.Errorf("the route wrote %d alert lines of refresh-held-alert, want %d: %v", len(written), lines, written)
	}
	for _, line := range written {
		if line["issue"] != heldAlertIssue || line["role"] != string(told.Role) || line["key"] != "outbox/"+strconv.FormatInt(id, 10) {
			r.t.Errorf("the alert line %v, want issue %s, role %s and key outbox/%d", line, heldAlertIssue, told.Role, id)
		}
		if text, _ := line["text"].(string); !strings.HasPrefix(text, told.Reason) {
			r.t.Errorf("the alert line's text is %q, want the telling's words first", text)
		}
	}
}

// wantAlertTaken fails the test unless the alert topic took one refresh-held-alert, that of row
// id, naming the held role, its issue and the hold's start, with told's words.
func (r *heldCopyRig) wantAlertTaken(told record.Notice, id int64) {
	r.t.Helper()
	taken := r.alertsTaken()
	if len(taken) != 1 {
		r.t.Fatalf("the alert topic took %d refresh-held-alerts, want one: %v", len(taken), taken)
	}
	want := map[string]string{"key": "legion/LEGION/outbox/" + strconv.FormatInt(id, 10),
		"summary": "refresh-held-alert on " + heldAlertIssue + ", role " + string(told.Role) + ": " + heldCopySinceText}
	for key, value := range want {
		if taken[0][key] != value {
			r.t.Errorf("the alert's %s is %q, want %q", key, taken[0][key], value)
		}
	}
	if !strings.HasPrefix(taken[0]["instructions"], told.Reason) {
		r.t.Errorf("the alert's instructions are %q, want the telling's words first", taken[0]["instructions"])
	}
}

// wantCopyWaits fails the test unless the controller's copy is still queued and unpublished.
func (r *heldCopyRig) wantCopyWaits() {
	r.t.Helper()
	if copies, taken := r.copies(), r.copiesTaken(); len(copies) != 1 || len(taken) != 0 {
		r.t.Fatalf("controller copy rows %v and copies taken %v, want the one copy still waiting", copies, taken)
	}
}

// wantCopyTaken fails the test unless the controller's role topic took told's copy once and the
// copy's row is gone.
func (r *heldCopyRig) wantCopyTaken(told record.Notice) {
	r.t.Helper()
	taken := r.copiesTaken()
	if len(taken) != 1 {
		r.t.Fatalf("the controller's role topic took %d copies, want one", len(taken))
	}
	wantHeldCopy(r.t, taken[0], told, heldCopySentences(told.Role, heldAlertIssue, "outbox:41"))
	if copies := r.copies(); len(copies) != 0 {
		r.t.Errorf("controller copy rows %v still queued, want the copy published", copies)
	}
}

// alertsWhileTheCopyWaits is what the three no-publish cases share: the telling is handed to the
// controller, whose copy cannot be published; exactly one refresh-held-alert row is queued, and the
// route takes one alert from it with the telling's words, the held role and issue and the hold's
// start; later attempts, and a new outbox over the same store, queue and publish no more, and the
// copy keeps waiting. Once live makes the copy publishable, it is published once.
func (r *heldCopyRig) alertsWhileTheCopyWaits(live func()) {
	r.t.Helper()
	told := heldAlertTelling()
	r.handOver(told)
	r.drain(1)
	id := r.oneAlert()
	r.drain(1)
	r.wantAlertTaken(told, id)
	r.wantAlertLines(told, id, 1)
	r.drain(3)
	again := r.newRunner(r.runner.records)
	for range 3 {
		if err := again.RunOnce(r.ctx); err != nil {
			r.t.Fatalf("drain a new outbox over the same store: %v", err)
		}
		r.clock = r.clock.Add(2 * time.Minute)
	}
	if alerts := r.alerts(); len(alerts) != 0 {
		r.t.Errorf("refresh-held-alert rows %v after later attempts, want none queued again", alerts)
	}
	r.wantAlertTaken(told, id)
	r.wantAlertLines(told, id, 1)
	r.wantCopyWaits()

	live()
	r.drain(1)
	r.wantCopyTaken(told)
	if attempts := r.listener.attemptsOf(controllerRoleTopic); attempts != 1 {
		r.t.Errorf("%d publishes to the controller's role topic, want one", attempts)
	}
	r.wantAlertTaken(told, id)
}

// No controller is registered, and the held role's telling reaches a hand-off ending.
// The controller's copy is queued, and the route takes exactly one refresh-held-alert of it, keyed
// by the alert's row, whose role, issue and hold's start are the telling's own: the start the
// store kept for the held launch, though another held claim of the same role and issue (a
// numbered agent) and a later launch of the same claim each stand beside it with a start of their
// own. No later attempt and no new outbox over the same store alerts again; the copy waits, each
// wait settle's own line, until a registered session holds the controller's role live, and is
// published once.
func TestAHeldRefreshTellsItsOwnerByAnAlertWhileNoControllerIsRegistered(t *testing.T) {
	t.Parallel()
	r := newHeldCopyRig(t, heldCopyOptions{unregistered: true})
	held := mustClaimToken(t, heldAlertIssue, claim.RoleImplementer)
	numbered, err := claim.AgentToken("legion", heldAlertIssue, claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber))
	if err != nil {
		t.Fatalf("the numbered implementer's token: %v", err)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, start := range []struct {
			token      claim.Token
			generation uint64
			at         time.Time
		}{{held, 3, heldCopySince}, {numbered, 1, heldCopySince.Add(-time.Hour)}, {held, 4, heldCopySince.Add(time.Hour)}} {
			if _, err := store.StartStaleRefreshHold(ctx, tx, start.token, start.generation, start.at); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("keep the holds' starts: %v", err)
	}
	r.alertsWhileTheCopyWaits(r.registerController)
	var waits int
	for _, line := range loggedMessages(t, r.logged.String(), "outbox row waits") {
		if line["kind"] == string(record.OutboxKindControllerNotice) {
			waits++
		}
	}
	if waits == 0 {
		t.Errorf("settle wrote no \"outbox row waits\" line of the controller's copy, want its own line of the wait")
	}
}

// A controller is registered, but its session does not hold the controller's role live: no session
// holds it, its holder is unresponsive, or another session holds it live. The outcome is the one
// where no controller is registered, as a copy of its own, until the registered session holds the
// role live.
func TestAHeldRefreshTellsItsOwnerByAnAlertWhileTheControllersSessionIsGone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, holder, state string
	}{
		{"no holder", "", ""},
		{"an unresponsive holder", "ses_controller", notify.StateUnresponsive},
		{"another session holding the role live", "ses_other", notify.StateLive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldCopyRig(t, heldCopyOptions{})
			r.listener.holds(legionController, tc.holder, tc.state)
			r.alertsWhileTheCopyWaits(func() { r.listener.holds(legionController, "ses_controller", notify.StateLive) })
		})
	}
}

// Under `controller: daemon`, a registered, live controller holds the role topic, but the daemon's
// controller claim does not hold its session, which another claim recorded first (as
// TestTheControllerRoleTopicIsHeldOnlyToTheDaemonsOwnController builds it). The outcome is the one
// where no controller is registered, as a copy of its own; once that name is settled, the copy is
// published once.
func TestAHeldRefreshTellsItsOwnerByAnAlertWhileTheDaemonsControllerDoesNotHoldItsSession(t *testing.T) {
	t.Parallel()
	r := newHeldCopyRig(t, heldCopyOptions{launched: true})
	claimStore := r.withClaims(nil, "ses_controller")
	r.alertsWhileTheCopyWaits(func() {
		holder := supervise.Claim{Token: mustClaimToken(t, "LEGION-943", claim.RoleImplementer), Project: "legion"}
		if _, err := claimStore.ReleaseHolds(r.ctx, holder, supervise.RecordedHolds("ses_controller", "")); err != nil {
			t.Fatalf("settle the name ses_controller: %v", err)
		}
	})
}

// No alert topic and no live controller. The alert row writes one alert line and the
// route's ERROR line, and ends with the outbox's own ERROR line; no further alert is written. The
// copy's row stays, and reaches the controller once a registered session holds the role live.
func TestAHeldRefreshTellsItsOwnerByAnAlertLineWhereNoAlertTopicIsSet(t *testing.T) {
	t.Parallel()
	r := newHeldCopyRig(t, heldCopyOptions{unregistered: true, noTopic: true})
	told := heldAlertTelling()
	r.handOver(told)
	r.drain(1)
	id := r.oneAlert()
	r.drain(1)
	if alerts := r.alerts(); len(alerts) != 0 {
		t.Fatalf("refresh-held-alert rows %v after the route found no topic, want the alert's row ended", alerts)
	}
	r.drain(3)
	r.wantAlertLines(told, id, 1)
	for _, msg := range []string{alertline.NoRecipientMessage, "outbox alert finished undelivered"} {
		var written int
		for _, line := range loggedMessages(t, r.logged.String(), msg) {
			if line["kind"] == string(record.RefreshHeldAlertNotice) {
				written++
				if line["level"] != "ERROR" {
					t.Errorf("the line %v, want it at ERROR", line)
				}
			}
		}
		if written != 1 {
			t.Errorf("%d lines %q of the alert, want one", written, msg)
		}
	}
	r.wantCopyWaits()
	r.registerController()
	r.drain(1)
	r.wantCopyTaken(told)
}

// An alert topic that refuses the first publish, and no live controller. The alert row
// stays at the refused publish and is published at a later attempt, once, with an alert line at
// each attempt; the copy still waits.
func TestAHeldRefreshTellsItsOwnerByAnAlertTheTopicTakesAtALaterAttempt(t *testing.T) {
	t.Parallel()
	r := newHeldCopyRig(t, heldCopyOptions{unregistered: true})
	r.refuseAlerts(true)
	told := heldAlertTelling()
	r.handOver(told)
	r.drain(1)
	id := r.oneAlert()
	r.drain(1)
	if alerts, taken := r.alerts(), r.alertsTaken(); len(alerts) != 1 || len(taken) != 0 {
		t.Fatalf("after the refused publish, refresh-held-alert rows %v and alerts taken %v; want the alert's row kept and nothing taken", alerts, taken)
	}
	r.wantCopyWaits()
	r.refuseAlerts(false)
	r.drain(3)
	r.wantAlertTaken(told, id)
	r.wantAlertLines(told, id, 2)
	if alerts := r.alerts(); len(alerts) != 0 {
		t.Errorf("refresh-held-alert rows %v once the topic took the alert, want none", alerts)
	}
	r.wantCopyWaits()
}

// The listener refuses the controller's copy itself. The copy ends with its own refusal at that
// attempt, and one alert row is queued, whose alert is published once: at once where the topic
// takes it, or at a later attempt where the topic refuses its first publish. No second copy is
// queued, and the controller's topic is asked once.
func TestAHeldRefreshTellsItsOwnerByAnAlertWhenTheListenerRefusesTheControllersCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		refusesFirst  bool
		alertAttempts int
	}{
		{"L4l8 the topic takes the alert", false, 1},
		{"L4l9 the topic refuses the alert's first publish", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldCopyRig(t, heldCopyOptions{})
			r.listener.refuse(controllerRoleTopic, notify.ErrMessageRefused{Status: 400, Message: "payload.reason: must be at most 4096 characters"})
			r.refuseAlerts(tc.refusesFirst)
			told := heldAlertTelling()
			r.handOver(told)
			r.drain(1)
			if copies := r.copies(); len(copies) != 0 {
				t.Fatalf("controller copy rows %v after the listener refused the copy, want it ended at that attempt", copies)
			}
			var refused int
			for _, line := range loggedMessages(t, r.logged.String(), messageRefusedLine) {
				if line["kind"] == string(record.OutboxKindControllerNotice) {
					refused++
				}
			}
			if refused != 1 {
				t.Errorf("%d refused-message lines of the copy, want one", refused)
			}
			id := r.oneAlert()
			if tc.refusesFirst {
				r.drain(1)
				if alerts, taken := r.alerts(), r.alertsTaken(); len(alerts) != 1 || len(taken) != 0 {
					t.Fatalf("after the refused publish, refresh-held-alert rows %v and alerts taken %v; want the alert's row kept", alerts, taken)
				}
				r.refuseAlerts(false)
			}
			r.drain(3)
			r.wantAlertTaken(told, id)
			r.wantAlertLines(told, id, tc.alertAttempts)
			if copies, alerts := r.copies(), r.alerts(); len(copies) != 0 || len(alerts) != 0 {
				t.Errorf("controller copy rows %v and refresh-held-alert rows %v, want none queued again", copies, alerts)
			}
			if attempts := r.listener.attemptsOf(controllerRoleTopic); attempts != 1 {
				t.Errorf("%d publishes to the controller's role topic, want the one refused", attempts)
			}
		})
	}
}

// The topic refuses every post, and no controller is live; then a registered, live
// controller holds the role. The copy reaches the controller at its next attempt, while the alert
// row still waits; once the topic takes a post, the alert is published once, and no second alert
// row is queued.
func TestAHeldRefreshTellsItsOwnerThroughTheControllerOnceItIsLiveWhileTheAlertStillWaits(t *testing.T) {
	t.Parallel()
	r := newHeldCopyRig(t, heldCopyOptions{unregistered: true})
	r.refuseAlerts(true)
	told := heldAlertTelling()
	r.handOver(told)
	r.drain(1)
	id := r.oneAlert()
	r.drain(1)
	r.wantCopyWaits()
	r.registerController()
	r.drain(1)
	r.wantCopyTaken(told)
	if alerts, taken := r.alerts(), r.alertsTaken(); len(alerts) != 1 || len(taken) != 0 {
		t.Fatalf("once the copy was published, refresh-held-alert rows %v and alerts taken %v; want the alert's row still waiting", alerts, taken)
	}
	r.refuseAlerts(false)
	r.drain(3)
	r.wantAlertTaken(told, id)
	if alerts := r.alerts(); len(alerts) != 0 {
		t.Errorf("refresh-held-alert rows %v, want none queued again", alerts)
	}
}

// At a refused copy, the alert's queue fails once with a store error (a fault
// stand-in). The copy's row runs again, rather than end on its refusal, queues one alert row, and
// then ends with its refusal; one alert is published.
func TestAHeldRefreshTellsItsOwnerByAnAlertQueuedAgainAfterTheStoreRefusedIt(t *testing.T) {
	t.Parallel()
	fault := &heldCopyAlertFault{fails: 1}
	r := newHeldCopyRig(t, heldCopyOptions{records: func(records record.Store) record.Store {
		fault.Store = records
		return fault
	}})
	r.listener.refuse(controllerRoleTopic, notify.ErrMessageRefused{Status: 400, Message: "payload.reason: must be at most 4096 characters"})
	told := heldAlertTelling()
	r.handOver(told)
	r.drain(1)
	if copies, alerts := r.copies(), r.alerts(); len(copies) != 1 || len(alerts) != 0 {
		t.Fatalf("after the alert's queue failed, controller copy rows %v and refresh-held-alert rows %v; want the copy kept to run again and no alert", copies, alerts)
	}
	r.drain(1)
	if copies := r.copies(); len(copies) != 0 {
		t.Fatalf("controller copy rows %v after its second refused attempt, want it ended", copies)
	}
	id := r.oneAlert()
	r.drain(3)
	r.wantAlertTaken(told, id)
	if attempts := r.listener.attemptsOf(controllerRoleTopic); attempts != 2 {
		t.Errorf("%d publishes to the controller's role topic, want the two refused", attempts)
	}
	if alerts := r.alerts(); len(alerts) != 0 {
		t.Errorf("refresh-held-alert rows %v, want none queued again", alerts)
	}
}

// A registered, live controller holds the role topic, and the copy's publish fails once
// with an error that is neither a wait nor a refusal (a listener outage). One alert row is queued
// and its alert is published once; the copy is tried again and reaches the controller once the
// publish succeeds; no second alert row is queued.
func TestAHeldRefreshTellsItsOwnerByAnAlertWhenTheCopysPublishFails(t *testing.T) {
	t.Parallel()
	r := newHeldCopyRig(t, heldCopyOptions{})
	r.listener.refuseNext(controllerRoleTopic, errors.New("publish to the listener: dial tcp 127.0.0.1:13370: connect: connection refused"))
	told := heldAlertTelling()
	r.handOver(told)
	r.drain(1)
	id := r.oneAlert()
	r.wantCopyWaits()
	r.drain(3)
	r.wantCopyTaken(told)
	r.wantAlertTaken(told, id)
	if alerts := r.alerts(); len(alerts) != 0 {
		t.Errorf("refresh-held-alert rows %v, want none queued again", alerts)
	}
}
