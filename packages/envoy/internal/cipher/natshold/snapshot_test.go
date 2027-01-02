package natshold_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/bus/signedrecord"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natshold"
	cipherstore "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/natsholdwire"
)

func TestHoldSnapshotUsesTheRowsTransactionClock(t *testing.T) {
	pool, schema := testPool(t)
	ctx := context.Background()
	store := natshold.Store{Pool: pool, Schema: schema}
	absent, err := store.RowSnapshot(ctx)
	if err != nil || absent.Row != nil {
		t.Fatalf("empty snapshot = %+v, %v, want nil row", absent, err)
	}
	if _, err := pool.Exec(ctx, `insert into nats_hold (id, gen, phase, hold_id, reason, updated_at, updated_by, signed_at, sig)
		values (1, 7, 'held', 'hold-clock', 'clock fixture', now(), 'operator', now(), 'fixture')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `alter table nats_hold rename to nats_hold_stored;
		create view nats_hold as select id, gen, phase, hold_id, reason, now() as updated_at, updated_by, signed_at, sig from nats_hold_stored`); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.RowSnapshot(ctx)
	if err != nil || snapshot.Row == nil {
		t.Fatalf("snapshot = %+v, %v", snapshot, err)
	}
	if snapshot.Now.IsZero() || !snapshot.Now.Equal(snapshot.Row.UpdatedAt) {
		t.Fatalf("snapshot clock %s differs from the selected row's transaction clock %s", snapshot.Now, snapshot.Row.UpdatedAt)
	}
	if snapshot.Effective.Phase != "held" || snapshot.Effective.Reason != "" || !snapshot.Effective.At.Equal(snapshot.Row.UpdatedAt) {
		t.Fatalf("ordinary snapshot effective = %+v, row %+v", snapshot.Effective, snapshot.Row)
	}
}

func TestRowSnapshotAndMoveUseOnePhaseRule(t *testing.T) {
	pool, schema := testPool(t)
	ctx := context.Background()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	sig, err := signedrecord.Sign(private, signedrecord.HoldRow(7, "held", "hold-rule", at))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into nats_hold (id, gen, phase, hold_id, reason, updated_at, updated_by, signed_at, sig)
		values (1, 7, 'held', 'hold-rule', 'stored reason', $1, 'stored operator', $1, $2)`, at, sig); err != nil {
		t.Fatal(err)
	}
	ordinary := natshold.Store{Pool: pool, Schema: schema}
	store := natshold.WithEffectiveForTest(ordinary, func(row natshold.Row, now time.Time) natshold.Effective {
		return natshold.Effective{Phase: "released", Reason: "bound", At: row.UpdatedAt}
	})
	snapshot, err := store.RowSnapshot(ctx)
	if err != nil || snapshot.Row == nil || snapshot.Effective.Phase != "released" || snapshot.Row.Phase != "held" {
		t.Fatalf("fixture snapshot = %+v, %v, want stored held and effective released", snapshot, err)
	}
	unmodified, err := ordinary.RowSnapshot(ctx)
	if err != nil || unmodified.Effective.Phase != "held" {
		t.Fatalf("instance fixture changed ordinary store: %+v, %v", unmodified, err)
	}
	mux := http.NewServeMux()
	operator := identity.Account{Kind: "kubernetes", Address: "system:serviceaccount:example:operator"}
	api.Register(mux, api.Deps{Enroll: &enroll.Service{Store: &cipherstore.Store{Pool: pool}}, NATSHold: api.NATSHold{
		Store: store, Keys: []ed25519.PublicKey{public}, OperatorAccount: operator,
		OperatorToken: func(context.Context, string) (identity.Caller, error) {
			return identity.Caller{Account: operator, IssuedAt: at, Expiry: at.Add(10 * time.Minute)}, nil
		},
	}})
	request := httptest.NewRequest(http.MethodGet, "/v1/nats-hold", nil)
	request.Header.Set("Authorization", "Bearer fixture")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	var wire natsholdwire.Read
	if err := json.Unmarshal(response.Body.Bytes(), &wire); err != nil || response.Code != http.StatusOK {
		t.Fatalf("GET = %d %s, %v", response.Code, response.Body.Bytes(), err)
	}
	if wire.Effective.Phase != "released" || wire.Effective.Reason != "bound" || wire.Effective.At != at.Format(time.RFC3339Nano) {
		t.Fatalf("GET discarded fixture effective result: %+v", wire)
	}
	if wire.Gen != 7 || wire.Row.Phase != "held" || wire.HoldID != "hold-rule" || wire.Row.Reason != "stored reason" ||
		wire.UpdatedAt != at.Format(time.RFC3339Nano) || wire.UpdatedBy != "stored operator" || wire.SignedAt != at.Format(time.RFC3339Nano) || wire.Sig != sig {
		t.Fatalf("GET changed flat stored fields: %+v", wire.Row)
	}
	next := natshold.Row{Phase: "prepare", HoldID: "hold-next", Reason: "next", UpdatedBy: "operator", SignedAt: at, Sig: "next"}
	accept := func(current natshold.Row, _ []natshold.LogEntry) error {
		if current.Phase != "held" || current.Sig != sig {
			t.Fatalf("Move accept did not see stored signed row: %+v", current)
		}
		return nil
	}
	if _, err := ordinary.Move(ctx, 7, next, accept); !errors.Is(err, natshold.ErrBadTransition) {
		t.Fatalf("ordinary held to prepare = %v, want bad transition", err)
	}
	moved, err := store.Move(ctx, 7, next, accept)
	if err != nil || moved.Gen != 8 || moved.Phase != "prepare" || moved.HoldID != "hold-next" {
		t.Fatalf("fixture effective released to prepare = %+v, %v", moved, err)
	}
}

func TestMoveRefusesByTheEffectivePhase(t *testing.T) {
	pool, schema := testPool(t)
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx, `insert into nats_hold (id, gen, phase, hold_id, reason, updated_at, updated_by, signed_at, sig)
		values (1, 7, 'released', '', 'stored reason', $1, 'stored operator', $1, 'fixture')`, at); err != nil {
		t.Fatal(err)
	}
	ordinary := natshold.Store{Pool: pool, Schema: schema}
	held := natshold.WithEffectiveForTest(ordinary, func(row natshold.Row, _ time.Time) natshold.Effective {
		return natshold.Effective{Phase: "held", Reason: "fixture", At: row.UpdatedAt}
	})
	next := natshold.Row{Phase: "prepare", HoldID: "hold-next", Reason: "next", UpdatedBy: "operator", SignedAt: at, Sig: "next"}
	accept := func(natshold.Row, []natshold.LogEntry) error { return nil }
	if moved, err := held.Move(ctx, 7, next, accept); !errors.Is(err, natshold.ErrBadTransition) {
		t.Fatalf("stored released, effective held, to prepare = %+v, %v; want bad transition", moved, err)
	}
	moved, err := ordinary.Move(ctx, 7, next, accept)
	if err != nil || moved.Gen != 8 || moved.Phase != "prepare" {
		t.Fatalf("the same move under the ordinary rule = %+v, %v; want accepted at generation 8", moved, err)
	}
}
