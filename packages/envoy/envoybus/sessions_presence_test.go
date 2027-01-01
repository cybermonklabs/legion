//go:build unix

package envoybus_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

const presenceStreamName = "KV_" + native.PresenceBucket
const presenceInfoSubject = "$JS.API.STREAM.INFO." + presenceStreamName

func connectPresenceStandIn(t *testing.T, url string) *nats.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, url, "")
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func presencePage(subjects map[string]uint64, last uint64) []byte {
	body, _ := json.Marshal(map[string]any{
		"type": "io.nats.jetstream.api.v1.stream_info_response", "total": len(subjects), "offset": 0, "limit": max(1, len(subjects)),
		"config":  map[string]any{"name": presenceStreamName},
		"cluster": map[string]any{"leader": "example-server"}, "state": map[string]any{"subjects": subjects, "messages": len(subjects), "last_seq": last},
	})
	return body
}

func TestPresentReadsInGroupsAndNamesWhatIsAbsent(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "", nil, true)
	server := connectPresenceStandIn(t, url)
	client := connectSessions(t, url, "")
	var mu sync.Mutex
	var readIDs []string
	fail := atomic.Bool{}
	_, err := server.Subscribe(presenceInfoSubject, func(request *nats.Msg) {
		var body struct {
			Filter string `json:"subjects_filter"`
		}
		_ = json.Unmarshal(request.Data, &body)
		id := strings.TrimSuffix(strings.TrimPrefix(body.Filter, "$KV."+native.PresenceBucket+"."), ".*")
		mu.Lock()
		readIDs = append(readIDs, id)
		mu.Unlock()
		if fail.Load() && id == "ses_220" {
			_ = request.Respond([]byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":500,"err_code":10000,"description":"the second group failed"}}`))
			return
		}
		if id == "ses_absent" {
			_ = request.Respond(presencePage(nil, 0))
			return
		}
		key, _ := native.PresenceKeySubject(id, "process-1")
		_ = request.Respond(presencePage(map[string]uint64{key: 1}, 1))
	})
	require.NoError(t, err)
	_, err = server.Subscribe("$JS.API.STREAM.MSG.GET."+presenceStreamName, func(request *nats.Msg) {
		var body struct {
			Last string `json:"last_by_subj"`
		}
		_ = json.Unmarshal(request.Data, &body)
		answer, _ := json.Marshal(map[string]any{"type": "io.nats.jetstream.api.v1.stream_msg_get_response", "message": map[string]any{"subject": body.Last, "seq": 1, "data": []byte(`{}`), "time": time.Now().UTC()}})
		_ = request.Respond(answer)
	})
	require.NoError(t, err)
	require.NoError(t, server.Flush())
	ids := make([]string, 450)
	for i := range ids {
		ids[i] = fmt.Sprintf("ses_%03d", i)
	}
	ids = append(ids, "ses_absent", "fits.no*key")
	result, err := client.Present(testwait.Context(t), ids)
	require.NoError(t, err)
	require.Len(t, result, len(ids))
	for _, id := range ids[:450] {
		require.True(t, result[id].Present, id)
	}
	require.Equal(t, "ses_absent", result["ses_absent"].SessionID)
	require.False(t, result["ses_absent"].Present)
	require.Empty(t, result["ses_absent"].Entries)
	require.Equal(t, presence.SessionPresence{SessionID: "fits.no*key"}, result["fits.no*key"])
	mu.Lock()
	got := slices.Clone(readIDs)
	readIDs = nil
	mu.Unlock()
	require.Len(t, got, 451)
	require.NotContains(t, got, "fits.no*key")
	for _, id := range ids[:450] {
		require.Contains(t, got, id)
	}
	for start := 0; start < len(ids)-1; start += 200 {
		end := min(start+200, len(ids)-1)
		require.ElementsMatch(t, ids[start:end], got[start:end], "one group must finish before the next begins")
	}

	fail.Store(true)
	result, err = client.Present(testwait.Context(t), ids)
	var unavailable *envoybus.ErrUnavailable
	require.ErrorAs(t, err, &unavailable)
	require.ErrorContains(t, err, "the second group failed")
	require.Nil(t, result, "a failed group must not return the other groups")
	mu.Lock()
	defer mu.Unlock()
	for _, id := range readIDs {
		require.NotContains(t, ids[400:], id, "the third group must not run after the second failed")
	}
}

func TestAPresenceListThatLosesItsMiddleIsUnavailable(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "", nil, true)
	server := connectPresenceStandIn(t, url)
	client := connectSessions(t, url, "")
	keys := map[string]uint64{}
	for _, id := range []string{"ses_a", "ses_b", "ses_c"} {
		key, err := native.PresenceKeySubject(id, "process-1")
		require.NoError(t, err)
		keys[key] = 1
	}
	_, err := server.Subscribe(presenceInfoSubject, func(request *nats.Msg) { _ = request.Respond(presencePage(keys, 3)) })
	require.NoError(t, err)
	_, err = server.Subscribe("$JS.API.DIRECT.GET."+presenceStreamName, func(request *nats.Msg) {
		for _, sequence := range []int{1, 3} {
			_ = request.RespondMsg(&nats.Msg{Data: []byte(`{}`), Header: nats.Header{
				"Nats-Stream": {presenceStreamName}, "Nats-Subject": {fmt.Sprintf("$KV.%s.ses_%c.cHJvY2Vzcy0x", native.PresenceBucket, 'a'+sequence-1)},
				"Nats-Sequence": {fmt.Sprint(sequence)}, "Nats-Last-Sequence": {fmt.Sprint(sequence - 1)}, "Nats-Time-Stamp": {time.Now().UTC().Format(time.RFC3339Nano)},
			}})
		}
		_ = request.RespondMsg(&nats.Msg{Header: nats.Header{"Status": {"204"}, "Nats-Num-Pending": {"0"}, "Nats-Last-Sequence": {"3"}, "Nats-UpTo-Sequence": {"3"}}})
	})
	require.NoError(t, err)
	require.NoError(t, server.Flush())
	rows, err := client.EverySession(testwait.Context(t))
	var unavailable *envoybus.ErrUnavailable
	require.ErrorAs(t, err, &unavailable)
	require.ErrorContains(t, err, "lost messages")
	require.Nil(t, rows)
}

//nolint:paralleltest // Each call has to end before the held handshake's five-second timeout.
func TestPresenceReadsEndWhileTheConnectionHangsInItsHandshake(t *testing.T) {
	for _, operation := range []string{"Present", "EverySession"} {
		t.Run(operation, func(t *testing.T) {
			_, url := testnats.StartConfig(t, "", nil, true)
			service := connectPresenceStandIn(t, url)
			heard := make(chan struct{}, 1)
			_, err := service.Subscribe(presenceInfoSubject, func(*nats.Msg) { heard <- struct{}{} })
			require.NoError(t, err)
			require.NoError(t, service.Flush())
			hold := testnats.StartHandshakeHold(t, url)
			client := connectSessions(t, hold.URL(), "")
			t.Cleanup(hold.Release)
			require.NoError(t, client.AwaitReplies(testwait.Context(t)))
			ctx, end := context.WithCancel(testwait.Context(t))
			defer end()
			answered := make(chan error, 1)
			go func() {
				if operation == "Present" {
					_, err := client.Present(ctx, []string{"ses_a"})
					answered <- err
				} else {
					_, err := client.EverySession(ctx)
					answered <- err
				}
			}()
			testwait.Receive(t, "the presence read to begin", heard)
			testwait.Receive(t, "the reconnect to reach the held handshake", hold.Hold())
			end()
			guard := time.NewTimer(4 * time.Second)
			defer guard.Stop()
			select {
			case err := <-answered:
				var unavailable *envoybus.ErrUnavailable
				require.ErrorAs(t, err, &unavailable)
			case <-guard.C:
				t.Fatal("the presence read outlasted its context: it waited for nats.go's held connection lock")
			}
		})
	}
}
