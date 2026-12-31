//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func DeclineBody(note *string) map[string]any {
	if note == nil {
		return map[string]any{}
	}
	return map[string]any{"note": *note}
}

func StoredAskResolution(t *testing.T, database *store.Store, askID string) model.AskResolution {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), `select resolution from asks where id = $1`, askID).Scan(&raw); err != nil {
		t.Fatalf("read ask %s's resolution: %v", askID, err)
	}
	var resolution model.AskResolution
	if err := json.Unmarshal(raw, &resolution); err != nil {
		t.Fatalf("decode ask %s's resolution %s: %v", askID, raw, err)
	}
	return resolution
}

func RequireAskState(t *testing.T, database *store.Store, what, askID, state string) {
	t.Helper()
	var stored string
	if err := database.Pool.QueryRow(context.Background(), `select state from asks where id = $1`, askID).Scan(&stored); err != nil {
		t.Fatalf("read ask %s's state: %v", askID, err)
	}
	if stored != state {
		t.Fatalf("%s: the ask is %q, want it %q", what, stored, state)
	}
}
