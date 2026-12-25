package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// Keep ordinary-path bookkeeping separate from index and recovery work so added requests remain visible.
func indexCostBaseRequests(role string) map[string]int {
	return map[string]int{
		"$JS.API.DIRECT.GET.KV_envoy_interests.$KV.envoy_interests.ses_crash_sender":           1,
		"$JS.API.DIRECT.GET.KV_envoy_roles.$KV.envoy_roles." + role:                            1,
		"$JS.API.DIRECT.GET.KV_envoy_sessions.$KV.envoy_sessions.ses_crash_sender":             1,
		"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS filter=notifications.agent.ses_index_cost": 1,
	}
}

func TestPromptRoleDuplicateWithdrawalLookupHasConstantCost(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{"confirmed", "cold"} {
		t.Run(entry, func(t *testing.T) {
			for _, length := range []int{0, 60, 600} {
				t.Run(fmt.Sprintf("lane length %d", length), func(t *testing.T) {
					for _, age := range []time.Duration{0, 59 * time.Minute, 61 * time.Minute} {
						t.Run(fmt.Sprintf("ordinary age %dm", int(age/time.Minute)), func(t *testing.T) { runIndexCost(t, entry, "ordinary", length, age) })
					}
					for _, state := range []string{"cross-role", "recovery", "KeptAt", "legacy late", "late replacement", "late duplicate winner", "fence return", "fence return over a standing copy"} {
						t.Run(state, func(t *testing.T) { runIndexCost(t, entry, state, length, 0) })
					}
				})
			}
		})
	}
}

func runIndexCost(t *testing.T, entry, state string, length int, age time.Duration) {
	t.Helper()
	rig := newCrashRig(t)
	const holder, next, role = "ses_index_cost", "ses_index_cost_next", "index-cost"
	rig.gone(holder)
	rig.claim(rig.away, holder, role)
	if state == "fence return over a standing copy" {
		rig.gone(next)
	}
	body := keyedRoleMessage(t, role, crashSender, "the measured prompt frame")
	var request listenerwire.PublishRequest
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal(err)
	}
	var original bus.StoredMessage
	if state == "KeptAt" || state == "legacy late" {
		item := contracts.MessageEnvelope(contracts.Message{SourceSession: crashSender, Text: "the measured prompt frame"}, contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+request.IdempotencyKey)
		if state == "KeptAt" {
			at := contracts.NowMillis()
			item.KeptAt = &at
		} else {
			item.IssuedAt -= lateFrameAge.Milliseconds()
		}
		forward := roleForward{item: item, sessionID: holder}
		subject := contracts.LegacyAgentSubject(holder)
		ack, err := rig.cfg().client.PublishStoredAck(testwait.Context(t), subject, forward.forwarded(), forward.msgID(subject))
		if err != nil {
			t.Fatal(err)
		}
		original, err = readStoredAt(testwait.Context(t), rig.cfg().client, subject, ack.Sequence)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		requireAnswered(t, "first publish", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), holder)
		var err error
		original, err = rig.cfg().client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(holder))
		if err != nil {
			t.Fatal(err)
		}
	}
	var originalEnvelope contracts.Envelope
	if err := json.Unmarshal(original.Data, &originalEnvelope); err != nil {
		t.Fatal(err)
	}
	rig.idle(rig.cfg(), role)
	release, held := rig.cfg().roleKeepDrains.hold(testwait.Context(t), role)
	if !held {
		t.Fatal("hold cost fixture lane")
	}
	defer release()
	if length > 0 {
		js, err := rig.cfg().client.Connection().JetStream(testnats.MaxWait(t), natsgo.PublishAsyncMaxPending(length))
		if err != nil {
			t.Fatalf("open JetStream for cost fixture copies: %v", err)
		}
		futures := make([]natsgo.PubAckFuture, 0, length)
		for i := range length {
			item := newEnvelope("agent", contracts.RoleTopicPrefix+role, fmt.Sprintf("fixture copy %d", i))
			data, err := json.Marshal(item)
			if err != nil {
				t.Fatalf("marshal fixture copy %d: %v", i, err)
			}
			future, err := js.PublishAsync(bus.KeptRoleSubject(role), data, natsgo.MsgId(bus.KeptMsgID(item.DedupeKey, role)))
			if err != nil {
				t.Fatalf("store fixture copy %d: %v", i, err)
			}
			futures = append(futures, future)
		}
		for i, ack := range burstAcks(t, js, "the stream's acknowledgement of the cost fixture copies", futures) {
			if ack.Duplicate || ack.Stream != bus.Stream {
				t.Fatalf("fixture copy %d acknowledgement: %+v, want a nonduplicate in %s", i, ack, bus.Stream)
			}
		}
	}
	prefix := "_INBOX.indexcost" + id.New()
	proxy, watch := watchIndexRequestCost(t, rig.url)
	client, err := bus.Connect([]string{proxy.URL()}, heldClient(t, bus.WithInboxPrefix(prefix), bus.WithStreamSubjectsRefresh(backgroundReadsHeld))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	harness := newListenerDeliveryHarnessAt(t, client, rig.harness.sessionClock.Now, nil)
	heldProbes := kvwatch.WithStreamProbeInterval(backgroundReadsHeld)
	replaceWatcher(t, harness.registry, "watcher", "interest registry", unwrappedKV, heldProbes)
	replaceWatcher(t, harness.registry, "roleWatcher", "role claims", unwrappedKV, heldProbes)
	replaceWatcher(t, harness.sessions, "watcher", "session registry", unwrappedKV, heldProbes)
	testwait.Eventually(t, "every measured cache to complete its quiet first read", func() bool {
		return harness.registry.Servable() == nil && harness.registry.RoleViewErr() == nil && harness.sessions.Servable() == nil
	})
	rig.cleanupHandovers(harness.config)
	holdHarnessDeliveryBounds(t, &harness)
	cfg := harness.config
	cfg.now = rig.clock.Now
	cfg.takeoverFaults = rig.cfg().takeoverFaults
	fence := state == "fence return" || state == "fence return over a standing copy"
	lateAcceptance := state == "late replacement" || state == "late duplicate winner" || fence
	copyCtx := testwait.Context(t)
	// A late acceptance's replacement is late by the stream's time of its store as the rig's
	// clock reads it (crashRig.storedAt), so the measured listener's forwards record that offset too.
	if lateAcceptance {
		forward := rig.recordStores(cfg.forwardRole)
		cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep, bound holdBound) (func() (bus.StoredAck, error), error) {
			stored, err := forward(ctx, subject, item, msgID, timeout, keep, bound)
			if err != nil {
				return nil, err
			}
			if state != "fence return over a standing copy" {
				return stored, nil
			}
			return func() (bus.StoredAck, error) {
				ack, err := stored()
				if err == nil && !ack.Duplicate {
					// The replacement's takeover copy stands before the fence's mark publish, as a
					// takeover pass's or a relay's of another listener would: stored on the rig's
					// own connection, which the row does not count.
					if _, err := keepTakenRoleFrame(copyCtx, rig.cfg(), role, item, ack.Sequence, keep); err != nil {
						return ack, err
					}
				}
				return ack, err
			}, nil
		}
	}
	// Each kept-lane publish of the measured listener, in order, with its message id and whether it is
	// a withdrawal mark, so the row counts the fence's mark attempt and the copy check apart.
	var keptPublishes struct {
		sync.Mutex
		marks []bool
		ids   []string
	}
	if lateAcceptance {
		publish := cfg.keepPublish
		cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
			keptPublishes.Lock()
			keptPublishes.marks = append(keptPublishes.marks, strings.HasPrefix(item.DedupeKey, withdrawnFrameKeyPrefix))
			keptPublishes.ids = append(keptPublishes.ids, msgID)
			keptPublishes.Unlock()
			return publish(ctx, subject, item, msgID, keep)
		}
	}
	cfg = wireTestRoleForwarder(t, cfg)
	releaseMeasured, held := cfg.roleKeepDrains.hold(testwait.Context(t), role)
	if !held {
		t.Fatal("hold measured listener's late-copy handover")
	}
	defer releaseMeasured()
	deps := holdRouteBounds(&listenerDeps{client: client, registry: harness.registry, sessions: harness.sessions, delivery: &cfg, confirmed: newConfirmedRecord(t)})
	mux := http.NewServeMux()
	registerV1Routes(mux, deps, "cost-machine", cfg.logger)
	if entry == "confirmed" || state == "KeptAt" || state == "legacy late" {
		requireAnswered(t, "prime stored original", rig.send(mux, http.MethodPost, "/v1/messages/publish", body), holder)
	}
	if entry == "cold" {
		deps.confirmed = newConfirmedRecord(t)
	}
	requestedRole := role
	if state == "cross-role" || state == "recovery" || lateAcceptance {
		indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
	}
	if state == "cross-role" {
		requestedRole = "index-cost-other"
		rig.claim(rig.away, holder, requestedRole)
		body = withRoleTopic(t, body, requestedRole)
	}
	rig.clock.advance(age)
	if lateAcceptance {
		rig.clock.advance(lateFrameAge + time.Minute)
	}
	if state == "late duplicate winner" {
		// An earlier attempt stored W late under the exact id recovery's forward takes.
		var item contracts.Envelope
		if err := json.Unmarshal(original.Data, &item); err != nil {
			t.Fatal(err)
		}
		winner, err := rig.cfg().forwardAndWait(copyCtx, original.Subject, item, withdrawnForwardMsgID(original.MsgID, original.Sequence), roleForwardBound(), original.Keep, holdBound{})
		if err != nil || winner.Duplicate {
			t.Fatalf("store the earlier late winner: %+v %v", winner, err)
		}
	}
	watch.start(t, client.Connection())
	var response *httptest.ResponseRecorder
	if fence {
		// Recovery's resolution waits while the clock passes its fence, so the replacement it then
		// stores for the holder it resolved is past that fence.
		resolving, resolve := make(chan struct{}), make(chan struct{})
		letResolve := sync.OnceFunc(func() { close(resolve) })
		defer letResolve()
		var paused sync.Once
		setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }, recoveryHolderLive: func(r, h string) {
			if r == role && h == holder {
				paused.Do(func() {
					close(resolving)
					<-resolve
				})
			}
		}})
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- rig.send(mux, http.MethodPost, "/v1/messages/publish", body) }()
		beforeAnswer(t, "recovery's live holder snapshot before its resolution returns", resolving, answered)
		if state == "fence return over a standing copy" {
			// The claim moves on, so the fence publishes the replacement's mark, which meets the
			// copy standing and leaves the replacement accepted at the fence return.
			rig.claim(rig.away, next, role)
		}
		rig.clock.advance(takeoverRecordLife + time.Minute)
		letResolve()
		response = testwait.Receive(t, "the measured HTTP operation's answer", answered)
	} else {
		response = rig.send(mux, http.MethodPost, "/v1/messages/publish", body)
	}
	requests, data := watch.counts(t)
	if state == "cross-role" {
		if response.Code != http.StatusConflict {
			t.Fatalf("present cross-role fact answered %d %s", response.Code, response.Body.String())
		}
	} else {
		answered := requireAnswered(t, "measured HTTP operation", response, holder)
		if answered.EventID != originalEnvelope.EventID {
			t.Fatalf("measured HTTP operation changed original event %s to %s", originalEnvelope.EventID, answered.EventID)
		}
	}
	wantRequests := indexCostBaseRequests(requestedRole)
	wantData := map[string]int{}
	if entry == "cold" {
		wantData[original.Subject] = 1
	}
	indexSubject, _ := withdrawalIndexSubject(role, original.Sequence)
	info := "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS filter="
	get := "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS filter="
	switch state {
	case "ordinary":
		wantRequests[info+indexSubject] = 1
	case "cross-role":
		wantRequests[info+indexSubject] = 1
		wantRequests[get+indexSubject] = 1
	case "recovery":
		wantRequests[info+indexSubject] = 1
		wantRequests[get+indexSubject] = 1
		wantRequests[get+original.Subject]++ // Actual replacement receipt, not the pending frame.
		wantRequests["$JS.API.STREAM.MSG.GET.KV_envoy_roles filter=$KV.envoy_roles."+role] = 1
		wantRequests["$JS.API.STREAM.MSG.GET.KV_envoy_sessions filter=$KV.envoy_sessions."+holder] = 1
		wantData[original.Subject]++
		last, err := rig.cfg().client.LastStoredMessage(testwait.Context(t), original.Subject)
		if err != nil {
			t.Fatal(err)
		}
		replacementSubject, _ := withdrawalIndexSubject(role, last.Sequence)
		wantRequests[info+replacementSubject] = 1
	case "legacy late":
		wantRequests[get+bus.KeptTopicPrefix+">"] = 1
		wantData[bus.KeptRoleSubject(role)] = 1
	case "late replacement", "late duplicate winner", "fence return", "fence return over a standing copy":
		wantRequests[info+indexSubject] = 1
		wantRequests[get+indexSubject] = 1
		wantRequests[get+original.Subject]++ // Actual replacement receipt, not the pending frame.
		wantRequests["$JS.API.STREAM.MSG.GET.KV_envoy_roles filter=$KV.envoy_roles."+role] = 1
		wantRequests["$JS.API.STREAM.MSG.GET.KV_envoy_sessions filter=$KV.envoy_sessions."+holder] = 1
		wantData[original.Subject]++
		if fence {
			// The fence's claim read.
			wantRequests["$JS.API.STREAM.MSG.GET.KV_envoy_roles filter=$KV.envoy_roles."+role]++
		}
		// The copy check's one takeover-copy publish under the replacement's arbitration id, which
		// stores, so it reads no duplicate; a replacement stored late has no prompt-index lookup.
		wantData[bus.KeptRoleSubject(role)] = 1
		if state == "fence return over a standing copy" {
			// The fence's mark publish meets the standing copy and reads it, as on this path at the
			// merge base; the copy check's publish then meets the same copy and reads it once.
			wantData[bus.KeptRoleSubject(role)] = 2
			wantRequests[get+bus.KeptTopicPrefix+">"] = 2
		}
	}
	if lateAcceptance {
		requireLateCopyCheckByKind(t, rig, harness.metrics, state, role, original.Subject, watch.trace, keptPublishes.marks, keptPublishes.ids)
	}
	if !reflect.DeepEqual(requests, wantRequests) || !reflect.DeepEqual(data, wantData) {
		t.Fatalf("whole-request budget differs from measured merge-base plus the explicit recovery chain: entry=%s state=%s length=%d age=%s\nrequests=%#v\nwant=%#v\ndata=%#v\nwant=%#v", entry, state, length, age, requests, wantRequests, data, wantData)
	}
	wantCopies := 1
	if state == "recovery" || lateAcceptance {
		wantCopies = 2
	}
	if got := len(rig.stored(original.Subject)); got != wantCopies {
		t.Fatalf("HTTP operation stored %d copies on the holder, want %d including withdrawn originals", got, wantCopies)
	}
	if !lateAcceptance {
		return
	}
	// The handover a stored copy starts is counted apart from the hop: it waits on the measured
	// listener's guard of the lane, which the row holds.
	started := int64(0)
	if count, ok := cfg.roleKeepDrains.started.Load(role); ok {
		started = count.(*atomic.Int64).Load()
	}
	if started != 1 {
		t.Fatalf("the late acceptance started %d handovers of role %s's kept lane, want the one its stored copy starts", started, role)
	}
}

// requireLateCopyCheckByKind counts a late acceptance's kept-lane work by kind, not as a total: each
// kept-lane read in trace, the measured operation's publications in order, belongs to the kept-lane
// publish before it, which marks names a withdrawal mark or a copy. The fence's mark attempt, made
// only over a copy that already stands, is exactly one publish and one read; recovery's copy check is
// exactly one publish under the accepted replacement's arbitration id, the last frame on subject, and
// at most one read of its duplicate. The acceptance counts stood over a standing copy and stored
// otherwise.
func requireLateCopyCheckByKind(t *testing.T, rig *crashRig, met *metrics.Registry, state, role, subject string, trace []string, marks []bool, ids []string) {
	t.Helper()
	kept, keptRead := bus.KeptRoleSubject(role), "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS filter="+bus.KeptTopicPrefix+">"
	var markPublishes, markReads, copyPublishes, copyReads, unattributed int
	published := -1
	for _, kind := range trace {
		switch kind {
		case kept:
			published++
			if published < len(marks) && marks[published] {
				markPublishes++
			} else {
				copyPublishes++
			}
		case keptRead:
			switch {
			case published < 0:
				unattributed++
			case published < len(marks) && marks[published]:
				markReads++
			default:
				copyReads++
			}
		}
	}
	wantMarks, outcome := 0, `test_role_late_acceptances{copy="stored"}`
	if state == "fence return over a standing copy" {
		wantMarks, outcome = 1, `test_role_late_acceptances{copy="stood"}`
	}
	if published+1 != len(marks) || markPublishes != wantMarks || markReads != wantMarks || copyPublishes != 1 || copyReads > 1 || unattributed != 0 {
		t.Fatalf("by kind, the fence's mark attempt made %d publishes and %d reads, want %d and %d; the copy check made %d publishes and %d reads of its duplicate, want 1 and at most 1; %d kept-lane reads came before any kept-lane publish (trace %v)",
			markPublishes, markReads, wantMarks, wantMarks, copyPublishes, copyReads, unattributed, trace)
	}
	last, err := rig.cfg().client.LastStoredMessage(testwait.Context(t), subject)
	if err != nil {
		t.Fatal(err)
	}
	var replacement contracts.Envelope
	if err := json.Unmarshal(last.Data, &replacement); err != nil {
		t.Fatal(err)
	}
	arbitration := takenFrameMsgID(strings.TrimPrefix(replacement.DedupeKey, contracts.RoleForwardDedupePrefix), role, last.Sequence)
	for _, id := range ids {
		if id != arbitration {
			t.Fatalf("a kept-lane publish of the late acceptance took id %q, want the accepted replacement's arbitration id %q", id, arbitration)
		}
	}
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if counted := counterValue(t, recorder.Body.String(), outcome); counted != 1 {
		t.Fatalf("%s counts %d, want 1", outcome, counted)
	}
}
