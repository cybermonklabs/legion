package daemon

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// unheardIssue is the issue of the held role whose telling the tests of this file queue: no
// architect is found for it, which is an undelivered ending, so its owner's row ends after the
// message and the alert are queued.
const unheardIssue = "LEGION-9"

// unheardIssueTelling is the telling of the implementer of unheardIssue, and unheardIssueWant what its
// message and alert say.
func unheardIssueTelling() record.Notice {
	return unheardTelling(claim.RoleImplementer, unheardIssue, phase.Implementing, "outbox:41")
}

func unheardIssueWant(t *testing.T) unheardWant {
	return unheardWant{told: unheardIssueTelling(), sentences: unheardSentences(claim.RoleImplementer, unheardIssue, "outbox:41"),
		issue: unheardIssue, why: "the issue has no architect the notice can reach",
		commands: unheardCommands(mustClaimToken(t, unheardIssue, claim.RoleImplementer), false)}
}

// suspendedOwner suspends the root's architect by the operator, whose topic no live session holds:
// the ending where the owner's row keeps waiting after the message and the alert are queued.
func suspendedOwner(r *unheardRig) {
	r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByOperator)})
	rootUnheld(r)
}

// suspendedWant is what the message and the alert of the implementer of LEGION-2's telling say,
// which waits on the suspended owner.
func suspendedWant(t *testing.T) unheardWant {
	return unheardWant{told: unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41"),
		sentences: unheardSentences(claim.RoleImplementer, "LEGION-2", "outbox:41"), issue: "LEGION-2", architect: "LEGION-1",
		why: "its architect's claim is suspended", commands: unheardCommands(mustClaimToken(t, "LEGION-2", claim.RoleImplementer), false)}
}

// refuseAlerts has the alert topic refuse every publish from now on, or take them again.
func (r *unheardRig) refuseAlerts(refusing bool) {
	r.topic.mu.Lock()
	defer r.topic.mu.Unlock()
	r.topic.refusing = refusing
}

// wantNothingQueued fails the test unless no message row, no alert row and no once-only mark of the
// telling under key stand, while the owner's telling row does.
func (r *unheardRig) wantNothingQueued(key string) {
	r.t.Helper()
	if messages, alerts := r.messages(), r.alerts(); len(messages) != 0 || len(alerts) != 0 {
		r.t.Errorf("message rows %v and alert rows %v after the failed run, want none", messages, alerts)
	}
	if r.unheardMarked(key) {
		r.t.Errorf("the once-only mark under %s stands after the failed run, want it rolled back with the rows", key)
	}
	if tellings := r.tellings(); len(tellings) != 1 {
		r.t.Errorf("the owner's telling rows %v after the failed run, want the one row standing for its next run", tellings)
	}
}

// At an ending, the queue of the message alone (L4m) or of the alert alone (L4m1) fails once, as a
// store that fails the write: the run writes no mark, no message row and no alert row, and the
// owner's row stands. Its next run queues both and the mark, and Dispatch and the alert topic each
// take one.
func TestAHeldRefreshTellsItsOwnerByAMessageAndAnAlertQueuedAgainAfterAQueueFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		message bool
	}{
		{name: "L4m the message's queue fails", message: true},
		{name: "L4m1 the alert's queue fails"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{records: func(records record.Store) record.Store {
				return &unheardWriteFault{Store: records, message: tc.message, fails: 1}
			}})
			row := r.queue(unheardIssue, unheardIssueTelling())
			key := record.OutboxKey(row.ID)
			r.drain(1)
			r.wantNothingQueued(key)

			r.drain(4)
			r.wantUnheard(unheardIssueWant(t))
			if !r.unheardMarked(key) {
				t.Errorf("no once-only mark under %s after the run that queued the message and the alert", key)
			}
			if tellings := r.tellings(); len(tellings) != 0 {
				t.Errorf("the owner's telling rows %v, want the row ended", tellings)
			}
		})
	}
}

// The outbox runs the owner's row again after the message and the alert were queued (its finish
// lost), and then a restarted daemon's outbox runs over the same store: Dispatch takes one message
// and the alert topic one alert, and no second row of either is queued.
func TestAHeldRefreshTellsItsOwnerByOneMessageAndOneAlertAcrossARunAgainAndARestart(t *testing.T) {
	t.Parallel()
	r := newUnheardRig(t, unheardOptions{})
	row := r.queue(unheardIssue, unheardIssueTelling())
	r.runLost(row)
	if messages, alerts := r.messages(), r.alerts(); len(messages) != 1 || len(alerts) != 1 {
		t.Fatalf("after the run whose finish was lost, message rows %v and alert rows %v; want one each", messages, alerts)
	}
	r.runLost(row)
	r.runner = r.newRunner(r.runner.records)
	r.withClaims(nil)
	r.drain(4)
	r.wantUnheard(unheardIssueWant(t))
	r.wantNoControllerCopy()
}

// Dispatch does not answer the message's posts while the owner's claim is suspended: the alert is
// taken at once while the message is still owed, and the owner's row keeps waiting. The owner
// resumes while the message is still owed and is told; then Dispatch answers, and the message is
// written once.
func TestAHeldRefreshTellsItsOwnerByAnAlertWhileDispatchDoesNotAnswerTheMessage(t *testing.T) {
	t.Parallel()
	r := newUnheardRig(t, unheardOptions{})
	suspendedOwner(r)
	r.dispatch.refuse(errors.New("post Dispatch message: context deadline exceeded"))
	want := suspendedWant(t)
	r.queue("LEGION-2", want.told)
	r.drain(2)
	if alerts := r.alertsOn("LEGION-2"); len(alerts) != 1 {
		t.Fatalf("the alert topic took %d alerts while Dispatch does not answer, want one", len(alerts))
	}
	if messages, posts := r.messages(), r.dispatch.postsTo("LEGION-2"); len(messages) != 1 || len(posts) != 0 || r.dispatch.asked() == 0 {
		t.Fatalf("message rows %v, %d posts taken of %d asked; want the message still owed after a post Dispatch did not answer", messages, len(posts), r.dispatch.asked())
	}
	if tellings := r.tellings(); len(tellings) != 1 {
		t.Fatalf("the owner's telling rows %v, want the row still waiting for the owner", tellings)
	}

	r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateWorking, "")})
	r.listener.refuse(architectTopic(t, "LEGION-1"), nil)
	r.drain(3)
	if told := r.listener.taken(architectTopic(t, "LEGION-1"), record.RefreshHeldNotice); len(told) != 1 || told[0].Reason != want.told.Reason {
		t.Fatalf("the resumed owner took %v, want the telling once", told)
	}
	if messages := r.messages(); len(messages) != 1 {
		t.Fatalf("message rows %v once the owner was told, want the message still owed", messages)
	}

	r.dispatch.refuse(nil)
	r.drain(3)
	r.wantUnheard(want)
	r.wantNoControllerCopy()
}

// Dispatch refuses the daemon's credential (403) at the message's first post: the message's row is
// tried again and written once, and the alert is taken once.
func TestAHeldRefreshTellsItsOwnerByAMessageTriedAgainAfterDispatchRefusedTheCredential(t *testing.T) {
	t.Parallel()
	r := newUnheardRig(t, unheardOptions{})
	r.dispatch.refuse(&dispatch.Error{Status: http.StatusForbidden, Code: "FORBIDDEN", Message: "the token is not allowed"})
	r.queue(unheardIssue, unheardIssueTelling())
	r.drain(2)
	messages := r.messages()
	if len(messages) != 1 || r.dispatch.asked() == 0 {
		t.Fatalf("message rows %v after %d refused posts, want the row kept to be tried again", messages, r.dispatch.asked())
	}
	if alerts := r.alertsOn(unheardIssue); len(alerts) != 1 {
		t.Fatalf("the alert topic took %d alerts while Dispatch refuses the credential, want one", len(alerts))
	}
	r.dispatch.refuse(nil)
	r.drain(3)
	r.wantUnheard(unheardIssueWant(t))
}

// Dispatch refuses the message for good (a coded 4xx other than 401 and 403: the issue is gone):
// the message's row ends with one line at ERROR that names it, and the alert is still published
// once.
func TestAHeldRefreshTellsItsOwnerByAnAlertWhereDispatchRefusesTheMessageForGood(t *testing.T) {
	t.Parallel()
	r := newUnheardRig(t, unheardOptions{})
	r.dispatch.refuse(&dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound, Message: "issue not found"})
	r.queue(unheardIssue, unheardIssueTelling())
	r.drain(4)
	messages := r.messageIDs[unheardIssue]
	if len(messages) != 1 {
		t.Fatalf("message rows %v were queued, want one", messages)
	}
	if left := r.messages(); len(left) != 0 {
		t.Errorf("message rows %v still queued, want the refused row ended", left)
	}
	var refused []map[string]any
	for _, line := range loggedMessages(t, r.logged.String(), "outbox Dispatch message refused and dropped; its architect is told") {
		if line["row"] == float64(messages[0]) {
			refused = append(refused, line)
		}
	}
	if len(refused) != 1 || refused[0]["level"] != "ERROR" || refused[0]["issue"] != unheardIssue {
		t.Errorf("the lines of the refused message row %d are %v, want one at ERROR naming %s", messages[0], refused, unheardIssue)
	}
	alerts := r.alertsOn(unheardIssue)
	if len(alerts) != 1 {
		t.Fatalf("the alert topic took %d alerts, want one", len(alerts))
	}
	if want := "legion/LEGION/outbox/" + strconv.FormatInt(r.alertIDs[unheardIssue][0], 10); alerts[0]["key"] != want {
		t.Errorf("the alert's key is %q, want %q", alerts[0]["key"], want)
	}
	words, _, _ := strings.Cut(alerts[0]["instructions"], "\nnotice: ")
	r.wantUnheardWords("the alert", words, unheardIssueWant(t))
}

// The alert topic refuses every publish until the test lets one through: while the alert is owed,
// the message is written once and the owner's row ends (no architect for the issue) or keeps
// waiting (an owner whose claim is suspended), as the ending says; the alert is then published once
// at a later attempt, with its summary and its row's key.
func TestAHeldRefreshTellsItsOwnerByAMessageWhileTheAlertTopicRefusesTheAlert(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		owner   func(r *unheardRig)
		want    func(t *testing.T) unheardWant
		waiting int
	}{
		{name: "no architect for the issue", want: unheardIssueWant},
		{name: "an owner whose claim is suspended", owner: suspendedOwner, want: suspendedWant, waiting: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{})
			if tc.owner != nil {
				tc.owner(r)
			}
			want := tc.want(t)
			r.refuseAlerts(true)
			r.queue(want.issue, want.told)
			r.drain(3)
			if posts := r.dispatch.postsTo(want.issue); len(posts) != 1 {
				t.Fatalf("Dispatch took %d messages while the alert topic refuses, want one", len(posts))
			}
			if alerts, taken := r.alerts(), r.alertsTaken(); len(alerts) != 1 || len(taken) != 0 {
				t.Fatalf("alert rows %v and alerts taken %v while the topic refuses, want the alert row kept and nothing taken", alerts, taken)
			}
			if tellings := r.tellings(); len(tellings) != tc.waiting {
				t.Fatalf("the owner's telling rows %v while the alert is owed, want %d", tellings, tc.waiting)
			}
			r.refuseAlerts(false)
			r.drain(3)
			r.wantUnheard(want)
			if alerts := r.alerts(); len(alerts) != 0 {
				t.Errorf("alert rows %v once the topic took the alert, want none", alerts)
			}
		})
	}
}

// No alert topic: the alert row writes one alert line and the route's ERROR line, and ends with the
// outbox's own ERROR line; no further alert is written. The message is written once.
func TestAHeldRefreshTellsItsOwnerByAnAlertLineWhereNoAlertTopicIsSet(t *testing.T) {
	t.Parallel()
	r := newUnheardRig(t, unheardOptions{noTopic: true})
	r.queue(unheardIssue, unheardIssueTelling())
	r.drain(4)
	want := unheardIssueWant(t)
	if alerts := r.alerts(); len(alerts) != 0 {
		t.Fatalf("refresh-held-alert rows %v after the route found no topic, want the alert's row ended", alerts)
	}
	alerts := r.alertIDs[unheardIssue]
	if len(alerts) != 1 {
		t.Fatalf("refresh-held-alert rows %v were queued, want one", alerts)
	}
	lines := r.alertLines()
	if len(lines) != 1 || lines[0]["issue"] != unheardIssue || lines[0]["role"] != string(claim.RoleImplementer) ||
		lines[0]["key"] != "outbox/"+strconv.FormatInt(alerts[0], 10) {
		t.Fatalf("the alert lines are %v, want one naming %s, the implementer and outbox/%d", lines, unheardIssue, alerts[0])
	}
	text, _ := lines[0]["text"].(string)
	words, _, _ := strings.Cut(text, "\nnotice: ")
	r.wantUnheardWords("the alert line", words, want)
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
	posts := r.dispatch.postsTo(unheardIssue)
	if len(posts) != 1 {
		t.Fatalf("Dispatch took %d messages, want one", len(posts))
	}
}
