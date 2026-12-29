//go:build natslive

package stores

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
)

func sizedRecord(t *testing.T, body []byte, size int) []byte {
	t.Helper()
	const field = `,"future":"`
	const end = `"}`
	start := string(body[:len(body)-1]) + field
	padding := size - len(start) - len(end)
	require.GreaterOrEqual(t, padding, 0)
	return []byte(start + strings.Repeat("a", padding) + end)
}

func TestTheLargestRecordsFitAndOversizedRecordsAreNeverSent(t *testing.T) {
	cluster, _, js := recordsCluster(t)
	store := connectedStore(t, cluster.URL())
	const last = uint64(9_007_199_254_740_991)
	list := sizedRecord(t, []byte(`{"context_id":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","scope":{},"topics":[],"list_id":"l","rests_on":null,"first_write":"44444444444444444444444444444444","taken_off":{},"left_out":0,"sign_in":false,"came_back":{"after":9007199254740991,"projects":["PROJECT001","PROJECT002","PROJECT003","PROJECT004","PROJECT005","PROJECT006","PROJECT007","PROJECT008","PROJECT009","PROJECT010","PROJECT011","PROJECT012","PROJECT013","PROJECT014","PROJECT015","PROJECT016"],"others":true}}`), 81_920)
	handover := sizedRecord(t, []byte(`{"context_id":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","scope":{},"list_id":"l","rests_on":null,"first_write":"55555555555555555555555555555555","taken_off":{},"left_out":0,"sign_in":false,"handover":{"to":"ses_b","since":1798525300000,"of_list":9007199254740991,"of_write":"44444444444444444444444444444444","own_end":false}}`), 81_920)
	value := ListCopy{
		RecordsID: "records-a", LogID: "log-a",
		Newest:      &FinishedList{Seq: last, FirstSeq: last, Write: strings.Repeat("1", 32), Count: 17, List: list},
		Before:      &FinishedList{Seq: last - 1, FirstSeq: last - 1, Write: strings.Repeat("2", 32), Count: 16, List: list},
		Writing:     &WritingList{LogID: strings.Repeat("l", 100), Write: strings.Repeat("3", 32), Count: 18, After: last, WriteBefore: strings.Repeat("1", 32), Why: "lost", Above: last, Noted: true, Since: 1798525300000, List: handover},
		WholeWanted: &WholeWanted{Above: last, Every: true, Since: 1798525300000},
	}
	listBody, err := EncodeListCopy(value)
	require.NoError(t, err)
	for _, row := range []struct {
		key   string
		size  int
		body  []byte
		check func([]byte) error
	}{
		{
			key: "list.ses_a", size: 258_048, body: listBody,
			check: func(body []byte) error { _, err := DecodeListCopy(body); return err },
		},
		{
			key: "session.ses_a", size: 344_064,
			body:  []byte(`{"v":1,"mailbox_id":"mail-a","log_id":"log-a","records_id":"records-a","fanout_id":"fanout-a","place":{"seq":0,"log_seq":0}}`),
			check: func(body []byte) error { _, err := DecodeSession(body); return err },
		},
		{
			key: "replaced.ses_a", size: 300_000,
			body:  []byte(`{"v":1,"sessions":[],"left_out":0}`),
			check: func(body []byte) error { _, err := DecodeReplaced(body); return err },
		},
	} {
		t.Run(row.key, func(t *testing.T) {
			body := sizedRecord(t, row.body, row.size)
			require.NoError(t, row.check(body))
			at, err := store.ReadRecord(testnats.Context(t), row.key)
			require.NoError(t, err)
			written, err := store.WriteRecord(testnats.Context(t), time.Second, at, body, false)
			require.NoError(t, err)
			require.Equal(t, Stored, written.Operation)
			current, err := store.ReadRecord(testnats.Context(t), row.key)
			require.NoError(t, err)
			require.Equal(t, body, current.Value.Data)
			require.NoError(t, row.check(current.Value.Data))
			stored, err := js.GetMsg(recordsStream, current.Value.Seq)
			require.NoError(t, err)
			require.Equal(t, body, stored.Data)
			require.Equal(t, "0", stored.Header.Get("Nats-Expected-Last-Subject-Sequence"))
			before, err := js.StreamInfo(recordsStream)
			require.NoError(t, err)
			_, err = store.WriteRecord(testnats.Context(t), time.Second, current, append(body, ' '), false)
			require.Error(t, err)
			after, err := js.StreamInfo(recordsStream)
			require.NoError(t, err)
			require.Equal(t, before.State.LastSeq, after.State.LastSeq)
			last, err := js.GetLastMsg(recordsStream, recordsSubject+row.key)
			require.NoError(t, err)
			require.Equal(t, body, last.Data)
		})
	}
}
