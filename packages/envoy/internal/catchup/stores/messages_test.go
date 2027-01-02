package stores

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// listPublishTime is the publish time of a list write in these tests. A list write's publish time also covers its last
// read of the log before its entry goes out, so this one has room for that read when the read's first ask goes
// unanswered (infoWait) and its second ask answers (infoAgainWait).
const listPublishTime = 2 * (infoWait + infoAgainWait)

func TestAFirstListTakesOnlyAConfirmationOfTheLog(t *testing.T) {
	t.Parallel()
	const missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	info := string(snapshotInfo(bus.Stream, "current", 9))
	for stream, want := range map[string]Outcome{bus.Stream: Stored, native.MailboxStream: Unknown} {
		t.Run(stream, func(t *testing.T) {
			_, url := testnats.Start(t)
			s := recordStore(t, info, info, info, missing, info, info)
			conn := testnats.Connect(t, url, nats.ReconnectBufSize(-1))
			s.conns = oneSet(conn)
			testnats.RespondOn(t, conn, native.SessionListPrefix+"ses_a", fmt.Sprintf(`{"stream":%q,"seq":12}`, stream))
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			got, err := s.WriteList(ctx, 5*time.Second, "ses_a", "current", 0, recoveryListEntry(t), false)
			require.NoError(t, err)
			require.Equal(t, WriteOutcome{Attempt: want, Operation: want}, got.WriteOutcome)
		})
	}
}

// scriptedLog answers a list write's reads of the log: each read of the newest list at once with value, and each
// STREAM.INFO with info, after the wait that waits gives for it by its order. A negative wait leaves that ask unanswered,
// and an ask past the end of waits is answered at once.
type scriptedLog struct {
	info, value string
	waits       []time.Duration

	mu    sync.Mutex
	infos int
}

func (l *scriptedLog) RequestWithContext(ctx context.Context, subject string, _ []byte) (*nats.Msg, error) {
	if !strings.Contains(subject, infoRequest) {
		return &nats.Msg{Data: []byte(l.value)}, nil
	}
	l.mu.Lock()
	ask := l.infos
	l.infos++
	l.mu.Unlock()
	if ask < len(l.waits) {
		var answered <-chan time.Time
		if l.waits[ask] >= 0 {
			answered = time.After(l.waits[ask])
		}
		select {
		case <-answered:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &nats.Msg{Data: bustest.NamedInfo(subject, []byte(l.info))}, nil
}

// A list write's publish time also covers its last read of the log before its entry goes out. When that read takes
// longer, the write sends nothing and says Unknown: 100 ms has no room for a read that answers late. listPublishTime has
// room for such a read and for one whose first ask goes unanswered.
func TestAListWritesPublishTimeAlsoCoversItsLastReadOfTheLog(t *testing.T) {
	t.Parallel()
	const late, unanswered = 500 * time.Millisecond, -1
	stored, unknown := WriteOutcome{Attempt: Stored, Operation: Stored}, WriteOutcome{Attempt: Unknown, Operation: Unknown}
	for _, row := range []struct {
		name     string
		waits    []time.Duration
		publish  time.Duration
		sent     int
		want     WriteOutcome
		revision uint64
	}{
		{name: "100 ms and a late read", waits: []time.Duration{0, late}, publish: 100 * time.Millisecond, want: unknown, revision: 7},
		{name: "listPublishTime and a late read", waits: []time.Duration{0, late}, publish: listPublishTime, sent: 1, want: stored, revision: 10},
		{name: "listPublishTime and an unanswered first ask", waits: []time.Duration{0, unanswered}, publish: listPublishTime, sent: 1, want: stored, revision: 10},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				log := &scriptedLog{info: string(snapshotInfo(bus.Stream, "current", 9)), value: string(snapshotValue(native.SessionListPrefix+"ses_a", 7)), waits: row.waits}
				api := bus.JetStreamAPI{Requests: log}
				s := &Store{places: NewPlaces(), api: api, infoAPI: api}
				server := testnats.NewPipeServer(func(string) (string, bool) { return fmt.Sprintf(`{"stream":%q,"seq":10}`, bus.Stream), true })
				conn, err := nats.Connect(nats.DefaultURL, nats.NoReconnect(), nats.InProcessServer(server))
				require.NoError(t, err)
				defer conn.Close()
				s.conns = oneSet(conn)
				entry := recoveryListEntry(t)
				entry.Before, entry.WriteBefore = 7, "22222222222222222222222222222222"
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				got, err := s.WriteList(ctx, row.publish, "ses_a", "current", 7, entry, false)
				require.NoError(t, err)
				// The count waits out each timer of the write, so it also holds a send that comes after the write answered.
				time.Sleep(time.Minute)
				sent := 0
				for _, line := range server.Sent() {
					if line == "HPUB "+native.SessionListPrefix+"ses_a" {
						sent++
					}
				}
				require.Equal(t, row.sent, sent)
				require.Equal(t, row.want, got.WriteOutcome)
				require.Equal(t, row.revision, got.Revision)
			})
		})
	}
}
