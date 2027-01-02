package stores

import (
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
)

func recordsState(identity string, last uint64, keys ...string) string {
	subjects := make([]string, len(keys))
	for i, key := range keys {
		subjects[i] = fmt.Sprintf("%q:1", recordsSubject+key)
	}
	body := strings.Replace(recordInfo, `"last_seq":9`, fmt.Sprintf(`"last_seq":%d,"subjects":{%s}`, last, strings.Join(subjects, ",")), 1)
	return strings.Replace(body, `"records-a"`, `"`+identity+`"`, 1)
}

func TestAPassCountsOnlyWhereOneStoreGaveAllOfIt(t *testing.T) {
	const missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	stored := func(seq uint64) []string {
		return []string{strings.Replace(storedRecord(t, `{"v":1,"records_id":"records-a","log_id":"log-a"}`, seq), "session.ses_a", "list.ses_a", 1)}
	}
	for _, row := range []struct {
		name        string
		names       string
		list        []string
		after       string
		reconnected bool
		want        error
	}{
		{name: "one store", names: recordsState("records-a", 9), list: stored(9), after: recordInfo},
		{name: "a store that grows", names: recordsState("records-a", 11), list: stored(10), after: recordsState("records-a", 12)},
		{name: "a store that was made anew", names: recordsState("records-a", 9), list: stored(9), after: recordsState("records-b", 9), want: bus.ErrStreamIdentityChanged},
		{name: "a store that lost its end", names: recordsState("records-a", 9), list: stored(9), after: recordsState("records-a", 8), want: bus.ErrStreamWentBack},
		{name: "a record above the store's end", names: recordsState("records-a", 9), list: stored(12), after: recordInfo, want: bus.ErrStreamWentBack},
		{name: "names of another store", names: recordsState("records-b", 9), list: stored(9), after: recordInfo, want: bus.ErrStreamIdentityChanged},
		{name: "names of a server that is behind", names: recordsState("records-a", 8), list: stored(9), after: recordInfo, want: bus.ErrStreamWentBack},
		{name: "no record", names: recordsState("records-a", 9), list: []string{missing, recordsState("records-a", 9)}, after: recordInfo},
		{name: "no record on a server that is behind", names: recordsState("records-a", 9), list: []string{missing, recordsState("records-a", 8)}, after: recordInfo, want: bus.ErrStreamWentBack},
		{name: "a connection made again", names: recordsState("records-a", 9), list: stored(9), after: recordInfo, reconnected: true, want: ErrConnectionChanged},
	} {
		t.Run(row.name, func(t *testing.T) {
			answers := append([]string{recordInfo, row.names, row.names}, row.list...)
			s := recordStore(t, append(answers, row.after)...)
			pass, err := s.Begin(t.Context())
			require.NoError(t, err)
			if _, held, err := pass.ReadReplaced(t.Context(), "ses_a"); err != nil || len(held.Sessions) != 0 {
				t.Fatalf("the names that ses_a replaced: %+v, %v", held, err)
			}
			record, held, err := pass.ReadListCopy(t.Context(), "ses_a")
			if found := len(row.list) == 1; err != nil || found != (record.Value.Seq != 0) || found != (held.LogID == "log-a") {
				t.Fatalf("the record of ses_a: %+v, %+v, %v", record, held, err)
			}
			if row.reconnected {
				pass.connection.native++
			}
			require.ErrorIs(t, pass.End(t.Context()), row.want)
		})
	}
}

func TestAPassTakesNoNamesFromAFormerLeader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now, former := recordsState("records-a", 100), recordsState("records-a", 80)
		s := recordStore(t, now)
		_, err := s.recordsInfo(t.Context())
		require.NoError(t, err)
		for _, waited := range []time.Duration{0, 0, formerLeads - time.Second} {
			time.Sleep(waited)
			s.api.Requests.(*recordAnswers).answers = []string{former, former, former, now}
			pass, err := s.Begin(t.Context())
			if err == nil {
				_, held, _ := pass.ReadReplaced(t.Context(), "ses_a")
				t.Fatalf("a former leader's names count: ses_a replaced %v, and the pass ends with %v", held.Sessions, pass.End(t.Context()))
			}
			require.ErrorIs(t, err, bus.ErrStreamWentBack)
		}
		namesReplaced(t, s, now, recordsState("records-a", 100, "replaced.ses_a"), storedReplaced(t, 90), now)
	})
}

func TestAPassTakesAStoreThatStaysBehindItsHighestNumber(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lost := recordsState("records-a", 80)
		s := recordStore(t, recordsState("records-a", 100))
		_, err := s.recordsInfo(t.Context())
		require.NoError(t, err)
		for _, waited := range []time.Duration{0, formerLeads / 2, formerLeads / 2} {
			time.Sleep(waited)
			s.api.Requests.(*recordAnswers).answers = []string{lost}
			_, err = s.Begin(t.Context())
			require.ErrorIs(t, err, bus.ErrStreamWentBack)
		}
		namesReplaced(t, s, lost, recordsState("records-a", 80, "replaced.ses_a"), storedReplaced(t, 70), lost)
	})
}

func TestAPassAsksAgainWhereNobodyIsNamed(t *testing.T) {
	plain := recordsState("records-a", 9)
	namesReplaced(t, recordStore(t), plain, plain, recordsState("records-a", 9, "replaced.ses_a"), storedReplaced(t, 9), plain)
}

func storedReplaced(t *testing.T, seq uint64) string {
	t.Helper()
	body, err := EncodeReplaced(Replaced{Sessions: []ReplacedName{{Session: "ses_b", Since: 1}}})
	require.NoError(t, err)
	return strings.Replace(storedRecord(t, string(body), seq), "session.ses_a", "replaced.ses_a", 1)
}

func namesReplaced(t *testing.T, s *Store, answers ...string) {
	t.Helper()
	s.api.Requests.(*recordAnswers).answers = answers
	pass, err := s.Begin(t.Context())
	require.NoError(t, err)
	_, held, err := pass.ReadReplaced(t.Context(), "ses_a")
	require.NoError(t, err)
	require.Len(t, held.Sessions, 1)
	require.NoError(t, pass.End(t.Context()))
}
