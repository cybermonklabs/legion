// packages/envoy/internal/cipher/requests/event_subscriptions_test.go
//
// The rows about the record of a GitHub Event Streams subscription the airlock proxy carried the
// create of (Machine.RecordEventSubscription, Machine.EventSubscriptionOf): which secret, slot and
// installation made it, so a later call by its id goes under the same installation, on whichever
// broker pod it reaches.
package requests_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// TestAnEventSubscriptionRecordIsSharedByEveryPod: a subscription one broker pod records is read
// by another pod of the same database, whole, and an id no pod recorded is answered as no record,
// not an error. The named revert: hold the records in the pod's memory, and the second pod reads
// none.
func TestAnEventSubscriptionRecordIsSharedByEveryPod(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	start := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	first := &requests.Machine{Store: st, Clock: clocktest.New(start)}
	second := &requests.Machine{Store: st, Clock: clocktest.New(start)}
	made := requests.EventSubscription{
		ID: "es_42", Secret: "GITHUB_APP_TEST", Slot: requests.GitHubSlot("beta"),
		Account: "beta", Repository: "beta/b", Installation: 7002, ExpiresAt: start.Add(24 * time.Hour),
	}
	if err := first.RecordEventSubscription(t.Context(), made); err != nil {
		t.Fatalf("the first pod's record: %v", err)
	}
	read, found, err := second.EventSubscriptionOf(t.Context(), "es_42")
	if err != nil || !found {
		t.Fatalf("the second pod read es_42 as %+v, %t, %v; want the record the first pod wrote", read, found, err)
	}
	if !read.ExpiresAt.Equal(made.ExpiresAt) {
		t.Errorf("the record expires %v; want %v", read.ExpiresAt, made.ExpiresAt)
	}
	read.ExpiresAt = made.ExpiresAt
	if read != made {
		t.Errorf("the second pod read %+v; want %+v", read, made)
	}
	if none, found, err := second.EventSubscriptionOf(t.Context(), "es_none"); err != nil || found {
		t.Errorf("an id no pod recorded read as %+v, %t, %v; want no record and no error", none, found, err)
	}
}

// TestARecordedSubscriptionIsReplacedNotDuplicated: GitHub answers the create of a subscription
// that already exists with that subscription, so a second record of one id replaces the first, and
// a record is kept two days from the write that made it: a write after that ends it.
// If this test fails because it is brittle, delete it.
func TestARecordedSubscriptionIsReplacedNotDuplicated(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	start := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	clock := clocktest.New(start)
	m := &requests.Machine{Store: st, Clock: clock}
	record := func(id, secret, slot, account string, installation int64) {
		t.Helper()
		if err := m.RecordEventSubscription(t.Context(), requests.EventSubscription{ID: id, Secret: secret, Slot: slot, Account: account, Repository: account + "/r", Installation: installation}); err != nil {
			t.Fatalf("record %s: %v", id, err)
		}
	}
	record("es_1", "GITHUB_APP_TEST", requests.GitHubSlot("acme"), "acme", 7001)
	record("es_1", "GITHUB_APP_TEST", requests.GitHubSlot("beta"), "beta", 7002)
	read, found, err := m.EventSubscriptionOf(t.Context(), "es_1")
	if err != nil || !found || read.Account != "beta" || read.Installation != 7002 {
		t.Fatalf("es_1 recorded twice reads %+v, %t, %v; want the second record", read, found, err)
	}
	var rows int
	if err := st.Pool.QueryRow(t.Context(), "select count(*) from github_event_subscriptions where id = 'es_1'").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("es_1 has %d rows, %v; want one", rows, err)
	}
	clock.Set(start.Add(49 * time.Hour))
	record("es_2", requests.SlotValue, requests.SlotValue, "upstream", 0)
	if _, found, err := m.EventSubscriptionOf(t.Context(), "es_1"); err != nil || found {
		t.Errorf("es_1, recorded 49 hours before the next write, reads as found %t, %v; want it ended", found, err)
	}
	if _, found, err := m.EventSubscriptionOf(t.Context(), "es_2"); err != nil || !found {
		t.Errorf("es_2 reads as found %t, %v; want it kept", found, err)
	}
}
