package api

// project_scope.go answers what a write is about to touch — which project does the object it
// addresses belong to, and which session does its path name? — and refuses a caller whose
// credential does not cover that project, or proves another session. owner.go is not this: it
// resolves collaboration ownership, the issue, unlinked document or project a comment, an ask or
// an event hangs from and whether that owner is still open, and decides no authority at all.
// These resolvers decide authority.
//
// The project check and the session check run in one place — withinProjectScope and
// withinSessionScope, which register wraps around every route whose method is not GET, in front
// of the handler — rather than in each route that writes. Some writes are also checked in their
// handlers, among them the issue create and the going request, on the project their body names,
// and a write that names a parent or a `blocked_by` target of another project, on that issue
// (below); and gateV2Authorities holds each session some /api/v2 writes name to the session the
// credential proved (sessionAddressing). Two things make a pre-handler read sound:
//
//   - Nothing moves an object between projects. An issue's, an artifact's, an ask's, a comment's
//     and a message's project is written when the row is inserted and updated by no route: no
//     update of issues, artifacts, asks, comments or messages sets project_key or issue_key
//     outside the migrations and the tests, and the three writes that take another issue's
//     project into account move nothing: a rank neighbour, a parent and a `blocked_by` target
//     may each be an issue of any project, a rank neighbour one of another project where the
//     writer's view sees it (boardrank's neighbourStatement). The write asks
//     access.CredentialCovers about a parent or a target of another project itself, because this
//     check reads the project of the object the path names and no key in the body. So the
//     project this check reads before the handler runs is the project of the object the handler
//     writes, and the check needs no transaction to keep that project fixed. That project's
//     visibility, which the check reads with it, can change before the handler writes; a status
//     change decides its issue's scope again under its owner locks (planStatusChangeUnderLocks).
//     A rank move between two neighbours of one rank also rewrites the rank of each issue of that
//     rank from the one it lands before onward, of any project and whoever may see it
//     (boardrank.Plan's Run), keeping every issue's place in the one board order, and no check of
//     the caller's projects limits that rewrite.
//   - The check is a no-op for a credential that carries no project: a browser cookie, a personal
//     agent token, a Kubernetes service-account token and the shared token name none, and so does
//     every access token the broker issues that brokerTokenActor gives no Project. Those the
//     broker scopes to a person rather than to one project, each read under the project scope
//     `person` (ciphertoken.Caller.ProjectScope), are a dev box session's, a person's pod's and a
//     Dispatch sign-in's, unscoped here; an approve-only token, which refuseLimitedToken holds to
//     the routes that state ApproveOnly; and a machine's that names a service and no person, whose
//     every write is refused, on a row that states OAuth scopes by the scope gate further out
//     (gateRouteScopes), since it holds no scope, and on every other by writeNeedsASignedInPerson
//     below. Another is the `named` token of an account entry that names no project
//     (`<service account>==<person>`, the shared public-session account's), which names its
//     person and writes wherever Dispatch's own rules let it (brokerTokenActor). Another is the
//     `named` token of an account entry that names no person either (`<service account>==`),
//     which names the account as its service and writes the same way, recorded under that
//     account. Another is a job's `public` token, which names its job's identity as its service
//     and no person, carries the private projects its list names, which no check here reads, and
//     writes wherever Dispatch's own rules let a token naming no project:
//     writeNeedsASignedInPerson lets it write, and a write that belongs to the deployment is not
//     refused here. Another is the read entry's token, which carries `project_scope` `none` and
//     the scope `read` alone and names a service and no person. It never reaches this check but
//     on a caller-introspection POST, and nor does any other
//     read-only credential (a token narrowed to reading, which may name the project it reads as,
//     or an account it would have written as): the limited-token gate register puts outside it
//     answers every such credential 403 READ_ONLY_TOKEN on every route outside the read class
//     but a caller-introspection route, every other write among them (refuseLimitedToken,
//     routeDecl.Read). A caller-introspection POST lets a read-only token reach the write
//     layers, where signInRequired returns false. A job's `named` token is no such credential: it
//     carries the one project its entry names, and the check below judges it as it judges a
//     person's named token for that project.
//
// An ordinary credential naming one project can write other public projects. Results and
// delegated writes are restricted to their one project through access.CredentialCovers;
// computations retain ordinary read visibility. Each resolver reads the target's visibility
// in the same statement as its project.
// A target of a private project that the credential does not name gets the refusal of a target
// that resolves to nothing: an object that the caller cannot see answers as one that does not
// exist. A target that resolves to no project at all, or to nothing at all — no such row, or an
// id Postgres will not read as a uuid — is refused, so the check fails closed. Each resolver reads
// the value the prefix layer left, the one the handler behind it reads too: an id written as a
// unique prefix is the whole id by the time either reads it, a whole uuid written in another
// spelling uuid.Parse reads is its canonical spelling (canonicalizeUUIDPath), and anything else is
// the path value as written (resolveIDPrefixes, which register wraps outside this check for
// exactly that reason). So the parser that decides what this check resolved is the parser the
// handler then addresses its row by, and the two cannot disagree about which object a path
// names: Go's uuid.Parse refuses spellings Postgres accepts (a hyphen after any group of four
// digits), and a check that resolved nothing where the handler resolves a row would be a write
// nothing judged.
//
// Failing closed does not hide which ids exist, and does not claim to. A target of another
// project that the credential covers reaches its handler. A target that resolves to nothing gets
// this refusal, and so does an object of a private project that the credential does not name. So
// a scoped caller can tell an object it may write from an id nobody holds, but not an id nobody
// holds from an object it cannot see. Nothing is read out that way: no GET route is
// project-scoped. What a caller sees is the sight gate's to hold, on every read and, just outside
// this check, on a write (sight.go), except the write of a project's row (scopeProject) by a
// credential that names a project, which the gate holds to no class and leaves to this check
// (holdsEveryCaller).
//
// Beside the list, this check holds three kinds of write to what its caller reads now: one whose
// path names a document by its id (readsDocumentByID), one whose path names an ask by its id, and a
// comment's create on an issue. There a document of a private project that the credential names,
// whose caller does not read that project (requestViewer, the read the document check behind
// reuses), gets this refusal too, so it answers as an id no document has, the answer the document
// check gives every other caller (withinSeenDocument); and so do an ask and an issue the
// hidden-target layer outside marked (withinSeenTarget), which answer as an id no ask has and a
// key no issue has. On every other write of a project's row (scopeProject) the credential's
// list decides here (access.CredentialCovers), read as restricted for a results token, a
// delegated write and a restricted member's token (requestViewer's member kind), and the check
// holds the write to no project its caller reads: a token naming a private project, held by a
// person that the project's access list does not name, passes this check. A document such a
// write names by its issue's or its project's key is then the document check's to answer, with
// the 404 of a document, an issue or a project that does not exist, where a key nobody holds gets
// this refusal; and its other writes of the project's issues, comments, messages and results
// reach their handlers, a gap left to row security. A write that belongs to the deployment
// (scopeDeployment) is refused to every credential that names a project, whatever its list
// (PROJECT_SCOPE_DEPLOYMENT).
//
// A third check stands outside both, in front of every mutating row whatever its class
// (writeNeedsASignedInPerson): a broker credential that names a service and no person writes only
// when its project scope is `named` or `public`: the two shapes of a job's token, which the
// exchange mints from an entry that names the job's identity and its projects and no person, and
// under `named` the token of an account entry that names no person and no project, whose service
// is that account. Every other broker credential naming no person that may write is refused: on a
// row that states OAuth scopes by the scope gate further out, 403 OAUTH_SCOPE_REQUIRED, since it
// holds no scope (gateRouteScopes), and on every other row by this check, SIGN_IN_REQUIRED. A
// read-only one is refused 403 READ_ONLY_TOKEN further out (refuseLimitedToken), but on a
// caller-introspection POST, which reaches this check, it passes (signInRequired). The rule names
// the scopes that write rather than the one that does not, so it fails closed: today the one other
// scope a token that may write brings to it is `person`, a machine nobody has signed in on, and a
// project scope the broker answers later is refused until this rule names it.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// brokerCredentialActor is the caller an access token the secrets broker issued decided, and
// whether this request presents one that resolved at all. Every other credential answers false
// without resolving anything: a browser cookie, a personal agent token, a Kubernetes
// service-account token and the shared token each name no project and prove no session, so a
// request presenting no DPoP-bound token is outside both checks. A credential that does not
// resolve is outside them too: its refusal is written further in, by the keyed layer for a keyed
// write and by the handler for any other.
func (s *server) brokerCredentialActor(r *http.Request) (model.Actor, bool) {
	if _, presented := ciphertoken.Presented(r); !presented {
		return model.Actor{}, false
	}
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return model.Actor{}, false
	}
	return actor, true
}

// callerProject is the one project this request's credential names, and whether it names one
// at all. Only an access token the secrets broker issued for a named project carries one
// (model.Actor.Project, set by brokerTokenActor from the token and never from a body). Such a
// caller writes every project that access.CredentialCovers covers, not only the one it names.
func (s *server) callerProject(r *http.Request) (string, bool) {
	actor, resolved := s.brokerCredentialActor(r)
	if !resolved || actor.Project == nil || *actor.Project == "" {
		return "", false
	}
	return *actor.Project, true
}

// callerSession is the session this request's credential proved, and whether it proved one at
// all. A broker-issued token is the only credential that does: the broker binds it to one
// session and brokerTokenActor takes that session from the token, never from a body. Every
// other credential proves none — a cookie, a personal token, a Kubernetes service-account token
// and the shared token each leave the session to the body — and is outside this check.
func (s *server) callerSession(r *http.Request) (string, bool) {
	actor, resolved := s.brokerCredentialActor(r)
	if !resolved || actor.Kind != "session" || actor.ID == "" {
		return "", false
	}
	return actor.ID, true
}

// projectResolver answers the project a request's addressed object belongs to, and whether that
// project is private, read in one statement. An empty project with no error means the address
// resolved to no project: an object that belongs to none, a target that does not exist, or an id
// Postgres will not read as a uuid.
type projectResolver func(ctx context.Context, q queryer, r *http.Request) (project string, private bool, err error)

// resolverOf is the resolver of the object a route's path names (routeRow.ProjectOf), and whether
// it names one at all. Every row the table classes scopeProject names one; undecidableWrites
// holds the table to that and register refuses to mount a table that breaks it, so a mounted
// scopeProject row always resolves.
func (s *server) resolverOf(of projectPath) (projectResolver, bool) {
	switch of {
	case projectPathIssue:
		return s.projectOfIssue, true
	case projectPathProject:
		return s.projectOfProject, true
	case projectPathArtifact:
		return s.projectOfArtifact, true
	case projectPathAsk:
		return s.projectOfAsk, true
	case projectPathComment:
		return s.projectOfComment, true
	case projectPathMessage:
		return s.projectOfMessage, true
	case projectPathResult:
		return s.projectOfCheckResult, true
	case projectPathMarkedDocument:
		return s.projectOfMarkedDocument, true
	}
	return nil, false
}

// projectPathOf is the object a pattern names, read from its shape: the issue of /issues/{key},
// the project of /projects/{key}, and the artifact, ask, comment, message or check result of
// /<kind>/{id}, each with anything under it, and the session of the upload into its conversation,
// /agents/{session_id}/artifacts, under /api/v1, under /api/v2 or with no version prefix, as a
// routeRow states its pattern. v1Route copies it onto a /api/v1 route's ProjectOf column, and
// mountRow onto a row's that names no object of its own.
func projectPathOf(pattern string) projectPath {
	for _, prefix := range []string{versionPrefix(apiV1), versionPrefix(apiV2)} {
		if after, versioned := strings.CutPrefix(pattern, prefix); versioned {
			pattern = after
			break
		}
	}
	switch {
	case addresses(pattern, "/issues/{key}"):
		return projectPathIssue
	case addresses(pattern, "/projects/{key}"):
		return projectPathProject
	case addresses(pattern, "/artifacts/{id}"):
		return projectPathArtifact
	case addresses(pattern, "/asks/{id}"):
		return projectPathAsk
	case addresses(pattern, "/comments/{id}"):
		return projectPathComment
	case addresses(pattern, "/messages/{id}"):
		return projectPathMessage
	case addresses(pattern, "/results/{id}"):
		return projectPathResult
	case pattern == "/agents/{session_id}/artifacts":
		return projectPathSession
	}
	return projectPathNone
}

// secondProjectResolverFor is the resolver of a second project that a route's write is appended
// to, beside the project of the object its path names, or nil for a route that writes one
// project's objects alone. A retraction is appended to the result's check's issue, which a parent
// of another project can put in another project than the result's own issue
// (projectOfRetractedCheck). Asking it here, before the keyed layer and the handler, gives a check
// of a private project the answer of a result that does not exist, header and stored key alike.
func (s *server) secondProjectResolverFor(route apiRoute) projectResolver {
	if route.ProjectOf == projectPathResult {
		return projectOfRetractedCheck
	}
	return nil
}

// addresses answers whether pattern addresses the object prefix names: that object itself, or
// anything under it.
func addresses(pattern, prefix string) bool {
	return pattern == prefix || strings.HasPrefix(pattern, prefix+"/")
}

// projectOfIssue reads the project of the issue the path names and that project's visibility
// (issueProject).
func (s *server) projectOfIssue(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return issueProject(ctx, q, r.PathValue("key"))
}

// issueProject reads the project of the issue key and whether that project is private, in one
// statement. An empty project with no error means that no issue has the key (scanProjectKey). It
// serves the pre-handler check of an issue's address (projectOfIssue), the subscriber routes' hold
// of their issue to the projects the caller sees (requireSeenIssue), the results routes' check of
// a check's issue (checkIssueProject), a status change's check of its named issue under its locks
// (planStatusChangeUnderLocks), and the reads under the locks of a parent (validateIssueParent)
// and of a blocked_by target (writeBlockedBy). A write check that needs more of the issue's row
// reads the project and its visibility in a statement of its own, as a create's read of its
// parent under its locks does (readCreateParent).
// It names public's tables, so a read of the document check under a request's cut reads the
// present rows, as access.VisibleProjectsSQL does, and no shadow of them: nothing moves an issue
// between projects.
func issueProject(ctx context.Context, q queryer, key string) (project string, private bool, err error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select i.project_key, p.visibility = 'private'
		from public.issues i
		join public.projects p on p.key = i.project_key
		where i.key = $1
	`, key))
}

// projectOfProject is the one-row read the other resolvers make, against the projects table
// itself: a project's own key is the project it belongs to, and a key no project has resolves
// to none. It reads the key and the visibility alone rather than going through loadProject, whose
// 404 this would only have to undo.
func (s *server) projectOfProject(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return scanProjectKey(q.QueryRow(ctx, `select key, visibility = 'private' from public.projects where key = $1`, r.PathValue("key")))
}

// projectOfArtifact reads the project of the artifact the path's {id} names (artifactProject).
func (s *server) projectOfArtifact(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return artifactProject(ctx, q, r.PathValue("id"))
}

// artifactProject reads the project_key every artifact carries (docs.ArtifactColumns), which is
// its issue's for an issue document and its own for a project document, and that project's
// visibility. An agent conversation's artifact carries none, so it resolves to no project and a
// project-scoped caller is refused it. An id Postgres reads as no uuid (postgresUUID) is no
// artifact's, so it resolves to no project and reads nothing: a route that takes such an id
// refuses it itself, before it uses the database (TestArtifactIDRoutesValidateBeforeDatabaseUse).
// Every spelling Postgres reads as a uuid is read, so this resolves the artifact each handler's
// query resolves (TestAProjectScopedTokenWritesAnotherProjectsObjects).
func artifactProject(ctx context.Context, q queryer, id string) (string, bool, error) {
	if _, ok := postgresUUID(id); !ok {
		return "", false, nil
	}
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(a.project_key, ''), coalesce(p.visibility = 'private', false)
		from public.artifacts a
		left join public.projects p on p.key = a.project_key
		where a.id = $1
	`, id))
}

// postgresUUID answers the canonical form (lower case, 8-4-4-4-12) of value when Postgres's uuid
// input reads value as a uuid, and false when it reads none. It reads what that input reads: 32
// hex digits of either case, a single optional hyphen after any group of four digits but the
// last, and the whole optionally between a brace and its closing brace. Go's uuid.Parse reads
// fewer spellings (no hyphen after every four digits) and some Postgres refuses (a urn:uuid:
// prefix), so a check that reads an id a handler's query reads uses this, not uuid.Parse.
func postgresUUID(value string) (string, bool) {
	if strings.HasPrefix(value, "{") {
		if !strings.HasSuffix(value, "}") {
			return "", false
		}
		value = value[1 : len(value)-1]
	}
	digits := make([]byte, 0, 32)
	for index := range len(value) {
		c := value[index]
		switch {
		case c == '-' && len(digits) > 0 && len(digits)%4 == 0 && len(digits) < 32 && value[index-1] != '-':
		case len(digits) < 32 && ('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'):
			digits = append(digits, c|0x20)
		default:
			return "", false
		}
	}
	if len(digits) != 32 || strings.HasSuffix(value, "-") {
		return "", false
	}
	return string(digits[:8]) + "-" + string(digits[8:12]) + "-" + string(digits[12:16]) + "-" + string(digits[16:20]) + "-" + string(digits[20:]), true
}

// projectOfMarkedDocument reads the project of the document a mark's path names
// (artifactProject), and resolves a mark of any other kind to no project.
func (s *server) projectOfMarkedDocument(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	if r.PathValue("kind") != "document" {
		return "", false, nil
	}
	return artifactProject(ctx, q, r.PathValue("id"))
}

// projectOfAsk resolves an ask's owner project and visibility through askedOfPersonJoins. An ask
// belongs to an issue or a document, and takes that owner's project.
func (s *server) projectOfAsk(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return askProject(ctx, q, r.PathValue("id"))
}

func askProject(ctx context.Context, q queryer, id string) (string, bool, error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from asks a`+inboxsql.AskedOfPersonJoins+`
		where a.id = $1
	`, id))
}

// projectOfComment is one hop to the comment's issue or document, since the comments table holds
// no project of its own (store/migrations/0001_init.up.sql, 0009_project_artifacts.up.sql).
func (s *server) projectOfComment(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return commentProject(ctx, q, r.PathValue("id"))
}

func commentProject(ctx context.Context, q queryer, id string) (string, bool, error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from comments c
		left join issues i on i.key = c.issue_key
		left join artifacts ar on ar.id = c.artifact_id`+inboxsql.OwnerProjectJoin+`
		where c.id = $1
	`, id))
}

// projectOfMessage is the same one hop for a message, which hangs from an issue or from nothing
// at all: a direct message between a person and a session belongs to no project, so it resolves
// to none here, and the two routes a session answers its own delivery on are classed
// scopeSession rather than this.
func (s *server) projectOfMessage(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return messageProject(ctx, q, r.PathValue("id"))
}

func messageProject(ctx context.Context, q queryer, id string) (string, bool, error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from messages m
		left join issues i on i.key = m.issue_key
		left join projects p on p.key = i.project_key
		where m.id = $1
	`, id))
}

// projectOfCheckResult is one hop to the project of the issue the result was recorded on,
// since the check_results table holds no project of its own
// (store/migrations/20261102122200_check_results.up.sql). It reads issue_key and not
// check_issue_key: a result recorded on a child against a parent's check belongs to the child.
// The two issues can be of different projects, since an issue's parent may be of another
// project, so a retraction asks access.CredentialCovers about a check of another project itself
// (retractCheckResult), as the record route does (readResultRequest).
func (s *server) projectOfCheckResult(ctx context.Context, q queryer, r *http.Request) (string, bool, error) {
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from check_results c
		left join issues i on i.key = c.issue_key
		left join projects p on p.key = i.project_key
		where c.id = $1
	`, r.PathValue("id")))
}

// checkIssueProject reads the project of a check's issue, checkIssue, and whether that project is
// private, for a caller whose credential names one project, caller. An issue with no row resolves
// to no project and is refused, failing closed as the pre-handler check does.
func checkIssueProject(ctx context.Context, q queryer, caller, checkIssue string) (string, bool, error) {
	project, private, err := issueProject(ctx, q, checkIssue)
	if err != nil {
		return "", false, err
	}
	if project == "" {
		return "", false, errorf(apicode.ProjectScope,
			"this request's credential names project %s, and the check's issue %s belongs to no project", caller, checkIssue)
	}
	return project, private, nil
}

// projectVisibility reads whether the project key is private, and whether any project has that
// key: the one-statement read of a write whose project its body names (createIssue,
// createGoingRequest).
func projectVisibility(ctx context.Context, q queryer, key string) (private, found bool, err error) {
	err = q.QueryRow(ctx, `select visibility = 'private' from projects where key = $1`, key).Scan(&private)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return private, true, nil
}

// scanProjectKey reads a resolver's two columns, the project and whether it is private, answering
// no project for a target that does not resolve rather than an error: no such row, or a path
// value Postgres will not read as a uuid (SQLSTATE 22P02, which it reports as it binds the
// parameter). Those are the ids a handler answers 404 or 400 for, and withinProjectScope refuses
// them to a project-scoped caller rather than letting that answer out.
func scanProjectKey(row pgx.Row) (string, bool, error) {
	var project string
	var private bool
	if err := row.Scan(&project, &private); err != nil {
		if unaddressed(err) {
			return "", false, nil
		}
		return "", false, err
	}
	return project, private, nil
}

// unaddressed answers whether err means the target resolves to no row at all, which is the
// handler's answer to make for an unscoped caller and a refusal for a scoped one. Every
// resolver reads its one column itself, so what reaches this is Postgres's own answer and never
// a refusal some loader already wrote a status onto.
func unaddressed(err error) bool {
	return errors.Is(err, pgx.ErrNoRows) || store.ReadSQLState(err).Is(pgerrcode.InvalidTextRepresentation)
}

// withinProjectScope runs the project check in front of one mutating route's handler. The row's
// class is decided once here, at mount, as withinSessionScope decides its own: a class this
// check does not cover returns the handler unchanged, so no route it leaves alone pays for it.
//
// For a caller whose credential names no project, a covered route costs one header read and
// calls the handler. For one that names a project, the check resolves the target's project and
// that project's visibility. A target of a project that access.CredentialCovers covers reaches
// the handler, whichever project the credential names. A results token's credential is read as
// restricted there, so its one project narrows every project it reaches: it writes the results of
// that project alone. A target that resolves to no project or to nothing is refused, so the check
// fails closed, and an object of a private project that the credential does not name gets that
// same refusal.
// A write whose path names a document or an ask by its id, and a comment's create on an issue, is
// held to its caller's own projects too, as the file comment says. A restricted member's token is
// read as restricted as a results token is, as its person reads the projects it is listed on
// alone: its write of a public project's row it does not list is refused as one outside its scope.
func (s *server) withinProjectScope(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	switch route.Scope {
	case scopeProject:
		resolve, addressed := s.resolverOf(route.ProjectOf)
		second := s.secondProjectResolverFor(route)
		namesDocumentByID := readsDocumentByID(route, documentRowOf(route))
		if !addressed {
			// Nothing mounts such a row: undecidableWrites names it and register refuses the
			// table holding it. A project-scoped caller is refused it here all the same, so
			// what stands between that caller and a write nothing judged is this check rather
			// than a panic somewhere else.
			return func(w http.ResponseWriter, r *http.Request) {
				covers, scoped := s.callerProject(r)
				if !scoped {
					handler(w, r)
					return
				}
				s.writeHandlerError(w, r, projectScopeRefusal(r, route, covers))
			}
		}
		return func(w http.ResponseWriter, r *http.Request) {
			covers, scoped := s.callerProject(r)
			if !scoped {
				handler(w, r)
				return
			}
			caller, _ := s.brokerCredentialActor(r)
			r = requestWithViewer(r, caller)
			viewer, err := s.requestViewer(r.Context())
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			// Delegated answer writes and a CI run's results belong to their one project, so a
			// results token's or a delegated write's one project narrows every project it reaches,
			// private or not, as a restricted member's list does (access.CredentialCovers;
			// routeDecl.ResultsScope, spec_results.go). A restricted member's token narrows them so
			// too, as its person reads the projects it is listed on alone. A computation remains a
			// read, and any other named token's list narrows the private projects alone, as the
			// file comment says.
			credential := access.Credential{Listed: []string{covers}, Restricted: resultsOnlyRequest(r) || viewer.Restricted || (delegatedRequest(r) && !route.DelegationRead)}
			belongsTo, private, err := resolve(r.Context(), s.deps.Store.Pool, r)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			// An object that belongs to no project, a row that is not there, or an id Postgres
			// will not read: refusing these is what makes the check fail closed. An object of a
			// private project that the credential does not name gets the same answer, so the
			// caller cannot tell it from an id nobody holds, and so does an ask or an issue its
			// caller does not see, which the hidden-target layer outside marked
			// (withinSeenTarget). The check does not hide which ids exist, and it does not claim
			// to (the file comment).
			if belongsTo == "" || hidesPathTarget(r) || !access.CredentialCovers(credential, belongsTo, private) {
				s.writeHandlerError(w, r, projectScopeRefusal(r, route, covers))
				return
			}
			if namesDocumentByID && private && !viewerReads(viewer, belongsTo) {
				// The file comment's write of a document by its id, held to what its caller reads,
				// answered as a target that resolves to nothing is, a delegated write's refusal
				// included. The document check behind reads the projects this reads
				// (withRequestViewer).
				s.writeHandlerError(w, r, projectScopeRefusal(r, route, covers))
				return
			}
			if second != nil {
				checkProject, checkPrivate, err := second(r.Context(), s.deps.Store.Pool, r)
				if err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
				if checkProject == "" || !access.CredentialCovers(credential, checkProject, checkPrivate) {
					s.writeHandlerError(w, r, projectScopeRefusal(r, route, covers))
					return
				}
			}
			handler(w, r)
		}
	case scopeDeployment:
		return func(w http.ResponseWriter, r *http.Request) {
			covers, scoped := s.callerProject(r)
			if !scoped {
				handler(w, r)
				return
			}
			writeError(w, r, apicode.ProjectScopeDeployment, fmt.Sprintf(
				"this request's credential names project %s, and %s %s belongs to the deployment rather than to a project",
				covers, route.Method, route.Pattern))
		}
	default:
		// A write that belongs to the calling session (scopeSession, held to its own session by
		// withinSessionScope), the issue create and the going request, whose project each
		// handler reads from the body (scopeProjectInBody), and a row that writes nothing at
		// all (scopeNoWrite).
		return handler
	}
}

// outsideProjectScopeError is the refusal of a write whose target resolves to no project or to
// nothing, to a caller whose credential names the one project covers. It names that project and
// nothing of the credential itself. It names no project of the target, since there is none to
// name and an invented one would say something about what exists. withinProjectScope answers it
// before a handler runs, also for an object of a private project that the credential does not
// name, retractCheckResult answers it for a check of such a project
// (refuseRetractionOfUncoveredCheck), and planStatusChangeUnderLocks answers it for a named issue
// whose project turned private after withinProjectScope, so each answers as for a target that does
// not exist. Each writes this one value through writeHandlerError, so the answers cannot drift.
func outsideProjectScopeError(covers string) *apiError {
	return errorf(apicode.ProjectScope,
		"this request's credential names project %s, and this write resolves to no project", covers)
}

// withinSessionScope runs the session check in front of one mutating route's handler. A row
// classed scopeSession whose pattern addresses a session by id belongs to that session alone,
// so a caller whose credential proved a session — a broker-issued token, the one credential
// that proves one — may address only its own. Every other credential proves no session and
// names one in the body where a route needs it, so the check leaves it to the handler, which is
// the rule those routes have always kept.
//
// A row that declares OAuth scopes passes whatever session the credential proved, because those
// rows are the person's own writes into someone else's conversation:
// `POST /api/v1/agents/{session_id}/messages` and `PUT /api/v1/me/agents/{session_id}/state`
// need the `person` scope (its route's OAuthScopes), and a person writing to a session is by design writing
// into a session that is not theirs. Without this a person's own broker-issued credential could
// only ever address the session it was issued for, which is nobody's conversation but its own.
// The row decides it, not the request: gateRouteScopes stands ahead of this wrapper and has
// already refused every credential that does not hold the row's whole set, so on a row that
// declares any, the caller holds them. A row that declares none is open to every authenticated
// caller, and this check refuses a session other than the one it proved as it always did.
//
// Every other row returns the handler unchanged, so no route it does not cover pays for it. A
// /api/v2 row whose path names a session for one kind of object alone, or whose body names
// several, is held by gateV2Authorities (sessionAddressing) to the session the credential proved,
// and there the row's OAuth scopes exempt nothing (refusesSessionOtherThanProved): the agent
// marks of PATCH /api/v2/me/marks/{kind}/{id} and PATCH /api/v2/me/marks need the person scope,
// and a broker token of one session that holds it is still refused 403 SESSION_SCOPE for another
// session's agent mark (c-authority of dispatch://INFRA-4071).
func (s *server) withinSessionScope(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !addressesOneSession(route) {
		return handler
	}
	// The closure holds this copy rather than the parameter, which, held, would be moved to the
	// heap on every call, for the routes returned unwrapped above too.
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		if s.refusesAnotherSession(w, r, mounted, r.PathValue(mounted.SessionPath)) {
			return
		}
		handler(w, r)
	}
}

// refusesAnotherSession holds one session a route's write goes into, addressed, to the rule
// withinSessionScope's comment gives: on a row that declares no OAuth scopes it refuses as
// refusesSessionOtherThanProved does, and on a row that declares any it writes nothing and
// reports false.
func (s *server) refusesAnotherSession(w http.ResponseWriter, r *http.Request, route apiRoute, addressed string) bool {
	return len(route.OAuthScopes) == 0 && s.refusesSessionOtherThanProved(w, r, route, addressed)
}

// refusesSessionOtherThanProved holds one session a route's write goes into, addressed, to the
// session the caller's credential proved, whatever OAuth scopes the row declares: it answers 403
// SESSION_SCOPE and reports true when the credential proved a session other than addressed, and
// otherwise writes nothing and reports false. The refusal names the route and addressed, which the
// request itself names, and not the session the credential proved, which only the token carries:
// it points the caller at GET /api/v1/whoami, which names that session, as the
// ACTOR_SESSION_MISMATCH refusals do (bearerSessionActor). A credential that proves no session
// (callerSession) is held to none. gateV2Authorities holds each session a /api/v2 body names to
// it (sessionAddressing), and refusesAnotherSession holds a path's session to it on a row that
// declares no OAuth scopes.
func (s *server) refusesSessionOtherThanProved(w http.ResponseWriter, r *http.Request, route apiRoute, addressed string) bool {
	proved, provedOne := s.callerSession(r)
	if !provedOne || addressed == proved {
		return false
	}
	writeError(w, r, apicode.SessionScope, fmt.Sprintf(
		"this request's credential acts for a session of its own. %s %s writes into session %s. GET /api/v1/whoami names the credential's session",
		route.Method, route.Pattern, addressed))
	return true
}

// addressesOneSession answers whether route is a write to the rows of the one session its path
// names: the scopeSession rows whose path names a session (routeRow.SessionPath; a v1 route's
// {session_id}).
func addressesOneSession(route apiRoute) bool {
	return route.Scope == scopeSession && route.SessionPath != ""
}

// writeNeedsASignedInPerson refuses every write by a caller whose broker-issued credential names
// a service and no person and may write, unless its project scope is `named` or `public`: the two
// shapes of a job's token, which the secrets broker's exchange mints from a job entry that names
// the job's identity, its projects and no person, and, under `named`, the token of an exchange
// account entry that names no person and no project, whose service is that account
// (brokerTokenActor). Such a token writes as its session, for its service, and the project check
// judges a `named` one naming a project as it judges a person's named token for that project. The
// refusal is here, in front of every mutating row whatever its class, rather than in each route,
// for the reason the two checks above are: a route added later is covered by the table it joins
// and not by a line someone remembered to write.
//
// The rule names the scopes that write and refuses every other, so it fails closed. The verifier
// lets one other such token that may write reach it, under `person` (ciphertoken.Caller): an
// access token the broker issued to a machine nobody has signed in on. Such a caller may read
// everything its session may read. What it may not do is write, because nobody signed in on that
// machine and no entry named it a job's; a session that accepted a delivery or answered an ask
// under it would write for a machine nobody stands behind. The refusal's message names
// `agent-secrets login`, the command that signs a person in on that machine, since running it is
// the whole remedy. A project scope the verifier comes to read (ciphertoken's shapeOf) is refused
// the same way until this rule names it; until then the verifier refuses a token under it as no
// session's (401 BROKER_TOKEN_NOT_A_SESSION).
//
// A token naming no person that writes under one of the named scopes has its writes recorded
// under its service (model.Actor.Service), so it reaches the handler as a credential naming a
// person does, and it is held to the routes its lack of OAuth scope leaves it (gateRouteScopes).
// The test is on the base word of the project scope the broker answered
// (ciphertoken.Caller.ProjectScope), one of writingServiceScopes and nothing else, so a scope this
// check does not know is refused as a machine's is.
//
// A read-only token may name a service and no person too, the read entry's token (`none`) and an
// account entry's narrowed to reading among them. The limited-token gate refuses it with 403
// READ_ONLY_TOKEN before this check on writes other than a caller-introspection POST
// (refuseLimitedToken). On such a POST the token can reach the write layers, and signInRequired
// returns false for it: signing a person in does not change what a read-only credential can do.
//
// Every other credential passes it: a cookie, a personal token, a service-account token, the
// shared token and a broker token that does name a person. A credential that is no broker token
// costs it the one header read brokerCredentialActor makes.
//
// The decision is signInRequired's, which whoami and getMeV2 answer as sign_in_required, so a
// client reads it from Dispatch rather than guessing it from the shape of who it is.
func (s *server) writeNeedsASignedInPerson(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		service, required := s.signInRequired(r)
		if !required {
			handler(w, r)
			return
		}
		writeError(w, r, apicode.SignInRequired, fmt.Sprintf(
			"this request's credential acts for service %s and no person, so there is nobody to "+
				"record this write under; run `agent-secrets login` on this machine and try again",
			service))
	}
}

// signInRequired is the decision writeNeedsASignedInPerson refuses a write on and both whoami
// and getMeV2 answer: whether r presents a broker-issued token that resolved, may write,
// and names a service and no person, and whose project scope is not one under which such a token
// writes as its service (writesAsItsService), which is a machine nobody has signed in on, and the
// service that token names. Every other caller answers false: a credential that is no broker
// token, one that did not resolve (its refusal is written further in), one that names a person, a
// job's token and an account entry's token naming no person, whose writes are recorded under
// their service, and a read-only token, whatever it names. The limited-token gate answers
// 403 READ_ONLY_TOKEN before the write layers on any write except a caller-introspection POST,
// where a read-only token can reach those layers and this function returns false. Whoami lists
// read among the token's scopes rather than telling it a person must sign in.
func (s *server) signInRequired(r *http.Request) (string, bool) {
	actor, resolved := s.brokerCredentialActor(r)
	if !resolved || actor.Owner != nil || actor.Service == nil || writesAsItsService(actor.Credential) || (actor.Credential != nil && actor.Credential.ReadOnly) {
		return "", false
	}
	return *actor.Service, true
}

// writingServiceScopes holds the project scopes under which a broker-issued token that names a
// service and no person writes as that service: `named`, which a job's token naming its one
// project and an exchange account entry's naming no person and no project (whose service is that
// account) carry, and `public`, a job's. Every other such token that may write is refused every
// write (writeNeedsASignedInPerson), a project scope the verifier comes to read among them, until
// this list names it.
var writingServiceScopes = []string{ciphertoken.ProjectScopeNamed, ciphertoken.ProjectScopePublic}

// writesAsItsService answers whether a broker-issued credential carries one of the project
// scopes under which a token naming a service and no person writes as that service,
// writingServiceScopes: `named`, a job's token naming its one project or an exchange account
// entry's naming no person and no project, whose service is that account, and `public`, a job's.
// whoami answers the decision built on it as sign_in_required (signInRequired), which `dispatch
// whoami` reads. A nil credential, an empty scope and every other word answer false, `person`
// among them, a machine's nobody signed in on.
func writesAsItsService(credential *model.Credential) bool {
	return credential != nil && slices.Contains(writingServiceScopes, credential.ProjectScope)
}

// undecidableWrites names every mutating route the project check cannot decide: one that states no
// write class - a route file in its declaration's WriteClass, a routeRow in its Scope column - and
// one classed scopeProject whose path names no object to resolve (ProjectOf). Every other class is
// decided: scopeDeployment and scopeProjectInBody by the class itself, scopeSession by
// withinSessionScope and the handlers behind it, and scopeNoWrite by writing nothing at all.
// TestEveryMutatingRouteIsClassed walks the table through it, and register refuses to mount a
// table it names anything in, so a route added later cannot be left undecided. A class naming no
// route cannot happen: a class is a field of the route's own declaration or row.
func (s *server) undecidableWrites(routes []apiRoute) []string {
	var undecidable []string
	for _, route := range routes {
		if route.Method == http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		switch route.Scope {
		case scopeSession, scopeDeployment, scopeProjectInBody, scopeNoWrite:
		case scopeProject:
			if _, addressed := s.resolverOf(route.ProjectOf); !addressed {
				undecidable = append(undecidable, name+": classed as a project's write, but its address names no object whose project can be resolved")
			}
		default:
			source := "routeDecl.WriteClass"
			if route.columns {
				source = "its Scope column"
			}
			undecidable = append(undecidable, name+": no write class ("+source+")")
		}
	}
	return undecidable
}
