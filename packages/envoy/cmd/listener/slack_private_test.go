package main

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/privatebucket"
)

const (
	slackPrivateProject = "PRIV"
	slackPublicProject  = "PUB"

	slackPrivateChannel = "C01SLACKPRIV"
	slackPublicChannel  = "C02SLACKPUB"

	slackMemberPerson  = "slack-member@example.com"
	slackLimitedPerson = "slack-limited@example.com"
)

// TestASlackEventOfAPrivateProjectsChannelReachesOnlyItsSessions holds every row of the Slack
// route's rule for a closing or private project's channel.
func TestASlackEventOfAPrivateProjectsChannelReachesOnlyItsSessions(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	rig.putValue(t, rig.projectValue(slackPrivateProject, []string{slackPrivateChannel}, []string{slackMemberPerson, slackLimitedPerson}))
	rig.putValue(t, privatebucket.NewLimitedMembers(map[string][]string{
		slackLimitedPerson: {slackPrivateProject, slackPublicProject},
	}))
	rig.startView(t)
	rig.awaitCurrent(t)

	privTopic := fmt.Sprintf("notifications.slack.%s.%s.>", privateRigSlackTeam, slackPrivateChannel)
	pubTopic := fmt.Sprintf("notifications.slack.%s.%s.>", privateRigSlackTeam, slackPublicChannel)
	privMsgSubject := contracts.SlackSubject(privateRigSlackTeam, slackPrivateChannel, "message")
	pubMsgSubject := contracts.SlackSubject(privateRigSlackTeam, slackPublicChannel, "message")

	seeing := rig.startSession(t, rig.token("ses_slack_seeing", slackMemberPerson, slackPrivateProject), "ses_slack_seeing", privTopic)
	otherProj := rig.startSession(t, rig.token("ses_slack_other", slackMemberPerson, slackPublicProject), "ses_slack_other", privTopic, pubTopic)
	noToken := rig.startOpenSession(t, "ses_slack_open", privTopic)

	t.Run("private_channel_stored_private", func(t *testing.T) {
		before := rig.lastSeq(t)
		recorder, key := rig.slackEvent(t, slackPrivateChannel, "private channel message")
		requireStatus(t, recorder, http.StatusOK, "signed Slack event for PRIV's channel")

		wantStored := contracts.PrivateSubject(slackPrivateProject, privMsgSubject)
		stored := rig.storedSince(t, before)
		var matched []privateRigStored
		for _, msg := range stored {
			if msg.item.DedupeKey == key {
				matched = append(matched, msg)
			}
		}
		if len(matched) != 1 {
			t.Fatalf("Slack event %s stored %d messages, want 1", key, len(matched))
		}
		if matched[0].subject != wantStored {
			t.Fatalf("Slack event %s stored on %q, want %q", key, matched[0].subject, wantStored)
		}
		if matched[0].item.Topic != privMsgSubject {
			t.Fatalf("Slack event %s envelope Topic = %q, want public %q", key, matched[0].item.Topic, privMsgSubject)
		}
	})

	t.Run("thread_copy_private", func(t *testing.T) {
		const threadTS = "1700000000.000100"
		before := rig.lastSeq(t)
		recorder, key := rig.slackThreadEvent(t, slackPrivateChannel, threadTS, "private thread reply")
		requireStatus(t, recorder, http.StatusOK, "signed threaded Slack event for PRIV's channel")

		threadPublic := contracts.SlackThreadSubject(privateRigSlackTeam, slackPrivateChannel, threadTS, "message")
		wantSubjects := []string{
			contracts.PrivateSubject(slackPrivateProject, threadPublic),
			contracts.PrivateSubject(slackPrivateProject, privMsgSubject),
		}
		var gotSubjects, gotTopics []string
		for _, msg := range rig.storedSince(t, before) {
			if msg.item.DedupeKey == key {
				gotSubjects = append(gotSubjects, msg.subject)
				gotTopics = append(gotTopics, msg.item.Topic)
			}
		}
		if !slices.Equal(gotSubjects, wantSubjects) {
			t.Fatalf("threaded Slack event %s stored on %v, want %v", key, gotSubjects, wantSubjects)
		}
		wantTopics := []string{threadPublic, privMsgSubject}
		if !slices.Equal(gotTopics, wantTopics) {
			t.Fatalf("threaded Slack event %s envelope topics = %v, want public %v", key, gotTopics, wantTopics)
		}
	})

	t.Run("reaches_session_that_sees", func(t *testing.T) {
		before := rig.lastSeq(t)
		recorder, key := rig.slackEvent(t, slackPrivateChannel, "private event for seeing session")
		requireStatus(t, recorder, http.StatusOK, "signed Slack event for PRIV's channel")

		stored := rig.awaitStored(t, before, "the private Slack event", func(m privateRigStored) bool { return m.item.DedupeKey == key })
		requireEnvoySubject(t, seeing, "private Slack event", stored.item.EventID, privMsgSubject)
	})

	t.Run("not_session_without_project", func(t *testing.T) {
		before := rig.lastSeq(t)
		recorder, key := rig.slackEvent(t, slackPrivateChannel, "private event withheld from non-PRIV sessions")
		requireStatus(t, recorder, http.StatusOK, "signed Slack event for PRIV's channel")

		stored := rig.awaitStored(t, before, "the private Slack event", func(m privateRigStored) bool { return m.item.DedupeKey == key })
		seeing.awaitFrame(t, stored.item.EventID)
		otherProj.requireNoFrame(t, stored.item.EventID, gateQuiet)
		noToken.requireNoFrame(t, stored.item.EventID, 0)
	})

	t.Run("public_channel_unchanged", func(t *testing.T) {
		before := rig.lastSeq(t)
		recorder, key := rig.slackEvent(t, slackPublicChannel, "public channel message")
		requireStatus(t, recorder, http.StatusOK, "signed Slack event for public channel")

		subjects := rig.subjectsOf(t, before, func(item contracts.Envelope) bool { return item.DedupeKey == key })
		if !slices.Equal(subjects, []string{pubMsgSubject}) {
			t.Fatalf("public Slack event %s stored on %v, want [%s]", key, subjects, pubMsgSubject)
		}
		stored := rig.awaitStored(t, before, "the public Slack event", func(m privateRigStored) bool { return m.item.DedupeKey == key })
		requireEnvoySubject(t, otherProj, "public Slack event", stored.item.EventID, pubMsgSubject)
	})

	t.Run("limited_member_channels", func(t *testing.T) {
		const limSession = "ses_slack_limited"
		limToken := rig.token(limSession, slackLimitedPerson, slackPrivateProject, slackPublicProject)

		refused := rig.post(t, limToken, "/v1/interests/subscribe", map[string]any{
			"session_id": limSession,
			"machine_id": privateRigMachine,
			"dir":        "/tmp/" + limSession,
			"topics":     []string{pubTopic},
			"delivery":   map[string]any{"consumer": true, "epoch": "epoch-slack-lim"},
		})
		requireTopicRefusal(t, refused, edgeTopicNotInProject, pubTopic)

		lim := rig.startSession(t, limToken, limSession, privTopic)
		before := rig.lastSeq(t)
		recorder, key := rig.slackEvent(t, slackPrivateChannel, "private Slack event for limited member")
		requireStatus(t, recorder, http.StatusOK, "signed Slack event for PRIV's channel")
		stored := rig.awaitStored(t, before, "the private Slack event for limited member", func(m privateRigStored) bool { return m.item.DedupeKey == key })
		requireEnvoySubject(t, lim, "private Slack event to limited member", stored.item.EventID, privMsgSubject)
	})

	t.Run("fail_closed_503", func(t *testing.T) {
		release := rig.failClosed(t)

		before := rig.lastSeq(t)
		for _, ch := range []string{slackPrivateChannel, slackPublicChannel} {
			recorder, _ := rig.slackEvent(t, ch, "event while failed closed")
			requireStatus(t, recorder, http.StatusServiceUnavailable, "Slack event for "+ch+" while failed closed")
			if code := answerCode(recorder); code != privateProjectsUnconfirmedCode {
				t.Fatalf("Slack 503 code for %s = %q, want %q", ch, code, privateProjectsUnconfirmedCode)
			}
			if got := recorder.Header().Get("Retry-After"); got != "2" {
				t.Fatalf("Slack 503 Retry-After for %s = %q, want 2", ch, got)
			}
		}
		if stored := rig.storedSince(t, before); len(stored) != 0 {
			t.Fatalf("stored %d messages while failed closed, want 0", len(stored))
		}

		release()
		rig.awaitCurrent(t)
		afterSeq := rig.lastSeq(t)
		recorder, key := rig.slackEvent(t, slackPrivateChannel, "event after recovery")
		requireStatus(t, recorder, http.StatusOK, "Slack event after view confirmed again")
		wantStored := contracts.PrivateSubject(slackPrivateProject, privMsgSubject)
		if subjects := rig.subjectsOf(t, afterSeq, func(item contracts.Envelope) bool { return item.DedupeKey == key }); !slices.Equal(subjects, []string{wantStored}) {
			t.Fatalf("recovered Slack event %s stored on %v, want [%s]", key, subjects, wantStored)
		}
	})

	t.Run("fail_closed_empty_bucket_503", func(t *testing.T) {
		// An empty bucket holds no keys in v.held, so while the watch fails closed, answersLocked
		// must still report unknown (via note("")) and Slack events must be answered 503
		// private_projects_unconfirmed instead of being stored public.
		empty := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
		empty.startView(t)
		empty.awaitCurrent(t)
		release := empty.failClosed(t)

		before := empty.lastSeq(t)
		recorder, _ := empty.slackEvent(t, slackPublicChannel, "event while empty-bucket view failed closed")
		requireStatus(t, recorder, http.StatusServiceUnavailable, "Slack event on empty-bucket view while failed closed")
		if code := answerCode(recorder); code != privateProjectsUnconfirmedCode {
			t.Fatalf("Slack 503 code on empty-bucket view = %q, want %q", code, privateProjectsUnconfirmedCode)
		}
		if got := recorder.Header().Get("Retry-After"); got != "2" {
			t.Fatalf("Slack 503 Retry-After on empty-bucket view = %q, want 2", got)
		}
		if stored := empty.storedSince(t, before); len(stored) != 0 {
			t.Fatalf("stored %d messages on empty-bucket view while failed closed, want 0", len(stored))
		}
		release()
		empty.awaitCurrent(t)
	})
}

// TestSlackChannelInTwoProjectsTakesFirstByKeyAndLogsError holds the Slack route's tie-breaker: a
// channel that two bucket values name (which Dispatch's writes prevent) takes the first project by
// key and logs at ERROR.
func TestSlackChannelInTwoProjectsTakesFirstByKeyAndLogsError(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	view := newPrivateProjects(logging.NewWithWriter("test-machine", &logged))
	put := func(rev uint64, val privatebucket.Value) {
		data, err := privatebucket.Encode(val, 1<<20)
		if err != nil {
			t.Fatalf("encode %s: %v", val.Key(), err)
		}
		privateProjectsCopy{v: view}.Apply(kvwatch.Entry{Key: val.Key(), Revision: rev, Value: data, Op: kvwatch.OpPut}, kvwatch.Read{})
	}
	firstPut := time.Now()
	put(1, privatebucket.NewProject("ZETA", []string{"C0SHARED"}, nil, firstPut))
	put(2, privatebucket.NewProject("ALPHA", []string{"C0SHARED"}, nil, firstPut))
	put(3, privatebucket.Reconciled{ReconciledAt: firstPut.UTC(), Generation: firstPut.UTC()})

	// The view follows a complete snapshot, so every channel's project can be decided.
	view.mu.Lock()
	view.state, view.confirmedAt, view.created = privateProjectsWatched, view.now(), firstPut.UTC()
	view.mu.Unlock()
	project, ok, err := view.slackChannel("C0SHARED")
	if err != nil || !ok || project != "ALPHA" {
		t.Fatalf("slackChannel(C0SHARED) = (%q, %t, %v), want (ALPHA, true, nil)", project, ok, err)
	}
	out := logged.String()
	if !strings.Contains(out, `"level":"ERROR"`) || !strings.Contains(out, "C0SHARED") || !strings.Contains(out, "ALPHA") {
		t.Fatalf("expected ERROR log naming channel and first project; got: %s", out)
	}
}
