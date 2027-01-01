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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

func HoldListed(lazy *LazyViewer, token *model.Credential, viewer model.Viewer, listed string) {
	lazy.listed.Store(&listed)
	if access.SeesEveryRow(viewer) {
		return
	}
	at, seen := slices.BinarySearch(viewer.Sees, listed)
	if seen || !viewer.Restricted && (token == nil || !token.ResultsOnly) {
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
		next(w, r.WithContext(context.WithValue(r.Context(), heldForFullMembersKey{}, message)))
	}
}

type heldForFullMembersKey struct{}

type heldToRowKey struct{}

// HoldToRow is ctx with refusalOf, the check that the caller may use the row that the route's path names, for CallerAfterWait
// to repeat.
func HoldToRow(ctx context.Context, refusalOf func(context.Context, model.Viewer) error) context.Context {
	return context.WithValue(ctx, heldToRowKey{}, refusalOf)
}

// CallerAfterWait reads ctx's caller again after a wait and repeats what HoldForFullMembers and HoldToRow hold them to. It
// answers the context to go on with.
func (s *Server) CallerAfterWait(ctx context.Context) (context.Context, error) {
	ctx, viewer, err := SnapshotViewerOf(ctx, s.Database())
	if err == nil {
		err = heldMemberRefusal(ctx, viewer)
	}
	if refusalOf, held := ctx.Value(heldToRowKey{}).(func(context.Context, model.Viewer) error); held && err == nil {
		err = refusalOf(ctx, viewer)
	}
	return ctx, err
}

// heldMemberRefusal is what HoldForFullMembers answers viewer on the route of ctx, and nil on a route that it does not hold.
func heldMemberRefusal(ctx context.Context, viewer model.Viewer) error {
	if message, held := ctx.Value(heldForFullMembersKey{}).(string); held {
		return FullMemberRefusal(message, viewer)
	}
	return nil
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

var SightRows = map[routing.ProjectPath]sightRow{
	routing.ProjectPathIssue:    {value: "key", Code: apicode.IssueNotFound, Noun: "issue"},
	routing.ProjectPathProject:  {value: "key", Code: apicode.ProjectNotFound, Noun: "project"},
	routing.ProjectPathArtifact: {value: "id", Kind: "artifact", Code: apicode.ArtifactNotFound, Noun: "document"},
	routing.ProjectPathAsk:      {value: "id", Kind: "ask", Code: apicode.NotFound, Noun: "ask"},
	routing.ProjectPathComment:  {value: "id", Kind: "comment", Code: apicode.CommentNotFound, Noun: "comment"},
	routing.ProjectPathMessage:  {value: "id", Kind: "message", Code: apicode.MessageNotFound, Noun: "message"},
	routing.ProjectPathSession:  {value: "session_id", Code: apicode.NotFound, Noun: "session"},
	routing.ProjectPathResult:   {value: "id", Code: apicode.ResultNotFound, Noun: "result"},
}

var (
	sightIssueStatement    = sightIssueBy("$2")
	sightProjectStatement  = `select ` + access.ProjectClause("p.key", "$2") + ` from projects p where p.key = btrim($1, E' \t\n\r\f\v')`
	sightArtifactStatement = sightArtifactBy("$2")
	sightCommentStatement  = `select ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$2") + ` from comments c where c.id = $1`
	sightMessageStatement  = `select ` + access.MessageClause("m", "$2") + ` from messages m where m.id = $1`
	sightSessionStatement  = `select ` + access.PartyClause(`array['session:' || $1::text]`, "$2")

	sightResultStatement = `select ` + access.ResultClause("c", "$2") + ` from check_results c where c.id = $1`
)

func sightIssueBy(viewer string) string {
	return `select ` + access.IssueProjectClause("i.key", viewer) + ` from issues i where i.key = $1`
}

func sightArtifactBy(viewer string) string {
	return `select ` + access.DocumentClause("a", viewer) + ` from artifacts a where a.id = $1`
}

var (
	sightIssueNowStatement    = sightNow(sightIssueBy)
	sightArtifactNowStatement = sightNow(sightArtifactBy)
)

func sightNow(statement func(viewer string) string) string {
	const viewer = `(select arg from sight_visibility)`
	return `with sight_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
		select ` + viewer + `, (` + statement(viewer) + `)`
}

// QueueSightNow queues a read of what the caller of a request may see now, whether the issue or the
// document that its path names is there, and whether they may see it. answer is given the three once
// the batch has run, and its error ends the batch. So a list whose first batch takes its snapshot
// tests its owner in no round trip of its own.
func QueueSightNow(ctx context.Context, b *pgx.Batch, of ProjectPathForAPI, path PathValues, answer func(viewer model.Viewer, found, sees bool) error) error {
	statement, held := map[ProjectPathForAPI]string{
		ProjectPathIssueForAPI: sightIssueNowStatement, ProjectPathArtifactForAPI: sightArtifactNowStatement,
	}[of]
	if !held {
		return fmt.Errorf("api: no sight of row kind %d in a batch", of)
	}
	credential, err := CredentialArgumentIn(ctx)
	if err != nil {
		return err
	}
	b.Queue(statement, path.PathValue(SightRows[of].value), string(credential)).QueryRow(func(row pgx.Row) error {
		var encoded []byte
		var sees *bool
		if err := row.Scan(&encoded, &sees); err != nil {
			return fmt.Errorf("read whether the caller sees the %s now: %w", SightRows[of].Noun, err)
		}
		viewer, err := access.ArgumentViewer(encoded)
		if err != nil {
			return err
		}
		return answer(viewer, sees != nil, sees != nil && (*sees || access.SeesEveryRow(viewer)))
	})
	return nil
}

type sightRow struct {
	value, Kind string       `json:"-" dispatch:"private"`
	Code        apicode.Code `json:"-" dispatch:"private"`
	Noun        string       `json:"-" dispatch:"private"`
}

func ReadSightRow(ctx context.Context, q store.Queryer, of routing.ProjectPath, path PathValues, viewer model.Viewer) (found, sees bool, err error) {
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
	} else if of == routing.ProjectPathIssue && access.HidesIssue(ctx, value) {
		return false, false, nil
	}
	var row pgx.Row
	visibility := access.VisibilityArgument(viewer)
	switch of {
	case routing.ProjectPathIssue:
		row = q.QueryRow(ctx, sightIssueStatement, value, visibility)
	case routing.ProjectPathProject:
		row = q.QueryRow(ctx, sightProjectStatement, value, visibility)
	case routing.ProjectPathArtifact:
		row = q.QueryRow(ctx, sightArtifactStatement, value, visibility)
	case routing.ProjectPathAsk:
		row = q.QueryRow(ctx, seenAskStatement, value, visibility)
	case routing.ProjectPathComment:
		row = q.QueryRow(ctx, sightCommentStatement, value, visibility)
	case routing.ProjectPathMessage:
		row = q.QueryRow(ctx, sightMessageStatement, value, visibility)
	case routing.ProjectPathSession:
		row = q.QueryRow(ctx, sightSessionStatement, value, visibility)
	case routing.ProjectPathResult:
		row = q.QueryRow(ctx, sightResultStatement, value, visibility)
	default:
		return false, false, fmt.Errorf("api: no sight statement for row kind %d", of)
	}
	return ScanSeen(row, "the "+read.Noun+" "+value)
}

func StatusProjectSeen(ctx context.Context) func(project string) bool {
	if !ViewerHidesRows(ctx) {
		return nil
	}
	return ProjectSeen(ctx)
}

// ReadsRow reports whether the request's viewer may read the row that path names. While no project
// is private, a full member may, whether or not the row exists.
func (s *Server) ReadsRow(ctx context.Context, of routing.ProjectPath, path PathValues) (bool, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil || access.SeesEveryRow(viewer) {
		return err == nil, err
	}
	_, reads, err := ReadSightRow(asof.WithoutCut(ctx), s.Deps.Store.Pool, of, path, viewer)
	return reads, err
}
