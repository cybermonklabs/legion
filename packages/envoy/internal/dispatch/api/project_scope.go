package api

// project_scope.go answers what a write is about to touch — which project does the object it
// addresses belong to, and which session does its path name? — and refuses a caller whose
// credential does not cover that project, or proves another session. owner.go is not this: it
// resolves collaboration ownership, the issue or unlinked document a comment, an ask or an
// event hangs from and whether that owner is still open, and decides no authority at all.
// These resolvers decide authority.
//
// Each check runs in one place — withinProjectScope and withinSessionScope, which register
// wraps around every mutating route after the caller is resolved and before the handler —
// rather than in each of the seventy routes that write. Two things make a pre-handler read
// sound, and both were read out of the tree rather than assumed:
//
//   - Nothing moves an object between projects. An issue's, an artifact's, an ask's, a comment's
//     and a message's project is written when the row is inserted and updated by no route: no
//     `update ... set project_key` and no `update ... set issue_key` exists outside the
//     migrations and the tests, and the three writes that take another issue's project into
//     account move nothing: a rank neighbour outside the issue's own project is refused, while
//     a parent and a `blocked_by` target may each be an issue of any project. The write asks
//     access.CredentialCovers about a parent or a target of another project itself, because
//     this check reads the project of the object the path names and no key in the body. So the
//     project this check reads before the handler runs is the project the handler will write,
//     and the check needs no transaction of its own.
//   - The check is a no-op for a credential that carries no project: a browser cookie, a personal
//     agent token, a Kubernetes service-account token and the shared token name none, and so do
//     six access tokens the broker issues, each of which reaches brokerTokenActor with no
//     Project. Two of them the broker scopes to a person rather than to one project, and both
//     carry `project_scope` `person`: a dev box session's, unscoped here with no second mechanism
//     of its own, and a machine's that names a service and no person, whose every write
//     writeNeedsASignedInPerson refuses below. The third is the `named` token of an account
//     entry that names no project (`<service account>==<person>`, the shared public-session
//     account's), which names its person and writes wherever Dispatch's own rules let it
//     (brokerTokenActor). The fourth is the `named` token of an account entry that names no
//     person either (`<service account>==`), which names the account as its service and writes
//     the same way, recorded under that account. The fifth is a job's `public` token, which
//     names its job's identity as its service and no person, carries the private projects its
//     list names, which no check here reads, and writes wherever Dispatch's own rules let a token
//     naming no project: writeNeedsASignedInPerson lets it write, and a write that belongs to the
//     deployment is not refused here. The sixth is the read entry's token, which carries
//     `project_scope` `none` and the scope `read` alone and names a service and no person. It
//     never reaches this check but on a caller-introspection POST, and nor does any other
//     read-only credential (a token narrowed to reading, which may name the project it reads as,
//     or an account it would have written as): the limited-token gate register puts outside it
//     answers every such credential 403 READ_ONLY_TOKEN on every route outside the read class
//     but a caller-introspection route, every other write among them (refuseLimitedToken,
//     routeDecl.Read). A caller-introspection POST lets a read-only token reach the write
//     layers, where signInRequired returns false. A job's `named` token is no such credential: it
//     carries the one project its entry names, and the check below judges it as it judges a
//     person's named token for that project. That is the rule and not a transitional measure:
//     every caller that exists today writes exactly what it wrote before, which is what lets this
//     deploy before anything presents a broker token.
//
// An ordinary credential naming one project can write other public projects. Results and
// delegated writes are restricted to their one project through access.CredentialCovers;
// computations retain ordinary read visibility. Each resolver reads the target's visibility
// in the same statement as its project.
// A target of a private project that the credential does not name gets the refusal of a target
// that resolves to nothing: an object that the caller cannot see answers as one that does not
// exist. A target that resolves to no project at all, or to nothing at all — no such row, or an
// id Postgres will not read as a uuid — is refused, so the check fails closed. Each resolver sends
// Postgres the value the prefix layer resolved, the one the handler behind it sends too: an id
// written as a unique prefix is the whole id by the time either reads it, and anything else is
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
// project-scoped.
//
// Beside the list, this check holds two kinds of write to what its caller reads now. One is a
// write whose path names a document by its id (readsDocumentByID). There a document of a private
// project that the credential names, whose caller does not read that project (requestViewer, the
// read the document check behind reuses), gets this refusal too, so it answers as an id no
// document has, the answer the document check gives every other caller (withinSeenDocument). The
// other is a write whose handler answers a row its caller does not read as an id no row has
// (rowsHiddenByHandler). There a row of a project its caller does not read gets this refusal, so
// it answers as an id no row has here, before the body is read and before every later layer: a
// row of a private project that the credential names and its caller's person does not read, and a
// row of a public project whose access list does not name the restricted member the credential
// acts for; for a result, the project that decides is its check's issue's. On every other write
// the list alone decides here, and the check reads no caller's projects: a token naming a private
// project, held by a person that the project's access list does not name, passes this check. A
// document such a write names by its issue's or its project's key is then the document check's to
// answer, with the 404 of a document, an issue or a project that does not exist, where a key
// nobody holds gets this refusal; and its other writes of the project's issues, asks, comments,
// messages and results reach their handlers, a gap left to row security.
//
// A third check stands outside both, in front of every mutating row whatever its class
// (writeNeedsASignedInPerson): a broker credential that names a service and no person writes only
// when its project scope is `named` or `public`: the two shapes of a job's token, which the
// exchange mints from an entry that names the job's identity and its projects and no person, and
// under `named` the token of an account entry that names no person and no project, whose service
// is that account. Every other broker credential naming no person is refused SIGN_IN_REQUIRED. The
// rule names the scopes that write rather than the one that does not, so it fails closed: today the
// one other scope that reaches it is `person`, a machine nobody has signed in on, and a project
// scope the broker answers later is refused until this rule names it.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

// projectResolver answers the project of the object a path addresses, and whether that project is
// private, read on q in one statement. An empty project with no error means the address resolved
// to no project: an object that belongs to none, a target that does not exist, or an id Postgres
// will not read as a uuid, which a resolver that reads an id by uuid sends no statement
// (postgresUUID), so the check of a capability's read-only transaction never fails a statement on
// one. A write passes its request's path values (*http.Request), and a capability check its
// planned step's.
type projectResolver func(ctx context.Context, q queryer, path pathValues) (project string, private bool, err error)

// resolverOf is the resolver of the object a route's path names (routeRow.ProjectOf), and whether
// it names one at all. Every row the table classes scopeProject names one; undecidableWrites
// holds the table to that and register refuses to mount a table that breaks it, so a mounted
// scopeProject row always resolves. The resolver is a literal that calls projectOf, rather than a
// method value, so a judge's walk of the capability census can name what it runs.
func (s *server) resolverOf(of projectPath) (projectResolver, bool) {
	switch of {
	case projectPathIssue, projectPathProject, projectPathArtifact, projectPathAsk, projectPathComment, projectPathMessage,
		projectPathResult, projectPathMarkedDocument:
		return func(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
			return s.projectOf(ctx, q, of, path)
		}, true
	}
	return nil, false
}

// projectOf is the project of the object of the kind of that path addresses, and whether that
// project is private (projectResolver), read by the kind's own resolver; no project for a kind
// that names no object (resolverOf).
func (s *server) projectOf(ctx context.Context, q queryer, of projectPath, path pathValues) (string, bool, error) {
	switch of {
	case projectPathIssue:
		return s.projectOfIssue(ctx, q, path)
	case projectPathProject:
		return s.projectOfProject(ctx, q, path)
	case projectPathArtifact:
		return s.projectOfArtifact(ctx, q, path)
	case projectPathAsk:
		return s.projectOfAsk(ctx, q, path)
	case projectPathComment:
		return s.projectOfComment(ctx, q, path)
	case projectPathMessage:
		return s.projectOfMessage(ctx, q, path)
	case projectPathResult:
		return s.projectOfCheckResult(ctx, q, path)
	case projectPathMarkedDocument:
		return s.projectOfMarkedDocument(ctx, q, path)
	}
	return "", false, nil
}

// projectPathOf is the object a /api/v1 pattern names, read from its shape, which routes() copies
// onto a v1 route's ProjectOf column (v1Route): the object its first collection and the wildcard
// after it name (pathObjectOf), with anything under it.
func projectPathOf(pattern string) projectPath {
	rest, versioned := strings.CutPrefix(pattern, "/api/v1/")
	if !versioned {
		return projectPathNone
	}
	collection, rest, _ := strings.Cut(rest, "/")
	wildcard, _, _ := strings.Cut(rest, "/")
	return pathObjectOf(collection, wildcard)
}

// pathObjectOf is the object that a path's collection segment and the wildcard segment after it
// name, whose project the project check resolves: the issue of issues/{key}, the project of
// projects/{key}, and the artifact, ask, comment, message or check result of <kind>/{id}. It is
// projectPathNone for any other two segments, a wildcard of another name among them, since each
// object's resolver reads the path value of that name.
func pathObjectOf(collection, wildcard string) projectPath {
	switch {
	case collection == "issues" && wildcard == "{key}":
		return projectPathIssue
	case collection == "projects" && wildcard == "{key}":
		return projectPathProject
	case wildcard != "{id}":
		return projectPathNone
	case collection == "artifacts":
		return projectPathArtifact
	case collection == "asks":
		return projectPathAsk
	case collection == "comments":
		return projectPathComment
	case collection == "messages":
		return projectPathMessage
	case collection == "results":
		return projectPathResult
	}
	return projectPathNone
}

// secondProjectResolverFor is the resolver of a second project that a route's write is appended
// to, beside the project of the object its path names, or nil for a route that writes one
// project's objects alone. A retraction is appended to the result's check's issue, which a parent
// of another project can put in another project than the result's own issue
// (projectOfRetractedCheck). Asking it here, before the keyed layer and the handler, gives a check
// of a private project the answer of a result that does not exist, header and stored key alike.
// A result is read through that project: the project check and the hidden-row check hold a caller
// to it (requireReadResultV2), and so does a capability check (readStepTargets). The resolver is a
// literal for the reason resolverOf's is.
func (s *server) secondProjectResolverFor(route apiRoute) projectResolver {
	if route.ProjectOf == projectPathResult {
		return func(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
			return projectOfRetractedCheck(ctx, q, path)
		}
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
func (s *server) projectOfIssue(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	return issueProject(ctx, q, path.PathValue("key"))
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
func (s *server) projectOfProject(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	return scanProjectKey(q.QueryRow(ctx, `select key, visibility = 'private' from public.projects where key = $1`, path.PathValue("key")))
}

// projectOfArtifact reads the project of the artifact the path's {id} names (artifactProject).
func (s *server) projectOfArtifact(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	return artifactProject(ctx, q, path.PathValue("id"))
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
func (s *server) projectOfMarkedDocument(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	if path.PathValue("kind") != "document" {
		return "", false, nil
	}
	return artifactProject(ctx, q, path.PathValue("id"))
}

// projectOfAsk resolves the project of the ask the path's {id} names (askProject).
func (s *server) projectOfAsk(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	return askProject(ctx, q, path.PathValue("id"))
}

// askProject resolves an ask's owner project and visibility through askedOfPersonJoins. An ask
// belongs to an issue or a document, and takes that owner's project. An id Postgres reads as no
// uuid (postgresUUID) is no ask's, so it resolves to no project and reads nothing.
func askProject(ctx context.Context, q queryer, id string) (string, bool, error) {
	id, ok := postgresUUID(id)
	if !ok {
		return "", false, nil
	}
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from asks a`+askedOfPersonJoins+`
		where a.id = $1
	`, id))
}

// projectOfComment resolves the project of the comment the path's {id} names (commentProject).
func (s *server) projectOfComment(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	return commentProject(ctx, q, path.PathValue("id"))
}

// commentProject is one hop to the comment's issue or document, since the comments table holds
// no project of its own (store/migrations/0001_init.up.sql, 0009_project_artifacts.up.sql). An id
// Postgres reads as no uuid (postgresUUID) resolves to no project and reads nothing.
func commentProject(ctx context.Context, q queryer, id string) (string, bool, error) {
	id, ok := postgresUUID(id)
	if !ok {
		return "", false, nil
	}
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from comments c
		left join issues i on i.key = c.issue_key
		left join artifacts ar on ar.id = c.artifact_id`+ownerProjectJoin+`
		where c.id = $1
	`, id))
}

// projectOfMessage resolves the project of the message the path's {id} names (messageProject).
func (s *server) projectOfMessage(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	return messageProject(ctx, q, path.PathValue("id"))
}

// messageProject is the same one hop for a message, which hangs from an issue or from nothing at
// all: a direct message between a person and a session belongs to no project, so it resolves to
// none here, and the two routes a session answers its own delivery on are classed scopeSession
// rather than this. An id Postgres reads as no uuid (postgresUUID) resolves to no project and
// reads nothing.
func messageProject(ctx context.Context, q queryer, id string) (string, bool, error) {
	id, ok := postgresUUID(id)
	if !ok {
		return "", false, nil
	}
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
func (s *server) projectOfCheckResult(ctx context.Context, q queryer, path pathValues) (string, bool, error) {
	id, ok := postgresUUID(path.PathValue("id"))
	if !ok {
		return "", false, nil
	}
	return scanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from check_results c
		left join issues i on i.key = c.issue_key
		left join projects p on p.key = i.project_key
		where c.id = $1
	`, id))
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
// For a caller whose credential names no project, a covered route costs one header read and
// calls the handler; for one that names a project, projectScopeRefusal decides.
func (s *server) withinProjectScope(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.Scope != scopeProject && route.Scope != scopeDeployment {
		// A write that belongs to the calling session (scopeSession, held to its own session by
		// withinSessionScope), the issue create and the going request, whose project each
		// handler reads from the body (scopeProjectInBody), and a row that writes nothing at
		// all (scopeNoWrite).
		return handler
	}
	// The closure holds this copy rather than the parameter, which, held, would be moved to the
	// heap on every call.
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		covers, scoped := s.callerProject(r)
		if !scoped {
			handler(w, r)
			return
		}
		// The document check behind reads the projects this reads (withRequestViewer), on the
		// request the handler is then given.
		viewed := r
		if err := s.projectScopeRefusal(r.Context(), s.deps.Store.Pool, covers, resolvedCredential(r.Context()), func(context.Context) (model.Viewer, error) {
			caller, _ := s.brokerCredentialActor(viewed)
			viewed = requestWithViewer(viewed, caller)
			return s.requestViewer(viewed.Context())
		}, &mounted, r); err != nil {
			s.writeHandlerError(w, viewed, err)
			return
		}
		handler(w, viewed)
	}
}

// projectScopeRefusal is the project check of a write to route at path by a caller whose
// credential, token, names the one project callerProject, read on q, and nil for a caller whose
// credential names none and for a route of a class the check does not cover. It resolves the
// target's project and that project's visibility. A target of a project that
// access.CredentialCovers covers passes, whichever project the credential names. A results
// token's credential is read as restricted there, so its one project narrows every project it
// reaches: it writes the results of that project alone. So is a delegated token's, on every write
// but a computation the delegation admits as a read (routeDecl.DelegationRead), and a delegated
// write that does not resolve within its project is refused as the delegation refuses
// (outsideScopeRefusal). A target that resolves to no project or to nothing is refused, so the
// check fails closed, and an object of a private project that the credential does not name gets
// that same refusal. A write whose path names a document by its id, and a write of
// rowsHiddenByHandler, is held to its caller's own projects too, as the file comment says, the two
// places it asks viewer for them. A deployment's write is refused such a caller by name.
func (s *server) projectScopeRefusal(
	ctx context.Context,
	q queryer,
	callerProject string,
	token *model.Credential,
	viewer func(context.Context) (model.Viewer, error),
	route *apiRoute,
	path pathValues,
) error {
	if callerProject == "" {
		return nil
	}
	switch route.Scope {
	case scopeProject:
	case scopeDeployment:
		return errorf(apicode.ProjectScopeDeployment,
			"this request's credential names project %s, and %s %s belongs to the deployment rather than to a project",
			callerProject, route.Method, route.Pattern)
	default:
		return nil
	}
	delegatedWrite := token != nil && token.Delegated && !route.DelegationRead
	resolve, addressed := s.resolverOf(route.ProjectOf)
	if !addressed {
		// Nothing mounts such a row: undecidableWrites names it and register refuses the table
		// holding it. A project-scoped caller is refused it here all the same, so what stands
		// between that caller and a write nothing judged is this check rather than a panic
		// somewhere else.
		return outsideScopeRefusal(callerProject, delegatedWrite)
	}
	// A results token's one project narrows every project it reaches, private or not, as a
	// restricted member's list does (access.CredentialCovers): the broker minted it for one CI run
	// of one project, and that run writes the results of its own project alone
	// (routeDecl.ResultsScope, spec_results.go). A delegated token's answer writes belong to its
	// one project the same way. A named token's list narrows the private projects alone, as the
	// file comment says.
	credential := access.Credential{Listed: []string{callerProject}, Restricted: (token != nil && token.ResultsOnly) || delegatedWrite}
	belongsTo, private, err := resolve(ctx, q, path)
	if err != nil {
		return err
	}
	// An object that belongs to no project, a row that is not there, or an id Postgres will not
	// read: refusing these is what makes the check fail closed. An object of a private project
	// that the credential does not name gets the same answer, so the caller cannot tell it from an
	// id nobody holds. The check does not hide which ids exist, and it does not claim to (the file
	// comment).
	if belongsTo == "" || !access.CredentialCovers(credential, belongsTo, private) {
		return outsideScopeRefusal(callerProject, delegatedWrite)
	}
	if private && readsDocumentByID(*route, documentPathOf(*route)) {
		reads, err := viewer(ctx)
		if err != nil {
			return err
		}
		if !viewerReads(reads, belongsTo) {
			return outsideProjectScopeError(callerProject)
		}
	}
	checkProject := ""
	if second := s.secondProjectResolverFor(*route); second != nil {
		var checkPrivate bool
		checkProject, checkPrivate, err = second(ctx, q, path)
		if err != nil {
			return err
		}
		if checkProject == "" || !access.CredentialCovers(credential, checkProject, checkPrivate) {
			return outsideScopeRefusal(callerProject, delegatedWrite)
		}
	}
	if _, hides := rowsHiddenByHandler[route.Method+" "+route.Pattern]; hides {
		// The project whose readers may read the row: a result's is its check's issue's
		// (requireReadResultV2), every other row's its own. The list cannot tell a restricted
		// member from a full one, so a public project is read here too. It is the request's one
		// read of the caller's projects (requestViewer), which the handler's own check then reuses
		// (hiddenRowViewer).
		decides := belongsTo
		if checkProject != "" {
			decides = checkProject
		}
		reads, err := viewer(ctx)
		if err != nil {
			return err
		}
		if !viewerReads(reads, decides) {
			return outsideScopeRefusal(callerProject, delegatedWrite)
		}
	}
	return nil
}

// rowsHiddenByHandler are the writes, by "<METHOD> <pattern>" on both versions, whose handler
// answers a row its caller may not read as an id no row has (requireCallerReads,
// hiddenRowRefusal), each with the route's own answer to an id no row has. projectScopeRefusal
// holds a caller whose credential names a project to what it reads on them, so such a row is
// refused there as a missing id is, before any later layer can refuse the one and not the other,
// and the keyed layer asks the handler's check before every answer from a key that shows the row
// or reads it again (keyedRoute.readsRow).
var rowsHiddenByHandler = map[string]func(id string) error{
	"PATCH /api/v1/comments/{id}":        missingRowV1,
	"DELETE /api/v1/comments/{id}":       missingRowV1,
	"POST /api/v1/comments/{id}/resolve": missingRowV1,
	"POST /api/v1/comments/{id}/accept":  missingRowV1,
	"POST /api/v1/comments/{id}/reject":  missingRowV1,
	"POST /api/v1/comments/{id}/reopen":  missingRowV1,
	"PATCH /api/v1/messages/{id}":        missingRowV1,
	"DELETE /api/v1/messages/{id}":       missingRowV1,
	"PATCH /api/v1/asks/{id}":            missingRowV1,
	"POST /api/v1/asks/{id}/resolve":     missingRowV1,
	"POST /api/v1/asks/{id}/answer":      missingRowV1,
	"POST /api/v1/asks/{id}/decline":     missingRowV1,
	"PUT /api/v1/asks/{id}/asked-of":     missingRowV1,
	"POST /api/v1/results/{id}/retract":  func(string) error { return retractedResultMissing() },
	"PATCH /api/v2/comments/{id}":        missingCommentV2,
	"DELETE /api/v2/comments/{id}":       missingCommentV2,
	"PUT /api/v2/comments/{id}/body":     missingCommentV2,
	"PUT /api/v2/comments/{id}/state":    missingCommentV2,
	"PATCH /api/v2/messages/{id}":        missingMessageV2,
	"DELETE /api/v2/messages/{id}":       missingMessageV2,
	"PATCH /api/v2/asks/{id}":            func(id string) error { return askNotFoundV2(id) },
	"PUT /api/v2/asks/{id}/state":        func(id string) error { return askNotFoundV2(id) },
	"PUT /api/v2/results/{id}/state":     missingResultV2,
}

// missingRowV1 is /api/v1's answer to an id no comment, message or ask has: the read's own
// pgx.ErrNoRows, which writeHandlerError answers 404 NOT_FOUND.
func missingRowV1(string) error { return pgx.ErrNoRows }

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
// and there the row's OAuth scopes exempt nothing (otherSessionRefusal): the agent marks of PATCH
// /api/v2/me/marks/{kind}/{id} and PATCH /api/v2/me/marks need the person scope, and a broker
// token of one session that holds it is still refused 403 SESSION_SCOPE for another session's
// agent mark (c-authority of dispatch://INFRA-4071). The decision is sessionScopeRefusal's.
func (s *server) withinSessionScope(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !addressesOneSession(route) {
		return handler
	}
	// The closure holds this copy rather than the parameter, which, held, would be moved to the
	// heap on every call, for the routes returned unwrapped above too.
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		proved, _ := s.callerSession(r)
		if err := sessionScopeRefusal(proved, &mounted, r); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		handler(w, r)
	}
}

// sessionScopeRefusal holds the session route's path names to the rule withinSessionScope's
// comment gives, for a caller whose credential proved provedSession, "" where it proved none: on a
// row that addresses one session and declares no OAuth scopes it refuses as otherSessionRefusal
// does, and on every other row it refuses nothing.
func sessionScopeRefusal(provedSession string, route *apiRoute, path pathValues) error {
	if !addressesOneSession(*route) || len(route.OAuthScopes) > 0 {
		return nil
	}
	return otherSessionRefusal(provedSession, route, path.PathValue(route.SessionPath))
}

// otherSessionRefusal holds one session a route's write goes into, addressed, to the session the
// caller's credential proved, provedSession, whatever OAuth scopes the row declares: 403
// SESSION_SCOPE where the credential proved a session other than addressed, and nil otherwise. The
// refusal names the route and addressed, which the request itself names, and not the session the
// credential proved, which only the token carries: it points the caller at GET /api/v1/whoami,
// which names that session, as the ACTOR_SESSION_MISMATCH refusals do (bearerSessionActor). A
// credential that proves no session (callerSession) is held to none. authorityRefusal holds each
// session a /api/v2 body names to it (sessionAddressing), and sessionScopeRefusal holds a path's
// session to it on a row that declares no OAuth scopes.
func otherSessionRefusal(provedSession string, route *apiRoute, addressed string) error {
	if provedSession == "" || addressed == provedSession {
		return nil
	}
	return errorf(apicode.SessionScope,
		"this request's credential acts for a session of its own. %s %s writes into session %s. GET /api/v1/whoami names the credential's session",
		route.Method, route.Pattern, addressed)
}

// addressesOneSession answers whether route is a write to the rows of the one session its path
// names: the scopeSession rows whose path names a session (routeRow.SessionPath; a v1 route's
// {session_id}).
func addressesOneSession(route apiRoute) bool {
	return route.Scope == scopeSession && route.SessionPath != ""
}

// writeNeedsASignedInPerson refuses every write by a caller whose broker-issued credential names
// a service and no person, unless its project scope is `named` or `public`: the two shapes of a
// job's token, which the secrets broker's exchange mints from a job entry that names the job's
// identity, its projects and no person, and, under `named`, the token of an exchange account
// entry that names no person and no project, whose service is that account (brokerTokenActor).
// Such a token writes as its session, for its service, and the project check judges a `named` one
// naming a project as it judges a person's named token for that project. The refusal is here, in
// front of every mutating row whatever its class, rather than in each route, for the reason the
// two checks above are: a route added later is covered by the table it joins and not by a line
// someone remembered to write.
//
// The rule names the scopes that write and refuses every other, so it fails closed. The one
// other scope the verifier lets reach it is `person` (ciphertoken.Caller): an access token the
// broker issued to a machine nobody has signed in on. Such a caller may read everything its
// session may read. What it may not do is write, because nobody signed in on that machine and no
// entry named it a job's; a session that accepted a delivery or answered an ask under it would
// write for a machine nobody stands behind. The refusal's message names `agent-secrets login`,
// the command that signs a person in on that machine, since running it is the whole remedy. A
// project scope the broker answers later is refused the same way until this rule names it.
//
// A token naming no person that writes under one of the named scopes has its writes recorded
// under its service (model.Actor.Service), so it reaches the handler as a credential naming a
// person does, and it is held to the routes its lack of OAuth scope leaves it (gateRouteScopes).
// The test is on the project scope the broker answered, one of writingServiceScopes and nothing
// else, so a scope this check does not know is refused as a machine's is.
//
// A caller-introspection route (routeRow.CallerIntrospection) is passed through: POST
// /api/v2/me/capability-checks writes nothing and judges the caller's own credential, so every
// credential class gets its answer, and the check judges this rule for each step it plans
// (judgeStep runs signInRefusal). A read-only token may name a service and no person too, an
// account entry's narrowed to reading among them; the limited-token gate refuses it with 403
// READ_ONLY_TOKEN before this check on every write but a caller-introspection POST
// (refuseLimitedToken), which this check passes through.
//
// Every other credential is unaffected: a cookie, a personal token, a service-account token, the
// shared token and a broker token that does name a person each reach the handler as before, at
// the cost of the one header read brokerCredentialActor makes.
//
// The decision is signInRefusal's, which whoami and getMeV2 answer as sign_in_required
// (signInRequired), so a client reads it from Dispatch rather than guessing it from the shape of
// who it is.
func (s *server) writeNeedsASignedInPerson(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.CallerIntrospection {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if err := signInRefusal(s.brokerCredentialActor(r)); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		handler(w, r)
	}
}

// signInRequired is whether signInRefusal refuses r's caller every write, which whoami and
// getMeV2 answer as sign_in_required.
func (s *server) signInRequired(r *http.Request) bool {
	return signInRefusal(s.brokerCredentialActor(r)) != nil
}

// signInRefusal is the decision writeNeedsASignedInPerson refuses a write on: 403
// SIGN_IN_REQUIRED, naming the service, for actor, the caller of a broker-issued token that
// resolved (broker), that may write and names a service and no person, and whose project scope is
// not one under which such a token writes as its service (writesAsItsService), which is a machine
// nobody has signed in on. Every other caller is refused nothing: a credential that is no broker
// token, one that did not resolve (its refusal is written further in), one that names a person, a
// job's token and an account entry's token naming no person, whose writes are recorded under
// their service, and a read-only token, whatever it names: the limited-token gate refuses such a
// token every write before this rule is asked, and whoami lists read among its scopes rather than
// telling it a person must sign in.
func signInRefusal(actor model.Actor, broker bool) error {
	if !broker || actor.Owner != nil || actor.Service == nil || writesAsItsService(actor.Credential) || (actor.Credential != nil && actor.Credential.ReadOnly) {
		return nil
	}
	return errorf(apicode.SignInRequired,
		"this request's credential acts for service %s and no person, so there is nobody to "+
			"record this write under; run `agent-secrets login` on this machine and try again",
		*actor.Service)
}

// writingServiceScopes holds the project scopes under which a broker-issued token that names a
// service and no person writes as that service: `named`, which a job's token naming its one
// project and an exchange account entry's naming no person and no project (whose service is that
// account) carry, and `public`, a job's. Dispatch refuses every other such token every write with
// SIGN_IN_REQUIRED, a project scope the broker answers later among them, until this list names
// it.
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
