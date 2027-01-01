package duties

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

func TestTheKeyOfTheDutyKeepsWhatThisBuildDoesNotKnow(t *testing.T) {
	now := stores.Compared{LogID: "log-b", RecordsID: "records-b", LogLast: 9}
	seen, err := naming(json.RawMessage(`{"log_id":"log-a","records_id":"records-a","log_last":7,"newer":[1]}`), now)
	require.NoError(t, err)
	require.JSONEq(t, `{"log_id":"log-b","records_id":"records-b","log_last":9,"newer":[1]}`, string(seen))
}

func TestListsGoInTheOrderOfTheLog(t *testing.T) {
	numbers := map[string]uint64{"ses_a": 30, "ses_c": 10, "ses_e": 20}
	got := inLogOrder(t.Context(), []string{"ses_a", "ses_b", "ses_c", "ses_d", "ses_e"}, func(session string) uint64 { return numbers[session] })
	require.Equal(t, []string{"ses_c", "ses_e", "ses_a", "ses_b", "ses_d"}, got)
}
