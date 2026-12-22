package store

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"
)

// The controller record's whole life: a mint issues generation 1 with nothing registered; a
// registration at that generation records the session; a second mint moves to generation 2 and
// clears it; and a registration still carrying generation 1 — the capability the second mint
// replaced — writes nothing.
func TestControllerMintRegisterAndRotate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)

	if _, found, err := store.Controller(ctx, "demo"); err != nil || found {
		t.Fatalf("Controller before any mint = %v, %v, want no record", found, err)
	}

	first, err := store.MintController(ctx, "demo", []byte("capability-1"))
	if err != nil || first != 1 {
		t.Fatalf("first mint = %d, %v, want generation 1", first, err)
	}
	record, found, err := store.Controller(ctx, "demo")
	if err != nil || !found {
		t.Fatalf("Controller after the mint = %v, %v", found, err)
	}
	if record.Generation != 1 || !bytes.Equal(record.CapabilityHash, []byte("capability-1")) || record.Registered() {
		t.Fatalf("record after the mint = %+v, want generation 1, its hash, and no session", record)
	}

	at := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	registered, err := store.RegisterController(ctx, "demo", 1, "ses_one", []byte("secret-1"), at, 24)
	if err != nil || !registered {
		t.Fatalf("register at generation 1 = %v, %v, want it written", registered, err)
	}
	record, _, err = store.Controller(ctx, "demo")
	if err != nil {
		t.Fatalf("Controller after the registration: %v", err)
	}
	if record.Session != "ses_one" || !bytes.Equal(record.SecretHash, []byte("secret-1")) || !record.RegisteredAt.Equal(at) || record.PluginContract != 24 {
		t.Fatalf("record after the registration = %+v, want ses_one, its secret hash, %s, and plugin contract 24", record, at)
	}

	second, err := store.MintController(ctx, "demo", []byte("capability-2"))
	if err != nil || second != 2 {
		t.Fatalf("second mint = %d, %v, want generation 2", second, err)
	}
	record, _, err = store.Controller(ctx, "demo")
	if err != nil {
		t.Fatalf("Controller after the second mint: %v", err)
	}
	if record.Generation != 2 || !bytes.Equal(record.CapabilityHash, []byte("capability-2")) || record.Registered() ||
		record.SecretHash != nil || !record.RegisteredAt.IsZero() {
		t.Fatalf("record after the second mint = %+v, want generation 2 and the registration cleared", record)
	}

	registered, err = store.RegisterController(ctx, "demo", 1, "ses_stale", []byte("secret-stale"), at, 24)
	if err != nil || registered {
		t.Fatalf("register at the replaced generation 1 = %v, %v, want nothing written", registered, err)
	}
	if record, _, _ := store.Controller(ctx, "demo"); record.Registered() {
		t.Fatalf("record after a stale registration = %+v, want no session", record)
	}
}

func TestControllerMintThenNeedsACommitHook(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	if _, err := store.MintControllerThen(context.Background(), "demo", []byte("capability"), nil); err == nil {
		t.Fatal("MintControllerThen without a commit hook = nil, want an error")
	}
	if _, found, err := store.Controller(context.Background(), "demo"); err != nil || found {
		t.Fatalf("Controller after the refused mint = %t, %v; want no record", found, err)
	}
}

// Each project has a controller of its own: two daemons sharing a database never read or rotate
// the other's.
func TestControllerIsPerProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	if _, err := store.MintController(ctx, "alpha", []byte("alpha-capability")); err != nil {
		t.Fatalf("mint alpha: %v", err)
	}
	if generation, err := store.MintController(ctx, "beta", []byte("beta-capability")); err != nil || generation != 1 {
		t.Fatalf("mint beta = %d, %v, want its own generation 1", generation, err)
	}
	alpha, _, err := store.Controller(ctx, "alpha")
	if err != nil || alpha.Generation != 1 || !bytes.Equal(alpha.CapabilityHash, []byte("alpha-capability")) {
		t.Fatalf("alpha after beta's mint = %+v, %v, want alpha's own record", alpha, err)
	}
}

func TestPendingControllerWithdrawalsReadsRetainedPublicationKeys(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedStore(t).Pool()
	now := time.Unix(1800000000, 0).UTC()
	for _, row := range []struct {
		id      int64
		project string
		payload string
		age     time.Duration
	}{
		{27, "EXAMPLE", `{"kind":"architect-stalled","key":"legion-outbox:27:1799850000000000","origin":"daemon","class":"escalation"}`, time.Hour},
		{11, "EXAMPLE", `{"kind":"tick","key":"legion-outbox:11:1799730000000000","origin":"daemon","class":"wake"}`, 72 * time.Hour},
		{10, "EXAMPLE", `{"kind":"tree-stalled","key":"legion-outbox:10:1799850000000000","origin":"daemon","class":"escalation"}`, time.Hour},
		{12, "EXAMPLE", `{"kind":"tick","key":"legion-outbox:12:1799850000000000","origin":"daemon","class":"wake"}`, time.Hour},
		{13, "OTHER", `{"kind":"tick","key":"legion-outbox:13:1799850000000000","origin":"daemon","class":"wake"}`, time.Hour},
		{14, "EXAMPLE", `{"kind":"tick","key":"legion-outbox:14:1799730000000000","origin":"daemon","class":"wake"}`, 72*time.Hour + time.Minute},
		{15, "EXAMPLE", `{"kind":"tick","origin":"daemon","class":"wake"}`, time.Hour},
		{16, "EXAMPLE", `{"kind":"tick","key":"","origin":"daemon","class":"wake"}`, time.Hour},
		{17, "EXAMPLE", `{"kind":"tick","key":17,"origin":"daemon","class":"wake"}`, time.Hour},
	} {
		if err := RetainControllerNotice(ctx, pool, row.project, row.id, row.project, []byte(row.payload), now.Add(-row.age)); err != nil {
			t.Fatalf("retain notice %d: %v", row.id, err)
		}
	}
	if _, err := pool.Exec(ctx, `insert into processed_events (source, event_id) values
		('controller-notice-withdrawn', 'legion-outbox:12:1799850000000000'),
		('outbox-notice-published', 'legion-outbox:27:1799850000000000')`); err != nil {
		t.Fatal(err)
	}

	kinds := []string{"tick", "architect-stalled"}
	want := []string{"legion-outbox:11:1799730000000000", "legion-outbox:27:1799850000000000"}
	got, err := PendingControllerWithdrawals(ctx, pool, "EXAMPLE", kinds, now, 100)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("pending EXAMPLE withdrawals = %q, %v; want %q", got, err, want)
	}
	got, err = PendingControllerWithdrawals(ctx, pool, "EXAMPLE", kinds, now, 1)
	if err != nil || !slices.Equal(got, want[:1]) {
		t.Fatalf("pending EXAMPLE withdrawals (limit 1) = %q, %v; want %q", got, err, want[:1])
	}
	got, err = PendingControllerWithdrawals(ctx, pool, "OTHER", kinds, now, 100)
	if err != nil || !slices.Equal(got, []string{"legion-outbox:13:1799850000000000"}) {
		t.Fatalf("pending OTHER withdrawals = %q, %v; want just OTHER's tick", got, err)
	}
}

func TestMarkControllerWithdrawnRecordsAnIdempotentBatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedStore(t).Pool()
	now := time.Unix(1800000000, 0).UTC()
	if err := RetainControllerNotice(ctx, pool, "EXAMPLE", 41, "EXAMPLE",
		[]byte(`{"kind":"tick","key":"legion-outbox:41:1799999999999999","origin":"daemon","class":"wake"}`), now); err != nil {
		t.Fatal(err)
	}
	if err := RetainControllerNotice(ctx, pool, "EXAMPLE", 42, "EXAMPLE",
		[]byte(`{"kind":"tick","key":"legion-outbox:42:1799999999999999","origin":"daemon","class":"wake"}`), now); err != nil {
		t.Fatal(err)
	}
	kinds := []string{"tick"}
	keys := []string{"legion-outbox:41:1799999999999999", "legion-outbox:42:1799999999999999"}
	got, err := PendingControllerWithdrawals(ctx, pool, "EXAMPLE", kinds, now, 100)
	if err != nil || !slices.Equal(got, keys) {
		t.Fatalf("pending before marking = %q, %v; want %q", got, err, keys)
	}
	for range 2 {
		if err := MarkControllerWithdrawn(ctx, pool, keys); err != nil {
			t.Fatalf("mark withdrawals: %v", err)
		}
	}

	var marked int
	if err := pool.QueryRow(ctx, `select count(*) from processed_events
		where source = 'controller-notice-withdrawn' and event_id = any($1)`, keys).Scan(&marked); err != nil || marked != 2 {
		t.Fatalf("keys marked under controller-notice-withdrawn = %d, %v; want 2", marked, err)
	}
	got, err = PendingControllerWithdrawals(ctx, pool, "EXAMPLE", kinds, now, 100)
	if err != nil || len(got) != 0 {
		t.Fatalf("pending after marking = %q, %v; want none", got, err)
	}
}
