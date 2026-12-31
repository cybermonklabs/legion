package streams_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// pagedAPI is a server with no JetStream whose JetStream API the test answers: each list subject
// pages names at the offset asked, one page at each offset (pages), every STREAM.LIST entry is the
// notification stream's info, and every other request is answered success and recorded (asked), so
// a row can tell whether a command wrote anything.
type pagedAPI struct {
	url   string
	mu    sync.Mutex
	asked []string
}

// page is one page of a JetStream list answer: the entries named, and the total and offset it
// says.
type page struct {
	total, offset int
	names         []string
}

// connectPlain connects to url with no credential and closes the connection when t ends. It waits
// for no JetStream, as testnats.Connect does: the paged API's server has none, and the test answers
// its JetStream API itself.
func connectPlain(t *testing.T, url string) *natsgo.Conn {
	t.Helper()
	conn, err := natsgo.Connect(url, natsgo.NoReconnect())
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func startPagedAPI(t *testing.T, pages map[string]map[int]page) *pagedAPI {
	t.Helper()
	_, url := testnats.StartConfig(t, "", nil, true)
	api := &pagedAPI{url: url}
	responder := connectPlain(t, url)
	_, err := responder.Subscribe("$JS.API.>", func(msg *natsgo.Msg) {
		var request struct {
			Offset int `json:"offset"`
		}
		_ = json.Unmarshal(msg.Data, &request)
		answer := map[string]any{"success": true}
		if byOffset, listed := pages[msg.Subject]; listed {
			p := byOffset[request.Offset]
			answer = map[string]any{"total": p.total, "offset": p.offset, "limit": 2}
			switch {
			case strings.HasPrefix(msg.Subject, "$JS.API.CONSUMER.LIST."):
				consumers := []natsgo.ConsumerInfo{}
				for _, name := range p.names {
					consumers = append(consumers, natsgo.ConsumerInfo{Stream: bus.Stream, Name: name, Config: natsgo.ConsumerConfig{Durable: name, AckPolicy: natsgo.AckExplicitPolicy}})
				}
				answer["consumers"] = consumers
			case msg.Subject == "$JS.API.STREAM.LIST":
				infos := []natsgo.StreamInfo{}
				for _, name := range p.names {
					infos = append(infos, natsgo.StreamInfo{Config: natsgo.StreamConfig{Name: name, Subjects: bus.StreamSubjects(), Storage: natsgo.FileStorage}})
				}
				answer["streams"] = infos
			default:
				answer["streams"] = p.names
			}
		} else {
			api.mu.Lock()
			api.asked = append(api.asked, msg.Subject)
			api.mu.Unlock()
		}
		raw, err := json.Marshal(answer)
		if err == nil {
			_ = msg.Respond(raw)
		}
	})
	require.NoError(t, err)
	require.NoError(t, responder.Flush())
	return api
}

// writes are the requests the command sent that were no list: a delete, an update, an info.
func (a *pagedAPI) writes() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var writes []string
	for _, subject := range a.asked {
		if !strings.HasPrefix(subject, "$JS.API.STREAM.INFO.") {
			writes = append(writes, subject)
		}
	}
	return writes
}

// pagedCensus is a census's input with nothing beside the hub to read: held, its one family
// converted, the barrier taken, a meta barrier that answers one meta leader, and no recorded
// consumer or fresh name.
func pagedCensus() streams.CensusInput {
	return streams.CensusInput{
		Phase:    phase(natsgrant.OperatorPhaseHeld),
		Families: []string{"session"},
		Cutovers: func(context.Context) (map[string]string, error) {
			return map[string]string{"session": streams.CutoverDone}, nil
		},
		HeldSince:                time.Now(),
		Barrier:                  func(context.Context, string) error { return nil },
		MetaBarrier:              oneMetaLeader,
		Consumers:                streams.DeclaredConsumers(streams.ConsumerSet{ListenerMachineIDs: []string{"hub"}}),
		RecordedSessionConsumers: func(context.Context) ([]streams.ConsumerShape, error) { return nil, nil },
		RecordedFreshNames: func(context.Context) (map[string][]string, map[string]string, error) {
			return nil, nil, nil
		},
	}
}

// A listing whose pages do not add up to one list is UNKNOWN, by the rules the census and the
// writer hold's census both list by (ListStreams, ListConsumers), and the command writes nothing:
// a consumer deleted between two pages of CONSUMER.LIST shifts the offsets, so the second page
// skips one consumer and answers a smaller total that the consumers listed still match; a page
// that repeats an entry of the one before it answers a total the repeat makes up; and STREAM.NAMES
// repeating a name makes check report a stream it never listed as missing. Control: the offsets
// asked at len(seen) with only the last total compared, which took each of these lists as
// complete, and reported the consumers the census found.
func TestAListingThatShiftsBetweenPagesIsUnknown(t *testing.T) {
	notifications := map[int]page{0: {total: 1, names: []string{bus.Stream}}}
	for name, consumers := range map[string]map[int]page{
		"a total that changes between pages": {
			0: {total: 3, names: []string{"plant-a", "plant-b"}},
			2: {total: 2, offset: 2},
		},
		"an entry listed twice": {
			0: {total: 3, names: []string{"plant-a", "plant-b"}},
			2: {total: 3, offset: 2, names: []string{"plant-b"}},
		},
	} {
		t.Run("census, "+name, func(t *testing.T) {
			api := startPagedAPI(t, map[string]map[int]page{
				"$JS.API.STREAM.LIST":                 notifications,
				"$JS.API.STREAM.NAMES":                notifications,
				"$JS.API.CONSUMER.LIST." + bus.Stream: consumers,
			})
			conn := connectPlain(t, api.url)
			report, err := streams.Census(t.Context(), conn, pagedCensus())
			require.NoError(t, err)
			require.Equal(t, 2, report.ExitCode(), "%v", report.Lines())
			require.Empty(t, report.Left, "an UNKNOWN census reported part of its listing")
			require.Empty(t, api.writes(), "an UNKNOWN census sent a write")
		})
	}
	t.Run("check, a stream name listed twice", func(t *testing.T) {
		api := startPagedAPI(t, map[string]map[int]page{
			"$JS.API.STREAM.NAMES": {
				0: {total: 3, names: []string{bus.Stream, "KV_" + bus.InterestBucket}},
				2: {total: 3, offset: 2, names: []string{"KV_" + bus.InterestBucket}},
			},
		})
		conn := connectPlain(t, api.url)
		report := streams.Check(t.Context(), conn, streamset.Settings{})
		require.Equal(t, 2, report.ExitCode(), "%v", report.Lines())
		require.NotEmpty(t, report.Unknown)
	})
}
