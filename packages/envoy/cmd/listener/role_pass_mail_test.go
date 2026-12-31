package main

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	passPublicRole  = "legion-infra-infra-8-architect"
	passPrivateRole = "legion-priv-priv-9-reviewer"
)

func (r *passRig) registeredSender(t *testing.T, roles []string, projects ...string) {
	t.Helper()
	token := r.personToken(passSender, projects...)
	requireStatus(t, r.call(t, http.MethodPost, token, subscribeRoute, string(mustJSON(t, listenerwire.SubscribeRequest{
		SessionID: passSender, Title: "the sender's title", Dir: "/the/senders/folder", Topics: []string{},
		SelfSubscribed: true, Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1"},
	}))), http.StatusOK, "the sender's registration")
	for _, role := range roles {
		requireStatus(t, r.claimAs(t, token, passSender, role), http.StatusOK, "the sender's claim of "+role)
	}
}

// TestDispatchSendsToARoleOfAPrivateProjectWhileTheListCannotBeRead: the session's send is the control that the
// listener has no list it may act on.
func TestDispatchSendsToARoleOfAPrivateProjectWhileTheListCannotBeRead(t *testing.T) {
	t.Parallel()
	var offset atomic.Int64
	rig := newPassRigWith(t, rolePassMaxInFlight, privateRigOptions{now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }})
	rig.makePrivate(t, "PRIV")
	offset.Store(int64(privateProjectsStale + time.Minute))
	refused := rig.send(t, passOf(t, passSession(passSender, "INFRA"), passEnvelope(passPrivateRole, "agent", passSender, "unread-"+id.New(), "a session's words"))).
		require(t, "a session's send while the list cannot be read", http.StatusServiceUnavailable)
	if !strings.Contains(refused.body, refusal.PrivateProjectsUnknown.String()) {
		t.Fatalf("the session's send answered %s, want the reason %s", refused.body, refusal.PrivateProjectsUnknown.String())
	}
	for _, item := range []contracts.Envelope{passPost(passPrivateRole), passEvent(passPrivateRole)} {
		rig.send(t, passOf(t, passDispatch(), item)).require(t, item.PayloadSummary+" of Dispatch's while the list cannot be read", http.StatusAccepted)
	}
}

func TestARepeatOverTheHandOverShowsNoCopyThatWentToARoleItsProjectsNoLongerName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		projects []string
		shown    bool
	}{
		{"a caller that lost the private project", []string{"INFRA"}, false},
		{"a caller that still names it (control)", []string{"INFRA", "PRIV"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.registeredSender(t, nil, "INFRA", "PRIV")
			const words, sharedRole = "words for the private project", "reviewers"
			for _, role := range []string{passPrivateRole, sharedRole} {
				rig.claimed(t, passHolder, role, "PRIV")
			}
			rig.makePrivate(t, "PRIV")
			key := "one-key-" + id.New()
			first := rig.send(t, passOf(t, passSession(passSender, "INFRA", "PRIV"), passEnvelope(passPrivateRole, "agent", passSender, key, words))).
				require(t, "the send to the private project's role", http.StatusOK)

			repeat := rig.send(t, passOf(t, passSession(passSender, row.projects...), passEnvelope(sharedRole, "agent", passSender, key, "words for the shared role")))

			if row.shown {
				repeat.requireOwnRepeat(t, "the repeat", first.taken.EventID)
				if !strings.Contains(repeat.body, words) {
					t.Errorf("the repeat answered %s, want the caller's own stored words", repeat.body)
				}
				return
			}
			repeat.requireKeyTaken(t, "the repeat", words)
			if repeat.taken.EventID != first.taken.EventID || strings.Contains(repeat.body, passPrivateRole) {
				t.Errorf("the repeat answered %s, want the first send's event %s and no name of the private project's role", repeat.body, first.taken.EventID)
			}
		})
	}
}

func TestAHandOverSaysOfItsSenderWhatTheReadersOfItsRoleMaySee(t *testing.T) {
	t.Parallel()
	const agent = "ses_pass_stopped_agent"
	toHolder := func(t *testing.T, rig *passRig) *contracts.EnvelopeSender {
		return rig.one(t, contracts.LegacyAgentSubject(passHolder)).Sender
	}
	toDaemon := func(t *testing.T, rig *passRig) *contracts.EnvelopeSender {
		stored := rig.stored(t, listenerwire.LegionHandoffSubject("infra", agent))
		if len(stored) != 1 {
			t.Fatalf("the daemon was handed %d messages, want 1", len(stored))
		}
		var handed listenerwire.LegionHandoff
		if err := json.Unmarshal(stored[0].Data, &handed); err != nil {
			t.Fatalf("decode what the daemon was handed: %v", err)
		}
		return handed.Envelope.Sender
	}
	holds := func(t *testing.T, rig *passRig) { rig.claimed(t, passHolder, passRole, "INFRA") }
	whole := &contracts.EnvelopeSender{SessionID: passSender, Title: "the sender's title", Machine: "test-machine", Cwd: "/the/senders/folder", Roles: []string{passPublicRole}}
	for _, row := range []struct {
		name     string
		projects []string
		roles    []string
		arrange  func(t *testing.T, rig *passRig)
		read     func(t *testing.T, rig *passRig) *contracts.EnvelopeSender
		want     *contracts.EnvelopeSender
	}{
		{"to a public role", []string{"INFRA", "PRIV"}, []string{passPublicRole, passPrivateRole}, holds, toHolder, whole},
		{"to a public role, from a private project alone", []string{"PRIV"}, []string{passPrivateRole}, holds, toHolder, &contracts.EnvelopeSender{SessionID: passSender}},
		{"to a daemon's role of a public project", []string{"INFRA", "PRIV"}, []string{passPublicRole, passPrivateRole}, func(t *testing.T, rig *passRig) {
			rig.legionAnswers(t, "infra", "INFRA-9", "reviewer", passRole, agent)
		}, toDaemon, whole},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.registeredSender(t, row.roles, row.projects...)
			row.arrange(t, rig)
			rig.makePrivate(t, "PRIV")

			rig.send(t, passOf(t, passSession(passSender, row.projects...), passEnvelope(passRole, "agent", passSender, "stamp-"+id.New(), "who sends this"))).
				require(t, "the send", http.StatusOK)

			if got := row.read(t, rig); !reflect.DeepEqual(got, row.want) {
				t.Errorf("the message names its sender as %+v, want %+v", got, row.want)
			}
		})
	}
}
