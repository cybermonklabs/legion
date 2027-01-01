package stores

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func TestAFirstWriteOverAListedRecordIsRefused(t *testing.T) {
	const missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	const standing = `{"v":1,"place":{"seq":7,"log_seq":9}}`
	for _, row := range []struct {
		name      string
		stands    string
		prior     bool
		want      error
		operation Outcome
	}{
		{"it_stands_there", storedRecord(t, standing, 9), false, nil, NotStored},
		{"it_stands_there_after_an_unanswered_try", storedRecord(t, standing, 9), true, nil, Unknown},
		{"the_leader_cannot_return_it", missing, false, bus.ErrUnreadableSubject, Unknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			listed := strings.Replace(recordInfo, `"last_seq":9`, `"last_seq":9,"subjects":{"`+recordsSubject+`session.ses_a":1}`, 1)
			api := bus.JetStreamAPI{Requests: answersBySubject(func(subject string) string {
				if strings.Contains(subject, ".STREAM.MSG.GET.") {
					return row.stands
				}
				return listed
			})}
			s := &Store{places: NewPlaces(), api: api, infoAPI: api}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			var sent []uint64
			got, err := s.changeRecord(ctx, time.Millisecond, Record{Key: "session.ses_a", StoreID: "records-a"}, []byte(`{"v":1}`), false, row.prior, func(_ context.Context, revision uint64) (uint64, error) {
				sent = append(sent, revision)
				return 10, nil
			})
			require.Empty(t, sent)
			require.ErrorIs(t, err, row.want)
			require.Equal(t, row.operation, got.Operation)
			if row.want != nil {
				return
			}
			require.Equal(t, NotStored, got.Attempt)
			require.ErrorIs(t, got.WriteError, bus.ErrSubjectExists)
			require.Equal(t, standing, string(got.Current.Value.Data))
			require.Equal(t, uint64(9), got.Revision)
		})
	}
}
