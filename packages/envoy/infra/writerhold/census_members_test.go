package writerhold

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// With a stream's group leaderless, every member that knows the group answers STREAM.INFO itself
// (nats-server jetstream_api.go:2100-2134): a member with the stream answers it, and one without a
// local copy answers 10059 (2165-2178). So the census accepts a declared-absent name that
// STREAM.LIST answers missing only when no reply within the request's window finds the stream: a
// member that holds it (42 messages, a source) answering after one that does not makes the census
// UNKNOWN, whichever answers first. The second member answers a request only once the first has
// answered it and flushed, so the server has the first answer queued for the census before the
// second comes, and the census reads them in that order. A dead restore's leftover has no stream on
// any member, so every member answers 10059, and the census passes. Control: a census that takes
// the first reply, which passes with the holding member second.
func TestTheCensusAcceptsAMissingNameOnlyWhenNoMemberFindsIt(t *testing.T) {
	leftover := kvStreamPrefix + bus.SessionConsumersBucket
	sessions := kvStreamPrefix + bus.SessionBucket
	notFound, err := json.Marshal(map[string]any{"error": map[string]any{"code": 404, "err_code": jetstream.JSErrCodeStreamNotFound, "description": "stream not found"}})
	require.NoError(t, err)
	found, err := json.Marshal(jetstream.StreamInfo{Config: jetstream.StreamConfig{Name: leftover, Sources: []*jetstream.StreamSource{{Name: "ELSEWHERE"}}},
		State: jetstream.StreamState{Msgs: 42, LastSeq: 42}})
	require.NoError(t, err)
	for _, row := range []struct {
		name    string
		answers [][]byte // the members' answers, in the order they answer
		passes  bool
	}{
		{"control: no member has the stream", [][]byte{notFound, notFound}, true},
		{"a member without the stream answers first", [][]byte{notFound, found}, false},
		{"the member with the stream answers first", [][]byte{found, notFound}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			_, url := testnats.StartConfig(t, "", nil, true)
			lists := newListResponder(t, url)
			lists.mu.Lock()
			lists.streams = []jetstream.StreamInfo{
				{Config: jetstream.StreamConfig{Name: leftover, Subjects: []string{"$KV." + bus.SessionConsumersBucket + ".>"}}},
				{Config: jetstream.StreamConfig{Name: sessions, Subjects: []string{"$KV." + bus.SessionBucket + ".>"}}},
			}
			lists.mu.Unlock()
			lists.set(func(subject string, _ int, page map[string]any) {
				if subject != natsserver.JSApiStreamList {
					return
				}
				kept := []any{}
				for _, entry := range page["streams"].([]any) {
					if entry.(jetstream.StreamInfo).Config.Name == leftover {
						page["missing"] = []string{leftover}
						continue
					}
					kept = append(kept, entry)
				}
				page["streams"] = kept
			})
			// answeredBy is closed once member i has answered the request whose reply subject is
			// reply and its flush has returned: the server then holds that answer for the census.
			var mu sync.Mutex
			answered := map[string][]chan struct{}{}
			answeredBy := func(reply string, i int) chan struct{} {
				mu.Lock()
				defer mu.Unlock()
				if answered[reply] == nil {
					answered[reply] = make([]chan struct{}, len(row.answers))
					for j := range answered[reply] {
						answered[reply][j] = make(chan struct{})
					}
				}
				return answered[reply][i]
			}
			for i, answer := range row.answers {
				conn, err := testnats.ConnectSeed(t, url, "")
				require.NoError(t, err)
				t.Cleanup(conn.Close)
				_, err = conn.Subscribe(strings.Replace(natsserver.JSApiStreamInfoT, "%s", "*", 1), func(msg *nats.Msg) {
					if i > 0 {
						select {
						case <-answeredBy(msg.Reply, i-1):
						case <-ctx.Done():
							return
						}
					}
					_ = msg.Respond(answer)
					_ = conn.Flush()
					close(answeredBy(msg.Reply, i))
				})
				require.NoError(t, err)
				require.NoError(t, conn.Flush())
			}
			census, err := testnats.ConnectSeed(t, url, "", nats.CustomInboxPrefix(natsgrant.OperatorInbox))
			require.NoError(t, err)
			t.Cleanup(census.Close)

			listing, err := takeCensus(ctx, census, StepCensus, repliesWindow, []string{sessions}, MissingAccepted(holdrecord.WorkflowSelectionRecovery))
			if row.passes {
				require.NoError(t, err, "the census with every member answering not found")
				require.Len(t, listing.Streams, 1)
				return
			}
			requireUnknown(t, err, StepCensus, leftover, "present")
		})
	}
}
