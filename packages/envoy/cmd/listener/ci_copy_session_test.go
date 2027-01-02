package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/githubbody"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ghrename"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

type ciCopyState struct {
	name             string
	expired          bool
	unresolved       bool
	denied           bool
	forged           bool
	sourceCheck      bool
	sendBeforeResume bool
}

func TestSessionRelaysCICopyReferenceWithoutChangingItsResumeStream(t *testing.T) {
	t.Parallel()
	for _, grant := range []string{"unrestricted", "Listener", "ListenerHost", "Edge"} {
		t.Run(grant, func(t *testing.T) {
			for _, state := range []ciCopyState{
				{name: "retained copy"},
				{name: "expired copy", expired: true},
				{name: "unknown final proof", unresolved: true},
				{name: "denied final proof", unresolved: true, denied: true},
			} {
				t.Run(state.name, func(t *testing.T) {
					testCICopyReferenceResumeStream(t, grant, state)
				})
			}
		})
	}
	for _, state := range []ciCopyState{
		{name: "forged copy", forged: true, sourceCheck: true},
		{name: "forged copy with the rule off", forged: true},
		{name: "publisher copy with the rule on", sourceCheck: true},
		{name: "forged copy after an unknown final proof", unresolved: true, forged: true, sourceCheck: true},
		{name: "retained copy after an unacknowledged send", sendBeforeResume: true},
		{name: "expired copy after an unacknowledged send", expired: true, sendBeforeResume: true},
	} {
		t.Run(state.name, func(t *testing.T) {
			testCICopyReferenceResumeStream(t, "unrestricted", state)
		})
	}
}

// The copy the listener stores of each of cybermonklabs/legion's CI deliveries, sent without the
// repository's full name, names its repository to the session relay as the body does, by the
// owner's login and the repository's name: resolveCICopy drops a copy it cannot name, so a session
// following the topic would receive none. Mutant: a repository shape without the owner and name.
func TestACICopyNamesItsRepositoryToTheRelayAsItsBodyDoes(t *testing.T) {
	t.Parallel()
	for event, name := range map[string]string{
		"check_run":    "legion-check_run-completed",
		"check_suite":  "legion-check_suite-completed",
		"workflow_job": "legion-workflow_job-completed",
		"workflow_run": "legion-workflow_run-completed",
		"status":       "legion-status-failure",
		"merge_group":  "legion-merge_group-checks_requested",
		"pull_request": "legion-pull_request-enqueued",
	} {
		var body map[string]any
		dec := json.NewDecoder(bytes.NewReader(recordedDelivery(t, name)))
		dec.UseNumber()
		if err := dec.Decode(&body); err != nil {
			t.Fatal(err)
		}
		repository, _ := body["repository"].(map[string]any)
		if _, ok := repository["full_name"]; !ok {
			t.Fatalf("UNKNOWN: the %s fixture names no full name to remove", name)
		}
		delete(repository, "full_name")
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		want, named, err := copyrules.CIRepository(raw)
		if err != nil || !named {
			t.Fatalf("UNKNOWN: the %s body without its full name names no repository (%v)", name, err)
		}
		copied, err := githubbody.ProjectCICopy(event, raw)
		if err != nil {
			t.Fatalf("%s: project: %v", name, err)
		}
		if got, named, err := copyrules.CIRepository([]byte(copied)); err != nil || !named || got != want {
			t.Errorf("the %s copy %s names repository %q (named %t, %v) to the relay, the body %q", name, copied, got, named, err, want)
		}
	}
}

func testCICopyReferenceResumeStream(t *testing.T, grant string, state ciCopyState) {
	t.Helper()
	expired, unresolved, forged := state.expired, state.unresolved, state.forged
	refused := forged && state.sourceCheck
	proofRequested := make(chan struct{}, 1)
	var unreadable atomic.Bool
	rig := newCICopyGrantRelayRigUnowned(t, grant, state.denied, state.sourceCheck, func(uri string) string {
		if !unresolved {
			return uri
		}
		fault := testnats.StartPublishRewriteRelayOn(t, uri, "$JS.API.STREAM.MSG.GET.ENVOY_CI_COPIES", func(data []byte) ([]byte, error) {
			if unreadable.Load() {
				return []byte(`{"seq":18446744073709551615}`), nil
			}
			return data, nil
		})
		info := testnats.StartPublishRewriteRelayOn(t, fault.URL(), "$JS.API.STREAM.INFO.ENVOY_CI_COPIES", func(data []byte) ([]byte, error) {
			if unreadable.Load() {
				select {
				case proofRequested <- struct{}{}:
				default:
				}
				if !state.denied {
					return []byte(`{"deleted_details":"invalid"}`), nil
				}
			}
			return data, nil
		})
		return info.URL()
	})
	if state.sendBeforeResume {
		rig.relays.receiptWait = math.MaxInt64
		rig.relays.setOwned(endlessTerm())
	}
	maxAge := 12 * time.Hour
	if expired {
		maxAge = 100 * time.Millisecond
	}
	ctx := testwait.Context(t)
	js := rig.harness.client.JS()
	if _, err := js.AddStream(&natsgo.StreamConfig{
		Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"}, MaxAge: maxAge,
	}); err != nil {
		t.Fatal(err)
	}
	const kind = "notifications.github.acme.widgets.ci.>"
	const follower, wildcard = "ses_ci_split_follower", "ses_ci_split_wildcard"
	registerFollowedSession(t, rig.sessionConsumerRig, follower, "first", contracts.LegacyAgentSubject(follower), kind)
	registerFollowedSession(t, rig.sessionConsumerRig, wildcard, "first", contracts.LegacyAgentSubject(wildcard), "notifications.github.acme.widgets.>")
	awaitSessionConsumerStored(t, rig.harness.client.Conn, follower)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, wildcard)
	const body = `{"action":"completed","repository":{"full_name":"acme/widgets"},"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
	input := contracts.GithubEnvelopeInput{Event: "workflow_job", Delivery: "d1", EventID: "raw", TraceID: "trace"}
	if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
		t.Fatal(err)
	}
	raw, ok := contracts.GithubCICopy(input, []byte(body))
	if !ok {
		t.Fatal("fixture has no raw copy")
	}
	delivery := raw
	if forged {
		raw.SourceSession = "Slack"
	}
	raw.Topic = contracts.GitHubCICopyReferenceStreamSubject(raw.Topic)
	var unanswered *sessionStandIn
	if state.sendBeforeResume {
		unanswered = startSessionStandIn(t, rig.url, follower, receiveCIReceiptWithoutAck)
	}
	store := func(item contracts.Envelope) uint64 {
		t.Helper()
		ack, err := js.Publish(item.Topic, marshalListenerEnvelope(t, item), natsgo.Context(ctx))
		if err != nil {
			t.Fatal(err)
		}
		return ack.Sequence
	}
	rawSeq := store(raw)
	input.EventID = "receipt"
	receipt, err := contracts.GitHubCIReceiptForCopy(input, rawSeq, testCopyEpoch(t, js))
	if err != nil {
		t.Fatal(err)
	}
	receiptSeq := store(receipt)
	refSeq := store(ciReference(t, delivery, receipt, receiptSeq))
	_, fenceSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(follower))
	if unanswered != nil {
		unanswered.closeOnceSent(t, fenceSeq)
	}
	if expired {
		testwait.Until(t, "the raw copy to age out", func() (error, bool) {
			_, err := js.GetMsg("ENVOY_CI_COPIES", rawSeq, testnats.MaxWait(t))
			return err, err == natsgo.ErrMsgNotFound
		})
	}
	unreadable.Store(unresolved)
	client := startSessionStandIn(t, rig.url, follower, answerDone)
	rig.subscribe(t, consumerRegistration(follower, "resume", contracts.LegacyAgentSubject(follower), kind))
	other := startSessionStandIn(t, rig.url, wildcard, answerDone)
	rig.subscribe(t, consumerRegistration(wildcard, "resume", contracts.LegacyAgentSubject(wildcard), "notifications.github.acme.widgets.>"))
	rig.relays.setOwned(endlessTerm())
	first := client.receive(t, 1)[0]
	if first.seq != receiptSeq || first.item.Topic != receipt.Topic || first.item.Source != receipt.Source ||
		first.item.EventID != receipt.EventID || first.item.Payload != receipt.Payload {
		t.Fatalf("the session was sent %+v at %d first, want the receipt at %d", first.item, first.seq, receiptSeq)
	}
	if !expired && !unresolved && !refused {
		second := client.receive(t, 1)[0]
		if second.seq != refSeq || second.item.Payload != body || second.item.Topic != "notifications.github.acme.widgets.ci.workflow_job.completed" {
			t.Fatalf("reference was not delivered as the original copy on notification sequence %d: %+v", refSeq, second.item)
		}
		if second.msg.Reply == first.msg.Reply {
			t.Fatalf("the copy and its receipt have one reply subject, %s", second.msg.Reply)
		}
	}
	if fence := client.receive(t, 1)[0]; fence.seq != fenceSeq {
		t.Fatalf("the session was sent %+v at %d, want the message at %d behind the reference", fence.item, fence.seq, fenceSeq)
	}
	if unresolved {
		testwait.Receive(t, "the final CI-copy proof request", proofRequested)
		testwait.Until(t, "the CI-copy resolution attempt to finish", func() (string, bool) {
			logs := rig.harness.logs.String()
			unresolved := len(linesIn(logs, "listener could not resolve a CI copy reference; the consumer will retry it",
				map[string]any{"session_id": follower, "stream_seq": float64(refSeq)})) > 0
			settled := len(linesIn(logs, "listener withheld a frame from a session",
				map[string]any{"session_id": follower, "subject": delivery.Topic, "reason": "ci_copy_absent"})) > 0
			return logs, unresolved || settled
		})
		requireUnsettledBefore(t, rig.consumers, follower, refSeq, fenceSeq)
		stored, err := js.GetMsg("ENVOY_CI_COPIES", rawSeq, natsgo.Context(ctx))
		if err != nil || stored == nil || !bytes.Equal(stored.Data, marshalListenerEnvelope(t, raw)) {
			t.Fatalf("the unresolved proof lost the retained raw copy: %+v, %v", stored, err)
		}
		if _, err := js.GetMsg(bus.Stream, refSeq, natsgo.Context(ctx)); err != nil {
			t.Fatalf("the unresolved proof lost its notification reference: %v", err)
		}
		unreadable.Store(false)
		if !refused {
			retried := client.receive(t, 1)[0]
			if retried.seq != refSeq || retried.item.Payload != body || retried.item.Topic != delivery.Topic {
				t.Fatalf("the retained copy was not delivered after its read recovered: %+v", retried)
			}
		}
	}
	if unresolved || !expired && !refused {
		awaitAcked(t, rig.consumers, follower, fenceSeq)
	} else {
		requireSettledBefore(t, rig.consumers, follower, refSeq, fenceSeq)
	}
	if expired || refused || unresolved {
		rig.noneThroughMarker(t, client, follower)
	}
	rig.noneThroughMarker(t, other, wildcard)
	want := int64(0)
	if refused {
		want = 1
	}
	if got := sourceRuleCountOn(t, rig.harness, "forged_source", "github", "relay"); got != want {
		t.Errorf("the resolved copy counts %d source refusals, want %d", got, want)
	}
}

func receiveCIReceiptWithoutAck(frame relayedFrame) []string {
	if contracts.IsGitHubCIReceiptSubject(frame.item.Topic) {
		// Open the next pull without settling the receipt, and leave its copy unanswered.
		return []string{bus.RelayReplyReceived}
	}
	return nil
}

func newCICopyGrantRelayRigUnowned(t *testing.T, name string, denyInfo, sourceCheck bool, resolverURL func(string) string) *relayRig {
	t.Helper()
	const machine = "ci-copy-grant"
	var permissions natsgrant.Permissions
	switch name {
	case "unrestricted":
		permissions = natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}
	case "Listener":
		permissions = natsgrant.Listener(machine, storeWords)
	case "ListenerHost":
		permissions = natsgrant.ListenerHost(machine, storeWords)
	case "Edge":
		var err error
		permissions, err = natsgrant.Edge(machine, []string{"PRIV"})
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown resolver grant %q", name)
	}
	if denyInfo {
		permissions.PublishDeny = append(permissions.PublishDeny, "$JS.API.STREAM.INFO.ENVOY_CI_COPIES")
	}
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: permissions.Publish, Deny: permissions.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: permissions.Subscribe, Deny: permissions.SubscribeDeny},
	}})
	owner := relayRigClient(t, server.AdminURL, bus.WithEnvironment(testnats.SeedOnly("")))
	rig := newSessionConsumerRigOn(t, owner, server.AdminURL)
	options := []bus.ConnectOption{answeredRequests(t), bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithStreamMessageReads(), bus.WithSourceCheck(sourceCheck)}
	if name == "Edge" {
		options = append(options, bus.WithInboxPrefix(natsgrant.EdgeInboxPrefix(machine)))
	}
	resolver, err := bus.Connect([]string{resolverURL(server.URL())}, options...)
	if err != nil {
		t.Fatalf("connect CI-copy resolver with %s grant: %v", name, err)
	}
	t.Cleanup(resolver.Close)
	rig.harness.config.client = resolver
	relay := startUnownedRelayRig(t, rig, server.AdminURL, nil)
	relay.serve(openKnownSessionsOn(t, owner.Conn, time.Now))
	shortenEdgeNakLadder(relay.relays)
	return relay
}

func TestSessionRelayKeepsAnUnreadableCICopyForRetry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		readableProof bool
		unknownProof  bool
	}{
		{name: "copy remains indexed"},
		{name: "proof reads retained copy", readableProof: true},
		{name: "unknown final proof", unknownProof: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			testSessionRelayUnresolvedCICopy(t, row.readableProof, row.unknownProof)
		})
	}
}

func testSessionRelayUnresolvedCICopy(t *testing.T, readableProof, unknownProof bool) {
	t.Helper()
	uri := testnats.URL(t)
	direct := testnats.Connect(t, uri)
	t.Cleanup(direct.Close)
	var unreadable atomic.Bool
	var reads atomic.Uint64
	fault := testnats.StartPublishRewriteRelayOn(t, uri, "$JS.API.STREAM.MSG.GET.ENVOY_CI_COPIES", func(data []byte) ([]byte, error) {
		if unreadable.Load() && (!readableProof || reads.Add(1)%2 == 1) {
			return []byte(`{"seq":18446744073709551615}`), nil
		}
		return data, nil
	})
	info := testnats.StartPublishRewriteRelayOn(t, fault.URL(), "$JS.API.STREAM.INFO.ENVOY_CI_COPIES", func(data []byte) ([]byte, error) {
		if unknownProof && unreadable.Load() {
			return []byte(`{"deleted_details":"invalid"}`), nil
		}
		return data, nil
	})
	rig := newRelayRigUnownedOn(t, relayRigClient(t, info.URL()), info.URL(), relayPauseFirst, relayPauseMax)
	rig.serve(openKnownSessionsOn(t, rig.harness.client.Conn, time.Now))
	shortenEdgeNakLadder(rig.relays)
	ctx := testwait.Context(t)
	js := rig.harness.client.JS()
	if _, err := js.AddStream(&natsgo.StreamConfig{
		Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"},
	}); err != nil {
		t.Fatal(err)
	}
	const follower = "ses_ci_unreadable"
	const kind = "notifications.github.acme.widgets.ci.>"
	registerFollowedSession(t, rig.sessionConsumerRig, follower, "first", contracts.LegacyAgentSubject(follower), kind)
	awaitSessionConsumerStored(t, direct, follower)
	const body = `{"action":"completed","repository":{"full_name":"acme/widgets"},"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
	input := contracts.GithubEnvelopeInput{Event: "workflow_job", Delivery: "unreadable", EventID: "raw", TraceID: "trace"}
	if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
		t.Fatal(err)
	}
	raw, ok := contracts.GithubCICopy(input, []byte(body))
	if !ok {
		t.Fatal("fixture has no raw copy")
	}
	delivery := raw
	raw.Topic = contracts.GitHubCICopyReferenceStreamSubject(raw.Topic)
	store := func(item contracts.Envelope) uint64 {
		t.Helper()
		ack, err := js.Publish(item.Topic, marshalListenerEnvelope(t, item), natsgo.Context(ctx))
		if err != nil {
			t.Fatal(err)
		}
		return ack.Sequence
	}
	rawSeq := store(raw)
	if _, err := js.GetMsg("ENVOY_CI_COPIES", rawSeq, natsgo.Context(ctx)); err != nil {
		t.Fatalf("read the retained copy before the fault: %v", err)
	}
	input.EventID = "receipt"
	receipt, err := contracts.GitHubCIReceiptForCopy(input, rawSeq, testCopyEpoch(t, js))
	if err != nil {
		t.Fatal(err)
	}
	receiptSeq := store(receipt)
	refSeq := store(ciReference(t, delivery, receipt, receiptSeq))
	_, fenceSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(follower))
	if unknownProof {
		if err := js.DeleteMsg("ENVOY_CI_COPIES", rawSeq, natsgo.Context(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	unreadable.Store(true)
	client := startSessionStandIn(t, rig.url, follower, answerDone)
	rig.subscribe(t, consumerRegistration(follower, "resume", contracts.LegacyAgentSubject(follower), kind))
	rig.relays.setOwned(endlessTerm())
	frames := client.receive(t, 2)
	if frames[0].seq != receiptSeq || frames[0].item.EventID != receipt.EventID || frames[1].seq != fenceSeq {
		t.Fatalf("an unreadable copy reached the session before the message behind it: %+v", frames)
	}
	requireUnsettledBefore(t, rig.consumers, follower, refSeq, fenceSeq)
	const warning = "listener could not resolve a CI copy reference; the consumer will retry it"
	var unresolvedLog string
	testwait.Until(t, "the unresolved CI copy to be logged", func() (string, bool) {
		logs := rig.harness.logs.String()
		lines := linesIn(logs, warning, map[string]any{"session_id": follower, "stream_seq": float64(refSeq)})
		if len(lines) > 0 {
			unresolvedLog, _ = lines[0]["error"].(string)
		}
		return logs, len(lines) > 0
	})
	if unresolvedLog == "" {
		t.Error("the unresolved CI-copy warning omitted its cause")
	}
	unreadable.Store(false)
	if !unknownProof {
		retried := client.receive(t, 1)[0]
		if retried.seq != refSeq || retried.item.Payload != body || retried.item.Topic != delivery.Topic {
			t.Fatalf("the retained copy was not delivered after its read recovered: %+v", retried)
		}
	}
	awaitAcked(t, rig.consumers, follower, fenceSeq)
	rig.noneThroughMarker(t, client, follower)
}

type ciCopyStreamCase struct {
	name           string
	madeAgain      bool
	infoUnanswered bool
	retryCause     string
}

func TestSessionRelaySettlesACICopyOnlyWhereANewerCopyStreamLacksIt(t *testing.T) {
	t.Parallel()
	for _, row := range []ciCopyStreamCase{
		{name: "copy stream missing", retryCause: "ENVOY_CI_COPIES is missing"},
		{name: "final proof unanswered", madeAgain: true, infoUnanswered: true, retryCause: "context deadline exceeded"},
		{name: "copy stream made again empty", madeAgain: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			testSessionRelayCICopyStreamCase(t, row)
		})
	}
}

func testSessionRelayCICopyStreamCase(t *testing.T, row ciCopyStreamCase) {
	t.Helper()
	uri := testnats.URL(t)
	direct := testnats.Connect(t, uri)
	t.Cleanup(direct.Close)
	reads := testnats.StartUnansweredRelayOn(t, uri, "$JS.API.STREAM.MSG.GET.ENVOY_CI_COPIES")
	info := testnats.StartUnansweredRelayOn(t, reads.URL(), "$JS.API.STREAM.INFO.ENVOY_CI_COPIES")
	rig := newRelayRigUnownedOn(t, relayRigClient(t, info.URL()), info.URL(), relayPauseFirst, relayPauseMax)
	rig.serve(openKnownSessionsOn(t, rig.harness.client.Conn, time.Now))
	shortenEdgeNakLadder(rig.relays)
	ctx := testwait.Context(t)
	js := rig.harness.client.JS()
	copies := natsgo.StreamConfig{Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"}}
	if _, err := js.AddStream(&copies); err != nil {
		t.Fatal(err)
	}
	const follower = "ses_ci_copy_stream"
	const kind = "notifications.github.acme.widgets.ci.>"
	registerFollowedSession(t, rig.sessionConsumerRig, follower, "first", contracts.LegacyAgentSubject(follower), kind)
	awaitSessionConsumerStored(t, direct, follower)
	const body = `{"action":"completed","repository":{"full_name":"acme/widgets"},"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
	input := contracts.GithubEnvelopeInput{Event: "workflow_job", Delivery: "copy-stream", EventID: "raw", TraceID: "trace"}
	if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
		t.Fatal(err)
	}
	raw, ok := contracts.GithubCICopy(input, []byte(body))
	if !ok {
		t.Fatal("fixture has no raw copy")
	}
	delivery := raw
	raw.Topic = contracts.GitHubCICopyReferenceStreamSubject(raw.Topic)
	store := func(item contracts.Envelope) uint64 {
		t.Helper()
		ack, err := js.Publish(item.Topic, marshalListenerEnvelope(t, item), natsgo.Context(ctx))
		if err != nil {
			t.Fatal(err)
		}
		return ack.Sequence
	}
	rawSeq := store(raw)
	epoch := testCopyEpoch(t, js)
	input.EventID = "receipt"
	receipt, err := contracts.GitHubCIReceiptForCopy(input, rawSeq, epoch)
	if err != nil {
		t.Fatal(err)
	}
	receiptSeq := store(receipt)
	refSeq := store(ciReference(t, delivery, receipt, receiptSeq))
	_, fenceSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(follower))
	if err := js.DeleteStream(copies.Name); err != nil {
		t.Fatal(err)
	}
	if row.madeAgain {
		if _, err := js.AddStream(&copies); err != nil {
			t.Fatal(err)
		}
		if newer := testCopyEpoch(t, js); newer <= epoch {
			t.Fatalf("the copy stream was made again at epoch %d, not after the reference's %d", newer, epoch)
		}
	}
	attempts := reads
	if row.madeAgain {
		attempts = info
	}
	if row.infoUnanswered {
		info.Arm(math.MaxInt)
	}
	before := attempts.Sent()
	client := startSessionStandIn(t, rig.url, follower, answerDone)
	rig.subscribe(t, consumerRegistration(follower, "resume", contracts.LegacyAgentSubject(follower), kind))
	rig.relays.setOwned(endlessTerm())
	frames := client.receive(t, 2)
	if frames[0].seq != receiptSeq || frames[0].item.EventID != receipt.EventID || frames[1].seq != fenceSeq {
		t.Fatalf("the reference reached the session before the message behind it: %+v", frames)
	}
	const withheld = "listener withheld a frame from a session"
	absent := map[string]any{"session_id": follower, "subject": delivery.Topic, "reason": "ci_copy_absent"}
	if row.retryCause == "" {
		requireSettledBefore(t, rig.consumers, follower, refSeq, fenceSeq)
		if logs := rig.harness.logs.String(); len(linesIn(logs, withheld, absent)) == 0 {
			t.Errorf("the settled reference was not withheld as ci_copy_absent:\n%s", logs)
		}
		rig.noneThroughMarker(t, client, follower)
		return
	}
	const warning = "listener could not resolve a CI copy reference; the consumer will retry it"
	unresolved := map[string]any{"session_id": follower, "stream_seq": float64(refSeq)}
	logs := testwait.Until(t, "the relay to retry or settle the reference", func() (string, bool) {
		logs := rig.harness.logs.String()
		return logs, len(linesIn(logs, warning, unresolved)) > 0 || len(linesIn(logs, withheld, absent)) > 0
	})
	if len(linesIn(logs, withheld, absent)) != 0 {
		t.Fatalf("the reference was withheld as ci_copy_absent without a proof:\n%s", logs)
	}
	if cause, _ := linesIn(logs, warning, unresolved)[0]["error"].(string); !strings.Contains(cause, row.retryCause) {
		t.Errorf("the reference was retried for %q, want a cause naming %q", cause, row.retryCause)
	}
	testwait.Until(t, "the relay to try the reference a second time", func() (int, bool) {
		sent := attempts.Sent() - before
		return sent, sent >= 2
	})
	requireUnsettledBefore(t, rig.consumers, follower, refSeq, fenceSeq)
}

// The relay acknowledges a frame whose CI copy reference names a raw copy the copies stream no
// longer holds, where the session is sent the copy's receipt (ci_copy_absent), outside any frame's
// answer. That acknowledgement settles the message. The session naked its first copy, so no client
// entry of the message is open: once the stream removes it, the removal counts no stream_removed,
// and the floor that the next start reads drops it from the record. Control: an absent copy's
// acknowledgement that the record does not take leaves the message owed, so its removal counts one
// stream_removed.
func TestAnAbsentCICopysAcknowledgementSettlesTheMessage(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	rig.serve(openKnownSessionsOn(t, rig.harness.client.Conn, time.Now))
	rig.relays.nakDelay = 20 * time.Millisecond
	rig.relays.setOwned(endlessTerm())
	counted := &outcomeRig{relayRig: rig, met: countOutcomes(rig)}
	ctx := testwait.Context(t)
	js := rig.harness.client.JS()
	if _, err := js.AddStream(&natsgo.StreamConfig{
		Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"}, MaxAge: 12 * time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	const sessionID = "ses_ci_absent_acknowledged"
	subjects := []string{contracts.LegacyAgentSubject(sessionID), "notifications.github.acme.widgets.ci.>"}
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	registerFollowedSession(t, rig.sessionConsumerRig, sessionID, "first", subjects...)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	const body = `{"action":"completed","repository":{"full_name":"acme/widgets"},"workflow_job":{"id":52,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
	input := contracts.GithubEnvelopeInput{Event: "workflow_job", Delivery: "d-absent", EventID: "raw", TraceID: "trace"}
	if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
		t.Fatal(err)
	}
	raw, ok := contracts.GithubCICopy(input, []byte(body))
	if !ok {
		t.Fatal("fixture has no raw copy")
	}
	delivery := raw
	raw.Topic = contracts.GitHubCICopyReferenceStreamSubject(raw.Topic)
	store := func(item contracts.Envelope) uint64 {
		t.Helper()
		ack, err := js.Publish(item.Topic, marshalListenerEnvelope(t, item), natsgo.Context(ctx))
		if err != nil {
			t.Fatal(err)
		}
		return ack.Sequence
	}
	rawSeq := store(raw)
	input.EventID = "receipt"
	receipt, err := contracts.GitHubCIReceiptForCopy(input, rawSeq, testCopyEpoch(t, js))
	if err != nil {
		t.Fatal(err)
	}
	receiptSeq := store(receipt)
	refSeq := store(ciReference(t, delivery, receipt, receiptSeq))
	first := standIn.receive(t, 1)[0]
	if first.seq != receiptSeq {
		t.Fatalf("UNKNOWN: the session was sent the message at %d first, want the receipt at %d", first.seq, receiptSeq)
	}
	standIn.reply(first, bus.RelayReplyDone)
	frame := standIn.receive(t, 1)[0]
	if frame.seq != refSeq || frame.item.Payload != body {
		t.Fatalf("the session was sent %+v at %d, want the raw copy's body at the reference's sequence %d", frame.item, frame.seq, refSeq)
	}
	if err := js.DeleteMsg("ENVOY_CI_COPIES", rawSeq, natsgo.Context(ctx)); err != nil {
		t.Fatalf("delete the raw copy: %v", err)
	}
	standIn.reply(frame, bus.RelayReplyNak)
	awaitAcked(t, rig.consumers, sessionID, refSeq)
	relayPassedTo(t, rig, standIn, sessionID)
	counted.streamRemoved(t, refSeq)
	requireCounts(t, counted.met, outcomeCounts{
		expirySeries(expiryStreamRemoved): 0, outcomeSeries(outcomeNak): 1, outcomeSeries(outcomeDone): 2,
	})
	view := counted.restartedView(t, standIn, sessionID, consumerRegistration(sessionID, "resume-2", subjects...))
	if slices.Contains(view.kept, refSeq) || slices.Contains(view.identities, refSeq) {
		t.Fatalf("after the restart's floor read the record holds messages %v and settled %v, want neither to hold %d", view.identities, view.kept, refSeq)
	}
}

const (
	ciLaneTopic    = "notifications.github.acme.widgets.ci.>"
	ciCopyTopic    = "notifications.github.acme.widgets.ci.workflow_job.completed"
	ciReceiptTopic = "notifications.github.acme.widgets.ci.receipt"
	ciFormerLane   = "notifications.github.acme.old-widgets.ci.>"
	ciFormerCopy   = "notifications.github.acme.old-widgets.ci.workflow_job.completed"
	ciCopyBody     = `{"action":"completed","repository":{"full_name":"acme/widgets"},"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
)

var ciFollows = []struct {
	name    string
	topics  []string
	receipt bool
}{
	{"the whole lane", []string{ciLaneTopic}, true},
	{"the copy's subject and the receipt's", []string{ciCopyTopic, ciReceiptTopic}, true},
	{"the copy's subject", []string{ciCopyTopic}, false},
	{"each action of the event", []string{"notifications.github.acme.widgets.ci.workflow_job.*"}, false},
	{"all of the event", []string{"notifications.github.acme.widgets.ci.workflow_job.>"}, false},
	{"the action of each event", []string{"notifications.github.acme.widgets.ci.*.completed"}, false},
	{"each action of each event", []string{"notifications.github.acme.widgets.ci.*.*"}, false},
}

func ciDelivery(t *testing.T, delivery string) (contracts.Envelope, contracts.GithubEnvelopeInput) {
	t.Helper()
	return ciDeliveryOf(t, delivery, ciCopyBody)
}

func ciDeliveryOf(t *testing.T, delivery, body string) (contracts.Envelope, contracts.GithubEnvelopeInput) {
	t.Helper()
	input := contracts.GithubEnvelopeInput{Event: "workflow_job", Delivery: delivery, EventID: "copy-" + delivery, TraceID: "trace"}
	if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
		t.Fatal(err)
	}
	copied, ok := contracts.GithubCICopy(input, []byte(body))
	if !ok {
		t.Fatal("the fixture's delivery has no CI copy")
	}
	return copied, input
}

func ciReceipt(t *testing.T, input contracts.GithubEnvelopeInput, sequence uint64, epoch int64) contracts.Envelope {
	t.Helper()
	input.EventID = "receipt-" + input.Delivery
	receipt, err := contracts.GitHubCIReceiptForCopy(input, sequence, epoch)
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func addCICopies(t *testing.T, js natsgo.JetStreamContext, maxAge time.Duration) {
	t.Helper()
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"}, MaxAge: maxAge}); err != nil {
		t.Fatalf("add the stream of CI copies: %v", err)
	}
}

func dropCICopies(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	if err := js.PurgeStream("ENVOY_CI_COPIES"); err != nil {
		t.Fatalf("remove the stored CI copies: %v", err)
	}
}

func storeCIEnvelope(t *testing.T, js natsgo.JetStreamContext, item contracts.Envelope) uint64 {
	t.Helper()
	ack, err := js.Publish(item.Topic, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store a message on %s: %v", item.Topic, err)
	}
	return ack.Sequence
}

func storeCIBody(t *testing.T, js natsgo.JetStreamContext, copied contracts.Envelope) uint64 {
	t.Helper()
	copied.Topic = contracts.GitHubCICopyReferenceStreamSubject(copied.Topic)
	return storeCIEnvelope(t, js, copied)
}

func storeCIDelivery(t *testing.T, js natsgo.JetStreamContext, delivery string) (copied contracts.Envelope, reference, receipt uint64) {
	t.Helper()
	copied, input := ciDelivery(t, delivery)
	item := ciReceipt(t, input, storeCIBody(t, js, copied), testCopyEpoch(t, js))
	receipt = storeCIEnvelope(t, js, item)
	return copied, storeCIEnvelope(t, js, ciReference(t, copied, item, receipt)), receipt
}

// ciReference is the reference of copied that names receipt at place, and no place where place is 0.
func ciReference(t *testing.T, copied, receipt contracts.Envelope, place uint64) contracts.Envelope {
	t.Helper()
	reference, err := contracts.GitHubCICopyReference(copied, receipt, place)
	if err != nil {
		t.Fatal(err)
	}
	return reference
}

// expiryCIMail is the reference and the receipt of a copy whose stream is not there. The reference names no place.
func expiryCIMail(t *testing.T) (reference, receipt contracts.Envelope) {
	t.Helper()
	copied, input := ciDelivery(t, "d1")
	receipt = ciReceipt(t, input, 1, 1)
	return ciReference(t, copied, receipt, 0), receipt
}

func requireCICopyWithoutBody(t *testing.T, sessionID string, got, copied contracts.Envelope) {
	t.Helper()
	var marker contracts.GithubCIMarker
	err := json.Unmarshal([]byte(got.Payload), &marker)
	if got.Source != copied.Source || got.EventID != copied.EventID || got.SourceEventID != copied.SourceEventID ||
		got.DedupeKey != copied.DedupeKey || got.Topic != copied.Topic {
		t.Errorf("%s received %+v, which its host does not know as the message %+v", sessionID, got, copied)
	}
	if err != nil || marker.BodyOmitted == "" || marker.Delivery != copied.SourceEventID || marker.Repository != "acme/widgets" || marker.ObjectID != "51" {
		t.Errorf("%s received the payload %s (%v), want one that names delivery %s and its job without the body", sessionID, got.Payload, err, copied.SourceEventID)
	}
}

func TestTheReceiptStandsForACICopyWhereTheSessionTakesBoth(t *testing.T) {
	t.Parallel()
	const streamID, reference = "stream", 7
	requireOwed := func(t *testing.T, record session.KnownSession, place uint64, want bool) {
		t.Helper()
		reach, stored := expiryReachOf(record), bus.StoredMessage{Subject: ciCopyTopic, Sequence: reference}
		receipt := ciReceiptOf(ciCopyTopic, contracts.GitHubCIReceipt{ReceiptSequence: place}, reference)
		if !reach.takes(streamID, stored) || reach.owes(streamID, stored, receipt) != want {
			t.Errorf("a session that follows %q is owed the copy's reference: %t, want %t", record.Topics, !want, want)
		}
	}
	for _, follow := range ciFollows {
		t.Run(follow.name, func(t *testing.T) {
			t.Parallel()
			requireOwed(t, session.KnownSession{SessionID: "ses_ci", Topics: follow.topics}, reference-1, !follow.receipt)
		})
	}
	for _, row := range []struct {
		name  string
		place uint64
		after uint64
		owed  bool
	}{
		{"a follow of the receipt that is older than it", reference - 1, reference - 2, false},
		{"a follow of the receipt that is newer than it", reference - 1, reference - 1, true},
		{"a follow that is older than a receipt with other messages before the reference", reference - 4, reference - 5, false},
		{"a follow that began between such a receipt and those messages", reference - 4, reference - 4, true},
		{"a follow that began among those messages", reference - 4, reference - 2, true},
		{"a follow that is older than the message before a reference which names no place", 0, reference - 2, false},
		{"a follow that is newer than the message before a reference which names no place", 0, reference - 1, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireOwed(t, session.KnownSession{SessionID: "ses_ci", Topics: []string{ciCopyTopic, ciReceiptTopic}, Expiry: &session.KnownExpiry{
				StreamID: streamID, Follows: []session.ExpiryFollow{{Topic: ciReceiptTopic, AfterSequence: row.after}},
			}}, row.place, row.owed)
		})
	}
}

func TestACICopyWhoseBodyIsGoneReachesEachKindOfFollowOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		lose func(t *testing.T, js natsgo.JetStreamContext)
	}{
		{"nothing at its place", dropCICopies},
		{"another message at its place", func(t *testing.T, js natsgo.JetStreamContext) {
			t.Helper()
			if err := js.DeleteStream("ENVOY_CI_COPIES"); err != nil {
				t.Fatal(err)
			}
			addCICopies(t, js, 12*time.Hour)
			other, _ := ciDelivery(t, "d2")
			if place := storeCIBody(t, js, other); place != 1 {
				t.Fatalf("UNKNOWN: the other message is at %d, not at the place of the first", place)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			rig.serve(openKnownSessionsOn(t, rig.harness.client.Conn, time.Now))
			js := rig.harness.client.JS()
			addCICopies(t, js, 12*time.Hour)
			standIns := make([]*sessionStandIn, len(ciFollows))
			session := func(i int) string { return fmt.Sprintf("ses_ci_gone_%d", i) }
			for i, follow := range ciFollows {
				standIns[i] = startSessionStandIn(t, rig.url, session(i), answerDone)
				rig.subscribe(t, consumerRegistration(session(i), "epoch-1", follow.topics...))
			}
			copied, reference, receipt := storeCIDelivery(t, js, "d1")
			row.lose(t, js)
			after := make([]contracts.Envelope, len(ciFollows))
			for i := range ciFollows {
				after[i], _ = rig.storeEvent(t, contracts.LegacyAgentSubject(session(i)))
			}
			rig.relays.setOwned(endlessTerm())
			for i, follow := range ciFollows {
				frame := standIns[i].receive(t, 1)[0]
				want, what := reference, "the message without its body"
				if follow.receipt {
					want, what = receipt, "the receipt alone"
				}
				if frame.seq != want {
					t.Errorf("a follow of %s received the message at %d on %s first, want %s, at %d", follow.name, frame.seq, frame.item.Topic, what, want)
					continue
				}
				if !follow.receipt {
					requireCICopyWithoutBody(t, session(i), frame.item, copied)
				}
				standIns[i].noneBefore(t, after[i])
			}
		})
	}
}

func TestAForgedCICopyEndsWithTheRuleOnForAFollowWithoutTheReceipt(t *testing.T) {
	t.Parallel()
	const nothing, whole, withoutBody = "nothing", "the whole copy", "the message without its body"
	for _, row := range []struct {
		name, source, sender string
		rule, gone           bool
		want                 string
	}{
		{"a publisher as the sender", "github", "Slack", true, false, nothing},
		{"another publisher as the source", "dispatch", "", true, false, nothing},
		{"a publisher as the sender, rule off", "github", "Slack", false, false, whole},
		{"another publisher as the source, rule off", "dispatch", "", false, false, withoutBody},
		{"a genuine copy whose body is gone", "github", "", true, true, withoutBody},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const sessionID = "ses_ci_no_receipt"
			rig := newCICopyGrantRelayRigUnowned(t, "unrestricted", false, row.rule, func(uri string) string { return uri })
			js := rig.harness.client.JS()
			addCICopies(t, js, 12*time.Hour)
			standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", contracts.LegacyAgentSubject(sessionID), ciCopyTopic))
			copied, input := ciDelivery(t, "d1")
			body := copied
			body.Source, body.SourceSession = row.source, row.sender
			receipt := ciReceipt(t, input, storeCIBody(t, js, body), testCopyEpoch(t, js))
			reference := storeCIEnvelope(t, js, ciReference(t, copied, receipt, 0))
			if row.gone {
				dropCICopies(t, js)
			}
			marker, fence := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
			rig.relays.setOwned(endlessTerm())
			refused := int64(1)
			if row.want != nothing {
				refused = 0
				frame := standIn.receive(t, 1)[0]
				if frame.seq != reference || (frame.item.Payload == ciCopyBody) != (row.want == whole) {
					t.Fatalf("the session received %+v at %d first, want %s at %d", frame.item, frame.seq, row.want, reference)
				}
				if row.want == withoutBody {
					requireCICopyWithoutBody(t, sessionID, frame.item, copied)
				}
			}
			standIn.noneBefore(t, marker)
			requireSettledBefore(t, rig.consumers, sessionID, reference, fence)
			if got := sourceRuleCountOn(t, rig.harness, "forged_source", row.source, "relay"); got != refused {
				t.Errorf("the copy counts %d source refusals, want %d", got, refused)
			}
		})
	}
}

func TestACICopyWhoseBodyEndsWhileItsAnswerIsOutIsSentAgainAsTheSameMessage(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_ci_gone_paused"
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	js := rig.harness.client.JS()
	addCICopies(t, js, 12*time.Hour)
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", ciCopyTopic))
	storeCIDelivery(t, js, "d1")
	rig.relays.setOwned(endlessTerm())
	whole := standIn.receive(t, 1)[0]
	if whole.item.Payload != ciCopyBody {
		t.Fatalf("UNKNOWN: the first frame is %+v, not the whole copy", whole.item)
	}
	expireReceiptWait(t, fake)
	backoff := fake.Now().Add(relayPauseFirst)
	fake.AwaitArmedAt(t, "the pause on the unanswered frame", backoff)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	dropCICopies(t, js)
	rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	fake.Set(backoff)
	again := standIn.receive(t, 1)[0]
	if again.seq != whole.seq || again.msg.Reply != whole.msg.Reply {
		t.Fatalf("after the pause the session got %d on %s, want %d on %s again", again.seq, again.msg.Reply, whole.seq, whole.msg.Reply)
	}
	requireCICopyWithoutBody(t, sessionID, again.item, whole.item)
}

func TestCICopyReferenceAliasNeedsCanonicalSubjectAndProject(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	ctx := testwait.Context(t)
	js := rig.harness.client.JS()
	addCICopies(t, js, 12*time.Hour)
	const alias = "notifications.github.acme.old-widgets.ci.workflow_job.completed"
	raw, input := ciDelivery(t, "delivery")
	delivery := raw
	delivery.Topic = alias
	raw.Topic = contracts.GitHubCICopyReferenceStreamSubject(raw.Topic)
	storeBytes := func(subject string, data []byte) *natsgo.RawStreamMsg {
		t.Helper()
		ack, err := js.Publish(subject, data, natsgo.Context(ctx))
		if err != nil {
			t.Fatal(err)
		}
		held, err := js.GetMsg(ack.Stream, ack.Sequence, natsgo.Context(ctx))
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	store := func(item contracts.Envelope, add string) *natsgo.RawStreamMsg {
		t.Helper()
		return storeBytes(item.Topic, sourceRuleSenderBody(t, item, "", add))
	}
	copy := store(raw, `,"Source_Session":"slack"`)
	doubledCopy := storeBytes(raw.Topic, withKeyAfter(t, raw, "Topic", "notifications.team.a"))
	raw.Topic = "envoy.ci.copies.acme.third.workflow_job.completed"
	third := store(raw, "")
	gone := store(raw, "")
	if err := js.DeleteMsg("ENVOY_CI_COPIES", gone.Sequence, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, renames string
		seq           uint64
		ok, whole     bool
		doubled       string
	}{
		{"configured alias", "acme/old-widgets=acme/widgets", copy.Sequence, true, true, ""},
		{"configured alias with a topic in another case", "acme/old-widgets=acme/widgets", copy.Sequence, true, true, "notifications.team.a"},
		{"a raw copy with a topic in another case", "acme/old-widgets=acme/widgets", doubledCopy.Sequence, true, true, ""},
		{"unconfigured alias", "", copy.Sequence, false, false, ""},
		{"different alias target", "acme/old-widgets=acme/else", copy.Sequence, false, false, ""},
		{"another repository at the referenced sequence", "acme/old-widgets=acme/widgets", third.Sequence, true, false, ""},
		{"no message at the referenced sequence", "acme/old-widgets=acme/widgets", gone.Sequence, true, false, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			renames, err := ghrename.Parse(row.renames)
			if err != nil {
				t.Fatal(err)
			}
			relays := sessionRelays{cfg: listenerDeliveryHandlerConfig{client: rig.harness.client, repositoryRenames: renames}}
			receipt, err := contracts.GitHubCIReceiptForCopy(input, row.seq, testCopyEpoch(t, js))
			if err != nil {
				t.Fatal(err)
			}
			reference := ciReference(t, delivery, receipt, 0)
			ref := store(reference, `,"source_session":"ses_reference"`)
			if row.doubled != "" {
				ref.Data = withKeyAfter(t, reference, "Topic", row.doubled)
			}
			run, msg := &relayRun{sessionID: "ses_test"}, bus.SessionMessage{Subject: ref.Subject, Data: ref.Data, StoredAt: ref.Time}
			got, verdict, err := relays.resolveCICopy(ctx, run, "stream", msg)
			ok := verdict.action == framePass
			if err != nil || ok != row.ok {
				t.Fatalf("resolved=%t err=%v, want resolved=%t", ok, err, row.ok)
			}
			if !row.ok {
				return
			}
			var resolved contracts.Envelope
			if err := json.Unmarshal(got.Data, &resolved); err != nil || (resolved.Payload == ciCopyBody) != row.whole || resolved.Topic != alias || row.whole && resolved.SourceSession != "" {
				t.Fatalf("resolved alias = %+v, %v", resolved, err)
			}
			if !row.whole {
				requireCICopyWithoutBody(t, "ses_test", resolved, delivery)
			}
			now := ref.Time
			repositories := &edgeRepositories{now: func() time.Time { return now }, renames: renames, answers: map[string]repositoryAnswer{
				"ALIAS":     {repositories: []string{"acme/old-widgets"}, readAt: now},
				"CANONICAL": {repositories: []string{"acme/widgets"}, readAt: now},
			}}
			if verdict := edgeFrameVerdict(repositories, []string{"ALIAS"}, storedScope("ses_test", alias, got.Data)); verdict.action != frameDrop {
				t.Fatalf("a session with only alias project access received the private copy: %+v", verdict)
			}
			if verdict := edgeFrameVerdict(repositories, []string{"CANONICAL"}, storedScope("ses_test", alias, got.Data)); verdict.action != framePass {
				t.Fatalf("canonical project could not read the mapped alias: %+v", verdict)
			}
			relays.repositories, relays.delivery = repositories, &sessionDelivery{}
			relays.entries = &storedEntries{reading: true, through: storedMessagePlace{streamID: "notifications", seq: 7}}
			for _, place := range []struct {
				storedMessagePlace
				ends bool
			}{{storedMessagePlace{"notifications", 7}, true}, {storedMessagePlace{"notifications", 8}, false}, {storedMessagePlace{"copies", 7}, false}} {
				msg.StreamSeq = place.seq
				for project, reads := range map[string]bool{"ALIAS": false, "CANONICAL": true} {
					relays.delivery.admissions.admitUnstored("ses_test", []string{project})()
					if _, verdict, err := relays.resolveCICopy(ctx, run, place.streamID, msg); (verdict.action == framePass) != reads || (err == nil) != (reads || place.ends) {
						t.Errorf("a session of project %s has the copy referenced at %+v judged %+v err=%v, want resolved=%t, and otherwise ended: %t",
							project, place.storedMessagePlace, verdict, err, reads, place.ends)
					}
				}
			}
		})
	}
}

// What was stored before a repository got its present name gives the former one: the event, its receipt and its reference.
func TestACICopyFromBeforeItsRepositoryWasRenamedComesWhole(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	js := rig.harness.client.JS()
	addCICopies(t, js, 12*time.Hour)
	renames, err := ghrename.Parse("acme/old-widgets=acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(ciCopyBody, "acme/widgets", "acme/old-widgets", 1)
	copied, input := ciDeliveryOf(t, "delivery", body)
	receipt := ciReceipt(t, input, storeCIBody(t, js, copied), testCopyEpoch(t, js))
	reference := marshalListenerEnvelope(t, ciReference(t, copied, receipt, 6))
	relays := sessionRelays{cfg: listenerDeliveryHandlerConfig{client: rig.harness.client, repositoryRenames: renames}}
	got, verdict, err := relays.resolveCICopy(testwait.Context(t), &relayRun{sessionID: "ses_test"}, "stream",
		bus.SessionMessage{Subject: ciFormerCopy, Data: reference, StoredAt: time.Now(), StreamSeq: 7})
	if err != nil || verdict.action != framePass {
		t.Fatalf("the copy is judged %+v, %v, want it to pass", verdict, err)
	}
	var resolved contracts.Envelope
	if err := json.Unmarshal(got.Data, &resolved); err != nil || resolved.Payload != body || resolved.Topic != ciFormerCopy {
		t.Fatalf("the session gets %+v, %v, want the whole event on %s", resolved, err, ciFormerCopy)
	}
	if stands := relays.expiryReceipt(checkedStoredFrame(t, ciFormerCopy, reference), 7); stands.Subject != receipt.Topic || stands.Sequence != 6 {
		t.Errorf("the receipt of the copy is the one on %q at %d, want the one on %q at 6", stands.Subject, stands.Sequence, receipt.Topic)
	}
	now := time.Now()
	repositories := &edgeRepositories{now: func() time.Time { return now }, renames: renames, answers: map[string]repositoryAnswer{
		"CANONICAL": {repositories: []string{"acme/widgets"}, readAt: now},
	}}
	if verdict := edgeFrameVerdict(repositories, []string{"CANONICAL"}, storedScope("ses_test", ciFormerCopy, got.Data)); verdict.action != frameDrop {
		t.Errorf("an edge listener judges the event %+v, want it withheld: it goes by the name that the event gives", verdict)
	}
}

func TestRegisteredCIFollowerReplaysCopiesPublishedWhileDisconnected(t *testing.T) {
	t.Parallel()
	const (
		session      = "ses_ci_reconnect"
		filter       = "notifications.github.acme.widgets.ci.>"
		copyTopic    = "notifications.github.acme.widgets.ci.workflow_job.completed"
		receiptTopic = "notifications.github.acme.widgets.ci.receipt"
		body         = `{"action":"completed","repository":{"full_name":"acme/widgets"},"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
	)
	for _, test := range []struct {
		row              string
		sendBeforeResume bool
	}{
		{row: "just registered"},
		{row: "disconnected"},
		{row: "live-only control"},
		{row: "just registered", sendBeforeResume: true},
		{row: "disconnected", sendBeforeResume: true},
	} {
		row, name := test.row, test.row
		if test.sendBeforeResume {
			name += " after an unacknowledged send"
		}
		t.Run(name, func(t *testing.T) {
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			if test.sendBeforeResume {
				rig.relays.receiptWait = math.MaxInt64
			}
			if row == "live-only control" || test.sendBeforeResume {
				rig.relays.setOwned(endlessTerm())
			}
			js := rig.harness.client.JS()
			for _, stream := range []natsgo.StreamConfig{
				{Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"}},
				{Name: "ENVOY_CI_RECEIPTS", Subjects: []string{"envoy.ci.receipts.>"}},
			} {
				if _, err := js.AddStream(&stream); err != nil {
					t.Fatal(err)
				}
			}
			registered := func(ctx context.Context, topic string) (bool, error) {
				if row == "live-only control" {
					return len(rig.harness.registry.Match(rig.harness.config.machineID, topic)) > 0, nil
				}
				return rig.harness.registry.CaughtUpInterest(ctx, topic)
			}
			handler := webhook.GitHubHandler(ciLaneSecret, "@legion", "", rig.harness.client, nil,
				bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
				webhook.WithCICopies(true, func() int64 { return testCopyEpoch(t, js) }, func(context.Context) (int64, error) { return testCopyEpoch(t, js), nil }),
				webhook.WithCISessionFollowers(registered))
			self := contracts.LegacyAgentSubject(session)
			registerFollowedSession(t, rig.sessionConsumerRig, session, "before-webhook", self, filter)
			if row != "just registered" {
				awaitSessionConsumerStored(t, rig.harness.client.Conn, session)
				putWakeFollower(t, rig.harness, session, filter, true)
			}
			var unanswered *sessionStandIn
			if test.sendBeforeResume {
				unanswered = startSessionStandIn(t, rig.url, session, receiveCIReceiptWithoutAck)
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhook/github", bytes.NewBufferString(body))
			req.Header.Set("X-GitHub-Event", "workflow_job")
			req.Header.Set("X-GitHub-Delivery", "10dc29af-4aa0-4c49-aaa4-e9856ae38605")
			mac := hmac.New(sha256.New, []byte(ciLaneSecret))
			_, _ = mac.Write([]byte(body))
			req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != http.StatusOK {
				t.Fatalf("webhook HTTP %d: %s", response.Code, response.Body.String())
			}
			held, err := js.StreamInfo(bus.Stream, natsgo.Context(t.Context()))
			if err != nil {
				t.Fatal(err)
			}
			if row == "live-only control" {
				if held.State.Msgs != 0 {
					t.Fatalf("live-only control unexpectedly retained %d notifications", held.State.Msgs)
				}
				return
			}
			if held.State.Msgs != 2 {
				t.Fatalf("the registered session is owed a receipt and a reference, stream holds %d notifications", held.State.Msgs)
			}
			if unanswered != nil {
				unanswered.closeOnceSent(t, held.State.LastSeq)
			}
			client := startSessionStandIn(t, rig.url, session, answerDone)
			rig.subscribe(t, consumerRegistration(session, "after-webhook", self, filter))
			rig.relays.setOwned(endlessTerm())
			first := client.receive(t, 1)[0]
			second := client.receive(t, 1)[0]
			if first.item.Topic != receiptTopic || second.item.Topic != copyTopic || second.item.Payload != body || second.seq <= first.seq {
				t.Fatalf("wanted the receipt and then the original body on the notification stream, got %#v then %#v", first.item, second.item)
			}
			awaitAcked(t, rig.consumers, session, second.seq)
		})
	}
}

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

func TestCICopyWebhookAsksAgainForTheLeaderOfTheInterestStream(t *testing.T) {
	t.Parallel()
	member := testnats.StartLeaderlessMember(t, testnats.URL(t), "KV_"+bus.InterestBucket)
	member.Answers(testnats.AnswersNever, testnats.AnswersNever)
	client := setupPublishTestClient(t)
	harness := newListenerDeliveryHarnessOver(t, client, setupPublishTestClientOn(t, member.URL()).Conn, nil, nil)
	js := client.JS()
	for _, stream := range []natsgo.StreamConfig{
		{Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"}},
		{Name: "ENVOY_CI_RECEIPTS", Subjects: []string{"envoy.ci.receipts.>"}},
	} {
		if _, err := js.AddStream(&stream); err != nil {
			t.Fatal(err)
		}
	}
	epoch := testCopyEpoch(t, js)
	handler := webhook.GitHubHandler(webhookSecret, "@legion", "", client, nil,
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		webhook.WithCICopies(true, func() int64 { return epoch }, func(context.Context) (int64, error) { return epoch, nil }),
		webhook.WithCISessionFollowers(func(ctx context.Context, topic string) (bool, error) {
			member.Answers(testnats.AnswersFirst, testnats.AnswersNever)
			return harness.registry.CaughtUpInterest(ctx, topic)
		}))
	const delivery = "5b0a6c1e-3f0e-4d53-9a55-0d0f3f7f9c21"
	answer := testwait.Receive(t, "the webhook to answer delivery "+delivery, startWebhookDelivery(handler, githubDelivery("workflow_job", delivery, copyEpochJob)))
	if answer.Code != http.StatusOK {
		t.Fatalf("delivery %s answered HTTP %d (%s) where a server that knows no leader of the interest stream answers before the leader, want 200", delivery, answer.Code, answer.Body.String())
	}
}

func testCopyEpoch(t *testing.T, js natsgo.JetStreamContext) int64 {
	t.Helper()
	info, err := js.StreamInfo("ENVOY_CI_COPIES")
	if err != nil {
		t.Fatal(err)
	}
	return bus.StreamEpoch(info.Created)
}
