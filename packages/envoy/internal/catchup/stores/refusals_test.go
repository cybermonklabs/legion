package stores

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestARefusalTakesOnlyAConfirmationOfTheLog(t *testing.T) {
	t.Parallel()
	const word, contextID = "0123456789abcdef0123456789abcdef", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for stream, want := range map[string]Outcome{bus.Stream: Stored, native.MailboxStream: Unknown} {
		t.Run(stream, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			conn := testnats.Connect(t, url)
			s := &Store{places: NewPlaces(), conns: oneSet(conn)}
			for _, prefix := range []string{native.DeadLetterPrefix, native.NoticePrefix} {
				testnats.RespondOn(t, conn, prefix+">", fmt.Sprintf(`{"stream":%q,"seq":12}`, stream))
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			for name, write := range map[string]func() (WriteOutcome, error){
				"record": func() (WriteOutcome, error) {
					return s.WriteRefusal(ctx, 5*time.Second, "ses_a", contextID, word, []byte(`{}`), false)
				},
				"notice": func() (WriteOutcome, error) {
					return s.WriteNotice(ctx, 5*time.Second, native.NoticePrefix+"PRJ.ses_sender", word, []byte(`{}`), false)
				},
			} {
				got, err := write()
				require.Equal(t, WriteOutcome{Attempt: want, Operation: want}, got, name)
				require.Equal(t, want == Unknown, kvpublish.IsOutage(err), "%s: %v", name, err)
			}
		})
	}
}
