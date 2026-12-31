package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestDispatchDecidesAPrivateRecordThatItsProjectLetsThrough: two sessions follow every project's
// records, and only one's token names PRIV. While the stored answer is restricted, Dispatch refuses
// that one the first record of PRIV and allows it the second: the first is acknowledged and counted,
// so it holds back nothing, and the second arrives. Nobody asks Dispatch about the other session,
// which its projects refuse both records. Control: while the answer is open, nobody asks at all, and
// both records arrive.
func TestDispatchDecidesAPrivateRecordThatItsProjectLetsThrough(t *testing.T) {
	t.Parallel()
	const (
		broad   = "notifications.dispatch.record.>"
		subject = "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded"
		hidden  = "the-hidden-record"
		shown   = "the-shown-record"
	)
	for _, row := range []struct {
		answer  string
		asked   []string
		refused int64
	}{
		{bus.PrivacyAnswerRestricted, []string{hidden, shown}, 1},
		{bus.PrivacyAnswerOpen, nil, -1},
	} {
		t.Run(row.answer, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRigWith(t, privateRigOptions{nakDelay: 20 * time.Millisecond})
			rig.makePrivate(t, "PRIV")
			var mu sync.Mutex
			asked := map[string][]string{}
			listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Item == nil {
					return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
				}
				mu.Lock()
				defer mu.Unlock()
				if questions := asked[request.Session]; !slices.Contains(questions, request.Item.EventID) {
					asked[request.Session] = append(questions, request.Item.EventID)
				}
				return bus.DispatchSessionAccessAnswer{Allowed: request.Item.EventID != hidden}, nil
			})
			if row.answer != bus.PrivacyAnswerRestricted {
				rigPrivacyAnswer(t, rig, row.answer)
			}
			owner := startSessionStandIn(t, rig.url, privOwner, answerDone)
			other := startSessionStandIn(t, rig.url, privIntruder, answerDone)
			requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner, broad), http.StatusOK, "the registration of PRIV's session")
			requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder, broad), http.StatusOK, "the registration of INFRA's session")

			first := storePrivateRecord(t, rig, subject, "PRIV", "PRIV-1", "plan.recorded", hidden)
			second := storePrivateRecord(t, rig, subject, "PRIV", "PRIV-1", "plan.recorded", shown)

			want := []contracts.Envelope{first, second}
			if row.refused > 0 {
				want = want[1:]
			}
			requireFrames(t, owner.receive(t, len(want)), want...)
			marker := rig.noneThroughMarker(t, owner, privOwner)
			awaitAcked(t, rig.consumers, privOwner, marker.seq)
			rig.noneThroughMarker(t, other, privIntruder)
			if got := rig.withheld(t, withheldRecipientRefused); got != row.refused {
				t.Errorf("%d records were counted as %s, want %d", got, withheldRecipientRefused, row.refused)
			}
			if got := rig.withheld(t, withheldPrivateProject); got != 2 {
				t.Errorf("%d records were counted as %s, want both of INFRA's session", got, withheldPrivateProject)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(asked[privOwner], row.asked) || len(asked[privIntruder]) != 0 {
				t.Errorf("Dispatch was asked %v for PRIV's session and %v for INFRA's, want %v and nothing", asked[privOwner], asked[privIntruder], row.asked)
			}
		})
	}
}

// TestAnExpiredPrivateRecordIsJudgedByItsProjectAndThenByDispatch: no project is listed as private.
// What the walk records of a private record of PRIV names the record and its ids. INFRA's session is
// not told of it, and Dispatch is not asked. PRIV's session is told of it where Dispatch allows the
// record that the question names, and never of a message under a private subject that is no valid
// record. Control: INFRA's session is told of the same facts of a record that is not private.
func TestAnExpiredPrivateRecordIsJudgedByItsProjectAndThenByDispatch(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	var refuses atomic.Bool
	asked := make(chan listenerwire.SessionAccessItem, 8)
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Named != nil {
			asked <- *request.Named
			return bus.DispatchSessionAccessAnswer{Allowed: !refuses.Load()}, nil
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	for sessionID, project := range map[string]string{privOwner: "PRIV", privIntruder: "INFRA"} {
		requireStatus(t, rig.subscribe(t, rig.namedToken(sessionID, project), sessionID), http.StatusOK, "the registration of "+sessionID)
	}
	record := privateRecordMessage(t, "PRIV")
	private, read := rig.relays.expiryFactsAndRecipient(privOwner, bus.StoredMessage{Subject: record.Subject, Data: record.Data})
	named := listenerwire.SessionAccessItem{EventID: "dispatch-41", SourceEventID: "41", Topic: record.Subject}
	if got := (listenerwire.SessionAccessItem{IssueKey: private.IssueKey, EventID: private.EventID, SourceEventID: private.SourceEventID, Topic: private.Topic}); !read ||
		!private.PrivateRecord || private.Source != "dispatch" || got != named {
		t.Fatalf("the walk records %s of a private record (its recipient facts read: %t), want a private record of Dispatch named by %+v", mustJSON(t, private), read, named)
	}
	public := private
	public.PrivateRecord = false
	invalid, read := rig.relays.expiryFactsAndRecipient(privOwner, bus.StoredMessage{Subject: record.Subject, Data: alteredEvent(t, record.Data, func(item *contracts.Envelope) {
		item.Topic = "notifications.dispatch.record.INFRA.INFRA-1.plan.recorded"
	})})
	if !read || invalid.Unread != withheldDispatchProjectUnread {
		t.Fatalf("the walk records %s of a message whose topic names another record (its recipient facts read: %t), want it unread", mustJSON(t, invalid), read)
	}
	told := func(sessionID string, facts ...session.ExpiryAccessFacts) (permitted []bool) {
		t.Helper()
		permits := rig.relays.permitsExpiry(testwait.Context(t), sessionID, facts...)
		for _, one := range facts {
			permitted = append(permitted, permits(one))
		}
		return permitted
	}
	noQuestion := func(what string) {
		t.Helper()
		select {
		case item := <-asked:
			t.Errorf("%s asked Dispatch about %+v, want no question", what, item)
		default:
		}
	}

	if got := told(privIntruder, private); got[0] {
		t.Error("INFRA's session is told of an expired private record of PRIV")
	}
	noQuestion("the judgement for INFRA's session")
	if got := told(privIntruder, public, private); !got[0] || got[1] {
		t.Errorf("INFRA's session is told of a public record: %t, and of a private one of the same facts: %t; want only the public one", got[0], got[1])
	}
	testwait.Receive(t, "the question about the public record", asked)

	if got := told(privOwner, private); !got[0] {
		t.Error("PRIV's session is not told of the expired record that Dispatch allows it")
	}
	if got := testwait.Receive(t, "the question about the private record", asked); got != named {
		t.Errorf("the listener asks Dispatch about %+v, want %+v", got, named)
	}
	refuses.Store(true)
	if verdict := rig.relays.expiryVerdicts(testwait.Context(t), privOwner, []session.ExpiryCandidate{{AccessFacts: private}})(private); verdict != frameDrops(withheldRecipientRefused) {
		t.Errorf("the expired record that Dispatch refuses PRIV's session: action %d (%q), want a drop (%q)", verdict.action, verdict.reason, withheldRecipientRefused)
	}
	testwait.Receive(t, "the question about the refused record", asked)
	refuses.Store(false)
	if got := told(privOwner, invalid); got[0] {
		t.Error("PRIV's session is told of an expired message under a private subject that is no valid record")
	}
	noQuestion("the judgement of a message that is no valid record")
}

// TestAForwardOfAPrivateRecordIsHeldToTheRecordsRule: a kept role copy that was first published on a
// private subject goes to a holder as the record would, whether or not a list of private projects
// says that its project is private. A holder whose project check no longer counts has no answer for
// it. Control: a copy of the same record that is not private goes to a holder without its project.
func TestAForwardOfAPrivateRecordIsHeldToTheRecordsRule(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	checked, stale := time.Now().UnixMilli(), time.Now().Add(-mailProjectCheckLifetime).UnixMilli()
	for id, entry := range map[string]session.SessionEntry{
		"ses_forward_owner":   {MachineID: "test-machine", Projects: []string{"PRIV"}, BrokerToken: true, ProjectsCheckedAt: checked},
		"ses_forward_lost":    {MachineID: "test-machine", Projects: []string{"PRIV"}, RefusedProjects: []string{"PRIV"}, BrokerToken: true, ProjectsCheckedAt: checked},
		"ses_forward_stale":   {MachineID: "test-machine", Projects: []string{"PRIV"}, BrokerToken: true, ProjectsCheckedAt: stale},
		"ses_forward_other":   {MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true, ProjectsCheckedAt: checked},
		"ses_forward_service": {MachineID: "test-machine"},
	} {
		if err := rig.deps.sessions.Put(id, entry); err != nil {
			t.Fatal(err)
		}
	}
	message := privateRecordMessage(t, "PRIV")
	var record contracts.Envelope
	if err := json.Unmarshal(message.Data, &record); err != nil {
		t.Fatal(err)
	}
	marked, public := record, record
	marked.Role = "PRIV.reviewer"
	public.Topic = contracts.PublicForm(message.Subject)
	for _, listing := range []struct {
		name    string
		private *privateProjects
	}{{"no project listed as private", rig.private}, {"no list", nil}} {
		cfg := *rig.deps.delivery
		cfg.private = listing.private
		for _, row := range []struct {
			name, holder, origin string
			item                 contracts.Envelope
			want                 recipientOutcome
			missing              error
		}{
			{"the record, for a holder of its project", "ses_forward_owner", message.Subject, record, recipientAllowed, nil},
			{"the record, for a holder of another project", "ses_forward_other", message.Subject, record, recipientRefused, nil},
			{"the record, for a holder whose person lost the project", "ses_forward_lost", message.Subject, record, recipientRefused, nil},
			{"the record, for a holder whose check no longer counts", "ses_forward_stale", message.Subject, record, recipientUndecided, errProjectCheckStale},
			{"the record, for a holder without a token", "ses_forward_service", message.Subject, record, recipientRefused, nil},
			{"the record, for a holder that is not registered", "ses_forward_missing", message.Subject, record, recipientUndecided, nil},
			{"a record with a role's mark, for a holder of its project", "ses_forward_owner", message.Subject, marked, recipientRefused, nil},
			{"a record with a role's mark, for a holder without a token", "ses_forward_service", message.Subject, marked, recipientRefused, nil},
			{"control: the public record, for a holder of another project", "ses_forward_other", public.Topic, public, recipientAllowed, nil},
			{"control: the public record, for a holder without a token", "ses_forward_service", public.Topic, public, recipientAllowed, nil},
		} {
			if got, err := cfg.judgePrivateProjects(row.holder, row.item, row.origin); err != row.missing || got != row.want {
				t.Errorf("%s, with %s: outcome %d (%v), want %d (%v)", row.name, listing.name, got, err, row.want, row.missing)
			}
		}
	}
}
