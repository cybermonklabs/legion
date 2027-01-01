package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) BrokerCredentialActor(r *http.Request) (model.Actor, bool, error) {
	actor, _, ok := AdmittedCallerOf(r)
	if !ok {
		return model.Actor{}, false, ErrNoAdmittedCaller
	}
	if _, presented := ciphertoken.Presented(r); !presented {
		return model.Actor{}, false, nil
	}
	return actor, true, nil
}

// ProjectTie is the one project that a credential is bound to. The zero value binds it to none. A
// token that lost its project stays bound: every project is closed to it by the binding, and the
// binding names none.
type ProjectTie struct {
	project string
	gone    bool
}

// TiedTo binds a credential to project, and to none where project is empty.
func TiedTo(project string) ProjectTie { return ProjectTie{project: project} }

// Tied reports whether the credential is bound at all.
func (tie ProjectTie) Tied() bool { return tie.gone || tie.project != "" }

// Lost reports whether the credential is bound to a project that it lost.
func (tie ProjectTie) Lost() bool { return tie.gone }

// Is reports whether the credential is bound to exactly this project. One that is bound to none
// meets the empty project of a record that names none, and one that lost its project meets no
// record at all.
func (tie ProjectTie) Is(project string) bool { return !tie.gone && tie.project == project }

// Allows reports whether the binding leaves this project open, as it does for a credential that is
// bound to none.
func (tie ProjectTie) Allows(project string) bool { return !tie.Tied() || tie.Is(project) }

// Key is the bound project's key, empty where there is none to name.
func (tie ProjectTie) Key() string { return tie.project }

// Named is how a refusal says what the credential is bound to. It never names a lost project.
func (tie ProjectTie) Named() string {
	if tie.gone {
		return "no project any more"
	}
	return "project " + tie.project
}

// Credential is what the binding covers for reader, the person of token as the request reads them. A
// token that writes by its list alone (access.WritesByItsListAlone) reaches its project whether or not reader
// sees it. Token is nil where reader already holds such a token's project (HoldListed).
func (tie ProjectTie) Credential(reader model.Viewer, token *model.Credential) access.Credential {
	if tie.gone {
		return access.Credential{Lost: true, Restricted: reader.Restricted}
	}
	return access.CredentialOf(token, reader, tie.project)
}

// boundToItsList reports whether a broker token of this kind is bound to the one project that it
// lists. A delegated token is: the project scope of its caller is named (oauthwire.BaseProjectScope).
func boundToItsList(projectScope string, resultsOnly bool) bool {
	return projectScope == cipheroauth.ProjectScopeNamed || resultsOnly
}

// TieOf is the project that an admitted caller's credential is bound to. A token that lost its
// project stays bound if its kind was.
func TieOf(actor model.Actor) ProjectTie {
	if token := actor.Credential; token.LostEveryProject() && boundToItsList(token.ProjectScope, token.ResultsOnly) {
		return ProjectTie{gone: true}
	}
	return TiedTo(Deref(actor.Project))
}

// CallerProject is the project that the request's broker token is bound to. Every other
// credential is bound to none.
func (s *Server) CallerProject(r *http.Request) (ProjectTie, error) {
	actor, broker, err := s.BrokerCredentialActor(r)
	if err != nil || !broker {
		return ProjectTie{}, err
	}
	return TieOf(actor), nil
}

func (s *Server) CallerSession(r *http.Request) (string, bool, error) {
	actor, broker, err := s.BrokerCredentialActor(r)
	if err != nil {
		return "", false, err
	}
	if !broker || actor.Kind != "session" || actor.ID == "" {
		return "", false, nil
	}
	return actor.ID, true, nil
}

type ProjectResolver func(ctx context.Context, q Queryer, path PathValues) (project string, private bool, err error)

func ProjectPathOf(stated ProjectPathForAPI, pattern string) ProjectPathForAPI {
	if stated != ProjectPathNoneForAPI {
		return stated
	}
	for _, prefix := range []string{VersionPrefix(ApiV1), VersionPrefix(ApiV2)} {
		if after, versioned := strings.CutPrefix(pattern, prefix); versioned {
			pattern = after
			break
		}
	}
	switch {
	case addresses(pattern, "/issues/{key}"):
		return ProjectPathIssueForAPI
	case addresses(pattern, "/projects/{key}"):
		return ProjectPathProjectForAPI
	case addresses(pattern, "/artifacts/{id}"):
		return ProjectPathArtifactForAPI
	case addresses(pattern, "/asks/{id}"):
		return ProjectPathAskForAPI
	case addresses(pattern, "/comments/{id}"):
		return ProjectPathCommentForAPI
	case addresses(pattern, "/messages/{id}"):
		return ProjectPathMessageForAPI
	case addresses(pattern, "/results/{id}"):
		return ProjectPathResultForAPI
	}
	return ProjectPathNoneForAPI
}

func addresses(pattern, prefix string) bool {
	return pattern == prefix || strings.HasPrefix(pattern, prefix+"/")
}

func IssueProject(ctx context.Context, q Queryer, key string) (project string, private bool, err error) {
	defer AuthTimeOf(ctx).Span()()
	return ScanProjectKey(q.QueryRow(ctx, `
		select i.project_key, p.visibility = 'private'
		from public.issues i
		join public.projects p on p.key = i.project_key
		where i.key = $1
	`, key))
}

// isRowID says that value is an id in a spelling that a query may take as it stands. uuid.Parse
// also takes a URN and any two characters around an id, and PostgreSQL refuses both.
func isRowID(value string) bool {
	_, err := uuid.Parse(value)
	_, stored := access.CanonicalID(value)
	return err == nil && stored
}

func CheckIssueProject(ctx context.Context, q Queryer, caller ProjectTie, checkIssue string) (string, bool, error) {
	project, private, err := IssueProject(ctx, q, checkIssue)
	if err != nil {
		return "", false, err
	}
	if project == "" {
		return "", false, Errorf(apicode.ProjectScope,
			"this request's credential names %s, and the check's issue %s belongs to no project", caller.Named(), checkIssue)
	}
	return project, private, nil
}

func ProjectVisibility(ctx context.Context, q Queryer, key string) (private, found bool, err error) {
	defer AuthTimeOf(ctx).Span()()
	err = q.QueryRow(ctx, `select visibility = 'private' from projects where key = $1`, key).Scan(&private)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("read whether project %s is private: %w", key, err)
	}
	return private, true, nil
}

// parameter). Those are the ids a handler answers 404 or 400 for, and withinProjectScope refuses
func ScanProjectKey(row pgx.Row) (string, bool, error) {
	var project string
	var private bool
	if err := row.Scan(&project, &private); err != nil {
		if Unaddressed(err) {
			return "", false, nil
		}
		return "", false, err
	}
	return project, private, nil
}

func Unaddressed(err error) bool {
	return errors.Is(err, pgx.ErrNoRows) || store.ReadSQLState(err).Is(pgerrcode.InvalidTextRepresentation)
}

// name and an invented one would say something about what exists. withinProjectScope answers it
// (refuseRetractionOfUncoveredCheck), and planStatusChangeOn answers it for a named issue
// whose project turned private after withinProjectScope, so each answers as for a target that does
func OutsideProjectScopeError(covers ProjectTie) *apicode.Refused {
	return Errorf(apicode.ProjectScope,
		"this request's credential names %s, and this write resolves to no project that it may write: the target does not exist, "+
			"or the person the credential acts for is not on its project's list, which the project's owner can change", covers.Named())
}

func AddressesOneSession(route ApiRoute) bool {
	return route.Scope == ScopeSessionForAPI && route.SessionPath != ""
}

func (s *Server) SignInRequired(r *http.Request) (string, bool, error) {
	actor, broker, err := s.BrokerCredentialActor(r)
	if err != nil || SignInRefusal(actor, broker) == nil {
		return "", false, err
	}
	return *actor.Service, true, nil
}

func SignInRefusal(actor model.Actor, broker bool) error {
	if !broker || actor.Owner != nil || actor.Service == nil || writesAsItsService(actor.Credential) || (actor.Credential != nil && actor.Credential.ReadOnly) {
		return nil
	}
	return Errorf(apicode.SignInRequired,
		"this request's credential acts for service %s and no person, so there is nobody to "+
			"record this write under; run `agent-secrets login` on this machine and try again",
		*actor.Service)
}

var writingServiceScopes = []string{cipheroauth.ProjectScopeNamed, cipheroauth.ProjectScopePublic, cipheroauth.ProjectScopeDeploys}

func writesAsItsService(credential *model.Credential) bool {
	return credential != nil && slices.Contains(writingServiceScopes, credential.ProjectScope)
}
