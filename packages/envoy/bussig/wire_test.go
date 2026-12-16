package bussig

import (
	"log/slog"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// nats.go rewrites header values as it sends them, so a signature checked only on an in-memory
// message proves nothing about one a reader takes from the stream.
func TestEachVectorVerifiesAfterJetStreamStoresIt(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	js, err := testnats.Connect(t, url).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	var vectors vectorFile
	readVector(t, "vectors.json", &vectors, func(f vectorFile) int { return len(f.Cases) }, 8)
	for _, c := range vectors.Cases {
		// One stream a case: two cases share a message id, which one stream's duplicate check drops.
		if _, err := js.AddStream(&nats.StreamConfig{Name: "BUSSIG", Subjects: []string{"notifications.>", "github.>"}, Storage: nats.MemoryStorage}); err != nil {
			t.Fatalf("%s: add the stream: %v", c.Name, err)
		}
		header := nats.Header{}
		for name, values := range c.Headers {
			header[name] = slices.Clone(values)
		}
		ack, err := js.PublishMsg(&nats.Msg{Subject: c.Subject, Header: header, Data: decodeData(t, c.Name, c.DataBase64)})
		if err != nil {
			t.Fatalf("%s: publish: %v", c.Name, err)
		}
		stored, err := js.GetMsg("BUSSIG", ack.Sequence)
		if err != nil {
			t.Fatalf("%s: read back: %v", c.Name, err)
		}
		keys, err := ParseKeys(c.KeyID)
		if err != nil {
			t.Fatal(err)
		}
		var required []string
		for _, f := range c.Fields {
			required = append(required, f[0])
		}
		if _, err := Verify(keys, c.Purpose, stored.Subject, stored.Header, stored.Data, required...); err != nil {
			t.Errorf("%s: the stored copy: %v", c.Name, err)
		}
		if err := js.DeleteStream("BUSSIG"); err != nil {
			t.Fatalf("%s: delete the stream: %v", c.Name, err)
		}
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "BUSSIG", Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	signer := testSigner(t, "github-a")
	keys, err := ParseKeys(signer.KeyID())
	if err != nil {
		t.Fatal(err)
	}
	cutover := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	gate := NewGate(StaticTrust(newTrust(map[string]LaneTrust{"github": {Keys: keys, SignedFrom: cutover}})), "test", slog.New(&logtest.Recorder{}), GateOptions{})
	signed := &nats.Msg{Subject: githubSubject, Header: nats.Header{nats.MsgIdHdr: {"evt-9:" + githubSubject}}, Data: []byte(envelopeData("github", githubSubject))}
	if err := signer.Seal(GitHubEnvelope, signed, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	unsigned := &nats.Msg{Subject: githubSubject, Data: []byte(envelopeData("github", githubSubject))}
	for _, c := range []struct {
		msg  *nats.Msg
		want Result
	}{{signed, ResultVerified}, {unsigned, ResultRefusedUnsigned}} {
		ack, err := js.PublishMsg(c.msg)
		if err != nil {
			t.Fatal(err)
		}
		stored, err := js.GetMsg("BUSSIG", ack.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		got := gate.Judge(Message{Subject: stored.Subject, Header: stored.Header, Data: stored.Data, StoredAt: stored.Time, StreamSeq: stored.Sequence})
		if got.Result != c.want {
			t.Errorf("the stored message %d: %s (%v), want %s", stored.Sequence, got.Result, got.Err, c.want)
		}
	}
}
