package sessionlist

import (
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testpool"
)

func readOnly(t *testing.T, s Store) Store {
	t.Helper()
	address, err := url.Parse(s.Pool.Config().ConnString())
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	query := address.Query()
	query.Set("default_transaction_read_only", "on")
	address.RawQuery = query.Encode()
	pool, err := testpool.NewPool(t.Context(), address.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return Store{Pool: pool, Schema: s.Schema, Looks: s.Looks}
}

func TestWouldHoldSaysWhatHoldDoes(t *testing.T) {
	t.Parallel()
	other := List{Access: "projects", Projects: []string{"OTHER"}, Identity: held.Identity}
	over := func(t *testing.T, s Store) { pass(t, s, time.Hour) }
	looked := func(t *testing.T, s Store) {
		turnedAway(t, s, other)
		finishedLook(t, s)
	}
	for name, row := range map[string]struct {
		state func(t *testing.T, s Store)
		asks  List
		keeps bool
	}{
		"no-list":                            {nil, held, false},
		"the-same":                           {func(*testing.T, Store) {}, held, true},
		"the-same-whose-time-is-over":        {over, held, true},
		"another":                            {func(*testing.T, Store) {}, other, false},
		"another-whose-time-is-over":         {over, other, false},
		"another-with-an-open-look":          {func(t *testing.T, s Store) { turnedAway(t, s, other) }, other, false},
		"another-with-a-finished-look":       {looked, other, false},
		"the-same-with-a-finished-look":      {looked, held, true},
		"another-with-a-look-that-lost-time": {func(t *testing.T, s Store) { looked(t, s); hold(t, s, held, 10*time.Minute) }, other, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fixture(t)
			s.Looks = true
			if row.state != nil {
				hold(t, s, held, 10*time.Minute)
				row.state(t, s)
			}
			rows := func() (rows string) {
				if err := s.Pool.QueryRow(t.Context(), `select concat_ws(' ', (select string_agg(l::text, ' ') from session_lists l),
					(select string_agg(l::text, ' ') from session_list_looks l))`).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			before := rows()
			id, differs, err := readOnly(t, s).WouldHold(t.Context(), session, row.asks, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if after := rows(); after != before {
				t.Fatalf("WouldHold changed the rows from %s to %s", before, after)
			}
			holds, differ, err := s.Hold(t.Context(), session, row.asks, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if !row.keeps {
				holds = ""
			}
			if id != holds || !reflect.DeepEqual(differs, differ) {
				t.Errorf("WouldHold = %q, %q, and Hold = %q, %q", id, differs, holds, differ)
			}
		})
	}
}
