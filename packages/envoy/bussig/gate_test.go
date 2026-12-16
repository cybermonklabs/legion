package bussig

import (
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/logtest"
)

func cutoverTrust(t *testing.T) *TrustSource {
	t.Helper()
	return StaticTrust(trustSpec{
		"github":   {seeds: []string{"github-a"}, signedFrom: testCutover},
		"dispatch": {seeds: []string{"dispatch"}, signedFrom: testCutover},
	}.trust(t))
}

func clockAt(at time.Time) func() time.Time { return func() time.Time { return at } }

func TestAGenuineMessageStoredAgainLaterIsRefused(t *testing.T) {
	t.Parallel()
	signedAt := testCutover.Add(time.Hour)
	msg := sealed(t, testSigner(t, "github-a"), GitHubEnvelope, githubSubject, nil, envelopeData("github", githubSubject), signedAt)
	for _, c := range []struct {
		stored time.Time
		want   Result
	}{
		{signedAt.Add(MaxStoreLag), ResultVerified},
		{signedAt.Add(MaxStoreLag + time.Millisecond), ResultRefusedReplay},
		{signedAt.Add(24 * time.Hour), ResultRefusedReplay},
	} {
		gate := NewGate(cutoverTrust(t), "test", slog.New(&logtest.Recorder{}), GateOptions{Now: clockAt(c.stored)})
		got := gate.Judge(Message{Subject: msg.Subject, Header: msg.Header, Data: msg.Data, StoredAt: c.stored, StreamSeq: 9})
		if got.Result != c.want || got.Pass() != (c.want == ResultVerified) {
			t.Errorf("signed at %s, stored at %s: %s, pass %t (%v); want %s", signedAt, c.stored, got.Result, got.Pass(), got.Err, c.want)
		}
	}
}

func TestALaneMessageWithNoStoredTimeIsJudgedAsStoredNow(t *testing.T) {
	t.Parallel()
	unsigned := Message{Subject: githubSubject, Header: nats.Header{}, Data: []byte(envelopeData("github", githubSubject))}
	after := NewGate(cutoverTrust(t), "test", slog.New(&logtest.Recorder{}), GateOptions{Now: clockAt(testCutover.Add(time.Second))})
	if got := after.Judge(unsigned); got.Result != ResultRefusedUnsigned || got.Pass() {
		t.Fatalf("an unsigned message with no store time judged after the cutover: %s, pass %t; want %s", got.Result, got.Pass(), ResultRefusedUnsigned)
	}
	before := NewGate(cutoverTrust(t), "test", slog.New(&logtest.Recorder{}), GateOptions{Now: clockAt(testCutover.Add(-time.Second))})
	if got := before.Judge(unsigned); got.Result != ResultUnsigned || !got.Pass() {
		t.Fatalf("an unsigned message with no store time judged before the cutover: %s, pass %t; want %s", got.Result, got.Pass(), ResultUnsigned)
	}
}

func TestTheGateCountsAndKeepsTheNewestUnsignedStoreTime(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	var observedMu sync.Mutex
	observed := map[string]int{}
	gate := NewGate(cutoverTrust(t), "relay", slog.New(slog.NewJSONHandler(&logs, nil)), GateOptions{
		Now: clockAt(testCutover.Add(time.Hour)),
		Observe: func(lane string, r Result) {
			observedMu.Lock()
			defer observedMu.Unlock()
			observed[lane+" "+string(r)]++
		},
	})
	t1, t2 := testCutover.Add(-2*time.Hour), testCutover.Add(-time.Hour)
	data := []byte(envelopeData("github", githubSubject))
	signed := sealed(t, testSigner(t, "github-a"), GitHubEnvelope, githubSubject, nil, string(data), testCutover.Add(time.Hour))
	for _, m := range []Message{
		{Subject: githubSubject, Header: nats.Header{}, Data: data, StoredAt: t2, StreamSeq: 2},
		{Subject: githubSubject, Header: nats.Header{}, Data: data, StoredAt: testCutover.Add(time.Minute), StreamSeq: 4},
		{Subject: githubSubject, Header: signed.Header, Data: signed.Data, StoredAt: testCutover.Add(time.Hour), StreamSeq: 3},
		{Subject: githubSubject, Header: nats.Header{}, Data: data, StoredAt: t1, StreamSeq: 1},
		{Subject: slackSubject, Header: nats.Header{}, Data: data, StoredAt: testCutover.Add(2 * time.Minute), StreamSeq: 5},
	} {
		gate.Judge(m)
	}
	snapshot := gate.Snapshot()
	if snapshot.Reader != "relay" || snapshot.TrustRevision != cutoverTrust(t).Current().Revision {
		t.Errorf("snapshot reader %q revision %q", snapshot.Reader, snapshot.TrustRevision)
	}
	github := snapshot.Lanes["github"]
	want := map[Result]uint64{ResultUnsigned: 2, ResultVerified: 1, ResultRefusedUnsigned: 1}
	for _, r := range laneResults {
		if github.Counts[r] != want[r] {
			t.Errorf("github %s counted %d, want %d", r, github.Counts[r], want[r])
		}
		if count, held := snapshot.Lanes["dispatch"].Counts[r]; !held || count != 0 {
			t.Errorf("dispatch %s: %d (held %t), want a series at 0", r, count, held)
		}
	}
	if !github.NewestUnsignedStoredAt.Equal(testCutover.Add(time.Minute)) {
		t.Errorf("newest unsigned store time %s, want %s", github.NewestUnsignedStoredAt, testCutover.Add(time.Minute))
	}
	if github.Keys != 1 || !github.SignedFrom.Equal(testCutover) {
		t.Errorf("github lane snapshot keys %d cutover %s", github.Keys, github.SignedFrom)
	}
	observedMu.Lock()
	if observed["github unsigned"] != 2 || observed["github verified"] != 1 || observed["github refused_unsigned"] != 1 || len(observed) != 3 {
		t.Errorf("observed %v", observed)
	}
	observedMu.Unlock()
	refusals := logtest.JSONLines(t, logs.Lines(RefusedLine))
	if len(refusals) != 1 {
		t.Fatalf("%d refusal lines, want 1:\n%s", len(refusals), logs.String())
	}
	line := refusals[0]
	if line["level"] != "ERROR" || line["lane"] != "github" || line["reader"] != "relay" || line["subject"] != githubSubject ||
		line["stream_seq"] != float64(4) || line["result"] != string(ResultRefusedUnsigned) || line["reason"] == "" {
		t.Fatalf("refusal line %v", line)
	}
}

func TestABadSignatureThatPassesIsLoggedAsAWarning(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	gate := NewGate(cutoverTrust(t), "durable", slog.New(slog.NewJSONHandler(&logs, nil)), GateOptions{Now: clockAt(testCutover.Add(-time.Minute))})
	msg := sealed(t, testSigner(t, "github-b"), GitHubEnvelope, githubSubject, nil, "{}", testCutover.Add(-time.Hour))
	got := gate.Judge(Message{Subject: msg.Subject, Header: msg.Header, Data: msg.Data, StoredAt: testCutover.Add(-time.Hour), StreamSeq: 7})
	if got.Result != ResultBadSignaturePassed || !got.Pass() || refusalCode(got.Err) != UnknownKey {
		t.Fatalf("judged %s, pass %t, %v; want %s passing with %s", got.Result, got.Pass(), got.Err, ResultBadSignaturePassed, UnknownKey)
	}
	lines := logtest.JSONLines(t, logs.String())
	if len(lines) != 1 || lines[0]["msg"] != PassedBadSignatureLine || lines[0]["level"] != "WARN" || lines[0]["stream_seq"] != float64(7) {
		t.Fatalf("log lines %v, want one WARN %q naming stream sequence 7 and no refusal", lines, PassedBadSignatureLine)
	}
}

func TestALaneWithNoCutoverNameIsInForceFromItsFirstMessage(t *testing.T) {
	t.Parallel()
	lane := Lane{Name: "always", Prefix: "github.delivery.", Purpose: GitHubDelivery, KeysName: "GITHUB_DELIVERY_KEYS"}
	unsigned := Message{Subject: deliverySubject, Header: nats.Header{}, Data: []byte("{}"), StoredAt: testCutover}
	if got := judge(lane, LaneTrust{}, unsigned, testCutover); got.Result != ResultRefusedUnsigned {
		t.Fatalf("an unsigned message on a lane with no cutover name: %s, want %s", got.Result, ResultRefusedUnsigned)
	}
	signer := testSigner(t, "github-a")
	msg := sealed(t, signer, GitHubDelivery, deliverySubject, nil, "{}", testCutover)
	signedMessage := Message{Subject: msg.Subject, Header: msg.Header, Data: msg.Data, StoredAt: testCutover}
	if got := judge(lane, LaneTrust{}, signedMessage, testCutover); got.Result != ResultRefusedBadSignature {
		t.Fatalf("a signed message on a lane with no cutover name and no key: %s, want %s", got.Result, ResultRefusedBadSignature)
	}
	if got := judge(lane, LaneTrust{Keys: signer.Keys()}, signedMessage, testCutover); got.Result != ResultVerified {
		t.Fatalf("a signed message on a lane with no cutover name: %s (%v), want %s", got.Result, got.Err, ResultVerified)
	}
}

func TestNoTrustCountsEveryLaneMessageAndSaysSoOnce(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	source := NoTrust(slog.New(slog.NewJSONHandler(&logs, nil)))
	if lines := logtest.JSONLines(t, logs.Lines(NoTrustLine)); len(lines) != 1 || lines[0]["level"] != "WARN" {
		t.Fatalf("no-trust lines %v, want one WARN", lines)
	}
	gate := NewGate(source, "relay", slog.New(&logtest.Recorder{}), GateOptions{Now: clockAt(testCutover)})
	msg := sealed(t, testSigner(t, "dispatch"), DispatchEvent, dispatchSubject, nil, "{}", testCutover)
	for _, c := range []struct {
		m    Message
		want Result
	}{
		{Message{Subject: githubSubject, Header: nats.Header{}, Data: []byte("{}"), StoredAt: testCutover}, ResultUnsigned},
		{Message{Subject: msg.Subject, Header: msg.Header, Data: msg.Data, StoredAt: testCutover}, ResultUnverifiable},
	} {
		if got := gate.Judge(c.m); got.Result != c.want || !got.Pass() {
			t.Errorf("%s with no trust: %s, pass %t; want %s passing", c.m.Subject, got.Result, got.Pass(), c.want)
		}
	}
}

func TestConcurrentJudgmentsAreEachCountedAndKeepTheNewestStoreTime(t *testing.T) {
	t.Parallel()
	gate := NewGate(cutoverTrust(t), "relay", slog.New(&logtest.Recorder{}), GateOptions{Now: clockAt(testCutover)})
	const writers, each = 8, 200
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for i := range each {
				stored := testCutover.Add(-time.Duration(w*each+i+1) * time.Millisecond)
				gate.Judge(Message{Subject: githubSubject, Header: nats.Header{}, Data: []byte("{}"), StoredAt: stored})
				gate.Snapshot()
			}
		})
	}
	wg.Wait()
	github := gate.Snapshot().Lanes["github"]
	if github.Counts[ResultUnsigned] != writers*each {
		t.Errorf("counted %d unsigned, want %d", github.Counts[ResultUnsigned], writers*each)
	}
	if want := testCutover.Add(-time.Millisecond); !github.NewestUnsignedStoredAt.Equal(want) {
		t.Errorf("newest unsigned store time %s, want %s", github.NewestUnsignedStoredAt, want)
	}
}

// A reader may hold a message it took off the wire before it judges it; the signed-age bound is the
// stream's, so it reads the time the reader received the message, not the time it judges it.
func TestAMessageHeldBeforeItIsJudgedIsJudgedAtItsReceipt(t *testing.T) {
	t.Parallel()
	received := testCutover.Add(StoreRetention + MaxStoreLag)
	gate := NewGate(cutoverTrust(t), "intake", slog.New(&logtest.Recorder{}), GateOptions{Now: clockAt(received.Add(time.Hour))})
	msg := sealed(t, testSigner(t, "github-a"), GitHubEnvelope, githubSubject, nil, "{}", testCutover)
	held := Message{Subject: msg.Subject, Header: msg.Header, Data: msg.Data, StoredAt: testCutover.Add(time.Second), ReceivedAt: received}
	if got := gate.Judge(held); got.Result != ResultVerified {
		t.Fatalf("a message received within the stream's bound and judged an hour later: %s (%v), want %s", got.Result, got.Err, ResultVerified)
	}
	held.ReceivedAt = time.Time{}
	if got := gate.Judge(held); got.Result != ResultRefusedReplay {
		t.Fatalf("the same message with no receipt time, judged an hour past the bound: %s, want %s", got.Result, ResultRefusedReplay)
	}
	core := Message{Subject: githubSubject, Header: nats.Header{}, Data: []byte("{}"), ReceivedAt: received}
	gate.Judge(core)
	if got := gate.Snapshot().Lanes["github"].NewestUnsignedStoredAt; !got.Equal(received) {
		t.Fatalf("an unsigned core message received at %s counts as stored at %s, want its receipt", received, got)
	}
}
