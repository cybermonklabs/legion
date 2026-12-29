//go:build testhooks

package apitest

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func StampsAFirstTry(data pgx.TraceQueryStartData) bool {
	return strings.Contains(data.SQL, "update delivery_intents set first_tried_at") && strings.Contains(data.SQL, "returning first_tried_at")
}

func LaterReleaseTakesTheAttempt(t *testing.T, database *store.Store, message string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id)
		select 'comment', post_id, target, attempt, addressee, reason, delivery, dedupe_id from delivery_intents where post_id = $1
	`, message); err != nil {
		t.Errorf("commit the later release's intent over the attempt of message %s: %v", message, err)
	}
}
