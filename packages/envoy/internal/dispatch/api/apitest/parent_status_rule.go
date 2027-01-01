//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const RuleProject = "ACME"

type RuleWrite struct {
	Method, Path string
	Body         map[string]any
}

func (write RuleWrite) String() string { return write.Method + " " + write.Path }

func CreateUnder(parent, title string) RuleWrite {
	body := map[string]any{"project": RuleProject, "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	return RuleWrite{http.MethodPost, "/api/v2/issues", body}
}

func PatchOf(key string, body map[string]any) RuleWrite {
	return RuleWrite{http.MethodPatch, "/api/v2/issues/" + key, body}
}

func AwaitNoSettlementOwed(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "every document to settle (the settlements owed)", func() (int, bool) {
		var owed int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_settlements_pending`).Scan(&owed); err != nil {
			t.Fatalf("read the settlements owed: %v", err)
		}
		return owed, owed == 0
	})
}
