package proxy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"
)

type budgetTestStore struct{ refunds int }

func (*budgetTestStore) GitHubBudgetSource(string) string { return "" }
func (*budgetTestStore) ReserveGitHubBudget(context.Context, string, time.Time, int) (bool, error) {
	return true, nil
}
func (s *budgetTestStore) RefundGitHubBudget(context.Context, string, time.Time) error {
	s.refunds++
	return nil
}

type failingBudgetTransport struct{}

func (failingBudgetTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("no answer")
}

func TestGitHubBudgetRefundsTransportFailure(t *testing.T) {
	t.Parallel()
	store := &budgetTestStore{}
	result := &boundResult{}
	transport := &githubBudgetTransport{base: failingBudgetTransport{}, store: store, grant: "grant", hour: time.Now(), limit: 1, result: result, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	req, err := http.NewRequest(http.MethodGet, "https://api.github.com/repos/example/repo", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transport.RoundTrip(req); err == nil {
		t.Fatal("expected transport failure")
	}
	if store.refunds != 1 || result.budgetCount != 0 {
		t.Fatalf("refunds = %d, budget count = %d; want 1, 0", store.refunds, result.budgetCount)
	}
}
