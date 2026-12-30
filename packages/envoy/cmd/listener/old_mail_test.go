package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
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
		refused  []string
		receives []string
		known    bool
	}{
		{"fresh", true, now.Add(-9*time.Minute + time.Millisecond).UnixMilli(), []string{"PRIV"}, nil, []string{"PRIV"}, true},
		{"at nine minutes", true, now.Add(-9 * time.Minute).UnixMilli(), []string{"PRIV"}, nil, nil, false},
		{"legacy token", true, 0, []string{"PRIV"}, nil, nil, false},
		{"fresh, PRIV refused", true, now.UnixMilli(), []string{"PRIV"}, []string{"PRIV"}, []string{}, true},
		{"PRIV refused nine minutes ago", true, now.Add(-9 * time.Minute).UnixMilli(), []string{"PRIV"}, []string{"PRIV"}, nil, false},
		{"fresh empty", true, now.UnixMilli(), []string{}, nil, []string{}, true},
		{"no token", false, 0, []string{}, nil, []string{}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry := session.SessionEntry{Projects: row.projects, RefusedProjects: row.refused, BrokerToken: row.broker, UpdatedAt: now.UnixMilli(), CredentialAt: now.UnixMilli(), ProjectsCheckedAt: row.checked}
			got := mailScope(entry, now)
			if got.known() != row.known || !slices.Equal(got.receives, row.receives) {
				t.Fatalf("access = %+v, want %v known %t", got, row.receives, row.known)
			}
			verdict := privateFrameVerdict(got, listedCopy("PRIV").current, messageScope("ses_old_mail", bus.SessionMessage{Subject: privEvent}))
			want := frameGiveBack
			if row.known {
				want = frameDrop
				if slices.Contains(row.receives, "PRIV") {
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
	awaitConsumer(t, "aged private mail to remain unacknowledged below public mail", rig, sessionID, func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream < waitingSeq && info.NumAckPending >= 1 && info.Delivered.Stream >= markerSeq
	})
	if got := rig.withheld(t, withheldPrivateProject); got != -1 {
		t.Fatalf("aged mail counted as dropped: %d", got)
	}
	requireStatus(t, rig.subscribe(t, mailTokenAt(rig, sessionID, rig.private.now().UnixMilli(), "PRIV"), sessionID, issueWild), http.StatusOK, "registration after Dispatch answers again")
	if got := standIn.receive(t, 1)[0].item.EventID; got != waiting.EventID {
		t.Fatalf("recovery delivered %q, want waiting event %q", got, waiting.EventID)
	}
	awaitConsumer(t, "the recovered frame to be acknowledged", rig, sessionID, func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream >= markerSeq && info.NumAckPending == 0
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
	awaitConsumer(t, "all refused private frames to leave the consumer", rig.privateRig, sessionID, func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream > lastPrivate && info.NumAckPending == 0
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
	queued, marker, markerSeq := rig.queuePrivateMail(t, sessionID, standIn)
	queued[marker.EventID] = markerSeq
	recovery := collectMail(t, standIn, queued)
	requireStatus(t, rig.subscribe(t, mailTokenAt(rig, sessionID, rig.private.now().UnixMilli(), "PRIV"), sessionID, issueWild), http.StatusOK, "fresh registration after the queue filled")
	type progress struct {
		Missing  []string
		Consumer *natsgo.ConsumerInfo
	}
	testwait.Until(t, "all recovered mail to leave the pending window", func() (progress, bool) {
		info := polledConsumer(t, rig, sessionID)
		return progress{Missing: recovery.missing(t), Consumer: info}, info != nil && info.AckFloor.Stream >= markerSeq && info.NumAckPending == 0
	})
	handled := make(chan struct{})
	if err := standIn.conn.Barrier(func() { close(handled) }); err != nil {
		t.Fatalf("schedule a barrier after the stand-in's frames: %v", err)
	}
	testwait.Receive(t, "the stand-in's frame callbacks to finish", handled)
	recovery.stop()
	if missing := recovery.missing(t); len(missing) != 0 {
		t.Fatalf("recovery lost %d queued events: %v", len(missing), missing)
	}
}

type mailRecovery struct {
	stop       func()
	mu         sync.Mutex
	queued     map[string]uint64
	received   map[string]time.Time
	unexpected []string
}

func collectMail(t *testing.T, stand *sessionStandIn, queued map[string]uint64) *mailRecovery {
	t.Helper()
	recovery := &mailRecovery{queued: queued, received: make(map[string]time.Time, len(queued))}
	quit, done := make(chan struct{}), make(chan struct{})
	recovery.stop = sync.OnceFunc(func() {
		close(quit)
		<-done
	})
	t.Cleanup(recovery.stop)
	go func() {
		defer close(done)
		for {
			select {
			case frame := <-stand.frames:
				recovery.take(t, frame)
			case <-quit:
				for len(stand.frames) > 0 {
					recovery.take(t, <-stand.frames)
				}
				return
			}
		}
	}()
	return recovery
}

func (r *mailRecovery) take(t *testing.T, frame relayedFrame) {
	t.Helper()
	at := time.Now().UTC()
	eventID := frame.item.EventID
	r.mu.Lock()
	defer r.mu.Unlock()
	seq, known := r.queued[eventID]
	if !known {
		r.unexpected = append(r.unexpected, fmt.Sprintf("unknown event %q at stream sequence %d", eventID, frame.seq))
		return
	}
	if frame.seq != seq {
		r.unexpected = append(r.unexpected, fmt.Sprintf("event %q at stream sequence %d, stored at %d", eventID, frame.seq, seq))
		return
	}
	if first, repeated := r.received[eventID]; repeated {
		t.Logf("recovery repeated event_id=%s stream_seq=%d first_received_at=%s received_at=%s", eventID, seq, first.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
		return
	}
	r.received[eventID] = at
}

func (r *mailRecovery) missing(t *testing.T) []string {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.unexpected) != 0 {
		t.Fatalf("recovery delivered mail that was not queued: %v", r.unexpected)
	}
	var missing []string
	for eventID, seq := range r.queued {
		if _, received := r.received[eventID]; !received {
			missing = append(missing, fmt.Sprintf("%s at stream sequence %d", eventID, seq))
		}
	}
	slices.Sort(missing)
	return missing
}

func (r *privateRig) queuePrivateMail(t *testing.T, sessionID string, stand *sessionStandIn) (map[string]uint64, contracts.Envelope, uint64) {
	t.Helper()
	waiting := make(map[string]uint64, 1025)
	var firstSeq uint64
	for i := range 1025 {
		item, seq := r.storeEvent(t, privEvent)
		waiting[item.EventID] = seq
		if i == 0 {
			firstSeq = seq
		}
	}
	marker, markerSeq := r.storeEvent(t, infraEvent)
	awaitConsumer(t, "the full acknowledgement window to retain aged mail", r, sessionID, func(info *natsgo.ConsumerInfo) bool {
		return info.NumAckPending == 1024 && info.AckFloor.Stream < firstSeq && info.Delivered.Stream < markerSeq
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

func TestMailProjectConfirmationAgeDoesNotHideARegisteredSession(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		checkedAt int64
	}{
		{"no confirmation", 0},
		{"expired confirmation", time.Now().Add(-10 * time.Minute).UnixMilli()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			rig.ownedPrivRole(t)
			rig.makePrivate(t, "PRIV")
			rig.makePrivate(t, "OTHER")
			entry, err := rig.deps.sessions.Get(privOwner)
			if err != nil {
				t.Fatal(err)
			}
			entry.ProjectsCheckedAt = row.checkedAt
			if err := rig.deps.sessions.Put(privOwner, entry); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the registry's copy of the old project confirmation", func() bool {
				entry, err := rig.deps.sessions.Get(privOwner)
				return err == nil && entry.ProjectsCheckedAt == row.checkedAt
			})
			relays := &sessionRelays{sessions: rig.deps.sessions, private: rig.private}
			for _, frame := range []struct {
				subject string
				want    frameAction
			}{
				{privEvent, frameGiveBack},
				{infraEvent, framePass},
			} {
				if verdict := relays.privateWithholds(privOwner, bus.SessionMessage{Subject: frame.subject}); verdict.action != frame.want {
					t.Errorf("%s: action %d (%q), want %d", frame.subject, verdict.action, verdict.reason, frame.want)
				}
			}
			outsider := rig.namedToken(privIntruder, "INFRA")
			requireStatus(t, rig.sendTo(t, outsider, privOwner), http.StatusNotFound, "the outsider's send")
			if storedOn(t, rig, privOwner) {
				t.Error("the outsider's refused send stored a message")
			}
			member := rig.personToken(privIntruder, "INFRA", "PRIV")
			call := func(method, path, body string) *httptest.ResponseRecorder {
				return rig.call(t, method, member, path, body)
			}
			if _, shown := listed(t, call(http.MethodGet, "/v1/sessions", ""))[privOwner]; !shown {
				t.Error("the member's session list hid the registered session")
			}
			if _, shown := readInterestRows(t, call(http.MethodGet, "/v1/interests/", ""), "/v1/interests/")[privOwner]; !shown {
				t.Error("the member's interest list hid the registered session")
			}
			for _, path := range []string{"/v1/registry/" + privOwner, "/v1/interests/" + privOwner, "/v1/roles/" + privRole} {
				requireStatus(t, call(http.MethodGet, path, ""), http.StatusOK, "the member's read of "+path)
			}
			requireStatus(t, rig.sendTo(t, member, privOwner), http.StatusOK, "the member's send")
			if !storedOn(t, rig, privOwner) {
				t.Error("the member's send stored no message")
			}
		})
	}
}
