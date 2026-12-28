package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// goingSourceLimit bounds the sources one run's publication is rechecked against, as the saved
// evidence check bounds its own reads.
const goingSourceLimit = 128

func recordGoingSources(ctx context.Context, q interface {
	Begin(context.Context) (pgx.Tx, error)
}, run, tool string, paths []string, _ json.RawMessage) error {
	if run == "" || len(paths) == 0 {
		return nil
	}
	tx, err := q.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select id from going_runs where id = $1::uuid for no key update`, run); err != nil {
		return err
	}
	var fits bool
	err = tx.QueryRow(ctx, `
		with proposed as materialized (
			select distinct path from unnest($3::text[]) as input(path)
		), capacity as materialized (
			select $2 = $4 or (
				(select count(*) from (select from going_run_sources
					where run_id = $1::uuid and tool <> $4 limit $5 + 1) old)
				+ (select count(*) from proposed p where not exists (
					select from going_run_sources old where old.run_id = $1::uuid and old.tool = $2 and old.path = p.path
				)) <= $5
			) as fits
		), recorded as (
			insert into going_run_sources (run_id, tool, path)
			select $1::uuid, $2, proposed.path from proposed, capacity where capacity.fits
			on conflict (run_id, tool, path) do nothing
		)
		select fits from capacity
	`, run, tool, paths, agentwire.ReadRoster, goingSourceLimit).Scan(&fits)
	if err != nil {
		return err
	}
	if !fits {
		return goingAgentRefusal(agentwire.CodeCallRefused, "too many released sources to recheck")
	}
	return tx.Commit(ctx)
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

type goingIssueRelations struct {
	Parent       string   `json:"parent"`
	PriorityFrom string   `json:"priority_from"`
	BlockedBy    []string `json:"blocked_by"`
	Needs        []string `json:"needs"`
}

func (issue goingIssueRelations) appendSources(paths []string) []string {
	for _, key := range append(append(issue.BlockedBy, issue.Needs...), issue.Parent, issue.PriorityFrom) {
		if text.IsIssueKey(key) {
			paths = append(paths, "/api/v2/issues/"+url.PathEscape(key))
		}
	}
	return paths
}

func goingIssueRelationshipSources(body []byte, list bool) ([]string, error) {
	if !list {
		var issue goingIssueRelations
		if err := json.Unmarshal(body, &issue); err != nil {
			return nil, err
		}
		return issue.appendSources(nil), nil
	}
	var page struct {
		Items []goingIssueRelations `json:"items"`
	}
	body = bytes.TrimSpace(body)
	if len(body) != 0 && body[0] == '[' {
		if err := json.Unmarshal(body, &page.Items); err != nil {
			return nil, err
		}
	} else if err := json.Unmarshal(body, &page); err != nil {
		return nil, err
	}
	var paths []string
	for _, item := range page.Items {
		paths = item.appendSources(paths)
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

func (s *server) goingReaderGrant(r *http.Request) (goingGrant, error) {
	actor, human, admitted := admittedCallerOf(r)
	if !admitted {
		return goingGrant{}, errNoAdmittedCaller
	}
	grant, named := s.goingGrantOf(r, actor, human)
	if !named {
		return goingGrant{}, pgx.ErrNoRows
	}
	return grant, nil
}

func (s *server) writeGoingReadError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, pgx.ErrNoRows) {
		if out := goingResponseOf(r); out != nil && out.stopped {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeGoingRunNotFound(w, r)
	} else {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) holdGoingReader(ctx context.Context, tx pgx.Tx, grant goingGrant) error {
	var err error
	switch grant.kind {
	case goingGrantSignIn:
		err = store.ExecLockWait(ctx, tx, `select generation from user_sessions where login=$1 for share`, grant.login)
	case goingGrantToken:
		if grant.readOnly {
			err = store.ExecLockWait(ctx, tx, `select id from agent_read_tokens where id=$1 for share`, grant.token)
		} else {
			err = store.ExecLockWait(ctx, tx, `select id from agent_tokens where id=$1 for share`, grant.token)
		}
	}
	if err != nil {
		return err
	}
	return s.checkGoingReaderOn(ctx, tx, grant)
}

func (s *server) checkGoingReplay(r *http.Request, caller model.Actor, id string) error {
	return s.releaseGoingReplay(r, caller, id, nil)
}

func (s *server) releaseGoingReplay(r *http.Request, caller model.Actor, id string, send func() error) error {
	ctx := r.Context()
	grant, err := s.goingReaderGrant(r)
	if err != nil {
		return err
	}
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	err = checkGoingInputs(ctx, tx, caller, id, false)
	if closeErr := tx.Rollback(ctx); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if send == nil {
		return s.checkGoingReader(ctx, grant)
	}
	if out := goingResponseOf(r); out != nil && out.before != nil {
		return send()
	}
	return s.sendGoingReplay(r, caller, id, grant, send)
}

func (s *server) sendGoingReplay(r *http.Request, caller model.Actor, id string, grant goingGrant, send func() error) error {
	ctx := r.Context()
	current, err := s.deps.Store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer finishGoingRead(r, current)
	if err := s.holdGoingRun(r, current, caller, id, grant); err != nil {
		return err
	}
	return send()
}

// A stream can outlive the credential that opened it. Recheck that credential,
// not the stored run grant (which may belong to an earlier sign-in).
func (s *server) checkGoingReader(ctx context.Context, grant goingGrant) error {
	return s.checkGoingReaderOn(ctx, s.deps.Store.Pool, grant)
}

func (s *server) checkGoingReaderOn(ctx context.Context, q queryer, grant goingGrant) error {
	var err error
	switch grant.kind {
	case goingGrantSignIn:
		err = s.goingSignInStands(ctx, q, grant, true, currentGoingMembership)
	case goingGrantToken:
		if grant.readOnly {
			var live int
			return q.QueryRow(ctx, `
				select 1 from agent_read_tokens
				where id = $1 and owner = $2 and $3 = any(scopes)
				  and revoked_at is null and expires_at > clock_timestamp()
			`, grant.token, grant.login, model.ScopePerson).Scan(&live)
		}
		_, err = s.goingTokenCaller(ctx, q, grant, "", "")
	case goingGrantIAP:
		proxy, ok := s.deps.Identity.(identity.IAPIdentity)
		if !ok || proxy.Verifier == nil || grant.assertion == "" {
			return pgx.ErrNoRows
		}
		claims, verifyErr := proxy.Verifier.Verify(ctx, grant.assertion)
		if verifyErr != nil {
			return pgx.ErrNoRows
		}
		person, denied := proxy.Rule.Person(claims)
		if denied != nil || model.CanonicalLogin(person) != grant.login {
			return pgx.ErrNoRows
		}
	}
	var ended goingGrantEnded
	if errors.As(err, &ended) {
		return pgx.ErrNoRows
	}
	return err
}

func checkGoingInputs(ctx context.Context, tx pgx.Tx, caller model.Actor, id string, hold bool, extra ...releasedWorkerSource) error {
	var refusal *agentwire.Error
	err := checkReleasedWorkerSources(ctx, tx, resolvedCaller{actor: caller}, id, "", hold, extra...)
	if errors.As(err, &refusal) && refusal.Code == agentwire.CodeCallRefused {
		return pgx.ErrNoRows
	}
	return err
}

func checkReleasedWorkerSources(ctx context.Context, tx pgx.Tx, caller resolvedCaller, run, savedIssue string, hold bool, extra ...releasedWorkerSource) error {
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
	return checkWorkerSourceSet(ctx, tx, caller, append(sources, extra...), savedIssue, hold)
}

func checkWorkerSourcePaths(ctx context.Context, tx pgx.Tx, caller resolvedCaller, tool string, paths []string) error {
	sources := make([]releasedWorkerSource, len(paths))
	for i, path := range paths {
		sources[i] = releasedWorkerSource{tool: tool, path: path}
	}
	return checkWorkerSourceSet(ctx, tx, caller, sources, "", true)
}

type goingTargets struct {
	issues, projects, people, sessions, asks []string
	needsFullMember                          bool
}

func (targets *goingTargets) hold(ctx context.Context, tx pgx.Tx, login string) error {
	return lockGoingSources(ctx, tx, login, targets.issues, targets.projects, targets.sessions, targets.asks)
}

func (targets *goingTargets) add(sources []releasedWorkerSource) error {
	for _, source := range sources {
		switch source.tool {
		case agentwire.ReadRoster:
			if source.path == emptyRosterSource {
				continue
			}
			if encoded, ok := strings.CutPrefix(source.path, "/api/v1/agents/"); ok {
				if session, err := url.PathUnescape(encoded); err == nil && session != "" {
					targets.sessions = append(targets.sessions, session)
					continue
				}
			}
			if issue, ok := strings.CutPrefix(source.path, "/api/v2/issues/"); ok && text.IsIssueKey(issue) {
				targets.issues = append(targets.issues, issue)
				continue
			}
		case "dispatch_whoami", "dispatch_limits":
			continue
		case "dispatch_priorities":
			targets.needsFullMember = true
			continue
		case "dispatch_read", "dispatch_doc_read":
			path, _, _ := strings.Cut(source.path, "?")
			if issue, ok := strings.CutPrefix(path, "/api/v2/issues/"); ok && text.IsIssueKey(issue) {
				targets.issues = append(targets.issues, issue)
				continue
			}
		case agentwire.KindPeopleCandidates:
			path, _, _ := strings.Cut(source.path, "?")
			if encoded, ok := strings.CutPrefix(path, "/api/v1/people/"); ok {
				if email, err := url.PathUnescape(encoded); err == nil && email != "" {
					targets.people = append(targets.people, email)
					continue
				}
			}
		case agentwire.KindPlan, agentwire.ReadProgress, agentwire.ReadArchitecture:
			if id, ok := strings.CutPrefix(source.path, "/api/v2/asks/"); ok && source.tool == agentwire.KindPlan {
				if _, valid := postgresUUID(id); valid {
					targets.asks = append(targets.asks, id)
					continue
				}
			}
			if issue, ok := strings.CutPrefix(source.path, "/api/v2/issues/"); ok &&
				source.tool != agentwire.ReadArchitecture && text.IsIssueKey(issue) {
				targets.issues = append(targets.issues, issue)
				continue
			}
			suffix := "/issues"
			if source.tool == agentwire.ReadArchitecture {
				suffix = "/architecture"
			}
			remainder, isProject := strings.CutPrefix(source.path, "/api/v2/projects/")
			project, hasSuffix := strings.CutSuffix(remainder, suffix)
			if isProject && hasSuffix && projectKeyPattern.MatchString(project) {
				targets.projects = append(targets.projects, project)
				continue
			}
		}
		return goingAgentRefusal(agentwire.CodeCallRefused, "a released source has no supported read target")
	}
	return nil
}

func checkWorkerSourceSet(ctx context.Context, tx pgx.Tx, caller resolvedCaller, sources []releasedWorkerSource, savedIssue string, hold bool) error {
	var targets goingTargets
	if savedIssue != "" {
		if !text.IsIssueKey(savedIssue) {
			return goingAgentRefusal(agentwire.CodeCallRefused, "a saved evidence source has no supported read target")
		}
		targets.issues = append(targets.issues, savedIssue)
	}
	if err := targets.add(sources); err != nil {
		return err
	}
	issues, projects, people, sessions, asks := targets.issues, targets.projects, targets.people, targets.sessions, targets.asks
	actor := goingReadCaller(caller).actor
	if hold {
		if err := targets.hold(ctx, tx, model.CanonicalLogin(actor.ID)); err != nil {
			return err
		}
	}
	if targets.needsFullMember {
		var memberKind string
		readKind := func(row pgx.Row) error {
			if err := row.Scan(&memberKind); !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			return nil
		}
		login := model.CanonicalLogin(actor.ID)
		if err := readKind(tx.QueryRow(ctx, `select member_kind from people where email = $1`, login)); err != nil {
			return err
		}
		if memberKind == string(model.MemberRestricted) {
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

type goingSourceLocks struct {
	projects, logins, sessions []string
}

func discoverGoingSources(ctx context.Context, tx pgx.Tx, login string, issues, projects, sessions, asks []string) (goingSourceLocks, error) {
	var locks goingSourceLocks
	err := tx.QueryRow(ctx, `
		with asked as (
			select coalesce(i.project_key, artifact.project_key) as project_key,
				artifact.session_id
			from asks a left join issues i on i.key = a.issue_key
			left join artifacts artifact on artifact.id = a.artifact_id
			where a.id in (select id::uuid from unnest($4::text[]) as ids(id))
		), sessions as (
			select unnest($3::text[]) as id
			union select session_id from asked where session_id is not null
		), projects_to_hold as (
			select unnest($1::text[]) as key
			union select split_part(issue.key, '-', 1) from unnest($2::text[]) as issue(key)
			union select project_key from asked where project_key is not null
			union select pairs.project_key from session_projects pairs join sessions on sessions.id = pairs.session_id
			union select reached.project_key from session_reached_projects reached join sessions on sessions.id = reached.session_id
			union select project.key from sessions cross join route_roster_session_projects roster
			cross join lateral jsonb_array_elements_text(roster.projects -> sessions.id) as project(key)
		), people_to_hold as (
			select $5::text as login
			union select login from session_owners tied join sessions on sessions.id = tied.session_id
		)
		select array(select key from projects_to_hold order by key),
			array(select login from people_to_hold order by login),
			array(select id from sessions order by id)
	`, projects, issues, sessions, asks, login).Scan(&locks.projects, &locks.logins, &locks.sessions)
	return locks, err
}

func (locks goingSourceLocks) hold(ctx context.Context, tx pgx.Tx) error {
	owners := make([]store.Owner, len(locks.projects))
	for i, key := range locks.projects {
		owners[i] = store.ProjectOwner(key)
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return err
	}
	batch := store.NewWriteBatch(ctx)
	if len(locks.sessions) != 0 {
		batch.QueueLockWait("hold the session visibility predicates", `lock table session_projects_filled in share mode`)
	}
	batch.QueueLockWait("hold command source members", `select email from people
		where email = any($1::text[]) order by email for share`, locks.logins)
	batch.QueueLockWait("hold command source grants", `select pg_advisory_xact_lock_shared(hashtext('`+accessrule.SessionOwnerLock+`'), key)
		from (select distinct hashtext(login) as key from unnest($1::text[]) people(login) order by 1 offset 0) ordered`, locks.logins)
	if len(locks.sessions) != 0 {
		batch.QueueLockWait("hold command source sessions", `select pg_advisory_xact_lock_shared(hashtext('dispatch-command-session'), key)
			from (select distinct hashtext(id) as key from unnest($1::text[]) sessions(id) order by 1 offset 0) ordered`, locks.sessions)
	}
	return batch.Send(ctx, tx)
}

func lockGoingSources(ctx context.Context, tx pgx.Tx, login string, issues, projects, sessions, asks []string) error {
	if len(issues)+len(projects)+len(sessions)+len(asks) == 0 {
		return (goingSourceLocks{logins: []string{login}}).hold(ctx, tx)
	}
	for {
		locks, err := discoverGoingSources(ctx, tx, login, issues, projects, sessions, asks)
		if err != nil {
			return err
		}
		phase, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		if err := locks.hold(ctx, phase); err != nil {
			return err
		}
		if len(sessions)+len(asks) == 0 {
			return phase.Commit(ctx)
		}
		current, err := discoverGoingSources(ctx, phase, login, issues, projects, sessions, asks)
		if err != nil {
			return err
		}
		if slices.Equal(locks.projects, current.projects) && slices.Equal(locks.logins, current.logins) && slices.Equal(locks.sessions, current.sessions) {
			return phase.Commit(ctx)
		}
		if err := phase.Rollback(ctx); err != nil {
			return err
		}
	}
}

func (a *AgentListener) workerReleaseContext(ctx context.Context, run string) context.Context {
	return goingrun.WithPublicationCheck(a.storeContext(ctx), func(ctx context.Context, tx pgx.Tx) (func(context.Context, pgx.Tx) error, error) {
		deadline, err := goingrun.WorkBudgetDeadline(ctx, tx, run)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, tx pgx.Tx) error {
			return markDeniedWorkerPublication(checkWorkerGrantDeadline(ctx, tx, run, deadline))
		}, nil
	})
}

func (a *AgentListener) workerPublicationConfirm(run, token string) func(context.Context, pgx.Tx) error {
	return a.workerPublicationConfirmEvidence(run, token, false)
}

func (a *AgentListener) workerPublicationConfirmEvidence(run, token string, saved bool) func(context.Context, pgx.Tx) error {
	if !saved || a.private == nil {
		return func(ctx context.Context, tx pgx.Tx) error {
			return markDeniedWorkerPublication(a.confirmWorkerPublication(ctx, tx, run, token))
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
