package api

import (
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestConcurrentRankWritesOnThePriorityListGiveAStrictOrderEqualToASerialHistory(t *testing.T) {
	t.Parallel()
	const path = "/api/v1/priorities"
	testConcurrentRankHistory(t, rankHistoryRoutes{
		path:        path,
		listPath:    path,
		gapFrom:     " from priority_nodes where id <> $1 and ",
		decodeList:  decodePriorityRankHistoryList,
		createEvent: rankHistoryEvent{kind: "priority.updated", change: model.PriorityCreated},
		moveEvent:   rankHistoryEvent{kind: "priority.updated", change: model.PriorityChanged},
	})
}

func decodePriorityRankHistoryList(t testing.TB, answer *httptest.ResponseRecorder) []rankHistoryCard {
	t.Helper()
	return decodeBody[struct{ Priorities []rankHistoryCard }](t, answer).Priorities
}
