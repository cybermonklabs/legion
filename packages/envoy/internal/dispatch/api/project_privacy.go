package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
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
}

type returnConfirmation struct {
	Project     string    `json:"project,omitempty"`
	Stopper     string    `json:"stopper"`
	PublicSince time.Time `json:"public_since"`
	ConfirmedAt time.Time `json:"confirmed_at"`
}

type projectPrivacy struct {
	Project             string                `json:"project"`
	State               string                `json:"state" enum:"public,closing,private"`
	ClosingSince        *time.Time            `json:"closing_since"`
	Confirmations       []closingConfirmation `json:"confirmations"`
	PublicSince         *time.Time            `json:"public_since"`
	ReturnConfirmations []returnConfirmation  `json:"return_confirmations"`
}

type closingConfirmationInput struct {
	ClosingSince json.RawMessage `json:"closing_since" required:"true"`
}

type returnConfirmationInput struct {
	PublicSince json.RawMessage `json:"public_since" required:"true"`
}

// One statement reads a generation and every proof/discovery row of that same
// snapshot. Project row security hides a missing and an invisible key alike.
const projectPrivacyQuery = `select p.visibility,p.closing_since,p.public_since,
	coalesce((select jsonb_agg(jsonb_build_object(
		'stopper',c.stopper,'closing_since',c.closing_since,'confirmed_at',c.confirmed_at) order by c.stopper collate "C")
		from project_closing_confirmations c where c.project_key=p.key and c.closing_since=p.closing_since),'[]'::jsonb),
	coalesce((select jsonb_agg(jsonb_build_object('stopper',c.stopper,'public_since',c.public_since,
		'confirmed_at',c.confirmed_at) order by c.stopper collate "C")
		from project_return_confirmations c where c.project_key=p.key and c.public_since=p.public_since),'[]'::jsonb)
	from projects p where p.key=$1`

func (s *server) readProjectPrivacy(ctx context.Context, q access.Querier, key string) (projectPrivacy, error) {
	answer := projectPrivacy{Project: key}
	err := q.QueryRow(ctx, projectPrivacyQuery, key).Scan(&answer.State, &answer.ClosingSince, &answer.PublicSince,
		&answer.Confirmations, &answer.ReturnConfirmations)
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
	}
	for i := range answer.ReturnConfirmations {
		c := &answer.ReturnConfirmations[i]
		c.PublicSince = c.PublicSince.UTC()
		c.ConfirmedAt = c.ConfirmedAt.UTC()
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

func (s *server) privacyPool(r *http.Request, actor model.Actor) (*store.Pool, string, error) {
	key := r.PathValue("key")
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
	if stopper == "daemon" {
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
	if s.deps.System == nil || s.deps.System.Pool == nil {
		writeError(w, r, apicode.DatabaseUnavailable, "database unavailable")
		return
	}
	answer := closingConfirmation{Project: key, Stopper: stopper, ClosingSince: since}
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
		return tx.QueryRow(r.Context(), `insert into project_closing_confirmations(project_key,stopper,closing_since,confirmed_by)
			values($1,$2,$3,$4) on conflict(project_key,stopper) do update set closing_since=excluded.closing_since,
			confirmed_at=statement_timestamp(),confirmed_by=excluded.confirmed_by
			returning confirmed_at`, key, stopper, since, by).Scan(&answer.ConfirmedAt)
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
