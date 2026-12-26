package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// goingSourceLimit bounds the sources one run's publication is rechecked against, as the saved
// evidence check bounds its own reads.
const goingSourceLimit = 128

func (a *AgentListener) recordReleasedSources(ctx context.Context, run, tool string, paths []string, args json.RawMessage) *agentwire.Error {
	if err := recordGoingSources(ctx, a.s.deps.Store.Pool, run, tool, paths, args); err != nil {
		a.s.log().Error("dispatch: record the source released to the command worker", "run", run, "tool", tool, "error", err)
		return goingAgentFailed(agentwire.CallCall, err)
	}
	return nil
}

func recordGoingSources(ctx context.Context, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, run, tool string, paths []string, args json.RawMessage) error {
	if run == "" || len(paths) == 0 {
		return nil
	}
	_, err := q.Exec(ctx, `
		insert into going_run_sources (run_id, tool, arguments, path)
		select $1::uuid, $2, $3::jsonb, path from unnest($4::text[]) source(path)
		on conflict (run_id, tool, path) do nothing
	`, run, tool, argumentsOrNull(args), paths)
	return err
}

const emptyRosterSource = "/api/v1/agents?empty=1"

func goingRosterSources(body []byte) ([]string, error) {
	var roster goingRoster
	if err := json.Unmarshal(body, &roster); err != nil {
		return nil, err
	}
	if len(roster.Sessions) == 0 {
		return []string{emptyRosterSource}, nil
	}
	paths := make([]string, 0, len(roster.Sessions))
	for _, session := range roster.Sessions {
		paths = append(paths, "/api/v1/agents/"+url.PathEscape(session.SessionID))
		for _, claim := range session.Claims {
			paths = append(paths, "/api/v2/issues/"+url.PathEscape(claim.Issue))
		}
	}
	return paths, nil
}

func goingIssueRelationshipSources(body []byte) ([]string, error) {
	var issue struct {
		Parent       string   `json:"parent"`
		PriorityFrom string   `json:"priority_from"`
		BlockedBy    []string `json:"blocked_by"`
		Needs        []string `json:"needs"`
	}
	if err := json.Unmarshal(body, &issue); err != nil {
		return nil, err
	}
	keys := append(issue.BlockedBy, issue.Needs...)
	keys = append(keys, issue.Parent, issue.PriorityFrom)
	var paths []string
	for _, key := range keys {
		if text.IsIssueKey(key) {
			paths = append(paths, "/api/v2/issues/"+url.PathEscape(key))
		}
	}
	return paths, nil
}

func goingPlanSources(plan *goingplan.Plan) ([]string, error) {
	paths := make([]string, 0, len(plan.Rows))
	for _, row := range plan.Rows {
		switch {
		case row.Issue != "":
			paths = append(paths, "/api/v2/issues/"+url.PathEscape(row.Issue))
		case row.Class == goingtools.CreatePlain:
			paths = append(paths, "/api/v2/projects/"+url.PathEscape(row.Item)+"/issues")
		case row.Class == goingtools.Link:
			paths = append(paths, "/api/v2/asks/"+url.PathEscape(row.Item))
		}
		for _, value := range []json.RawMessage{row.Before, row.After} {
			if len(value) == 0 || !strings.HasPrefix(string(value), "{") {
				continue
			}
			var related struct {
				Parent       string   `json:"parent"`
				PriorityFrom string   `json:"priority_from"`
				Blockers     []string `json:"blocked_by"`
			}
			if err := json.Unmarshal(value, &related); err != nil {
				return nil, err
			}
			for _, issue := range append(related.Blockers, related.Parent, related.PriorityFrom) {
				if text.IsIssueKey(issue) {
					paths = append(paths, "/api/v2/issues/"+url.PathEscape(issue))
				}
			}
		}
	}
	return paths, nil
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
	return confirmReleasedWorkerSources(ctx, tx, caller, run)
}

func confirmReleasedWorkerSources(ctx context.Context, tx pgx.Tx, caller resolvedCaller, run string) error {
	if err := checkReleasedWorkerSources(ctx, tx, caller, run, "", true); err != nil {
		return err
	}
	if _, refusal := holdGoingCookie(ctx, tx, run); refusal != nil {
		return refusal
	}
	return nil
}

type releasedWorkerSource struct {
	tool, path string
}

func checkReleasedWorkerSources(ctx context.Context, tx pgx.Tx, caller resolvedCaller, run, savedIssue string, hold bool) error {
	read := func(sql string, args ...any) ([]releasedWorkerSource, error) {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (releasedWorkerSource, error) {
			var s releasedWorkerSource
			err := row.Scan(&s.tool, &s.path)
			return s, err
		})
	}
	sources, err := read(`select tool, path from going_run_sources
		where run_id = $1::uuid and tool <> $2 order by released_at limit $3`, run, agentwire.ReadRoster, goingSourceLimit+1)
	if err != nil {
		return err
	}
	if len(sources) > goingSourceLimit {
		return goingAgentRefusal(agentwire.CodeCallRefused, "too many released sources to recheck")
	}
	for after := ""; ; {
		page, err := read(`select tool, path from going_run_sources
			where run_id = $1::uuid and tool = $2 and path > $3
			order by path limit $4`, run, agentwire.ReadRoster, after, goingSourceLimit)
		if err != nil {
			return err
		}
		sources = append(sources, page...)
		if len(page) < goingSourceLimit {
			break
		}
		after = page[len(page)-1].path
	}
	return checkWorkerSourceSet(ctx, tx, caller, sources, savedIssue, hold)
}

func checkWorkerSourcePaths(ctx context.Context, tx pgx.Tx, caller resolvedCaller, tool string, paths []string) error {
	sources := make([]releasedWorkerSource, len(paths))
	for i, path := range paths {
		sources[i] = releasedWorkerSource{tool: tool, path: path}
	}
	return checkWorkerSourceSet(ctx, tx, caller, sources, "", true)
}

func checkWorkerSourceSet(ctx context.Context, tx pgx.Tx, caller resolvedCaller, sources []releasedWorkerSource, savedIssue string, hold bool) error {
	var issues, projects, people, sessions, asks []string
	var needsFullMember bool
	if savedIssue != "" {
		issues = append(issues, savedIssue)
	}
	for _, source := range sources {
		switch source.tool {
		case agentwire.ReadRoster:
			if source.path == emptyRosterSource {
				continue
			}
			if encoded, ok := strings.CutPrefix(source.path, "/api/v1/agents/"); ok {
				if session, err := url.PathUnescape(encoded); err == nil && session != "" {
					sessions = append(sessions, session)
					continue
				}
			}
			if issue, ok := strings.CutPrefix(source.path, "/api/v2/issues/"); ok && text.IsIssueKey(issue) {
				issues = append(issues, issue)
				continue
			}
		case "dispatch_whoami", "dispatch_limits":
			continue
		case "dispatch_priorities":
			needsFullMember = true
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
		case agentwire.KindPlan, agentwire.ReadProgress, agentwire.ReadArchitecture:
			if id, ok := strings.CutPrefix(source.path, "/api/v2/asks/"); ok && source.tool == agentwire.KindPlan {
				if _, valid := postgresUUID(id); valid {
					asks = append(asks, id)
					continue
				}
			}
			if issue, ok := strings.CutPrefix(source.path, "/api/v2/issues/"); ok &&
				source.tool != agentwire.ReadArchitecture && text.IsIssueKey(issue) {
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
	actor := goingReadCaller(caller).actor
	if hold {
		if err := lockGoingSourceProjects(ctx, tx, issues, projects, sessions, asks); err != nil {
			return err
		}
	}
	if hold || needsFullMember {
		var memberKind string
		readKind := func(row pgx.Row) error {
			if err := row.Scan(&memberKind); !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			return nil
		}
		login := model.CanonicalLogin(actor.ID)
		if hold {
			batch := store.NewWriteBatch(ctx)
			batch.QueueLockWait("hold the command worker's member row", `select member_kind from people where email = $1 for share`, login).QueryRow(readKind)
			if err := batch.Send(ctx, tx); err != nil {
				return err
			}
		} else if err := readKind(tx.QueryRow(ctx, `select member_kind from people where email = $1`, login)); err != nil {
			return err
		}
		if needsFullMember && memberKind == string(model.MemberRestricted) {
			return goingAgentRefusal(agentwire.CodeCallRefused, "a released source requires full membership")
		}
	}
	for len(issues)+len(projects)+len(people) > 0 {
		chunk := min(len(issues), goingSourceLimit)
		visible, err := access.ReleasedSourcesVisible(ctx, tx, actor, issues[:chunk], projects, people)
		if err != nil {
			return err
		}
		if !visible {
			return goingAgentRefusal(agentwire.CodeCallRefused, "a saved evidence source is no longer readable")
		}
		issues, projects, people = issues[chunk:], nil, nil
	}
	if len(sessions)+len(asks) == 0 {
		return nil
	}
	credential, err := access.CredentialArgument(actor)
	if err != nil {
		return err
	}
	for len(sessions)+len(asks) > 0 {
		chunk := min(len(sessions), goingSourceLimit)
		var visible bool
		err = tx.QueryRow(ctx, `
		with viewer as materialized (select `+access.ResolveArgumentSQL("$1")+` as argument)
		select not exists (
			select from unnest($2::text[]) as sessions(id), viewer
			where not `+access.SessionClause("sessions.id", "viewer.argument")+`
			union all
			select from unnest($3::text[]) as requested(id) cross join viewer
			left join asks a on a.id = requested.id::uuid
			where a.id is null or not `+access.ItemOwnerClause("a.issue_key", "a.artifact_id", "viewer.argument")+`
		)
		`, credential, sessions[:chunk], asks).Scan(&visible)
		if err != nil {
			return err
		}
		if !visible {
			return goingAgentRefusal(agentwire.CodeCallRefused, "a saved evidence source is no longer readable")
		}
		sessions, asks = sessions[chunk:], nil
	}
	return nil
}

func lockGoingSourceProjects(ctx context.Context, tx pgx.Tx, issues, projects, sessions, asks []string) error {
	if len(issues)+len(projects)+len(sessions)+len(asks) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
		with asked as (
			select coalesce(i.project_key, artifact.project_key) as project_key,
				artifact.session_id
			from asks a left join issues i on i.key = a.issue_key
			left join artifacts artifact on artifact.id = a.artifact_id
			where a.id in (select id::uuid from unnest($4::text[]) as ids(id))
		), sessions as (
			select unnest($3::text[]) as id
			union select session_id from asked where session_id is not null
		)
		select unnest($1::text[])
		union select project_key from issues where key = any($2::text[])
		union select project_key from asked where project_key is not null
		union select pairs.project_key from session_projects pairs join sessions on sessions.id = pairs.session_id
		union select project.key from sessions cross join route_roster_session_projects roster
		cross join lateral jsonb_array_elements_text(roster.projects -> sessions.id) as project(key)
	`, projects, issues, sessions, asks)
	if err != nil {
		return err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	slices.Sort(keys)
	owners := make([]store.Owner, len(keys))
	for i, key := range keys {
		owners[i] = store.ProjectOwner(key)
	}
	return store.LockOwners(ctx, tx, owners...)
}

// workerPublicationConfirm is the confirmation a private worker's publication carries, and nil for
// the local Unix fixture, whose caller is the supervisor rather than an untrusted worker.
func (a *AgentListener) workerPublicationConfirm(run, token string) func(context.Context, pgx.Tx) error {
	return a.workerPublicationConfirmEvidence(run, token, false)
}

func (a *AgentListener) workerPublicationConfirmEvidence(run, token string, saved bool) func(context.Context, pgx.Tx) error {
	if a.private == nil {
		return nil
	}
	if !saved {
		return func(ctx context.Context, tx pgx.Tx) error {
			return a.markDeniedPublication(a.confirmWorkerPublication(ctx, tx, run, token))
		}
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		caller, refusal := a.authorizeCallOn(ctx, tx, agentwire.CallRequest{Run: run, LeaseToken: token}, true)
		if refusal != nil {
			return a.markDeniedPublication(refusal)
		}
		if refusal := a.verifySavedWorkerEvidence(ctx, tx, caller, run); refusal != nil {
			return a.markDeniedPublication(refusal)
		}
		return a.markDeniedPublication(confirmReleasedWorkerSources(ctx, tx, caller, run))
	}
}
