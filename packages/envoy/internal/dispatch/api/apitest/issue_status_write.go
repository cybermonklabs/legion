//go:build testhooks

package apitest

import (
	"context"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type MarkedIssueState struct {
	Status  string
	LastSeq int
	events  int
}

func ReadMarkedIssueState(t *testing.T, database *store.Store, key string) MarkedIssueState {
	t.Helper()
	var state MarkedIssueState
	if err := database.Pool.QueryRow(context.Background(), `
		select status, last_seq, (select count(*) from events where issue_key = $1) from issues where key = $1
	`, key).Scan(&state.Status, &state.LastSeq, &state.events); err != nil {
		t.Fatalf("read issue %s: %v", key, err)
	}
	return state
}

func MarkedStatusWritePath(version, key string) string {
	return "/api/" + version + "/issues/" + key + "/status-writes"
}

func MarkedStatusWriteKey(writeID string, sequence, round int) string {
	return "legion:status-write:" + writeID + ":" + strconv.Itoa(sequence) + ":" + strconv.Itoa(round)
}
