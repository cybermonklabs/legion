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

	"github.com/sjawhar/envoy/internal/ciphertoken"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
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

func (s *Server) CallerProject(r *http.Request) (string, bool, error) {
	actor, broker, err := s.BrokerCredentialActor(r)
	if err != nil {
		return "", false, err
	}
	if !broker || actor.Project == nil || *actor.Project == "" {
		return "", false, nil
	}
	return *actor.Project, true, nil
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
	return ScanProjectKey(q.QueryRow(ctx, `
		select i.project_key, p.visibility = 'private'
		from public.issues i
		join public.projects p on p.key = i.project_key
		where i.key = $1
	`, key))
}

func PostgresUUID(value string) (string, bool) {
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

// isRowID says that value is an id in a spelling that a query may take as it stands. uuid.Parse
// also takes a URN and any two characters around an id, and PostgreSQL refuses both.
func isRowID(value string) bool {
	_, err := uuid.Parse(value)
	_, stored := PostgresUUID(value)
	return err == nil && stored
}

func CheckIssueProject(ctx context.Context, q Queryer, caller, checkIssue string) (string, bool, error) {
	project, private, err := IssueProject(ctx, q, checkIssue)
	if err != nil {
		return "", false, err
	}
	if project == "" {
		return "", false, Errorf(apicode.ProjectScope,
			"this request's credential names project %s, and the check's issue %s belongs to no project", caller, checkIssue)
	}
	return project, private, nil
}

func ProjectVisibility(ctx context.Context, q Queryer, key string) (private, found bool, err error) {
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
// (refuseRetractionOfUncoveredCheck), and planStatusChangeUnderLocks answers it for a named issue
// whose project turned private after withinProjectScope, so each answers as for a target that does
func OutsideProjectScopeError(covers string) *ApiError {
	return Errorf(apicode.ProjectScope,
		"this request's credential names project %s, and this write resolves to no project", covers)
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

var writingServiceScopes = []string{ciphertoken.ProjectScopeNamed, ciphertoken.ProjectScopePublic, ciphertoken.ProjectScopeDeploys}

func writesAsItsService(credential *model.Credential) bool {
	return credential != nil && slices.Contains(writingServiceScopes, credential.ProjectScope)
}

func AskProject(ctx context.Context, q Queryer, id string) (string, bool, error) {
	id, ok := PostgresUUID(id)
	if !ok {
		return "", false, nil
	}
	return ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from asks a`+inboxsql.AskedOfPersonJoins+`
		where a.id = $1
	`, id))
}
