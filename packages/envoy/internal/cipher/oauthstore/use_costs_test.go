package oauthstore_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestACostThatAnotherTransactionHoldsKeepsNoOtherFromItsConfirmation(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for _, number := range []int64{1, 2} {
		if err := s.RecordUseCost(t.Context(), oauthstore.UseAdmission{Number: number, Sealed: true, Project: true}, at); err != nil {
			t.Fatal(err)
		}
		if err := s.IssueUseCost(t.Context(), number, at); err != nil {
			t.Fatal(err)
		}
	}
	holder, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `select from oauth_use_costs where number=1 for update`); err != nil {
		t.Fatal(err)
	}
	confirming, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = confirming.Rollback(context.Background()) })
	if _, err := confirming.Exec(t.Context(), `set local lock_timeout='1s'`); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmUseCosts(oauthstore.WithTx(t.Context(), confirming), []int64{1, 2}, at.Add(time.Second)); err != nil {
		t.Fatalf("the confirmation of two costs, one of them held: %v", err)
	}
	if err := confirming.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into oauth_confirmed_uses(number) values (1),(2)`); err != nil {
		t.Fatal(err)
	}
	costs, err := s.MeasureUseCosts(t.Context(), at.Add(5*time.Second), 2*time.Second)
	if err != nil || len(costs) != 2 {
		t.Fatalf("the measured costs = %+v, %v; want both", costs, err)
	}
	for i, want := range []time.Duration{5 * time.Second, time.Second} {
		if costs[i].Latency == nil || *costs[i].Latency != want {
			t.Errorf("the use %d was confirmed after %v, want %s", i+1, costs[i].Latency, want)
		}
	}
}

func TestAMeasurementConfirmsAndDeletesOnePageOfCosts(t *testing.T) {
	t.Parallel()
	pool := poolWith(t, storetest.URL(t, storetest.SubqueryAgainForEachRow...), oneConnection)
	at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	execute(t, pool, `insert into oauth_use_costs (number, first_at, confirmed_at, sealed, person, service, project)
		select n, $1, case when n <= 700 then $1::timestamptz end, false, false, false, true from generate_series(1, 1400) n`, at)
	execute(t, pool, `insert into oauth_confirmed_uses (number) select generate_series(1, 1400)`)
	deleted := storetest.CountDeletes(t, pool, "oauth_use_costs")
	later := at.Add(time.Second)
	if _, err := oauthstore.New(pool).MeasureUseCosts(t.Context(), later, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if each, want := deleted(), []int{500}; !reflect.DeepEqual(each, want) {
		t.Errorf("of 1200 finished costs a measurement deleted %v, want %v", each, want)
	}
	var confirmed int
	if err := pool.QueryRow(t.Context(), `select count(*) from oauth_use_costs where confirmed_at = $1`, later).Scan(&confirmed); err != nil || confirmed != 500 {
		t.Errorf("of 700 costs whose confirmation was lost a measurement confirmed %d (%v), want 500", confirmed, err)
	}
}
