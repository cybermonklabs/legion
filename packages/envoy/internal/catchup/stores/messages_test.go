package stores

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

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
