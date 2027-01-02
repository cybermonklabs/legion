package access

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const ownerRecordTitleMax = 512

type ownerRecordInput struct {
	SessionID      string   `json:"session_id" required:"true" description:"The session whose actor the owner runs, by the id of its Envoy registration: the session_id of its rows in the lists of agents."`
	Person         string   `json:"person" required:"true" description:"The session's person, as the canonical full login <login>@<domain>."`
	Atespace       string   `json:"atespace" required:"true" description:"The namespace of the session's actor; not empty."`
	ActorUID       string   `json:"actor_uid" required:"true" description:"The uid of the session's actor; not empty."`
	State          string   `json:"state" required:"true" enum:"suspended,running,ended" description:"suspended once the owner's suspend of the actor is answered, running once a resume starts, and ended once the actor is deleted. Only a suspended record is listed; an ended one stays, so that an older write sent late does not list the session again."`
	SuspendedSince *string  `json:"suspended_since" required:"true" format:"date-time" description:"RFC 3339 UTC, with up to nine fractional digits: when the owner's suspend of the actor was answered, where state is suspended; null where state is running or ended."`
	Title          string   `json:"title" required:"true" description:"The session's title when the owner sent the record: at most 512 characters, and empty where it has none."`
	HostLabel      string   `json:"host_label" required:"true" description:"The machine group that the session runs in; not empty. The lists of agents show it as host and machine_label of a suspended session whose registration they do not show."`
	Projects       []string `json:"projects" required:"true" description:"The keys of the projects that the session's token names, an empty array where it names none: then only the session's person sees the session suspended."`
	Generation     string   `json:"generation" required:"true" format:"date-time" description:"RFC 3339 UTC, with up to nine fractional digits: the time of the owner's saved change that this record reports. Dispatch compares it as Unix nanoseconds, and keeps the record only where it is strictly greater than the generation of the record that it holds."`
}

type ownerRecordAnswer struct {
	SessionID  string `json:"session_id" description:"The session of the record."`
	State      string `json:"state" enum:"suspended,running,ended" description:"The state of the record that Dispatch holds after the write."`
	Generation string `json:"generation" format:"date-time" description:"The generation of the record that Dispatch holds after the write, in RFC 3339 UTC with nanoseconds."`
	Stored     bool   `json:"stored" description:"Whether Dispatch kept this write: false where the record that it holds has the same or a greater generation."`
}

var ownerRecordStates = []string{"suspended", "running", "ended"}

type ownerRecord struct {
	ownerRecordInput
	since      *time.Time
	generation int64
}

func ownerRecordUTC(value string) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339Nano, value)
	return at, err == nil && sessionMoveGenerationPattern.MatchString(value)
}

func ownerRecordOf(input ownerRecordInput) (ownerRecord, error) {
	record := ownerRecord{ownerRecordInput: input}
	invalid := func(format string, args ...any) (ownerRecord, error) {
		return ownerRecord{}, core.Errorf(apicode.InvalidBody, format, args...)
	}
	if input.SessionID == "" || input.SessionID != strings.TrimSpace(input.SessionID) || len(input.SessionID) > store.MaxSessionIDBytes ||
		strings.IndexFunc(input.SessionID, unicode.IsControl) >= 0 {
		return invalid("session_id must be a session id of 1 to %d bytes, without spaces around it or control characters", store.MaxSessionIDBytes)
	}
	local, domain, _ := strings.Cut(input.Person, "@")
	if local == "" || domain == "" || strings.Contains(domain, "@") || strings.IndexFunc(input.Person, unicode.IsSpace) >= 0 ||
		input.Person != model.CanonicalLogin(input.Person) {
		return invalid("person must be the canonical full login <login>@<domain> of the session's person")
	}
	if strings.TrimSpace(input.Atespace) == "" || strings.TrimSpace(input.ActorUID) == "" || strings.TrimSpace(input.HostLabel) == "" {
		return invalid("atespace, actor_uid and host_label must not be empty")
	}
	if utf8.RuneCountInString(input.Title) > ownerRecordTitleMax {
		return invalid("title must be at most %d characters", ownerRecordTitleMax)
	}
	if !slices.Contains(ownerRecordStates, input.State) {
		return invalid("state must be one of suspended, running or ended")
	}
	switch {
	case input.State == "suspended" && input.SuspendedSince == nil:
		return invalid("a suspended record requires suspended_since")
	case input.State != "suspended" && input.SuspendedSince != nil:
		return invalid("suspended_since must be null where state is %s", input.State)
	case input.SuspendedSince != nil:
		since, ok := ownerRecordUTC(*input.SuspendedSince)
		if !ok {
			return invalid("suspended_since must be an RFC 3339 UTC timestamp with at most nine fractional digits")
		}
		record.since = &since
	}
	if input.Projects == nil {
		return invalid("projects must be an array of project keys, empty where the token names none")
	}
	for _, key := range input.Projects {
		if !text.IsProjectKey(key) {
			return invalid("projects names %q, which is not a project key", key)
		}
	}
	record.Projects = slices.Compact(slices.Sorted(slices.Values(input.Projects)))
	if record.Projects == nil {
		record.Projects = []string{}
	}
	generation, ok := ownerRecordUTC(input.Generation)
	if !ok || generation.Year() < 1970 || generation.Year() > 2261 {
		return invalid("generation must be an RFC 3339 UTC timestamp from 1970 to 2261 with at most nine fractional digits")
	}
	record.generation = generation.UnixNano()
	return record, nil
}

const upsertOwnerRecordStatement = `
	insert into public.owner_session_records as held (session_id, person, atespace, actor_uid, state, suspended_since, title,
		host_label, projects, generation)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	on conflict (session_id) do update set person = excluded.person, atespace = excluded.atespace,
		actor_uid = excluded.actor_uid, state = excluded.state, suspended_since = excluded.suspended_since,
		title = excluded.title, host_label = excluded.host_label, projects = excluded.projects,
		generation = excluded.generation, recorded_at = statement_timestamp()
	where excluded.generation > held.generation
	returning true`

const heldOwnerRecordStatement = `select state, generation from public.owner_session_records where session_id = $1`

func (s *Server) recordOwnerSession(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.AdmittedCaller(w, r); !ok {
		return
	}
	var input ownerRecordInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	record, err := ownerRecordOf(input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := s.keepOwnerRecord(r.Context(), record)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("keep the owner's record of a session: %w", err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) keepOwnerRecord(ctx context.Context, record ownerRecord) (ownerRecordAnswer, error) {
	answer := ownerRecordAnswer{SessionID: record.SessionID}
	err := pgx.BeginFunc(ctx, s.Deps.Store.Pool, func(tx pgx.Tx) error {
		return store.AsOwner(ctx, tx, store.OwnerRecordsOwnerSessionRecord, func(tx pgx.Tx) error {
			err := tx.QueryRow(ctx, upsertOwnerRecordStatement, record.SessionID, record.Person, record.Atespace, record.ActorUID,
				record.State, record.since, record.Title, record.HostLabel, record.Projects, record.generation).Scan(&answer.Stored)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			var generation int64
			if err := tx.QueryRow(ctx, heldOwnerRecordStatement, record.SessionID).Scan(&answer.State, &generation); err != nil {
				return err
			}
			answer.Generation = time.Unix(0, generation).UTC().Format(time.RFC3339Nano)
			return nil
		})
	})
	return answer, err
}
