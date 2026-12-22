package main

// The answer an unchanged heartbeat gives, against the answer a full registration of the same
// body gives.

import (
	"encoding/json"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestAnUnchangedHeartbeatAnswersWhatTheFullRegistrationAnswered compares the
// answer of a heartbeat that takes the unchanged path, by registerBody's two oracles, with the
// answer a full registration of the same body gives at the same moment, inside
// store.InterestRefreshAge of the row's last write: that full registration is made on a second
// listener of the same server, which keeps nothing of the session, holds no durable binding and so
// runs the full path, as its own two oracles show, and it comes after the heartbeat, so its writes
// move nothing the heartbeat's decision reads. Each answer has gap false. The edge row
// also checks that the only changing fields are the successive registration proofs and their
// revisions. The rows: a private topic,
// a topic no stream subject captures, a topic in the old form of its name, a GitHub repository no
// event of which the stream holds, whose warning the answering listener's cache keeps, a stored
// topic of another project an edge listener drops, a topic the consumer filter leaves out, and a
// session whose first answer had gap true.
//
// Two rows hold the cases in which the uncaptured warnings differ, each on a listener whose client
// reads the deployed subjects again quickly. In the roll row the kept answer warned a topic only a
// subject this build does not compile captures, and a newer build's start then adds that subject
// while the listener's periodic read of the subjects is held at a relay (testnats.UnansweredRelay):
// the unchanged answer equals the kept answer, sends no read of the deployed subjects, and differs
// from a full registration's answer in that topic's warning alone; once the held read is answered,
// the next heartbeat runs the full path and answers what a full registration does. In the
// failed-read row every read of the deployed subjects goes unanswered at the relay, for a NATS user
// that may read the stream: the unchanged answer keeps the kept warning and sends no read, while a
// full registration on a listener whose read goes unanswered the same way warns of no topic, and
// the two differ in nothing else.
func TestAnUnchangedHeartbeatAnswersWhatTheFullRegistrationAnswered(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"a private topic", parityRowPrivate},
		{"an uncaptured topic", parityRowUncaptured},
		{"a topic in its old form", parityRowLegacy},
		{"a repository topic", parityRowRepository},
		{"an edge-dropped topic", parityRowEdgeDropped},
		{"a left-out topic", parityRowLeftOut},
		{"a first answer whose gap was true", parityRowGap},
		{"a roll that adds a subject capturing a warned topic", parityRowRoll},
		{"a read of the deployed subjects that fails", parityRowFailedRead},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

// fullOn is a registration of s on rig, a second listener of c's server, which must take the full
// path by registerBody's two oracles, read on c's wire.
func (c *causeCase) fullOn(t *testing.T, rig *causeRig, s *causeSession, what string) subscribeAnswer {
	t.Helper()
	return (&causeCase{url: c.url, a: rig, wire: c.wire}).register(t, s, what, wantFullPath)
}

// requireSameAnswer fails the row unless unchanged, an unchanged heartbeat's answer, is full's, a
// full registration's of the same body, byte for byte, with gap false.
func requireSameAnswer(t *testing.T, unchanged, full subscribeAnswer) {
	t.Helper()
	if unchanged.Delivery == nil || unchanged.Delivery.Gap == nil || *unchanged.Delivery.Gap {
		t.Errorf("the unchanged heartbeat was answered %s, want its delivery's gap false", unchanged.raw)
	}
	if unchanged.raw != full.raw {
		t.Errorf("the unchanged heartbeat was answered\n%s\nand a full registration of the same body\n%s\nwant the two byte for byte", unchanged.raw, full.raw)
	}
}

// requireDifferInWarningAlone fails the row unless unchanged warns warning, full does not, and the
// two answers are the same but for that warning.
func requireDifferInWarningAlone(t *testing.T, unchanged, full subscribeAnswer, warning string) {
	t.Helper()
	decode := func(answer subscribeAnswer) map[string]any {
		t.Helper()
		var fields map[string]any
		if err := json.Unmarshal([]byte(answer.raw), &fields); err != nil {
			t.Fatalf("decode the answer %s: %v", answer.raw, err)
		}
		return fields
	}
	if !slices.Contains(unchanged.Warnings, warning) || slices.Contains(full.Warnings, warning) {
		t.Errorf("the unchanged heartbeat warns %v and the full registration %v, want only the unchanged one to warn %q", unchanged.Warnings, full.Warnings, warning)
	}
	without := decode(unchanged)
	if warnings, ok := without["warnings"].([]any); ok {
		warnings = slices.DeleteFunc(slices.Clone(warnings), func(got any) bool { return got == warning })
		if len(warnings) == 0 {
			delete(without, "warnings")
		} else {
			without["warnings"] = warnings
		}
	}
	if !reflect.DeepEqual(without, decode(full)) {
		t.Errorf("the unchanged heartbeat was answered\n%s\nand a full registration of the same body\n%s\nwant them to differ in the warning %q alone", unchanged.raw, full.raw, warning)
	}
}

// parityRow registers s in full on c's listener and checks its first answer with first, sends the
// heartbeat that must take the unchanged path, and then registers the same body in full on a
// second listener of the server and requires the two answers the same, byte for byte.
func parityRow(t *testing.T, c *causeCase, s *causeSession, first func(subscribeAnswer)) {
	t.Helper()
	second := c.second(t, causeRigConfig{})
	first(c.register(t, s, "the first registration", wantFullPath))
	awaitPulled(t, c.a.consumers, []string{s.id})
	unchanged := c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)
	requireSameAnswer(t, unchanged, c.fullOn(t, second, s, "a second listener's full registration of the same body"))
}

// requireWarnedWith fails the row unless answer holds a warning beginning with prefix.
func requireWarnedWith(t *testing.T, answer subscribeAnswer, prefix string) {
	t.Helper()
	if !slices.ContainsFunc(answer.Warnings, func(warning string) bool { return strings.HasPrefix(warning, prefix) }) {
		t.Fatalf("the plant did not take: the first registration was answered %s, want a warning beginning %q", answer.raw, prefix)
	}
}

func parityRowPrivate(t *testing.T) {
	private := contracts.LegacyAgentSubject("ses_parity_elsewhere")
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "parity_private", "notifications.team.parity", private)
	parityRow(t, c, s, func(answer subscribeAnswer) { requireWarnedWith(t, answer, private+" was not registered") })
}

func parityRowUncaptured(t *testing.T) {
	if bus.StreamCaptures(rollTopic) {
		t.Fatalf("this build compiles a subject capturing %s; the row needs a topic no stream subject captures", rollTopic)
	}
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "parity_uncaptured", rollTopic)
	parityRow(t, c, s, func(answer subscribeAnswer) { requireCauseUncapturedWarning(t, answer, s, rollTopic, true) })
}

func parityRowLegacy(t *testing.T) {
	const legacy = "notifications.dispatch.issue.ACME-12.>"
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "parity_legacy", legacy)
	parityRow(t, c, s, func(answer subscribeAnswer) { requireWarnedWith(t, answer, legacy+" is the old form of") })
}

// parityRowRepository answers the warning from the answering listener's cache
// (repositoryWarningCache) and the second listener's from its own lookup.
func parityRowRepository(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	c.a.deps.repositoryWarnings = &repositoryWarningCache{}
	s := newCauseSession(t, "parity_repository", "notifications.github.acme.parity.pr.>")
	parityRow(t, c, s, func(answer subscribeAnswer) { requireWarnedWith(t, answer, "no GitHub event for acme/parity") })
}

func parityRowLeftOut(t *testing.T) {
	const outside = "parity.outside"
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "parity_left_out", "notifications.team.parity", outside)
	parityRow(t, c, s, func(answer subscribeAnswer) { requireWarnedWith(t, answer, outside+" was not registered") })
}

// parityRowGap registers a session whose resume point is below the stream's first sequence, as
// TestSessionConsumerResumePointBelowTheStreamsFirstSequenceIsAnsweredAGap builds it: the
// registration that creates its consumer is answered gap true, and every answer after it, its
// consumer standing, gap false.
func parityRowGap(t *testing.T) {
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "parity_gap", "notifications.team.parity")
	agent := contracts.LegacyAgentSubject(s.id)
	gone := c.a.store(t, agent)
	kept := c.a.store(t, agent)
	// The session answers the frame of the message the purge keeps, which its new consumer
	// delivers, so its relay never pauses on it.
	startSessionStandIn(t, c.url, s.id, answerDone)
	if err := c.a.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: kept}); err != nil {
		t.Fatalf("purge the stream below %d: %v", kept, err)
	}
	s.body = s.body.with("delivery", map[string]any{"consumer": true, "epoch": "epoch-1", "resume": map[string]any{"stream_id": c.a.streamID(t), "seq": gone - 1}})
	parityRow(t, c, s, func(answer subscribeAnswer) {
		if answer.Delivery == nil || answer.Delivery.Gap == nil || !*answer.Delivery.Gap {
			t.Fatalf("the plant did not take: the first registration was answered %s, want gap true: its consumer starts at %d, below the stream's first sequence %d", answer.raw, gone, kept)
		}
	})
}

// parityRowEdgeDropped registers at an edge listener serving PRIV a session whose interest row
// another listener stored with a subject of no project: the first registration drops it from the
// row and warns of it, and neither the unchanged heartbeat nor a second edge listener's full
// registration after it, whose row no longer holds it, does.
func parityRowEdgeDropped(t *testing.T) {
	const slack, privIssues = "notifications.slack.>", "notifications.dispatch.issue.PRIV.>"
	url := testnats.URL(t)
	edge, met := newEdgeHeartbeatRig(t, url, true, io.Discard)
	second, secondMet := newEdgeHeartbeatRig(t, url, false, io.Discard)
	// The same session is registering through a second listener, not changing its key.
	second.caller = edge.caller
	wire := watchCauseWire(t, url)
	s := newCauseSession(t, "parity_edge", privIssues)
	edge.placeElsewhereFollowing(t, s.id, []string{}, slack)
	token := edge.personToken(s.id, "PRIV")
	first, _ := edgeRegistration(t, edge, met, wire, s, token, "the first registration at the edge", wantFullPath)
	requireWarnedWith(t, first, slack+" was removed from the session's interests")
	awaitPulled(t, edge.consumers, []string{s.id})
	unchanged, _ := edgeRegistration(t, edge, met, wire, s, token, "the heartbeat that finds the session kept", wantUnchangedPath)
	full, _ := edgeRegistration(t, second, secondMet, wire, s, second.personToken(s.id, "PRIV"), "a second edge listener's full registration of the same body", wantFullPath)
	var previous listenerwire.SubscribeResponse
	for _, answer := range []*subscribeAnswer{&unchanged, &full} {
		var reply listenerwire.SubscribeResponse
		if err := json.Unmarshal([]byte(answer.raw), &reply); err != nil {
			t.Fatal("could not decode a registration answer")
		}
		if reply.RegistrationProof == "" || reply.RegistrationProofRevision == nil || reply.RegistrationProofBucket == "" ||
			previous.RegistrationProof == reply.RegistrationProof ||
			previous.RegistrationProofRevision != nil && (*reply.RegistrationProofRevision <= *previous.RegistrationProofRevision ||
				reply.RegistrationProofBucket != previous.RegistrationProofBucket) {
			t.Fatal("each registration on the same key must return a fresh proof and a later revision in the same bucket")
		}
		previous = reply
		// Compare every other field, and keep the proofs out of mismatch output.
		fields := registrationKeyFields(t, []byte(answer.raw))
		delete(fields, "registration_proof")
		delete(fields, "registration_proof_revision")
		body, err := json.Marshal(fields)
		if err != nil {
			t.Fatal("could not encode a proofless registration answer")
		}
		answer.raw = string(body)
	}
	requireSameAnswer(t, unchanged, full)
}

// parityRowRoll is the roll row: the answering listener's client reads the stream's info through a
// relay that holds its periodic read of the deployed subjects while the newer build's subject
// lands, and reads them every 100 ms otherwise; its keeper's read of the stream waits past the row.
// The wire at the server sees no read the relay holds, so a read in the unchanged heartbeat's
// window is one the heartbeat sent.
func parityRowRoll(t *testing.T) {
	if bus.StreamCaptures(rollTopic) {
		t.Fatalf("this build compiles a subject capturing %s; the row needs a topic only a newer build's subject captures", rollTopic)
	}
	url := testnats.URL(t)
	deployNewerBuildsStream(t, url)
	relay := testnats.StartUnansweredRelayOn(t, url, testnats.StreamInfo(bus.Stream))
	quiet := []bus.ConnectOption{bus.WithKeepInterval(backgroundReadsHeld)}
	c := newCauseCaseOn(t, url, causeRigConfig{clientURL: relay.URL(), clientOptions: append(slices.Clone(quiet), bus.WithStreamSubjectsRefresh(100*time.Millisecond))})
	// The second listener's client reads the stream on no period of its own within the row, so
	// the wire's reads of the stream's info in the unchanged heartbeat's window are the heartbeat's.
	second := c.second(t, causeRigConfig{clientOptions: append(slices.Clone(quiet), bus.WithStreamSubjectsRefresh(backgroundReadsHeld))})
	c.wire.syncRig(t, second.sessionConsumerRig)
	client := c.a.harness.client
	s := newCauseSession(t, "parity_roll", rollTopic)
	awaitDeployedCapture(t, client, rollTopic, false)
	requireCauseUncapturedWarning(t, c.register(t, s, "the first registration", wantFullPath), s, rollTopic, true)
	awaitPulled(t, c.a.consumers, []string{s.id})
	kept := c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)
	requireCauseUncapturedWarning(t, kept, s, rollTopic, true)

	release := make(chan struct{})
	unhold := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unhold)
	relay.HoldNext(release)
	testwait.Until(t, "the listener's next periodic read of the deployed subjects to reach the relay and be held there", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent >= 1
	})
	addStreamSubject(t, c.js(t), rollNewerSubject)
	if client.DeployedStreamCaptures(rollTopic) {
		t.Fatalf("the listener read the subjects the newer build added while its periodic read was held; the row needs the subjects it held before")
	}
	unchanged := c.register(t, s, "the heartbeat after the newer build's start, before the listener reads the subjects again", wantUnchangedPath)
	if reads := c.wire.count(testnats.StreamInfo(bus.Stream), c.lastFrom, len(c.wire.log)); reads != 0 {
		t.Errorf("the unchanged heartbeat sent %d reads of the stream's info, want none: it reads no deployed subjects", reads)
	}
	if unchanged.raw != kept.raw {
		t.Errorf("the unchanged heartbeat after the newer build's start was answered\n%s\nwant the kept answer\n%s", unchanged.raw, kept.raw)
	}

	unhold()
	awaitDeployedCapture(t, client, rollTopic, true)
	after := c.register(t, s, "the heartbeat after the listener read the subjects the newer build added", wantFullPath)
	requireCauseUncapturedWarning(t, after, s, rollTopic, false)
	full := c.fullOn(t, second, s, "a second listener's full registration of the same body")
	requireDifferInWarningAlone(t, unchanged, full, listenerwire.UncapturedTopicWarning(rollTopic, s.id))
	if after.raw != full.raw {
		t.Errorf("the full registration after the read was answered\n%s\nand a second listener's of the same body\n%s\nwant the two byte for byte", after.raw, full.raw)
	}
}

// parityRowFailedRead is the failed-read row: the answering listener's client and a second
// listener's both read the stream's info through one relay that, once armed, leaves every read of
// the deployed subjects unanswered. Neither client reads the subjects or the stream on a period of
// its own within the row, and the second one's read ends at the bus's own wait
// (bus.WithRequestWait(0)), inside its registration's budget.
func parityRowFailedRead(t *testing.T) {
	if bus.StreamCaptures(rollTopic) {
		t.Fatalf("this build compiles a subject capturing %s; the row needs a topic no stream subject captures", rollTopic)
	}
	url := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, url, testnats.StreamInfo(bus.Stream))
	quiet := []bus.ConnectOption{bus.WithStreamSubjectsRefresh(backgroundReadsHeld), bus.WithKeepInterval(backgroundReadsHeld)}
	c := newCauseCaseOn(t, url, causeRigConfig{clientURL: relay.URL(), clientOptions: quiet})
	failing := c.second(t, causeRigConfig{clientURL: relay.URL(), clientOptions: append(slices.Clone(quiet), bus.WithRequestWait(0))})
	s := newCauseSession(t, "parity_failed_read", rollTopic)
	requireCauseUncapturedWarning(t, c.register(t, s, "the first registration", wantFullPath), s, rollTopic, true)
	awaitPulled(t, c.a.consumers, []string{s.id})
	kept := c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)

	relay.Arm(1 << 20)
	unchanged := c.register(t, s, "the heartbeat while every read of the deployed subjects goes unanswered", wantUnchangedPath)
	if sent := relay.Sent(); sent != 0 {
		t.Errorf("the unchanged heartbeat sent %d reads of the deployed subjects, want none", sent)
	}
	if unchanged.raw != kept.raw {
		t.Errorf("the unchanged heartbeat while the reads fail was answered\n%s\nwant the kept answer, its warning kept,\n%s", unchanged.raw, kept.raw)
	}
	full := c.fullOn(t, failing, s, "a full registration on a listener whose read of the deployed subjects goes unanswered")
	if relay.Sent() == 0 {
		t.Fatalf("the plant did not take: the full registration sent no read of the deployed subjects for the relay to leave unanswered")
	}
	requireDifferInWarningAlone(t, unchanged, full, listenerwire.UncapturedTopicWarning(rollTopic, s.id))
}
