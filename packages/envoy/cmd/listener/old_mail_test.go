package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMailUsesTheProjectCheckForNineMinutes(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name     string
		broker   bool
		checked  int64
		projects []string
		known    bool
	}{
		{"fresh", true, now.Add(-9*time.Minute + time.Millisecond).UnixMilli(), []string{"PRIV"}, true},
		{"at nine minutes", true, now.Add(-9 * time.Minute).UnixMilli(), nil, false},
		{"legacy token", true, 0, nil, false},
		{"fresh empty", true, now.UnixMilli(), []string{}, true},
		{"no token", false, 0, []string{}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			projects := []string{"PRIV"}
			if len(row.projects) == 0 && row.known {
				projects = []string{}
			}
			entry := session.SessionEntry{Projects: projects, BrokerToken: row.broker, UpdatedAt: now.UnixMilli(), CredentialAt: now.UnixMilli(), ProjectsCheckedAt: row.checked}
			got := mailScope(entry, now)
			if got.known != row.known || !slices.Equal(got.projects, row.projects) {
				t.Fatalf("scope = %+v, want projects %v known %t", got, row.projects, row.known)
			}
			verdict := privateFrameVerdict(got, listedCopy("PRIV").current, messageScope("ses_old_mail", bus.SessionMessage{Subject: privEvent}))
			want := frameGiveBack
			if row.known {
				want = frameDrop
				if slices.Contains(row.projects, "PRIV") {
					want = framePass
				}
			}
			if verdict.action != want {
				t.Errorf("private message action %v, want %v", verdict.action, want)
			}
		})
	}
}

func TestMailHoldsCallersWithoutATokenAndKeepsWildcards(t *testing.T) {
	t.Parallel()
	private := listedCopy("PRIV")
	r := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)
	hold := private.holdOf(r)
	if hold == nil {
		t.Fatal("a caller with no broker token has no private-project hold")
	}
	if refused, err := hold.refuses("PRIV"); err != nil || !refused {
		t.Fatalf("private project refused %t, %v", refused, err)
	}
	for _, topic := range []string{"notifications.>", issueWild, "notifications.dispatch.issue.*.>"} {
		if refused, err := hold.topicRefused("ses_public", topic); err != nil || refused {
			t.Errorf("wildcard %s refused %t, %v", topic, refused, err)
		}
	}
	if refused, err := hold.topicRefused("ses_public", privTopic); err != nil || !refused {
		t.Errorf("explicit private topic refused %t, %v", refused, err)
	}
	private.view.Store(nil)
	if refused, err := hold.topicRefused("ses_public", issueWild); err != nil || refused {
		t.Errorf("wildcard with unknown list refused %t, %v", refused, err)
	}
}

func mailTokenAt(rig *privateRig, sessionID string, checked int64, projects ...string) string {
	token := fmt.Sprintf("mail-token-%s-%d-%v", sessionID, checked, projects)
	answer := sessionAnswer(sessionID, "outside@example.com", rig.caller.JKT())
	answer.Projects = slices.Sorted(slices.Values(projects))
	answer.ProjectsCheckedAt = checked
	rig.broker.Says(token, answer)
	return token
}

func TestMailRegistrationAndLandedRoleClaimsWriteOnlyTheSuppliedProjectTime(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	rig.deps.checkCounters = newProductionCheckCounters(rig.met)
	const sessionID = "ses_mail_check_registration"
	first := time.Now().Add(-time.Minute).UnixMilli()
	register := func(checked int64) {
		t.Helper()
		token := mailTokenAt(rig, sessionID, checked, "PRIV")
		requireStatus(t, rig.subscribe(t, token, sessionID, issueWild), http.StatusOK, "registration with the original Dispatch check time")
		if entry := leaderEntry(t, rig, sessionID); entry.ProjectsCheckedAt != checked {
			t.Fatalf("registered project time = %d, want %d", entry.ProjectsCheckedAt, checked)
		}
	}
	register(first)
	register(first + 1)
	metrics := httptest.NewRecorder()
	rig.met.Handler().ServeHTTP(metrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if got := counterValue(t, metrics.Body.String(), `envoy_listener_registrations_total{path="unchanged"}`); got != 1 {
		t.Fatalf("unchanged registrations = %d, want one when only the project check changed", got)
	}
	older := first - 1
	requireStatus(t, rig.claimAs(t, mailTokenAt(rig, sessionID, older, "PRIV"), sessionID, "mail-reviewer"), http.StatusOK, "a landed role claim with the same projects and an older original check")
	if entry := leaderEntry(t, rig, sessionID); entry.ProjectsCheckedAt != older {
		t.Fatalf("role claim project time = %d, want the supplied original time %d", entry.ProjectsCheckedAt, older)
	}
}

func TestAgedMailWaitsWithoutAcknowledgementAndRecoversAtRegistration(t *testing.T) {
	t.Parallel()
	var offset atomic.Int64
	base := time.Now()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: 20 * time.Millisecond, now: func() time.Time { return base.Add(time.Duration(offset.Load())) }})
	const sessionID = "ses_mail_age_recovery"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, mailTokenAt(rig, sessionID, base.UnixMilli(), "PRIV"), sessionID, issueWild), http.StatusOK, "fresh registration")
	rig.makePrivate(t, "PRIV")
	offset.Store(int64(mailProjectCheckLifetime))
	rig.read(t)
	acks := watchAcks(t, rig.url)
	consumer := consumerInfo(t, rig, sessionID).Name
	waiting, waitingSeq := rig.storeEvent(t, privEvent)
	if answer := acks.answer(t, consumer, waitingSeq, 1); !answer.waited(20 * time.Millisecond) {
		t.Fatalf("stale mail terminal answer = %s; want a NAK asking the server to wait %s", answer, 20*time.Millisecond)
	}
	marker, markerSeq := rig.storeEvent(t, infraEvent)
	standIn.noneBefore(t, marker)
	testwait.Until(t, "aged private mail to remain unacknowledged below public mail", func() (*natsgo.ConsumerInfo, bool) {
		info := consumerInfo(t, rig, sessionID)
		return info, info.AckFloor.Stream < waitingSeq && info.NumAckPending >= 1 && info.Delivered.Stream >= markerSeq
	})
	if got := rig.withheld(t, withheldPrivateProject); got != -1 {
		t.Fatalf("aged mail counted as dropped: %d", got)
	}
	requireStatus(t, rig.subscribe(t, mailTokenAt(rig, sessionID, rig.private.now().UnixMilli(), "PRIV"), sessionID, issueWild), http.StatusOK, "registration after Dispatch answers again")
	if got := standIn.receive(t, 1)[0].item.EventID; got != waiting.EventID {
		t.Fatalf("recovery delivered %q, want waiting event %q", got, waiting.EventID)
	}
	testwait.Until(t, "the recovered frame to be acknowledged", func() (*natsgo.ConsumerInfo, bool) {
		info := consumerInfo(t, rig, sessionID)
		return info, info.AckFloor.Stream >= markerSeq && info.NumAckPending == 0
	})
	last, _ := rig.storeEvent(t, infraEvent)
	standIn.noneBefore(t, last)
}

func TestAFreshEmptyMailScopeDrainsMoreThan1024PrivateFrames(t *testing.T) {
	t.Parallel()
	rig := newCipherMailRig(t)
	const sessionID = "ses_mail_empty_queue"
	token := rig.mintOutsider(t, sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.register(t, sessionID, token)
	var lastPrivate uint64
	for i := range 1025 {
		if i > 0 && i%125 == 0 {
			rig.at(t, rig.clock.Now().Add(90*time.Second))
			rig.register(t, sessionID, token)
		}
		_, lastPrivate = rig.storeEvent(t, privEvent)
	}
	entry := leaderEntry(t, rig.privateRig, sessionID)
	if len(entry.Projects) != 0 || entry.ProjectsCheckedAt != rig.clock.Now().UnixMilli() {
		t.Fatalf("Cipher's last empty-scope registration left %+v", entry)
	}
	marker, _ := rig.storeEvent(t, infraEvent)
	requireMarkerFirst(t, sessionID, standIn, marker)
	testwait.Until(t, "all refused private frames to leave the consumer", func() (*natsgo.ConsumerInfo, bool) {
		info := consumerInfo(t, rig.privateRig, sessionID)
		return info, info.AckFloor.Stream > lastPrivate && info.NumAckPending == 0
	})
	if got := rig.withheld(t, withheldPrivateProject); got != 1025 {
		t.Fatalf("dropped private frames = %d, want 1025", got)
	}
}

func TestAnAgedMailScopeKeepsMoreThan1024FramesUntilRegistration(t *testing.T) {
	t.Parallel()
	var offset atomic.Int64
	base := time.Now()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: 20 * time.Millisecond, now: func() time.Time { return base.Add(time.Duration(offset.Load())) }})
	const sessionID = "ses_mail_aged_queue"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, mailTokenAt(rig, sessionID, base.UnixMilli(), "PRIV"), sessionID, issueWild), http.StatusOK, "fresh registration")
	rig.makePrivate(t, "PRIV")
	offset.Store(int64(mailProjectCheckLifetime))
	rig.read(t)
	waiting, marker, markerSeq := rig.queuePrivateMail(t, sessionID, standIn)
	waiting[marker.EventID] = true
	requireStatus(t, rig.subscribe(t, mailTokenAt(rig, sessionID, rig.private.now().UnixMilli(), "PRIV"), sessionID, issueWild), http.StatusOK, "fresh registration after the queue filled")
	for range 1026 {
		frame := standIn.receive(t, 1)[0]
		if !waiting[frame.item.EventID] {
			t.Fatalf("recovery delivered an unexpected or repeated event %q", frame.item.EventID)
		}
		delete(waiting, frame.item.EventID)
	}
	if len(waiting) != 0 {
		t.Fatalf("recovery lost %d queued events", len(waiting))
	}
	testwait.Until(t, "all recovered mail to leave the pending window", func() (*natsgo.ConsumerInfo, bool) {
		info := consumerInfo(t, rig, sessionID)
		return info, info.AckFloor.Stream >= markerSeq && info.NumAckPending == 0
	})
}

func (r *privateRig) queuePrivateMail(t *testing.T, sessionID string, stand *sessionStandIn) (map[string]bool, contracts.Envelope, uint64) {
	t.Helper()
	waiting := make(map[string]bool, 1025)
	var firstSeq uint64
	for i := range 1025 {
		item, seq := r.storeEvent(t, privEvent)
		waiting[item.EventID] = true
		if i == 0 {
			firstSeq = seq
		}
	}
	marker, markerSeq := r.storeEvent(t, infraEvent)
	testwait.Until(t, "the full acknowledgement window to retain aged mail", func() (*natsgo.ConsumerInfo, bool) {
		info := consumerInfo(t, r, sessionID)
		return info, info.NumAckPending == 1024 && info.AckFloor.Stream < firstSeq && info.Delivered.Stream < markerSeq
	})
	select {
	case frame := <-stand.frames:
		t.Fatalf("%s's aged full queue delivered event %s", sessionID, frame.item.EventID)
	default:
	}
	return waiting, marker, markerSeq
}

func TestAPersonlessProjectTokenKeepsPrivateMailWithAFreshCheck(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const sessionID, token = "ses_mail_personless", "mail-personless"
	answer := serviceAnswer(sessionID, jobService, rig.caller.JKT())
	answer.ProjectScope = ciphertoken.ProjectScopeNamed
	answer.Projects, answer.IssuedProjects = []string{"PRIV"}, []string{"PRIV"}
	answer.ProjectsCheckedAt = time.Now().UnixMilli()
	rig.broker.Says(token, answer)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, token, sessionID, issueWild), http.StatusOK, "a personless project's registration")
	rig.makePrivate(t, "PRIV")
	item, _ := rig.storeEvent(t, privEvent)
	if got := standIn.receive(t, 1)[0].item.EventID; got != item.EventID {
		t.Fatalf("personless project token received %q, want %q", got, item.EventID)
	}
}
