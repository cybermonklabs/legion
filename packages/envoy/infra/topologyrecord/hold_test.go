package topologyrecord_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/topologyrecord"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// holdRow is the broker's hold row, which it stores as the operator's client signed it.
type holdRow struct {
	t      *testing.T
	client *holdrecord.Client

	mu       sync.Mutex
	gen      uint64
	row      map[string]any
	unserved bool
}

func startHoldRow(t *testing.T) *holdRow {
	t.Helper()
	h := &holdRow{t: t}
	server := httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(server.Close)
	public, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	h.client, err = holdrecord.New(holdrecord.Config{
		BrokerURL: server.URL, Token: func(context.Context) (string, error) { return operatorToken, nil },
		SigningKey: private, VerifyKeys: []ed25519.PublicKey{public},
	})
	require.NoError(t, err)
	return h
}

func (h *holdRow) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.unserved {
		http.Error(w, `{"error":"unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodPut {
		h.row = nil
		if err := json.NewDecoder(r.Body).Decode(&h.row); err != nil {
			h.t.Errorf("decode the hold row: %v", err)
		}
		h.gen++
		h.row["gen"] = h.gen
	}
	_ = json.NewEncoder(w).Encode(h.row)
}

func (h *holdRow) change(change func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change()
}

func (h *holdRow) move(phase natsgrant.OperatorPhase, holdID string) {
	h.t.Helper()
	h.mu.Lock()
	gen := h.gen
	h.mu.Unlock()
	if _, err := h.client.MoveRow(testwait.Context(h.t), gen, phase, holdID, "test"); err != nil {
		h.t.Errorf("move the hold row to %s under %s: %v", phase, holdID, err)
	}
}

// stands is what a held command gives StartHeld, from its broker client and its own hold's id.
func (h *holdRow) stands(holdID string) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		row, err := h.client.Row(ctx)
		return row.Phase == natsgrant.OperatorPhaseHeld && row.HoldID == holdID, err
	}
}

func startHeldIn(t *testing.T, a *api, stands func(context.Context) (bool, error)) *topologyrecord.Held {
	t.Helper()
	held, err := topologyrecord.StartHeld(testwait.Context(t), a.operator(), &recordName, digest, stands)
	require.NoError(t, err)
	return held
}

// A topology run that starts and ends between a held run's start and its end owns the shared keys,
// and the held run, whose hold still stands, records the age it applied, and the lanes it was given.
func TestAHeldRunATopologyRunOvertookRecordsItsKeys(t *testing.T) {
	t.Parallel()
	for name, lanes := range map[string]bool{"without the lanes": false, "with the lanes": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, row := startAPI(t, storedConfigMap(t, map[string]string{"session-max-age": "2h0m0s"})), startHoldRow(t)
			row.move(natsgrant.OperatorPhaseHeld, "hold-a")
			held := startHeldIn(t, a, row.stands("hold-a"))
			job := runJob(t, a, refusal)
			want := a.data()
			superseded, err := held.End(testwait.Context(t), topologyrecord.Outcome{}, topologyrecord.HeldKeys{Lanes: lanes, SessionMaxAge: 3 * time.Hour})
			require.NoError(t, err)
			require.True(t, superseded)
			want["session-max-age"] = "3h0m0s"
			if lanes {
				want["lanes"] = "on"
			}
			require.Equal(t, job.ID, want["run-id"])
			require.Equal(t, "refused", want["result"])
			require.Equal(t, want, a.data())
		})
	}
}

// A held run whose hold no longer stands leaves the record as it is, whether its own run id stands
// there or a topology run's: under another hold, on a row released with the run's own hold id, and
// on a row it cannot read. A run that failed has no keys to write and records its failure.
func TestAHeldRunWhoseHoldNoLongerStandsWritesNoKeys(t *testing.T) {
	t.Parallel()
	for _, ended := range []struct {
		name string
		end  func(*holdRow)
		read bool
	}{
		{"another hold", func(h *holdRow) { h.move(natsgrant.OperatorPhaseHeld, "hold-b") }, true},
		{"released", func(h *holdRow) { h.move(natsgrant.OperatorPhaseReleased, "hold-a") }, true},
		{"no answer", func(h *holdRow) { h.change(func() { h.unserved = true }) }, false},
		{"a row whose signature does not verify", func(h *holdRow) { h.change(func() { h.row["sig"] = "forged" }) }, false},
	} {
		for name, overtaken := range map[string]bool{"under its own id": false, "under a topology run's id": true} {
			t.Run(ended.name+", "+name, func(t *testing.T) {
				t.Parallel()
				a, row := startAPI(t, storedConfigMap(t, map[string]string{"session-max-age": "2h0m0s"})), startHoldRow(t)
				row.move(natsgrant.OperatorPhaseHeld, "hold-a")
				held := startHeldIn(t, a, row.stands("hold-a"))
				if overtaken {
					runJob(t, a, refusal)
				}
				before := a.data()
				ended.end(row)
				_, err := held.End(testwait.Context(t), topologyrecord.Outcome{}, heldKeys)
				require.Error(t, err)
				require.Equal(t, before, a.data())
				if ended.read {
					require.ErrorIs(t, err, topologyrecord.ErrHoldEnded)
				} else {
					require.NotErrorIs(t, err, topologyrecord.ErrHoldEnded, "an unread row is told as an ended hold")
				}
				if !overtaken {
					endHeld(t, held, failure, heldKeys)
					before["result"], before["failure"] = "failed", "the hub went away"
					require.Equal(t, before, a.data())
				}
			})
		}
	}
}

// A takeover ends a held run's hold and a later held run records a newer age, while the first run is
// inside its end: after the first run read its hold as standing, and after its first update was
// refused. Either way it leaves the later run's record as it is.
func TestAHeldRunTakenOverInsideItsEndLeavesTheLaterRunsRecord(t *testing.T) {
	t.Parallel()
	takeOver := func(t *testing.T, a *api, row *holdRow) map[string]string {
		t.Helper()
		row.move(natsgrant.OperatorPhaseReleased, "hold-a")
		row.move(natsgrant.OperatorPhaseHeld, "hold-b")
		later, err := topologyrecord.StartHeld(testwait.Context(t), a.operator(), &recordName, digest, row.stands("hold-b"))
		if err != nil {
			t.Errorf("the later run's start: %v", err)
			return nil
		}
		if _, err := later.End(testwait.Context(t), topologyrecord.Outcome{}, topologyrecord.HeldKeys{SessionMaxAge: 5 * time.Hour}); err != nil {
			t.Errorf("the later run's end: %v", err)
		}
		return maps.Clone(a.data())
	}

	t.Run("after its row is read", func(t *testing.T) {
		t.Parallel()
		a, row := startAPI(t, storedConfigMap(t, nil)), startHoldRow(t)
		row.move(natsgrant.OperatorPhaseHeld, "hold-a")
		var later map[string]string
		stands := row.stands("hold-a")
		held := startHeldIn(t, a, func(ctx context.Context) (bool, error) {
			standing, err := stands(ctx)
			if later == nil {
				later = takeOver(t, a, row)
			}
			return standing, err
		})
		_, err := held.End(testwait.Context(t), topologyrecord.Outcome{}, heldKeys)
		require.ErrorIs(t, err, topologyrecord.ErrHoldEnded)
		require.Equal(t, "5h0m0s", later["session-max-age"])
		require.Equal(t, later, a.data())
	})

	t.Run("before its update lands", func(t *testing.T) {
		t.Parallel()
		a, row := startAPI(t, storedConfigMap(t, nil)), startHoldRow(t)
		row.move(natsgrant.OperatorPhaseHeld, "hold-a")
		held := startHeldIn(t, a, row.stands("hold-a"))
		var later map[string]string
		a.raceNextUpdate(func() { later = takeOver(t, a, row) })
		_, err := held.End(testwait.Context(t), topologyrecord.Outcome{}, heldKeys)
		require.ErrorIs(t, err, topologyrecord.ErrHoldEnded)
		require.Equal(t, "5h0m0s", later["session-max-age"])
		require.Equal(t, later, a.data())
	})
}
