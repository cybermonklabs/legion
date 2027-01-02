package stores

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestAPassCountsOnlyWhereOneStoreGaveAllOfIt(t *testing.T) {
	info := func(identity string, last uint64, subjects string) string {
		body := strings.Replace(recordInfo, `"last_seq":9`, fmt.Sprintf(`"last_seq":%d,"subjects":{%s}`, last, subjects), 1)
		return strings.Replace(body, `"records-a"`, `"`+identity+`"`, 1)
	}
	for _, row := range []struct {
		name         string
		index, after string
		seq          uint64
		want         error
	}{
		{"one store", info("records-a", 9, ""), recordInfo, 9, nil},
		{"a store that grows", info("records-a", 11, ""), info("records-a", 12, ""), 10, nil},
		{"a store that was made anew", info("records-a", 9, ""), info("records-b", 9, ""), 9, bus.ErrStreamIdentityChanged},
		{"a store that lost its end", info("records-a", 9, ""), info("records-a", 8, ""), 9, bus.ErrStreamWentBack},
		{"a record above the store's end", info("records-a", 9, ""), recordInfo, 12, bus.ErrStreamWentBack},
		{"names of another store", info("records-b", 9, ""), recordInfo, 9, bus.ErrStreamIdentityChanged},
		{"names of a server that is behind", info("records-a", 8, ""), recordInfo, 9, bus.ErrStreamWentBack},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := recordStore(t, recordInfo, row.index, strings.Replace(storedRecord(t, `{"v":1,"records_id":"records-a","log_id":"log-a"}`, row.seq), "session.ses_a", "list.ses_a", 1), row.after)
			pass, err := s.Begin(t.Context())
			require.NoError(t, err)
			if _, held, err := pass.ReadReplaced(t.Context(), "ses_a"); err != nil || len(held.Sessions) != 0 {
				t.Fatalf("the names that ses_a replaced: %+v, %v", held, err)
			}
			record, held, err := pass.ReadListCopy(t.Context(), "ses_a")
			if err != nil || held.LogID != "log-a" || record.Value.Seq != row.seq {
				t.Fatalf("the record of ses_a: %+v, %+v, %v", record, held, err)
			}
			require.ErrorIs(t, pass.End(t.Context()), row.want)
		})
	}
}
