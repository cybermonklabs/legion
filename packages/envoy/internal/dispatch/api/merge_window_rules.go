package api

// merge_window_rules.go serves GET /api/v1/merge-window/rules: for each repository named to the
// merge window (Deps.MergeWindowRepos), its rules observation as the window's reconcile and
// evaluator recorded it (delivery.ReadWindowRules), and the coverage a merge_after write of it is
// judged by now (mergeWindowCoverage). It reads PostgreSQL alone, never GitHub.

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// mergeWindowRulesAnswer is GET /api/v1/merge-window/rules: each repository named to the merge
// window, sorted, [] where it names none.
type mergeWindowRulesAnswer struct {
	Repositories []mergeWindowRepositoryRules `json:"repositories"`
}

// mergeWindowRepositoryRules is one repository's answer: WindowTrunk is the trunk its observation
// is held to (refs/heads/ and the default branch the window's last complete read recorded, "" before
// one), Observation its stored row (null where none was written), and Coverage
// mergewindow.CoverageOf of it at the server's clock.
type mergeWindowRepositoryRules struct {
	Repo        string                `json:"repo"`
	WindowTrunk string                `json:"window_trunk"`
	Observation *delivery.WindowRules `json:"observation"`
	Coverage    mergeWindowCoverage   `json:"coverage"`
}

// mergeWindowCoverage is mergewindow.Coverage on the wire: whether the observation enforces merge
// order, and the first reason it does not ("" where it does).
type mergeWindowCoverage struct {
	Enforced bool   `json:"enforced"`
	Reason   string `json:"reason"`
}

// getMergeWindowRules answers the route for any authenticated caller.
func (s *server) getMergeWindowRules(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	ctx := r.Context()
	pool := s.deps.Store.Pool
	repos := slices.Sorted(slices.Values(s.deps.MergeWindowRepos))
	rows, err := delivery.ReadWindowRules(ctx, pool, repos)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	_, trunks := s.mergeWindowSources(pool)
	answer := mergeWindowRulesAnswer{Repositories: make([]mergeWindowRepositoryRules, 0, len(repos))}
	for _, repo := range repos {
		repository := mergeWindowRepositoryRules{Repo: repo}
		if row, ok := rows[repo]; ok {
			repository.Observation = &row
		}
		if trunks != nil {
			if repository.WindowTrunk, err = trunks.Trunk(ctx, repo); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		coverage := s.mergeWindowCoverage(ctx, pool, repo)
		repository.Coverage = mergeWindowCoverage{Enforced: coverage.Enforced, Reason: coverage.Reason}
		answer.Repositories = append(answer.Repositories, repository)
	}
	WriteJSON(w, http.StatusOK, answer)
}
