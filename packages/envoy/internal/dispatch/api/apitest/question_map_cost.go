//go:build testhooks

package apitest

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func QuestionBlockText(id, question string) string {
	return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n"
}

func WithoutViewerResolves(t *testing.T, statements []storetest.SentStatement, resolves int) []storetest.SentStatement {
	t.Helper()
	sent := 0
	for _, statement := range statements {
		if IsViewerResolve(statement.SQL) {
			sent++
		}
	}
	if sent != resolves {
		t.Fatalf("the request resolved its caller's viewer %d times, want %d", sent, resolves)
	}
	return slices.DeleteFunc(slices.Clone(statements), func(statement storetest.SentStatement) bool {
		return IsViewerResolve(statement.SQL)
	})
}

func CallersStatements(trips, batched []string) []string {
	statements := slices.DeleteFunc(slices.Clone(trips), func(trip string) bool { return strings.HasPrefix(trip, "batch of ") })
	sent := &pgx.Batch{}
	for _, statement := range batched {
		sent.Queue(statement)
	}
	callers, _ := store.CallersStatements(sent)
	for _, statement := range callers {
		statements = append(statements, statement.SQL)
	}
	return statements
}
