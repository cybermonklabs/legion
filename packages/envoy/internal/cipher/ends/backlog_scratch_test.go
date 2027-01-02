package ends_test

import (
	"testing"
	"time"
)

func TestScratchBacklogTakes(t *testing.T) {
	s := fixture(t)
	exec(t, s, `insert into nats_cuts (kind, record, cause) select 'path', number::text, 'a test' from generate_series(1, 300000) number`)
	for look := 1; ; look++ {
		start := time.Now()
		rows, err := s.Open(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("look %d: Open answers %d rows after %s", look, len(rows), time.Since(start).Round(time.Millisecond))
		if len(rows) == 300000 {
			start = time.Now()
			if err := s.Finish(t.Context(), numbers(rows)); err != nil {
				t.Fatal(err)
			}
			t.Logf("Finish of %d rows takes %s", len(rows), time.Since(start).Round(time.Millisecond))
			return
		}
	}
}
