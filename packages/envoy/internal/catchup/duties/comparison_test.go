package duties

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheKeyOfTheDutyKeepsWhatThisBuildDoesNotKnow(t *testing.T) {
	now := stores.Compared{LogID: "log-b", RecordsID: "records-b", LogLast: 9}
	seen, err := naming(json.RawMessage(`{"log_id":"log-a","records_id":"records-a","log_last":7,"newer":[1]}`), now)
	require.NoError(t, err)
	require.JSONEq(t, `{"log_id":"log-b","records_id":"records-b","log_last":9,"newer":[1]}`, string(seen))
}

func TestListsGoInTheOrderOfTheLog(t *testing.T) {
	numbers := map[string]uint64{"ses_a": 30, "ses_c": 10, "ses_e": 20}
	got := inLogOrder(t.Context(), clocktest.New(time.Now()), []string{"ses_a", "ses_b", "ses_c", "ses_d", "ses_e"}, func(_ context.Context, session string) uint64 { return numbers[session] })
	require.Equal(t, []string{"ses_c", "ses_e", "ses_a", "ses_b", "ses_d"}, got)
}

func TestSortingEndsWithTheNumbersThatItHas(t *testing.T) {
	numbers := map[string]uint64{"ses_00": 30, "ses_01": 10}
	sessions := make([]string, atOnce+4)
	for i := range sessions {
		sessions[i] = fmt.Sprintf("ses_%02d", i)
	}
	c := clocktest.New(time.Now())
	unanswered, sorted := make(chan string, len(sessions)), make(chan []string, 1)
	go func() {
		sorted <- inLogOrder(t.Context(), c, sessions, func(ctx context.Context, session string) uint64 {
			if number, answered := numbers[session]; answered {
				return number
			}
			unanswered <- session
			<-ctx.Done()
			return 0
		})
	}()
	for range atOnce {
		testwait.Receive(t, "a read that gets no answer", unanswered)
	}
	c.Advance(30*time.Second - time.Nanosecond)
	require.Empty(t, sorted, "the sorting gave up too early")
	c.Advance(time.Nanosecond)
	got := testwait.Receive(t, "the sorting to end without the other numbers", sorted)
	require.Equal(t, append([]string{"ses_01", "ses_00"}, sessions[2:]...), got)
}
