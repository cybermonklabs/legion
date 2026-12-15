package proxy

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/requests"
)

type githubBudgetStore interface {
	GitHubBudgetSource(name string) string
	ReserveGitHubBudget(ctx context.Context, grant string, hour time.Time, limit int) (bool, error)
	RefundGitHubBudget(ctx context.Context, grant string, hour time.Time) error
}

func gitHubInstallation(secret requests.AirlockSecret, slot string) int64 {
	if owner, ok := strings.CutPrefix(slot, requests.SlotGitHubPrefix); ok {
		return secret.InstallationIDs[owner]
	}
	if slot == requests.SlotValue && len(secret.InstallationIDs) == 1 {
		for _, id := range secret.InstallationIDs {
			return id
		}
	}
	return 0
}

type githubBudgetSpent struct {
	reset time.Time
	hint  string
}

func (e *githubBudgetSpent) Error() string {
	message := fmt.Sprintf("GITHUB_GRANT_BUDGET: this grant's GitHub call budget renews at %s", e.reset.Format(time.RFC3339))
	if e.hint != "" {
		message += "; " + e.hint
	}
	return message
}

type githubBudgetUnavailable struct{}

func (*githubBudgetUnavailable) Error() string { return "the GitHub grant budget is unavailable" }

type githubBudgetTransport struct {
	base   http.RoundTripper
	store  githubBudgetStore
	grant  string
	hour   time.Time
	limit  int
	hint   string
	result *boundResult
	log    *slog.Logger
}

func (t *githubBudgetTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/graphql" || (r.Method == http.MethodGet && r.URL.Path == "/rate_limit") {
		return t.base.RoundTrip(r)
	}
	reserved, err := t.store.ReserveGitHubBudget(r.Context(), t.grant, t.hour, t.limit)
	if err != nil {
		t.log.Warn("airlock proxy: could not reserve GitHub grant budget", "grant", t.grant, "error_type", fmt.Sprintf("%T", err))
		return nil, &githubBudgetUnavailable{}
	}
	if !reserved {
		return nil, &githubBudgetSpent{reset: t.hour.Add(time.Hour), hint: t.hint}
	}
	t.result.budgetCount = 1
	response, err := t.base.RoundTrip(r)
	if (response == nil && err != nil) || (response != nil && response.StatusCode == http.StatusNotModified) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		if refundErr := t.store.RefundGitHubBudget(ctx, t.grant, t.hour); refundErr == nil {
			t.result.budgetCount = 0
		} else {
			t.log.Warn("airlock proxy: could not refund GitHub grant budget", "grant", t.grant, "error_type", fmt.Sprintf("%T", refundErr))
		}
	}
	return response, err
}
