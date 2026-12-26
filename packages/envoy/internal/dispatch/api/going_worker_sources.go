package api

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// goingSourceLimit bounds the sources one run's publication is rechecked against, as the saved
// evidence check bounds its own reads.
const goingSourceLimit = 128

// recordReleasedSources keeps what the server released to a worker. The worker's own steps are no
// record of a read: it can receive an answer and never describe it, which is why a publication is
// held to these rows and not to the history the worker chose to write.
func (a *AgentListener) recordReleasedSources(ctx context.Context, run, tool string, paths []string, args json.RawMessage) *agentwire.Error {
	if run == "" || len(paths) == 0 {
		return nil
	}
	if _, err := a.s.deps.Store.Pool.Exec(ctx, `
		insert into going_run_sources (run_id, tool, arguments, path)
		select $1::uuid, $2, $3::jsonb, path from unnest($4::text[]) source(path)
		on conflict (run_id, tool, path) do nothing
	`, run, tool, argumentsOrNull(args), paths); err != nil {
		// A read whose source the server could not record would be a read no later publication
		// is held to, so the answer is withheld rather than released without its record.
		a.s.log().Error("dispatch: record the source released to the command worker", "run", run, "tool", tool, "error", err)
		return goingAgentFailed(agentwire.CallCall, err)
	}
	return nil
}

func argumentsOrNull(args json.RawMessage) any {
	if len(args) == 0 || !json.Valid(args) {
		return nil
	}
	return []byte(args)
}

// confirmWorkerPublication checks the live grant and released sources on the publishing transaction.
func (a *AgentListener) confirmWorkerPublication(ctx context.Context, tx pgx.Tx, run, token string) error {
	request := agentwire.CallRequest{Run: run, LeaseToken: token}
	caller, refusal := a.authorizeCallOn(ctx, tx, request, true)
	if refusal != nil {
		return refusal
	}
	return checkReleasedWorkerSources(ctx, tx, caller, run, "")
}

func checkReleasedWorkerSources(ctx context.Context, tx pgx.Tx, caller resolvedCaller, run, savedIssue string) error {
	rows, err := tx.Query(ctx, `
		select tool, path from going_run_sources
		where run_id = $1::uuid order by released_at limit $2
	`, run, goingSourceLimit+1)
	if err != nil {
		return err
	}
	type released struct {
		tool, path string
	}
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (released, error) {
		var s released
		err := row.Scan(&s.tool, &s.path)
		return s, err
	})
	if err != nil {
		return err
	}
	if len(sources) > goingSourceLimit {
		return goingAgentRefusal(agentwire.CodeCallRefused, "too many released sources to recheck")
	}
	var issues, projects, people []string
	if savedIssue != "" {
		issues = append(issues, savedIssue)
	}
	for _, source := range sources {
		switch source.tool {
		case agentwire.ReadRoster:
			// The roster projection is compared separately when there is saved roster evidence.
			continue
		case "dispatch_whoami", "dispatch_limits", "dispatch_priorities":
			continue
		case "dispatch_read":
			path, _, _ := strings.Cut(source.path, "?")
			if issue, ok := strings.CutPrefix(path, "/api/v2/issues/"); ok && text.IsIssueKey(issue) {
				issues = append(issues, issue)
				continue
			}
		case agentwire.KindPeopleCandidates:
			path, _, _ := strings.Cut(source.path, "?")
			if encoded, ok := strings.CutPrefix(path, "/api/v1/people/"); ok {
				if email, err := url.PathUnescape(encoded); err == nil && email != "" {
					people = append(people, email)
					continue
				}
			}
		case agentwire.ReadProgress, agentwire.ReadArchitecture:
			if issue, ok := strings.CutPrefix(source.path, "/api/v2/issues/"); ok &&
				source.tool == agentwire.ReadProgress && text.IsIssueKey(issue) {
				issues = append(issues, issue)
				continue
			}
			suffix := "/issues"
			if source.tool == agentwire.ReadArchitecture {
				suffix = "/architecture"
			}
			remainder, isProject := strings.CutPrefix(source.path, "/api/v2/projects/")
			project, hasSuffix := strings.CutSuffix(remainder, suffix)
			if isProject && hasSuffix && projectKeyPattern.MatchString(project) {
				projects = append(projects, project)
				continue
			}
		}
		return goingAgentRefusal(agentwire.CodeCallRefused, "a released source has no supported read target")
	}
	if len(issues)+len(projects)+len(people) == 0 {
		return nil
	}
	visible, err := access.ReleasedSourcesVisible(ctx, tx, goingReadCaller(caller).actor, issues, projects, people)
	if err != nil {
		return err
	}
	if !visible {
		return goingAgentRefusal(agentwire.CodeCallRefused, "a saved evidence source is no longer readable")
	}
	return nil
}

// workerPublicationConfirm is the confirmation a private worker's publication carries, and nil for
// the local Unix fixture, whose caller is the supervisor rather than an untrusted worker.
func (a *AgentListener) workerPublicationConfirm(run, token string) func(context.Context, pgx.Tx) error {
	if a.private == nil {
		return nil
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		return a.markDeniedPublication(a.confirmWorkerPublication(ctx, tx, run, token))
	}
}
