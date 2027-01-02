package api

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func stepRecordPayloads(t *testing.T, h *harness, key string) []string {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), `select payload::text from outbox where issue = $1 and kind = $2 order by id`,
		key, string(record.OutboxKindStepRecord))
	if err != nil {
		t.Fatalf("read the step records of %s: %v", key, err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the step records of %s: %v", key, err)
	}
	return payloads
}

func TestHandoffCompleteRequestRatedGolden(t *testing.T) {
	t.Parallel()
	golden(t, "handoff-complete-request-rated.json", HandoffCompleteRequest{
		GrantID: "grant-for-one-command", Summary: "Retro done.", Commit: "c0ffee5a1d2b3c4d5e6f708192a3b4c5d6e7f809",
		PlanRating: new(3), PlanReason: new("The tester found the bug the plan had left out."),
	})
}

func ratedStepRecords(t *testing.T, h *harness, key string) int {
	t.Helper()
	rated := 0
	for _, payload := range stepRecordPayloads(t, h, key) {
		if strings.Contains(payload, `"rating_reason"`) {
			rated++
		}
	}
	return rated
}
