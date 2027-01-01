package writerhold

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testwait"
)

// onStandIn runs read on a connection to hub, on a synctest bubble's clock, and returns how long it
// took there.
func onStandIn(t *testing.T, hub standIn, read func(ctx context.Context, nc *nats.Conn)) time.Duration {
	t.Helper()
	var took time.Duration
	testwait.Bubble(t, func(t testing.TB) {
		nc, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(hub), nats.NoReconnect())
		require.NoError(t, err)
		defer nc.Close()
		start := time.Now()
		read(context.Background(), nc)
		took = time.Since(start)
	})
	return took
}

// namesPage is a whole STREAM.NAMES answer that lists names.
func namesPage(t *testing.T, names ...string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"total": len(names), "offset": 0, "limit": 1024, "streams": append([]string{}, names...)})
	require.NoError(t, err)
	return string(body)
}

// The hub's names decide which streams are absent, whatever one server answers a stream's info. A
// listed stream is absent only where the caller names it as one that a dead restore may have left,
// and only when no reply finds it.
func TestTheHubsNamesDecideWhichStreamsAreAbsent(t *testing.T) {
	bucket := kvStreamPrefix + bus.SessionConsumersBucket
	const bound = 25 * time.Second
	for _, row := range []struct {
		name   string
		names  []string
		first  string
		info   string
		dead   []string
		absent []string
		took   time.Duration
	}{
		{name: "not listed", info: streamNotFound, absent: []string{bucket}},
		{name: "not listed, though a server answers its info", info: ledInfo(t, bucket, "n1"), absent: []string{bucket}},
		{name: "listed, and a server answers not found", names: []string{bucket}, info: streamNotFound},
		{name: "listed after a dead restore, and no reply finds it", names: []string{bucket}, info: streamNotFound,
			dead: []string{bucket}, absent: []string{bucket}, took: streams.RequestWait},
		{name: "listed after a dead restore, and a reply finds it", names: []string{bucket}, info: ledInfo(t, bucket, "n1"),
			dead: []string{bucket}, took: streams.RequestWait},
		{name: "listed after a dead restore, and no reply comes", names: []string{bucket},
			dead: []string{bucket}, took: streams.RequestWait},
		{name: "the names' first read finds no responder", first: noResponders, info: streamNotFound,
			absent: []string{bucket}, took: restartPoll},
	} {
		t.Run(row.name, func(t *testing.T) {
			page := namesPage(t, row.names...)
			asked := 0
			var absent []string
			var err error
			took := onStandIn(t, func(subject string) string {
				if subject != natsserver.JSApiStreams {
					return row.info
				}
				if asked++; asked == 1 && row.first != "" {
					return row.first
				}
				return page
			}, func(ctx context.Context, nc *nats.Conn) {
				within, cancel := context.WithTimeout(ctx, bound)
				defer cancel()
				absent, err = AbsentStreams(within, nc, StepPostcheck, []string{bucket}, row.dead)
			})
			require.NoError(t, err)
			require.Equal(t, row.absent, absent)
			require.Equal(t, row.took, took, "how long the reading took")
		})
	}

	const cut = 5 * time.Second // before streams.RequestWait ends the second read
	for _, row := range []struct {
		name, first, answer, says string
		bound                     time.Duration
		ends                      func(took time.Duration) bool
	}{
		{"no read of the names is answered", "", "", natsserver.JSApiStreams, bound, func(took time.Duration) bool { return took == bound }},
		{"the bound cuts off the read after names that are not whole", `{"total":1,"offset":0,"limit":1024,"streams":[],"offline":{"KV_other":"unsupported"}}`, "",
			"answered offline", cut, func(took time.Duration) bool { return took == cut }},
		{"the hub refuses the read of the names", "", refuses + natsserver.JSApiStreams, natsserver.JSApiStreams, bound, func(took time.Duration) bool { return took < time.Second }},
	} {
		t.Run(row.name, func(t *testing.T) {
			var absent []string
			var err error
			asked := 0
			took := onStandIn(t, func(string) string {
				if asked++; asked == 1 && row.first != "" {
					return row.first
				}
				return row.answer
			}, func(ctx context.Context, nc *nats.Conn) {
				within, cancel := context.WithTimeout(ctx, row.bound)
				defer cancel()
				absent, err = AbsentStreams(within, nc, StepPostcheck, []string{bucket}, nil)
			})
			requireUnknown(t, err, StepPostcheck, bucket, row.says)
			require.Empty(t, absent)
			require.True(t, row.ends(took), "the reading took %s", took)
		})
	}
}

// Each stream that step 1 read as `stream not found` is confirmed under the held grant: a stream
// that the hub lists is UNKNOWN, except a dead restore's in the workflow that recovers from it, for
// which every reply to its info decides.
func TestAnAbsenceReadAtStep1IsConfirmedUnderTheHeldGrant(t *testing.T) {
	bucket := kvStreamPrefix + bus.SessionConsumersBucket
	for _, row := range []struct {
		name     string
		workflow holdrecord.Workflow
		listed   []string
		info     string
		unknown  bool
		took     time.Duration
	}{
		{"control: the hub does not list it", holdrecord.WorkflowCutover, nil, streamNotFound, false, 0},
		{"the hub lists it", holdrecord.WorkflowCutover, []string{bucket}, streamNotFound, true, 0},
		{"a dead restore's, which no reply finds", holdrecord.WorkflowSelectionRecovery, []string{bucket}, streamNotFound, false, repliesWindow},
		{"a dead restore's, which a reply finds", holdrecord.WorkflowSelectionRecovery, []string{bucket}, ledInfo(t, bucket, "n1"), true, repliesWindow},
	} {
		t.Run(row.name, func(t *testing.T) {
			page := namesPage(t, row.listed...)
			step1 := []StreamReading{{Name: bus.Stream, LastSeq: 1, Messages: 1}, {Name: bucket, Absent: true}}
			var listed []string
			var err error
			took := onStandIn(t, func(subject string) string {
				if subject == natsserver.JSApiStreams {
					return page
				}
				return row.info
			}, func(ctx context.Context, nc *nats.Conn) {
				listed, err = confirmAbsent(ctx, nc, StepCensus, repliesWindow, step1, MissingAccepted(row.workflow))
			})
			require.Equal(t, row.took, took, "the confirmation ended with %v", err)
			if row.unknown {
				requireUnknown(t, err, StepCensus, bucket, "run the command again")
				require.Equal(t, []string{bucket}, listed)
				return
			}
			require.NoError(t, err)
			require.Empty(t, listed)
		})
	}
}

// The postcheck reads a stream that the hub lists again while its info answers `stream not found`,
// and is UNKNOWN when it does so for the whole bound of the read. Only a stream that the names leave
// out is absent, which stops a command that did not state it. A listing right after a command made a
// stream can still lack it, so the names are read again to the same bound first.
func TestThePostcheckReadsAListedStreamAgainWhileItAnswersNotFound(t *testing.T) {
	sessions := kvStreamPrefix + bus.SessionBucket
	created := time.Date(2026, 11, 22, 4, 0, 0, 0, time.UTC)
	info := jetstream.StreamInfo{
		Config:  jetstream.StreamConfig{Name: sessions, Subjects: []string{"$KV." + bus.SessionBucket + ".>"}},
		Created: created,
		State:   jetstream.StreamState{LastSeq: 5, Msgs: 5},
	}
	body, err := json.Marshal(info)
	require.NoError(t, err)
	var step1 []StreamReading
	for _, name := range streamset.HoldStreams() {
		reading := StreamReading{Name: name, Absent: true}
		if name == sessions {
			reading = StreamReading{Name: sessions, Created: created, LastSeq: info.State.LastSeq, Messages: info.State.Msgs}
		}
		step1 = append(step1, reading)
	}
	for _, row := range []struct {
		name     string
		unlisted int
		silent   bool
		missed   int
		took     time.Duration
		check    func(t *testing.T, err error)
	}{
		{"the names list it from the second read on", 1, false, 0, restartPoll, func(t *testing.T, err error) { require.NoError(t, err) }},
		{"its info comes at the third read", 0, false, 2, 2 * restartPoll, func(t *testing.T, err error) { require.NoError(t, err) }},
		{"its info never comes", 0, false, 1 << 30, streamInfoWithin, func(t *testing.T, err error) {
			requireUnknown(t, err, StepPostcheck, sessions, "stream not found")
		}},
		{"the names leave it out once, then never answer", 1, true, 0, streamInfoWithin, func(t *testing.T, err error) {
			requireUnknown(t, err, StepPostcheck, sessions, "the hub does not have")
		}},
		{"control: the names never list it", 1 << 30, false, 1 << 30, streamInfoWithin, func(t *testing.T, err error) {
			requireRefusal(t, err, StepPostcheck, sessions, "is absent after the command")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			listings, reads := 0, 0
			var err error
			took := onStandIn(t, func(subject string) string {
				switch {
				case subject == natsserver.JSApiStreams:
					if listings++; listings <= row.unlisted {
						return namesPage(t)
					}
					if row.silent {
						return ""
					}
					return namesPage(t, sessions)
				case subject == natsserver.JSApiStreamList:
					return `{"total":1,"offset":0,"limit":256,"streams":[` + string(body) + `]}`
				case strings.HasPrefix(subject, fmt.Sprintf(natsserver.JSApiConsumerListT, "")):
					return `{"total":0,"offset":0,"limit":256,"consumers":[]}`
				case subject != fmt.Sprintf(natsserver.JSApiStreamInfoT, sessions):
					return streamNotFound
				}
				if reads++; reads <= row.missed {
					return streamNotFound
				}
				return string(body)
			}, func(ctx context.Context, nc *nats.Conn) { _, err = Postcheck(ctx, nc, step1, nil) })
			row.check(t, err)
			require.Equal(t, row.took, took, "the postcheck ended with %v", err)
		})
	}
}
