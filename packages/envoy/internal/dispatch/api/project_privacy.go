package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type closingConfirmation struct {
	Project      string    `json:"project,omitempty"`
	Stopper      string    `json:"stopper"`
	ClosingSince time.Time `json:"closing_since"`
	ConfirmedAt  time.Time `json:"confirmed_at"`
	Repositories *[]string `json:"repositories,omitempty"`
	Resources    *int32    `json:"resources,omitempty"`
}

type returnConfirmation struct {
	Project     string    `json:"project,omitempty"`
	Stopper     string    `json:"stopper"`
	PublicSince time.Time `json:"public_since"`
	ConfirmedAt time.Time `json:"confirmed_at"`
}

type projectPrivacy struct {
	Project              string                       `json:"project"`
	State                string                       `json:"state" enum:"public,closing,private"`
	ClosingSince         *time.Time                   `json:"closing_since"`
	Confirmations        []closingConfirmation        `json:"confirmations"`
	PublicSince          *time.Time                   `json:"public_since"`
	ReturnConfirmations  []returnConfirmation         `json:"return_confirmations"`
	AdmittedRepositories *[]access.RepositoryIdentity `json:"admitted_repositories,omitempty"`
	RepositoryJoins      *[]access.RepositoryJoin     `json:"repository_joins,omitempty"`
}

type closingConfirmationInput struct {
	ClosingSince json.RawMessage `json:"closing_since" required:"true"`
	Repositories json.RawMessage `json:"repositories"`
	Resources    json.RawMessage `json:"resources"`
}

type returnConfirmationInput struct {
	PublicSince json.RawMessage `json:"public_since" required:"true"`
}

// One statement reads a generation and every proof/discovery row of that same
// snapshot. Project row security hides a missing and an invisible key alike.
const projectPrivacyQuery = `select p.visibility,p.closing_since,p.public_since,
	coalesce((select jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
		'stopper',c.stopper,'closing_since',c.closing_since,'confirmed_at',c.confirmed_at,
		'repositories',c.repositories,'resources',c.resources)) order by c.stopper collate "C")
		from project_closing_confirmations c where c.project_key=p.key and c.closing_since=p.closing_since),'[]'::jsonb),
	coalesce((select jsonb_agg(jsonb_build_object('stopper',c.stopper,'public_since',c.public_since,
		'confirmed_at',c.confirmed_at) order by c.stopper collate "C")
		from project_return_confirmations c where c.project_key=p.key and c.public_since=p.public_since),'[]'::jsonb),
	coalesce((select jsonb_agg(jsonb_build_object('repository',a.repository,'repository_id',a.repository_id)
		order by a.repository collate "C",a.repository_id) from project_repository_admissions a
		where a.project_key=p.key),'[]'::jsonb),
	coalesce((select jsonb_agg(jsonb_build_object('repository',j.repository,'repository_id',j.repository_id,
		'requested_at',to_char(j.requested_at at time zone 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"000Z"'),
		'confirmations',coalesce((select jsonb_agg(jsonb_build_object('stopper',c.stopper,'count',c.count,
			'confirmed_at',c.confirmed_at) order by c.stopper collate "C")
			from project_repository_join_confirmations c where c.project_key=j.project_key
			and c.repository=j.repository and c.requested_at=j.requested_at),'[]'::jsonb))
		order by j.repository collate "C",j.requested_at) from project_repository_joins j
		where j.project_key=p.key),'[]'::jsonb)
	from projects p where p.key=$1`

func (s *server) readProjectPrivacy(ctx context.Context, q access.Querier, key string) (projectPrivacy, error) {
	answer := projectPrivacy{Project: key}
	var admitted []access.RepositoryIdentity
	var joins []access.RepositoryJoin
	err := q.QueryRow(ctx, projectPrivacyQuery, key).Scan(&answer.State, &answer.ClosingSince, &answer.PublicSince,
		&answer.Confirmations, &answer.ReturnConfirmations, &admitted, &joins)
	if errors.Is(err, pgx.ErrNoRows) {
		return projectPrivacy{}, errorf(apicode.ProjectNotFound, "project %s not found", key)
	}
	if err != nil {
		return projectPrivacy{}, err
	}
	if answer.ClosingSince != nil {
		answer.State = "closing"
		stamp := answer.ClosingSince.UTC()
		answer.ClosingSince = &stamp
	}
	if answer.PublicSince != nil {
		stamp := answer.PublicSince.UTC()
		answer.PublicSince = &stamp
	}
	for i := range answer.Confirmations {
		c := &answer.Confirmations[i]
		c.ClosingSince = c.ClosingSince.UTC()
		c.ConfirmedAt = c.ConfirmedAt.UTC()
		if !s.repositoryStopper(c.Stopper) {
			c.Repositories = nil
		}
	}
	for i := range answer.ReturnConfirmations {
		c := &answer.ReturnConfirmations[i]
		c.PublicSince = c.PublicSince.UTC()
		c.ConfirmedAt = c.ConfirmedAt.UTC()
	}
	if answer.State != "public" {
		for i := range joins {
			join := &joins[i]
			join.State = "ready"
			for _, stopper := range s.repositoryStopperNames() {
				if !slices.ContainsFunc(join.Confirmations, func(c access.RepositoryJoinConfirmation) bool { return c.Stopper == stopper }) {
					join.State = "pending"
					break
				}
			}
			for n := range join.Confirmations {
				join.Confirmations[n].ConfirmedAt = join.Confirmations[n].ConfirmedAt.UTC()
			}
		}
		answer.AdmittedRepositories = &admitted
		answer.RepositoryJoins = &joins
	}
	return answer, nil
}

// A broker token may carry the same Service string, but it proves a session and
// is not a projected service-account credential. Keep the distinction explicit.
func projectedServiceSubject(actor model.Actor) (string, bool) {
	c := actor.Credential
	if actor.Service == nil || actor.Kind != "" || actor.Owner != nil || c == nil || c.Session != "" || c.TokenID != "" {
		return "", false
	}
	return *actor.Service, true
}

// privacyPool keeps ordinary readers under row security. Declared projected confirmers and
// verified mapped readers use the metadata pool; mapped keys remain pinned to the authorization.
func (s *server) privacyPool(r *http.Request, actor model.Actor) (*store.Pool, string, error) {
	key := r.PathValue("key")
	if _, reader := privacyAuthorization(r); reader {
		return s.projectMetadataPool(r, key)
	}
	if subject, ok := projectedServiceSubject(actor); ok {
		for _, declared := range s.deps.ClosingConfirmers {
			if subject == declared {
				return s.projectMetadataPool(r, key)
			}
		}
	}
	pool, err := s.readyPool()
	return pool, key, err
}

func (s *server) getProjectPrivacy(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	pool, key, err := s.privacyPool(r, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, err := s.readProjectPrivacy(r.Context(), pool, key)
	if err != nil {
		s.writePrivacyError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	WriteJSON(w, http.StatusOK, answer)
}

func privacyTimestamp(raw json.RawMessage, field string, microsecond bool) (time.Time, error) {
	var text string
	if len(raw) == 0 || json.Unmarshal(raw, &text) != nil || text == "" {
		return time.Time{}, errorf(apicode.ClosingConfirmationInput, "%s must be an RFC 3339 timestamp", field)
	}
	stamp, err := time.Parse(time.RFC3339Nano, text)
	exact := true
	if microsecond {
		if dot := strings.IndexAny(text, ".,"); dot >= 0 {
			for index := dot + 1; index < len(text) && text[index] >= '0' && text[index] <= '9'; index++ {
				if index > dot+6 && text[index] != '0' {
					exact = false
					break
				}
			}
		}
	}
	if err != nil || !exact {
		return time.Time{}, errorf(apicode.ClosingConfirmationInput, "%s must be RFC 3339 and exact to a microsecond", field)
	}
	return stamp.UTC(), nil
}

func privacyInventory(raw json.RawMessage, field string) (*int32, error) {
	var count int32
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &count) != nil || count < 0 {
		return nil, errorf(apicode.ClosingConfirmationInput, "%s must be a whole number from 0 to 2147483647", field)
	}
	return &count, nil
}

func (s *server) confirmationSubject(r *http.Request, kind string) (string, error) {
	stopper := r.PathValue("stopper")
	if !closingStopperName.MatchString(stopper) {
		return "", errorf(apicode.ClosingConfirmationInput, "stopper must contain only lower-case letters, digits and hyphens")
	}
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return "", err
	}
	if kind == "return" && stopper != "daemon" && stopper != "store-fence" {
		return "", errorf(apicode.ClosingConfirmerRequired, "only daemon and store-fence confirm a return")
	}
	if kind == "join" && !s.repositoryStopper(stopper) {
		return "", errorf(apicode.ClosingConfirmerRequired, "%s is not a repository-scoped stopper", stopper)
	}
	if stopper == "daemon" && kind != "join" {
		key := r.PathValue("key")
		project, _ := s.callerProject(r)
		if actor.Proven && credentialProvesSession(actor) && actor.ID == legionDaemonSessionPrefix+key && project == key && actor.Credential.Holds(model.ScopeLegionStatus) {
			return actor.ID, nil
		}
	} else if stopper != "broker" {
		if subject, ok := projectedServiceSubject(actor); ok && subject != "" && s.deps.ClosingConfirmers[stopper] == subject {
			return subject, nil
		}
	}
	return "", errorf(apicode.ClosingConfirmerRequired, "this credential is not the authorized confirmer of %s", stopper)
}

// Authorize before the generic project-scope resolver: an unrelated daemon must
// receive CLOSING_CONFIRMER_REQUIRED, not a generic scope error or hidden lookup.
func (s *server) gatePrivacyConfirmer(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	kind := ""
	switch {
	case strings.HasSuffix(route.Pattern, "/privacy/confirmations/{stopper}"):
		kind = "closing"
	case strings.HasSuffix(route.Pattern, "/privacy/return-confirmations/{stopper}"):
		kind = "return"
	case strings.HasSuffix(route.Pattern, "/privacy/repository-joins/confirmations/{stopper}"):
		kind = "join"
	default:
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if _, err := s.confirmationSubject(r, kind); err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) putClosingConfirmation(w http.ResponseWriter, r *http.Request) {
	by, err := s.confirmationSubject(r, "closing")
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	input := v2Body[closingConfirmationInput](r)
	since, err := privacyTimestamp(input.ClosingSince, "closing_since", false)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	stopper, key := r.PathValue("stopper"), r.PathValue("key")
	var repositories *[]string
	if s.repositoryStopper(stopper) {
		var names []string
		if len(input.Repositories) == 0 || json.Unmarshal(input.Repositories, &names) != nil || names == nil {
			writeError(w, r, apicode.ClosingConfirmationInput, "repositories must be an array of canonical repository names")
			return
		}
		for i, name := range names {
			parsed, _, parseErr := parseIssueRepo(json.RawMessage(fmt.Sprintf("%q", name)), "repository", apicode.ClosingConfirmationInput)
			if parseErr != nil || parsed == nil || *parsed != name || s.deps.Renames.Canonical(name) != name || (i > 0 && names[i-1] >= name) {
				writeError(w, r, apicode.ClosingConfirmationInput, "repositories must be canonical, sorted byte-wise and unique")
				return
			}
		}
		repositories = &names
	} else if len(input.Repositories) != 0 {
		writeError(w, r, apicode.ClosingConfirmationInput, "repositories is only allowed on a repository-scoped stopper")
		return
	}
	var resources *int32
	if countedClosingStopper(stopper) {
		resources, err = privacyInventory(input.Resources, "resources")
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	} else if len(input.Resources) != 0 {
		writeError(w, r, apicode.ClosingConfirmationInput, "resources is not allowed on this stopper")
		return
	}
	if s.deps.System == nil || s.deps.System.Pool == nil {
		writeError(w, r, apicode.DatabaseUnavailable, "database unavailable")
		return
	}
	answer := closingConfirmation{Project: key, Stopper: stopper, ClosingSince: since, Repositories: repositories, Resources: resources}
	err = pgx.BeginFunc(r.Context(), s.deps.System.Pool, func(tx pgx.Tx) error {
		if _, err := access.LockForAccessWrite(r.Context(), tx, key, "", ""); err != nil {
			return privacyProjectError(key, err)
		}
		var current *time.Time
		if err := tx.QueryRow(r.Context(), `select closing_since from projects where key=$1`, key).Scan(&current); err != nil {
			return err
		}
		if current == nil || !current.Equal(since) {
			return errorf(apicode.ClosingStateChanged, "project %s is not closing at %s", key, since.Format(time.RFC3339Nano))
		}
		if repositories != nil {
			fenced, err := access.FencedRepositories(r.Context(), tx, key)
			if err != nil {
				return err
			}
			actual := access.RepositoryNames(fenced)
			if !slices.Equal(actual, *repositories) {
				return errorf(apicode.ConfirmedRepositoriesChanged, "repository set changed: added %v; removed %v", repositoryDifference(actual, *repositories), repositoryDifference(*repositories, actual))
			}
		}
		return tx.QueryRow(r.Context(), `insert into project_closing_confirmations(project_key,stopper,closing_since,confirmed_by,repositories,resources)
			values($1,$2,$3,$4,$5,$6) on conflict(project_key,stopper) do update set closing_since=excluded.closing_since,
			confirmed_at=statement_timestamp(),confirmed_by=excluded.confirmed_by,repositories=excluded.repositories,resources=excluded.resources
			returning confirmed_at`, key, stopper, since, by, repositories, resources).Scan(&answer.ConfirmedAt)
	})
	if err != nil {
		s.writePrivacyError(w, r, err)
		return
	}
	s.tryCompleteSwitch(r.Context(), key)
	answer.ConfirmedAt = answer.ConfirmedAt.UTC()
	WriteJSON(w, http.StatusOK, answer)
}

func privacyProjectError(key string, err error) error {
	if errors.Is(err, access.ErrProjectNotFound) || errors.Is(err, pgx.ErrNoRows) {
		return errorf(apicode.ProjectNotFound, "project %s not found", key)
	}
	return err
}

func repositoryDifference(left, right []string) []string {
	difference := []string{}
	for _, name := range left {
		if _, found := slices.BinarySearch(right, name); !found {
			difference = append(difference, name)
		}
	}
	return difference
}

func (s *server) putReturnConfirmation(w http.ResponseWriter, r *http.Request) {
	by, err := s.confirmationSubject(r, "return")
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	since, err := privacyTimestamp(v2Body[returnConfirmationInput](r).PublicSince, "public_since", false)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	key, stopper := r.PathValue("key"), r.PathValue("stopper")
	if s.deps.System == nil || s.deps.System.Pool == nil {
		writeError(w, r, apicode.DatabaseUnavailable, "database unavailable")
		return
	}
	answer := returnConfirmation{Project: key, Stopper: stopper, PublicSince: since}
	err = pgx.BeginFunc(r.Context(), s.deps.System.Pool, func(tx pgx.Tx) error {
		if _, err := access.LockForAccessWrite(r.Context(), tx, key, "", ""); err != nil {
			return privacyProjectError(key, err)
		}
		var current *time.Time
		var visibility string
		var closing *time.Time
		if err := tx.QueryRow(r.Context(), `select visibility,closing_since,public_since from projects where key=$1`, key).Scan(&visibility, &closing, &current); err != nil {
			return err
		}
		if visibility != model.ProjectPublic || closing != nil || current == nil || !current.Equal(since) {
			return errorf(apicode.ReturnStateChanged, "project %s is not public at %s", key, since.Format(time.RFC3339Nano))
		}
		return tx.QueryRow(r.Context(), `insert into project_return_confirmations(project_key,stopper,public_since,confirmed_by)
			values($1,$2,$3,$4) on conflict(project_key,stopper) do update set public_since=excluded.public_since,
			confirmed_at=statement_timestamp(),confirmed_by=excluded.confirmed_by returning confirmed_at`, key, stopper, since, by).Scan(&answer.ConfirmedAt)
	})
	if err != nil {
		s.writePrivacyError(w, r, err)
		return
	}
	answer.ConfirmedAt = answer.ConfirmedAt.UTC()
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) writePrivacyError(w http.ResponseWriter, r *http.Request, err error) {
	var refusal *apiError
	if errors.As(err, &refusal) {
		s.writeHandlerError(w, r, err)
		return
	}
	if r.Context().Err() == nil {
		slog.Warn("dispatch: privacy database operation failed", "project", r.PathValue("key"), "error", err)
	}
	writeError(w, r, apicode.DatabaseUnavailable, "database unavailable")
}
