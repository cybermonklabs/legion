package signinlist

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/signinends/signinendstest"
)

func loginDatabase(t *testing.T) *logindb.Database {
	t.Helper()
	st := storetest.Open(t)
	var schema string
	if err := st.Pool.QueryRow(t.Context(), `select current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	return logindb.In(st, schema)
}

func TestTheListOpensFromItsSettingsAlone(t *testing.T) {
	t.Parallel()
	database, registry := loginDatabase(t), metrics.New()
	service := signinendstest.New("h1")
	list, err := Open(Settings{Client: service, Source: "example-signin", Database: database, Registry: registry})
	if err != nil {
		t.Fatal(err)
	}
	if list == nil {
		t.Fatal("no list is open, want the one of the source")
	}
	t.Cleanup(list.Close)
	database.PreparePools(t.Context())
	token := []Record{{Kind: "token", ID: "token-1"}}
	requireStanding := func(when string, holds func(Standing) bool) {
		t.Helper()
		testwait.Eventually(t, when, func() bool {
			standing, err := list.Standing(t.Context(), token)
			if err != nil {
				t.Fatal(err)
			}
			return holds(standing)
		})
	}
	requireStanding("the list to count as not read before it runs", func(s Standing) bool { return !s.Ended && s.Left <= 0 })

	ctx, stop := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { list.Run(ctx, func(context.Context) error { return nil }) })
	t.Cleanup(func() {
		stop()
		running.Wait()
	})
	requireStanding("the list to count", func(s Standing) bool { return !s.Ended && s.Left > 0 })
	service.End("token", "token-1")
	requireStanding("the end to be applied", func(s Standing) bool { return s.Ended })
}

func TestNothingOfTheListRunsWithoutASource(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	list, err := Open(Settings{Registry: registry})
	if list != nil || err != nil {
		t.Errorf("the list is %v (%v), want none", list, err)
	}
	list.Close()
	if text := string(registry.Text("broker_nats_signin_list_breaks_total")); strings.Contains(text, "broker_nats_signin_list") {
		t.Errorf("a program without a list shows its series:\n%s", text)
	}
}
