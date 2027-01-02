package testnats

import (
	"bytes"
	"encoding/json"
	"math"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

// StartingMember stands between a client and its server and answers the client's questions about one stream
// that a test names as a member of the stream's three copies does before its Raft node runs: it names itself
// as the leader, gives no time since when, and holds nothing. Every other answer is the server's own.
type StartingMember struct {
	relay   *UnansweredRelay
	answers atomic.Pointer[func(ofSubjects bool) bool]
}

// StartStartingMember starts the member before target for the questions about stream.
func StartStartingMember(t testing.TB, target, stream string) *StartingMember {
	t.Helper()
	const asked = "test.starting-member"
	m := &StartingMember{relay: StartUnansweredRelayOn(t, target, "$JS.API.STREAM.INFO."+stream)}
	conn, ctx := Connect(t, target), Context(t)
	t.Cleanup(conn.Close)
	if _, err := conn.Subscribe(asked, func(request *natsgo.Msg) {
		answer, err := conn.RequestWithContext(ctx, m.relay.Subject(), request.Data)
		if err != nil {
			return
		}
		data := answer.Data
		if answers := m.answers.Load(); answers != nil && (*answers)(bytes.Contains(request.Data, []byte(`"subjects_filter"`))) {
			if data, err = startingMembersAnswer(data); err != nil {
				t.Errorf("answer for %s as a starting member: %v", stream, err)
				return
			}
		}
		_ = request.Respond(data)
	}); err != nil {
		t.Fatalf("subscribe the starting member of %s: %v", stream, err)
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the starting member of %s: %v", stream, err)
	}
	m.relay.Misdirect(0, math.MaxInt, asked)
	return m
}

func (m *StartingMember) URL() string { return m.relay.URL() }

// Answers has the member answer each question that where chooses, by whether it asks for the stream's
// subjects, until the next call. A nil where leaves every question to the server.
func (m *StartingMember) Answers(where func(ofSubjects bool) bool) {
	if where == nil {
		m.answers.Store(nil)
		return
	}
	m.answers.Store(&where)
}

func startingMembersAnswer(leaders []byte) ([]byte, error) {
	var answer struct {
		Type    string          `json:"type"`
		Created json.RawMessage `json:"created"`
		Config  map[string]any  `json:"config"`
	}
	if err := json.Unmarshal(leaders, &answer); err != nil {
		return nil, err
	}
	answer.Config["num_replicas"] = 3
	return json.Marshal(map[string]any{
		"type": answer.Type, "created": answer.Created, "config": answer.Config, "total": 0,
		"state":   map[string]any{"messages": 0, "bytes": 0, "first_seq": 0, "last_seq": 0, "consumer_count": 0},
		"cluster": map[string]any{"name": "hub", "leader": "starting"},
	})
}
