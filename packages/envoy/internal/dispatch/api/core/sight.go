package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type SightClass int

const (
	SightUnset SightClass = iota
	SightPath
	SightFiltered
	SightUntilPrivate
	SightOpenOnly
	SightOwn
	SightDeployment
	SightProjectSettings
)

// String is the class as a route's declaration names it, for a refusal of the table and a test's
// message.
func (class SightClass) String() string {
	switch class {
	case SightPath:
		return "sightPath"
	case SightFiltered:
		return "sightFiltered"
	case SightUntilPrivate:
		return "sightUntilPrivate"
	case SightOpenOnly:
		return "sightOpenOnly"
	case SightOwn:
		return "sightOwn"
	case SightDeployment:
		return "sightDeployment"
	case SightProjectSettings:
		return "sightProjectSettings"
	}
	return "sightUnset"
}

func ViewerFrom(ctx context.Context) (model.Viewer, bool) {
	return cachedViewerFrom(ctx, true)
}

func cachedViewerFrom(ctx context.Context, includeWriteScope bool) (model.Viewer, bool) {
	lazy, carried := ctx.Value(RequestViewerKey{}).(*LazyViewer)
	if !carried || !lazy.Read.Load() {
		return model.Viewer{}, false
	}
	if lazy.Err != nil {
		return model.Viewer{}, true
	}
	if includeWriteScope {
		if hold := lazy.hold.Load(); hold != nil {
			return *hold, true
		}
	}
	return lazy.Viewer, true
}

// WritesByItsListAlone reports whether token writes for the project it lists and not for the person
// its entry names: a CI run's results token and a Legion daemon's own token.
func WritesByItsListAlone(token *model.Credential) bool {
	return token != nil && (token.ResultsOnly || token.Holds(model.ScopeLegionStatus))
}

func HoldListed(lazy *LazyViewer, token *model.Credential, viewer model.Viewer, listed string) {
	lazy.listed.Store(&listed)
	if access.SeesEveryRow(viewer) {
		return
	}
	at, seen := slices.BinarySearch(viewer.Sees, listed)
	if seen || !viewer.Restricted && !WritesByItsListAlone(token) {
		return
	}
	viewer.Sees = slices.Insert(slices.Clone(viewer.Sees), at, listed)
	lazy.hold.Store(&viewer)
}

// ListedCredential is what caller covers for the request's viewer. A request that carries none has no
// person whose sight could narrow it.
func ListedCredential(ctx context.Context, caller ProjectTie) access.Credential {
	viewer, held := ViewerFrom(ctx)
	if !held {
		viewer = *model.ServerViewer
	}
	return caller.Credential(viewer, nil)
}

func ViewerHidesRows(ctx context.Context) bool {
	viewer, held := ViewerFrom(ctx)
	return held && !access.SeesEveryRow(viewer)
}

func HeldStatement(ctx context.Context, every, held string, args ...any) (string, []any) {
	viewer, named := ViewerFrom(ctx)
	if !named || access.SeesEveryRow(viewer) {
		return every, args
	}
	return held, append(args, access.VisibilityArgument(viewer))
}

func ProjectSeen(ctx context.Context) func(project string) bool {
	viewer, held := ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return func(string) bool { return true }
	}
	return func(project string) bool { return project == "" || slices.Contains(viewer.Sees, project) }
}

func IssueKeySeen(ctx context.Context) func(key string) bool {
	seen := ProjectSeen(ctx)
	return func(key string) bool { return seen(LegionProjectOf(key)) }
}

// SeenProjects narrows a read's project filter, nil for every project, to the projects the caller
// sees. It answers a filter that withholds nothing unchanged, and never nil where rows are hidden.
func SeenProjects(ctx context.Context, named []string) []string {
	viewer, held := ViewerFrom(ctx)
	switch {
	case !held || access.SeesEveryRow(viewer):
		return named
	case named == nil:
		return append([]string{}, viewer.Sees...)
	}
	return slices.DeleteFunc(append([]string{}, named...), func(project string) bool { return !slices.Contains(viewer.Sees, project) })
}

// ShownIssueKey is key, the key of an issue that a row names beside its own, or nil where the request's
// viewer does not read that issue's project.
func ShownIssueKey(ctx context.Context, key *string) *string {
	if key == nil || IssueKeySeen(ctx)(*key) {
		return key
	}
	return nil
}

// ProjectRowsSeen is what a statement that binds no argument adds to its where clause to keep only the rows whose
// project the caller sees, with the argument that this binds. column names a row's project. While no project is
// private it adds nothing.
func ProjectRowsSeen(ctx context.Context, column string) (string, []any) {
	viewer, held := ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return "", nil
	}
	return " and " + access.ProjectClause(column, "$1"), []any{access.VisibilityArgument(viewer)}
}

func SeenIssueKeys(ctx context.Context, q store.Queryer, keys []string) ([]string, error) {
	viewer, held := ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) || len(keys) == 0 {
		return keys, nil
	}
	defer AuthTimeOf(ctx).Span()()
	return seenIssueKeysOf(ctx, q, viewer, keys)
}

func seenIssueKeysOf(ctx context.Context, q store.Queryer, viewer model.Viewer, keys []string) ([]string, error) {
	rows, err := q.Query(ctx, `select k.key from unnest($1::text[]) with ordinality k(key, ordinality)
		where not `+access.IssueKeyHiddenClause("k.key", "$2")+`
		order by k.ordinality`, keys, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which issues the caller sees: %w", err)
	}
	seen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which issues the caller sees: %w", err)
	}
	return seen, nil
}

// LegionWaitsSeen reads which of the questions and documents that waits name the reader sees. The function that it
// answers says of one of waits whether they see the question and the document that it names.
func LegionWaitsSeen(ctx context.Context, q store.Queryer, reader model.Viewer, waits []*legion.WaitDetail) (func(*legion.WaitDetail) bool, error) {
	var asks, documents []string
	for _, wait := range waits {
		if wait.Ask != "" {
			asks = append(asks, wait.Ask)
		}
		if wait.ArtifactID != "" {
			documents = append(documents, wait.ArtifactID)
		}
	}
	seen := map[string]bool{"": true}
	if len(asks)+len(documents) != 0 {
		defer AuthTimeOf(ctx).Span()()
		rows, err := q.Query(ctx, `select named.id from unnest($1::text[]) named(id)
				join `+askrows.Sight("$3")+` a on a.id = `+store.CastableUUID("named.id")+` where a.sees
			union all
			select named.id from unnest($2::text[]) named(id)
				join artifacts a on a.id = `+store.CastableUUID("named.id")+` where `+access.DocumentClause("a", "$3"),
			asks, documents, access.VisibilityArgument(reader))
		if err != nil {
			return nil, fmt.Errorf("read which asks and documents the caller sees: %w", err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("read which asks and documents the caller sees: %w", err)
		}
		for _, id := range found {
			seen[id] = true
		}
	}
	return func(wait *legion.WaitDetail) bool { return seen[wait.Ask] && seen[wait.ArtifactID] }, nil
}

func SeenIssues(ctx context.Context, q store.Queryer, keys []string) (map[string]bool, error) {
	keys, err := SeenIssueKeys(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		seen[key] = true
	}
	return seen, nil
}

func MissesProject(ctx context.Context, q store.Queryer, reader model.Viewer) (bool, error) {
	if access.SeesEveryRow(reader) {
		return false, nil
	}
	defer AuthTimeOf(ctx).Span()()
	var every bool
	if err := q.QueryRow(ctx, `select `+access.EveryProjectClause("$1"), access.VisibilityArgument(reader)).Scan(&every); err != nil {
		return false, fmt.Errorf("read whether the caller sees every project: %w", err)
	}
	return !every, nil
}

// CallerMissesProject is MissesProject of the request's caller.
func CallerMissesProject(ctx context.Context, q store.Queryer) (bool, error) {
	if !ViewerHidesRows(ctx) {
		return false, nil
	}
	viewer, _ := ViewerFrom(ctx)
	return MissesProject(ctx, q, viewer)
}

func SpecFormAnswerFor(ctx context.Context, q store.Queryer, read string, root *string, findings []SpecFormFinding, list SpecFormList) (*string, []SpecFormFinding, SpecFormList, error) {
	return specFormHeldFrom(ctx, q, read, root, findings, list, "you")
}

func specFormHeldFrom(ctx context.Context, q store.Queryer, read string, root *string, findings []SpecFormFinding, list SpecFormList, reader string) (*string, []SpecFormFinding, SpecFormList, error) {
	if !ViewerHidesRows(ctx) {
		return root, findings, list, nil
	}
	var named []string
	if root != nil && *root != "" {
		named = append(named, *root)
	}
	for _, term := range list.Terms {
		named = append(named, term.Issue)
	}
	for _, unread := range list.Unread {
		named = append(named, unread.Issue)
	}
	for _, finding := range findings {
		if finding.Issue != "" {
			named = append(named, finding.Issue)
		}
	}
	hidden, err := HiddenIssueKeys(ctx, q, named)
	if err != nil {
		return nil, nil, SpecFormList{}, err
	}
	if root != nil && hidden[*root] {
		root = nil
	}
	list.Terms = slices.DeleteFunc(slices.Clone(list.Terms), func(term specFormTerm) bool { return hidden[term.Issue] })
	list.Unread = slices.DeleteFunc(slices.Clone(list.Unread), func(unread specFormUnread) bool { return hidden[unread.Issue] })
	findings = slices.Clone(findings)
	for index, finding := range findings {
		if hidden[finding.Issue] {
			findings[index].Finding = finding.WithheldFrom(reader)
		}
	}
	var ids []string
	for _, finding := range findings {
		if finding.ArtifactID != read && !slices.Contains(ids, finding.ArtifactID) {
			ids = append(ids, finding.ArtifactID)
		}
	}
	if len(ids) == 0 {
		return root, findings, list, nil
	}
	defer AuthTimeOf(ctx).Span()()
	viewer, _ := ViewerFrom(ctx)
	rows, err := q.Query(ctx, `select a.id::text from artifacts a where a.id::text = any($1) and `+access.DocumentClause("a", "$2"),
		ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, nil, SpecFormList{}, fmt.Errorf("read which documents of the spec form's findings the caller sees: %w", err)
	}
	visible, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, SpecFormList{}, fmt.Errorf("read which documents of the spec form's findings the caller sees: %w", err)
	}
	return root, slices.DeleteFunc(findings, func(finding SpecFormFinding) bool {
		return finding.ArtifactID != read && !slices.Contains(visible, finding.ArtifactID)
	}), list, nil
}

func HiddenIssueKeys(ctx context.Context, q store.Queryer, keys []string) (map[string]bool, error) {
	slices.Sort(keys)
	keys = slices.Compact(keys)
	seen, err := SeenIssueKeys(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	hidden := make(map[string]bool, len(keys))
	for _, key := range keys {
		hidden[key] = true
	}
	for _, key := range seen {
		delete(hidden, key)
	}
	return hidden, nil
}

// WithheldIssueKeys tells which of keys an answer leaves out: the ones the request's viewer does not
// see, and every key where that read fails.
func WithheldIssueKeys(ctx context.Context, q store.Queryer, keys []string) func(string) bool {
	hidden, err := HiddenIssueKeys(ctx, q, keys)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit unverified issue keys from an answer", "route", RouteName(ctx), "error", err)
	}
	return func(key string) bool { return err != nil || hidden[key] }
}

func seenDescendants(ctx context.Context, q store.Queryer, root string, descendants []string) ([]string, error) {
	viewer, held := ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) || len(descendants) == 0 {
		return descendants, nil
	}
	defer AuthTimeOf(ctx).Span()()
	rows, err := q.Query(ctx, `
		with recursive seen as (
			select c.key, 1 as depth from issues c where c.parent_key = $1 and `+access.IssueProjectClause("c.key", "$3")+`
			union
			select c.key, s.depth + 1 from issues c join seen s on c.parent_key = s.key
			where s.depth < $4 and `+access.IssueProjectClause("c.key", "$3")+`
		)
		select key from seen where key = any($2)`, root, descendants, access.VisibilityArgument(viewer), refs.IssueDepthCap)
	if err != nil {
		return nil, fmt.Errorf("read which issues below %s the caller sees: %w", root, err)
	}
	reached, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which issues below %s the caller sees: %w", root, err)
	}
	seen := make(map[string]bool, len(reached))
	for _, key := range reached {
		seen[key] = true
	}
	return slices.DeleteFunc(slices.Clone(descendants), func(key string) bool { return !seen[key] }), nil
}

func DirectPostIDs(ctx context.Context, q store.Queryer, ids []string) (map[string]bool, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select c.id::text from comments c
		where c.id = any($1::uuid[]) and c.issue_key is null and c.artifact_id is null`, ids)
	if err != nil {
		return nil, fmt.Errorf("read which references are direct posts: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which references are direct posts: %w", err)
	}
	direct := make(map[string]bool, len(found))
	for _, id := range found {
		direct[id] = true
	}
	return direct, nil
}

func ReferenceSeen(ctx context.Context) func(project string) bool {
	viewer, held := ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return func(string) bool { return true }
	}
	return func(project string) bool { return project != "" && slices.Contains(viewer.Sees, project) }
}

func (s *Server) RequestViewerOf(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	if lazy, carried := r.Context().Value(RequestViewerKey{}).(*LazyViewer); carried && lazy.Read.Load() {
		if lazy.Err != nil {
			return r, model.Viewer{}, false, ViewerReadRefusal(lazy.Err)
		}
		return r, lazy.Viewer, true, nil
	}
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return r, model.Viewer{}, false, nil
	}
	actor, _, ok := AdmittedCallerOf(r)
	if !ok {
		return r, model.Viewer{}, false, ErrNoAdmittedCaller
	}
	r = RequestWithViewer(r, actor)
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		return r, model.Viewer{}, false, ViewerReadRefusal(err)
	}
	return r, viewer, true, nil
}

func ViewerReadRefusal(err error) error {
	if errors.Is(err, access.ErrUnresolvedActor) {
		return fmt.Errorf("%w: %w", identity.ErrNoIdentity, err)
	}
	return err
}

func (s *Server) HoldOpenViewer(message string, next http.HandlerFunc) http.HandlerFunc {
	return s.HoldForFullMembers(message, s.RequestViewerOf, s.WriteAuthenticationError, next)
}

func (s *Server) HoldForFullMembers(message string, viewerOf func(*http.Request) (*http.Request, model.Viewer, bool, error),
	refuse func(http.ResponseWriter, *http.Request, error), next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, viewer, resolved, err := viewerOf(r)
		if err != nil {
			refuse(w, r, err)
			return
		}
		if err := FullMemberRefusal(message, viewer); resolved && err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func FullMemberRefusal(message string, viewer model.Viewer) error {
	if viewer.Restricted {
		return Errorf(apicode.RestrictedMember, "%s", message)
	}
	return nil
}

// Administers reports whether viewer is one of admins and no limited member.
func Administers(viewer model.Viewer, admins []string) bool {
	return !viewer.Restricted && viewer.Person != "" && slices.Contains(admins, viewer.Person)
}

func AdminReachesCaller(viewer model.Viewer, caller model.Actor, ownSignIn bool, key string, admins []string) bool {
	if !Administers(viewer, admins) {
		return false
	}
	return ownSignIn || key != "" && caller.Credential != nil && slices.Contains(caller.Credential.Projects, key)
}

var SightRows = map[ProjectPathForAPI]sightRow{
	ProjectPathIssueForAPI:    {value: "key", code: apicode.IssueNotFound, noun: "issue"},
	ProjectPathProjectForAPI:  {value: "key", code: apicode.ProjectNotFound, noun: "project"},
	ProjectPathArtifactForAPI: {value: "id", kind: "artifact", code: apicode.ArtifactNotFound, noun: "document"},
	ProjectPathAskForAPI:      {value: "id", kind: "ask", code: apicode.NotFound, noun: "ask"},
	ProjectPathCommentForAPI:  {value: "id", kind: "comment", code: apicode.CommentNotFound, noun: "comment"},
	ProjectPathMessageForAPI:  {value: "id", kind: "comment", code: apicode.MessageNotFound, noun: "message"},
	ProjectPathSessionForAPI:  {value: "session_id", code: apicode.NotFound, noun: "session"},
	ProjectPathResultForAPI:   {value: "id", code: apicode.ResultNotFound, noun: "result"},
}

var (
	sightIssueStatement    = `select ` + access.IssueProjectClause("i.key", "$2") + ` from issues i where i.key = $1`
	sightProjectStatement  = `select ` + access.ProjectClause("p.key", "$2") + ` from projects p where p.key = btrim($1, E' \t\n\r\f\v')`
	sightArtifactStatement = `select ` + access.DocumentClause("a", "$2") + ` from artifacts a where a.id = $1`
	sightCommentStatement  = `select ` + access.CommentClause("c", access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$2"), "$2") + ` from comments c where c.id = $1`
	sightSessionStatement  = `select ` + access.PartyClause(`array['session:' || $1::text]`, "$2")
	sightResultStatement   = `select ` + access.ResultClause("c", "$2") + ` from check_results c where c.id = $1`
)

type sightRow struct {
	value, kind string
	code        apicode.Code
	noun        string
}

func SightNotFound(of ProjectPath, ids *IDRoute) (apicode.Code, string) {
	row, held := SightRows[of]
	if !held {
		return apicode.NotFound, "row not found"
	}
	code, message := row.code, row.noun+" not found"
	if ids != nil && row.kind != "" && ids.Kind == row.kind && !ids.NotFound.IsZero() {
		code = ids.NotFound
		if ids.NotFoundMessage != "" {
			message = ids.NotFoundMessage
		}
	}
	return code, message
}

func ReadSightRow(ctx context.Context, q store.Queryer, of ProjectPathForAPI, path PathValues, viewer model.Viewer) (found, sees bool, err error) {
	defer AuthTimeOf(ctx).Span()()
	read, held := SightRows[of]
	if !held {
		return false, false, fmt.Errorf("api: no sight rule for row kind %d", of)
	}
	value := path.PathValue(read.value)
	if read.value == "id" {
		var valid bool
		value, valid = access.CanonicalID(value)
		if !valid || access.HidesID(ctx, value) {
			return false, false, nil
		}
	} else if of == ProjectPathIssueForAPI && access.HidesIssue(ctx, value) {
		return false, false, nil
	}
	var row pgx.Row
	visibility := access.VisibilityArgument(viewer)
	switch of {
	case ProjectPathIssueForAPI:
		row = q.QueryRow(ctx, sightIssueStatement, value, visibility)
	case ProjectPathProjectForAPI:
		row = q.QueryRow(ctx, sightProjectStatement, value, visibility)
	case ProjectPathArtifactForAPI:
		row = q.QueryRow(ctx, sightArtifactStatement, value, visibility)
	case ProjectPathAskForAPI:
		row = q.QueryRow(ctx, seenAskStatement, value, visibility)
	case ProjectPathCommentForAPI, ProjectPathMessageForAPI:
		row = q.QueryRow(ctx, sightCommentStatement, value, visibility)
	case ProjectPathSessionForAPI:
		row = q.QueryRow(ctx, sightSessionStatement, value, visibility)
	case ProjectPathResultForAPI:
		row = q.QueryRow(ctx, sightResultStatement, value, visibility)
	default:
		return false, false, fmt.Errorf("api: no sight statement for row kind %d", of)
	}
	return ScanSeen(row, "the "+read.noun+" "+value)
}

func StatusProjectSeen(ctx context.Context) func(project string) bool {
	if !ViewerHidesRows(ctx) {
		return nil
	}
	return ProjectSeen(ctx)
}

// ReadsRow reports whether the request's viewer may read the row that path names. While no project
// is private, a full member may, whether or not the row exists.
func (s *Server) ReadsRow(ctx context.Context, of ProjectPathForAPI, path PathValues) (bool, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil || access.SeesEveryRow(viewer) {
		return err == nil, err
	}
	_, reads, err := ReadSightRow(asof.WithoutCut(ctx), s.Deps.Store.Pool, of, path, viewer)
	return reads, err
}
