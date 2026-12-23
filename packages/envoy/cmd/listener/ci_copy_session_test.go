package main

// A session follows a CI delivery's copy on GitHub's lane only by naming its kind, ci: a session on
// a wildcard of the lane is neither handed one nor woken by one.

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A stopped session that follows notifications.github.acme.widgets.> is woken by a pull request of
// the repository and not by a CI delivery's copy, while a stopped session that names ci on the same
// listener is woken by the copy: the copy reaches the fan-out through the session that names ci,
// and the fan-out wakes that session alone.
func TestAStoppedSessionOnAGitHubWildcardIsNotWokenByACICopy(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const wild, named = "ses_ci_wildcard", "ses_ci_named"
	putWakeFollower(t, harness, wild, "notifications.github.acme.widgets.>", true)
	putWakeFollower(t, harness, named, "notifications.github.acme.widgets.ci.>", true)
	handler := durableTestHandler(t, wireTestRoleForwarder(t, harness.config))
	conn := harness.client.Conn
	reports := subscribeWakes(t, conn)

	copied := contracts.GithubCICopySubject("acme", "widgets", contracts.GithubWorkflowJob, "completed")
	pr := contracts.GithubSubject("acme", "widgets", "pr.7")
	for _, subject := range []string{copied, "notifications.github.acme.widgets.ci.hook_deliveries", pr} {
		ack, err := harness.client.JS().Publish(subject, marshalListenerEnvelope(t, listenerTestEnvelope(subject, "ci-copy-wake-"+subject)))
		if err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
		handFollowedMessage(t, harness.client, handler, ack.Sequence)
		if subject != pr {
			requireFollowedWakes(t, heardFollowedWakes(t, conn, reports), subject, named)
		} else {
			requireFollowedWakes(t, heardFollowedWakes(t, conn, reports), pr, wild)
		}
	}
}

// A live session following a GitHub wildcard receives pull requests but not CI copies. Another
// session on the same listener names ci and receives those copies.
func TestALiveSessionOnAGitHubWildcardIsHandedNoCICopy(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID, named = "ses_ci_live_wildcard", "ses_ci_live_named"
	registerFollowedSession(t, rig, sessionID, "process-1", contracts.LegacyAgentSubject(sessionID),
		"notifications.github.acme.widgets.>", "notifications.github.acme.*.pr.7")
	registerFollowedSession(t, rig, named, "process-2", contracts.LegacyAgentSubject(named),
		"notifications.github.acme.*.ci.>")
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, named)

	copies := []string{
		contracts.GithubCICopySubject("acme", "widgets", contracts.GithubWorkflowJob, "completed"),
		contracts.GithubCICopySubject("acme", "gadgets", "check_run", "completed"),
	}
	var copySeqs []uint64
	for _, copied := range copies {
		copySeqs = append(copySeqs, rig.store(t, copied))
	}
	want := []uint64{
		rig.store(t, contracts.GithubSubject("acme", "gadgets", "pr.7")),
		rig.store(t, contracts.GithubSubject("acme", "widgets", "pr.9")),
	}
	ctx := testwait.Context(t)
	namedPull, err := rig.consumers.Pull(ctx, named, fixedConsumerName(t, named), nil)
	if err != nil {
		t.Fatalf("pull the named session's consumer: %v", err)
	}
	defer namedPull.Stop()
	for _, seq := range copySeqs {
		msg, err := namedPull.Next(ctx)
		if err != nil || msg.StreamSeq != seq {
			t.Fatalf("the named consumer delivered seq %d (%v), want the CI copy at %d", msg.StreamSeq, err, seq)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", seq, err)
		}
	}
	pull, err := rig.consumers.Pull(ctx, sessionID, fixedConsumerName(t, sessionID), nil)
	if err != nil {
		t.Fatalf("pull the session's consumer: %v", err)
	}
	defer pull.Stop()
	for _, seq := range want {
		msg, err := pull.Next(ctx)
		if err != nil || msg.StreamSeq != seq {
			t.Fatalf("the consumer delivered seq %d (%v), want the pull request at %d; the copies are at the sequences before it", msg.StreamSeq, err, seq)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", seq, err)
		}
	}
	rig.awaitPending(t, sessionID, 0)
}

// A session that follows both representations gets both envelopes through its own consumer.
func TestASessionFollowingGitHubAndCIReceivesBothRepresentations(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_ci_both"
	registerFollowedSession(t, rig, sessionID, "process-1", contracts.LegacyAgentSubject(sessionID),
		"notifications.github.acme.widgets.>", "notifications.github.acme.widgets.ci.>")
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)

	body := map[string]any{
		"action":       "completed",
		"repository":   map[string]any{"full_name": "acme/widgets"},
		"workflow_run": map[string]any{"path": ".github/workflows/ci.yml", "status": "completed"},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	input := contracts.GithubEnvelopeInput{Event: "workflow_run", Delivery: "delivery-1", Body: body,
		EventID: "normal-event", TraceID: "trace-1"}
	normal := contracts.GithubEnvelopes(input, "@legion")
	if len(normal) != 1 {
		t.Fatalf("normalized delivery has %d envelopes, want one", len(normal))
	}
	input.EventID = "ci-event"
	ciCopy, ok := contracts.GithubCICopy(input, raw)
	if !ok {
		t.Fatal("the delivery has no CI copy")
	}
	if normal[0].DedupeKey != "github.delivery-1" || ciCopy.DedupeKey != "github-ci.delivery-1" {
		t.Fatalf("normalized and CI keys are %q and %q; want distinct keys for the same delivery", normal[0].DedupeKey, ciCopy.DedupeKey)
	}
	for _, item := range []contracts.Envelope{normal[0], ciCopy} {
		if err := rig.harness.client.PublishEachWithin(testwait.Context(t), item, nil); err != nil {
			t.Fatalf("publish %s: %v", item.Topic, err)
		}
	}
	ctx := testwait.Context(t)
	pull, err := rig.consumers.Pull(ctx, sessionID, fixedConsumerName(t, sessionID), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pull.Stop()
	for _, want := range []contracts.Envelope{normal[0], ciCopy} {
		msg, err := pull.Next(ctx)
		if err != nil {
			t.Fatalf("pull %s: %v", want.Topic, err)
		}
		var got contracts.Envelope
		if err := json.Unmarshal(msg.Data, &got); err != nil {
			t.Fatal(err)
		}
		if got.Topic != want.Topic || got.DedupeKey != want.DedupeKey || got.SourceEventID != "delivery-1" {
			t.Fatalf("received %s under %s from %s, want %s under %s from delivery-1", got.Topic, got.DedupeKey, got.SourceEventID, want.Topic, want.DedupeKey)
		}
		if err := msg.Ack(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAGitHubWildcardSessionReceivesNeitherNamedKind(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	for _, row := range []struct {
		session, topic string
	}{
		{"ses_stream_wide", "notifications.github.acme.widgets.>"},
		{"ses_stream_kind", "notifications.github.acme.widgets.*.>"},
		{"ses_stream_named", "notifications.github.acme.widgets.stream.>"},
	} {
		registerFollowedSession(t, rig, row.session, row.session, contracts.LegacyAgentSubject(row.session), row.topic)
		awaitSessionConsumerStored(t, rig.harness.client.Conn, row.session)
	}
	copySeq := rig.store(t, "notifications.github.acme.widgets.ci.workflow_job.completed")
	streamSeqs := []uint64{
		rig.store(t, "notifications.github.acme.widgets.stream.7.merge_conflict"),
		rig.store(t, "notifications.github.acme.widgets.stream.7.read"),
		rig.store(t, "notifications.github.acme.widgets.stream.7.unwatched"),
	}
	prSeq := rig.store(t, "notifications.github.acme.widgets.pr.7")
	ctx := testwait.Context(t)
	for _, row := range []struct {
		session string
		want    []uint64
	}{
		{"ses_stream_wide", []uint64{prSeq}},
		{"ses_stream_kind", []uint64{prSeq}},
		{"ses_stream_named", streamSeqs},
	} {
		session := row.session
		pull, err := rig.consumers.Pull(ctx, session, fixedConsumerName(t, session), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer pull.Stop()
		for _, want := range row.want {
			msg, err := pull.Next(ctx)
			if err != nil {
				t.Fatalf("%s: pull sequence %d: %v", session, want, err)
			}
			if msg.StreamSeq != want {
				t.Fatalf("%s: delivered sequence %d, want %d (streams=%v, PR=%d, CI=%d)", session, msg.StreamSeq, want, streamSeqs, prSeq, copySeq)
			}
			if err := msg.Ack(); err != nil {
				t.Fatal(err)
			}
		}
		rig.awaitPending(t, session, 0)
	}
}
