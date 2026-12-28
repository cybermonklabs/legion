package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const agentMarkRecoverySource = "agent_mark_recovery_v1"
const agentMarkRecoveryRoute = "/api/v2/me/marks/{kind}/{id}"

type agentMarkRecovery struct {
	Version     int                    `json:"agent_mark_version"`
	Login       string                 `json:"login"`
	Person      string                 `json:"person"`
	Key         string                 `json:"key"`
	Digest      string                 `json:"digest"`
	Attempt     int                    `json:"attempt"`
	Method      string                 `json:"method"`
	Route       string                 `json:"route"`
	Path        string                 `json:"path"`
	Kind        string                 `json:"kind"`
	ID          string                 `json:"id"`
	Observation *agentMarkObservation  `json:"observation,omitempty"`
	Refusal     *agentMarkInputRefusal `json:"refusal,omitempty"`
}

type agentMarkObservation struct {
	Complete     bool                   `json:"complete"`
	Mark         markV2                 `json:"mark"`
	Units        []agentMarkCountedUnit `json:"units"`
	Dependencies []agentMarkDependency  `json:"dependencies"`
}

type agentMarkCountedUnit struct {
	Root  string   `json:"root_id"`
	Reply string   `json:"reply_id"`
	Path  []string `json:"path"`
}

type agentMarkDependency struct {
	ID         string          `json:"id"`
	Parent     *string         `json:"parent"`
	AuthorKind string          `json:"author_kind"`
	AuthorID   string          `json:"author_id"`
	Target     *string         `json:"target"`
	Issue      *string         `json:"issue_key"`
	CreatedAt  string          `json:"created_at"`
	Protection json.RawMessage `json:"protection"`
}

type agentMarkRefusalBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

type agentMarkInputRefusal struct {
	ValidatedAt string               `json:"validated_at"`
	Body        agentMarkRefusalBody `json:"body"`
}

func ownAgentMarkRoute(r *http.Request) bool {
	route, mounted := mountedRoute(r.Context())
	return mounted && route.Method == http.MethodPatch && route.Pattern == agentMarkRecoveryRoute &&
		r.Method == http.MethodPatch && r.PathValue("kind") == "agent" && r.PathValue("id") != ""
}

func (s *server) ownAgentMarkPerson(r *http.Request) (login, person string, ok bool) {
	actor, human, admitted := admittedCallerOf(r)
	if !admitted || !actor.Credential.Holds(model.ScopePerson) {
		return "", "", false
	}
	return requestKeyLogin(actor, human), personActor(actor, "").ID, true
}

func (s *server) ownAgentMarkKey(r *http.Request, held heldRequestKey) bool {
	if !ownAgentMarkRoute(r) || held.method != r.Method || held.path != r.URL.Path {
		return false
	}
	login, _, ok := s.ownAgentMarkPerson(r)
	if !ok || login != held.login {
		return false
	}
	if held.sourceRelation == agentMarkRecoverySource {
		return held.sourceID == r.PathValue("id")
	}
	return held.sourceRelation == "" && held.sourceID == ""
}

// agentMarkHidesRows reports whether a row can be hidden from the caller. Only such a caller's stored mark
// needs evidence of what it counted, and only their repeat is judged again.
func (s *server) agentMarkHidesRows(r *http.Request) bool {
	_, viewer, resolved, err := s.requestViewerOf(r)
	return err != nil || resolved && !viewerSeesEveryRow(viewer)
}

func (s *server) answerAgentMarkControl(w http.ResponseWriter, r *http.Request, key string, held heldRequestKey, state keyState, route keyedRoute) bool {
	if !s.ownAgentMarkKey(r, held) || !s.agentMarkHidesRows(r) {
		return false
	}
	switch state {
	case keyReused:
		s.refuseKeyed(w, r, route, errorf(apicode.KeyReused,
			"%s %q was already used with different content; this request was not run: a changed request needs a new key",
			contracts.IdempotencyKeyHeader, key), nil)
	case keyInFlight:
		s.writeKeyInFlight(w, r, route, key, nil)
	case keyCommitted:
		s.writeKeyCommitted(w, r, route, key, held)
	case keyAnswered:
		// A stored count without evidence cannot say which messages it counted.
		if *held.status != http.StatusOK || held.recovery != nil {
			return false
		}
		s.writeKeyCommitted(w, r, route, key, held)
	default:
		return false
	}
	return true
}

func (s *server) answerUndigestedAgentMark(w http.ResponseWriter, r *http.Request, key string, held heldRequestKey, found bool, route keyedRoute) bool {
	if !ownAgentMarkRoute(r) || !s.agentMarkHidesRows(r) {
		return false
	}
	if !found || !s.ownAgentMarkKey(r, held) {
		s.writeKeyedPathMissing(w, r)
		return true
	}
	switch {
	case held.expired || held.status != nil:
		s.writeKeyFreed(w, r, route, key, nil)
	case !held.lapsed:
		s.writeKeyInFlight(w, r, route, key, nil)
	case held.committed || held.recovery != nil:
		s.writeKeyCommitted(w, r, route, key, held)
	default:
		s.writeKeyFreed(w, r, route, key, nil)
	}
	return true
}

func agentMarkPoint(r *http.Request, claim requestKeyClaim, person string) agentMarkRecovery {
	return agentMarkRecovery{
		Version: 1, Login: claim.login, Person: person, Key: claim.key, Digest: claim.digest, Attempt: claim.attempt,
		Method: r.Method, Route: agentMarkRecoveryRoute, Path: r.URL.Path, Kind: "agent", ID: r.PathValue("id"),
	}
}

func lockAgentMarkRecoveryKey(ctx context.Context, tx pgx.Tx, point agentMarkRecovery) error {
	return store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(owner pgx.Tx) error {
		tag, err := store.ExecLockWaitTag(ctx, owner, `select 1 from request_keys
			where login=$1 and idempotency_key=$2 and attempt=$3 and request_digest=$4
			  and method=$5 and path=$6 and source_relation=$7 and source_id=$8
			  and status is null and recovery is null for update`,
			point.Login, point.Key, point.Attempt, point.Digest, point.Method, point.Path, agentMarkRecoverySource, point.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errRequestKeyTakenOver
		}
		return nil
	})
}

func bindAgentMarkRecovery(ctx context.Context, tx pgx.Tx, point agentMarkRecovery) error {
	if err := lockAgentMarkRecoveryKey(ctx, tx, point); err != nil {
		return err
	}
	return bindRequestKeyRecovery(ctx, tx, point)
}

func markAgentMarkExecuted(ctx context.Context, tx pgx.Tx) error {
	claim, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !keyed || claim.agentMarkID == "" {
		return nil
	}
	return store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(owner pgx.Tx) error {
		tag, err := owner.Exec(ctx, `update request_keys set committed_at=coalesce(committed_at, now())
			where login=$1 and idempotency_key=$2 and attempt=$3 and request_digest=$4
			  and source_relation=$5 and source_id=$6 and status is null and recovery is null`,
			claim.login, claim.key, claim.attempt, claim.digest, agentMarkRecoverySource, claim.agentMarkID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errRequestKeyTakenOver
		}
		return nil
	})
}

func agentMarkProtectionColumns() ([]string, store.RowSecurityMetadata, error) {
	metadata, err := store.RowSecurityMetadataFor(store.RowSecurityClasses, "messages")
	if err != nil {
		return nil, metadata, err
	}
	columns := make([]string, 0, len(metadata.Columns)+len(metadata.CopyColumns)+3)
	for _, column := range metadata.Columns {
		columns = append(columns, column.Name)
	}
	columns = append(columns, metadata.CopyColumns...)
	columns = append(columns, "author", "undelivered_role", "undelivered_event_ids")
	return columns, metadata, nil
}

func agentMarkProtectionSQL(alias string, columns []string) string {
	members := make([]string, 0, 2*len(columns))
	for _, column := range columns {
		members = append(members, store.QuoteLiteral(column), pgx.Identifier{alias, column}.Sanitize())
	}
	return "jsonb_build_object(" + strings.Join(members, ", ") + ")"
}

func (s *server) captureAgentMark(r *http.Request, actor model.Actor) (markV2, error) {
	claim, keyed := r.Context().Value(requestKeyClaimKey{}).(requestKeyClaim)
	// The mark is already stored, and a message that the key fill has not reached can give no evidence.
	if !keyed || !ownAgentMarkRoute(r) || !s.agentMarkHidesRows(r) {
		return s.markOf(r.Context(), actor, "agent", r.PathValue("id"))
	}
	columns, metadata, err := agentMarkProtectionColumns()
	if err != nil {
		return markV2{}, err
	}
	ctx := store.WithoutBeforeCommit(r.Context())
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return markV2{}, err
	}
	defer tx.Rollback(ctx)
	ctx, _, err = snapshotViewerOf(ctx, tx)
	if err != nil {
		return markV2{}, err
	}
	statement := `with recursive` + unreadDirectRepliesQuery(true) + `,
		counted as materialized (
			select root_id::text as root_id, reply_id::text as reply_id, dependency_path::text[] as path
			from unread_direct_replies
		), dependency_ids as (
			select distinct unnest(dependency_path) as id from unread_direct_replies
		), dependencies as materialized (
			select m.id::text as id, m.in_reply_to::text as parent, m.author->>'kind' as author_kind,
			       m.author->>'id' as author_id, m.target, m.issue_key, m.created_at,
			       ` + agentMarkProtectionSQL("m", columns) + ` as protection,
			       coalesce((select ` + metadata.Complete + ` from (select m.*) captured), false) as complete
			from messages m join dependency_ids on dependency_ids.id=m.id
		)
		select (select cleared_before from direct_marks where session_id=$3),
		       (select read_through from direct_marks where session_id=$3),
		       (select count(*)::int from counted),
		       (select pinned_at from user_agent_pin where login=$1 and session_id=$3),
		       coalesce((select jsonb_agg(to_jsonb(c) order by root_id, reply_id, path) from counted c), '[]'),
		       coalesce((select jsonb_agg(to_jsonb(d)-'complete' order by id) from dependencies d), '[]'),
		       coalesce((select bool_and(complete) from dependencies), true)`
	var state userAgentState
	var cleared, read, pinned *time.Time
	var units, dependencies []byte
	var complete bool
	id := r.PathValue("id")
	if err := tx.QueryRow(ctx, statement, unreadDirectRepliesArgs(actor.ID, &id)...).Scan(
		&cleared, &read, &state.UnreadReplies, &pinned, &units, &dependencies, &complete,
	); err != nil {
		return markV2{}, fmt.Errorf("capture the agent mark's original observation: %w", err)
	}
	state.ClearedBefore, state.ReadThrough, state.PinnedAt = timestampPtr(cleared), timestampPtr(read), timestampPtr(pinned)
	point := agentMarkPoint(r, claim, model.CanonicalLogin(actor.ID))
	point.Observation = &agentMarkObservation{Complete: complete, Mark: agentMark(id, state)}
	if err := json.Unmarshal(units, &point.Observation.Units); err != nil {
		return markV2{}, err
	}
	if err := json.Unmarshal(dependencies, &point.Observation.Dependencies); err != nil {
		return markV2{}, err
	}
	if !agentMarkObservationValid(point.Observation, point.Person, point.ID, columns) {
		return markV2{}, errors.New("the agent mark's original evidence is incomplete")
	}
	if err := tx.Rollback(ctx); err != nil {
		return markV2{}, err
	}
	if err := pgx.BeginFunc(ctx, s.deps.Store.Pool, func(bind pgx.Tx) error {
		return bindAgentMarkRecovery(ctx, bind, point)
	}); err != nil {
		return markV2{}, err
	}
	return point.Observation.Mark, nil
}

func (s *server) keepAgentMarkInputRefusal(r *http.Request, at time.Time, verdict error) error {
	claim, keyed := r.Context().Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !keyed || !ownAgentMarkRoute(r) {
		return nil
	}
	var failure *apiError
	if !errors.As(verdict, &failure) {
		return nil
	}
	code, status := refusalPair(r, failure.code)
	if status != http.StatusBadRequest || failure.code != apicode.InvalidState {
		return nil
	}
	_, person, ok := s.ownAgentMarkPerson(r)
	if !ok {
		return errors.New("the agent mark's person is unresolved")
	}
	point := agentMarkPoint(r, claim, person)
	point.Refusal = &agentMarkInputRefusal{ValidatedAt: timestampValue(at), Body: agentMarkRefusalBody{Code: code, Error: failure.message}}
	if claim.agentMarkRefusal == nil {
		return errors.New("the agent mark's refusal settlement is unavailable")
	}
	*claim.agentMarkRefusal = &point
	return nil
}

func (s *server) settleAgentMarkInputRefusal(ctx context.Context, claim requestKeyClaim, status int, headers http.Header, response []byte) error {
	ctx = store.WithoutBeforeCommit(ctx)
	ctx = context.WithValue(ctx, requestKeyClaimKey{}, claim)
	point := **claim.agentMarkRefusal
	if status != http.StatusBadRequest || point.Refusal == nil {
		return errors.New("the agent mark's refusal changed before settlement")
	}
	var saved agentMarkRefusalBody
	if !agentMarkDecodeExact(response, &saved) || saved != point.Refusal.Body {
		return errors.New("the agent mark's refusal changed before settlement")
	}
	encoded, err := json.Marshal(point)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.deps.Store.Pool, func(tx pgx.Tx) error {
		if err := bindAgentMarkRecovery(ctx, tx, point); err != nil {
			return err
		}
		return store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(owner pgx.Tx) error {
			tag, err := owner.Exec(ctx, `update request_keys set status=$4, headers=$5, response=$6, leased_at=null
				where login=$1 and idempotency_key=$2 and attempt=$3 and status is null and committed_at is null
				  and request_digest=$7 and method=$8 and path=$9 and recovery=$10::jsonb`,
				claim.login, claim.key, claim.attempt, status, headers, response, point.Digest, point.Method, point.Path, encoded)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errRequestKeyTakenOver
			}
			return nil
		})
	})
}

func agentMarkDecodeExact(encoded []byte, into any) bool {
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if decoder.Decode(into) != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) {
		return false
	}
	canonical, err := json.Marshal(into)
	if err != nil {
		return false
	}
	var original, roundTrip any
	return json.Unmarshal(encoded, &original) == nil && json.Unmarshal(canonical, &roundTrip) == nil &&
		reflect.DeepEqual(original, roundTrip)
}

func agentMarkObservationValid(observation *agentMarkObservation, login, id string, columns []string) bool {
	if observation == nil || !observation.Complete || observation.Units == nil || observation.Dependencies == nil ||
		observation.Mark.Kind != "agent" || observation.Mark.ID != id || observation.Mark.Pinned == nil ||
		observation.Mark.UnreadReplies == nil || *observation.Mark.UnreadReplies < 0 ||
		*observation.Mark.UnreadReplies != len(observation.Units) {
		return false
	}
	mark := observation.Mark
	if !reflect.DeepEqual(mark, agentMark(id, userAgentState{ClearedBefore: mark.ClearedBefore, ReadThrough: mark.ReadThrough,
		UnreadReplies: *mark.UnreadReplies, PinnedAt: mark.PinnedAt})) {
		return false
	}
	for _, value := range []*string{mark.ClearedBefore, mark.ReadThrough, mark.PinnedAt} {
		if value != nil {
			if _, err := time.Parse(time.RFC3339Nano, *value); err != nil {
				return false
			}
		}
	}
	dependencies := make(map[string]agentMarkDependency, len(observation.Dependencies))
	for _, dependency := range observation.Dependencies {
		parsed, err := uuid.Parse(dependency.ID)
		if err != nil || parsed.String() != dependency.ID || dependency.AuthorKind == "" || dependency.AuthorID == "" {
			return false
		}
		if _, duplicate := dependencies[dependency.ID]; duplicate {
			return false
		}
		if _, err := time.Parse(time.RFC3339Nano, dependency.CreatedAt); err != nil {
			return false
		}
		var protection map[string]json.RawMessage
		if !agentMarkDecodeExact(dependency.Protection, &protection) || len(protection) != len(columns) {
			return false
		}
		for _, column := range columns {
			if _, found := protection[column]; !found {
				return false
			}
		}
		dependencies[dependency.ID] = dependency
	}
	used := make(map[string]bool, len(dependencies))
	counted := make(map[string]bool, len(observation.Units))
	for _, unit := range observation.Units {
		if len(unit.Path) < 2 || unit.Path[0] != unit.Root || unit.Path[len(unit.Path)-1] != unit.Reply || counted[unit.Reply] {
			return false
		}
		counted[unit.Reply] = true
		path := make(map[string]bool, len(unit.Path))
		for index, identity := range unit.Path {
			dependency, found := dependencies[identity]
			if !found || path[identity] {
				return false
			}
			path[identity], used[identity] = true, true
			if index == 0 {
				if dependency.Parent != nil || dependency.AuthorKind != "user" || model.CanonicalLogin(dependency.AuthorID) != login ||
					dependency.Issue != nil || dependency.Target == nil || *dependency.Target != "session:"+id {
					return false
				}
			} else if dependency.Parent == nil || *dependency.Parent != unit.Path[index-1] {
				return false
			}
			if index == len(unit.Path)-1 && dependency.AuthorKind != "session" {
				return false
			}
		}
	}
	return len(used) == len(dependencies)
}

func (s *server) agentMarkAnswerVisible(r *http.Request, held heldRequestKey) (handled, visible bool, err error) {
	newFormat := held.sourceRelation == agentMarkRecoverySource
	own := s.ownAgentMarkKey(r, held)
	if !newFormat && !own {
		return false, false, nil
	}
	if !s.agentMarkHidesRows(r) {
		return true, true, nil
	}
	if !own {
		return true, false, nil
	}
	if !newFormat {
		if held.recovery != nil {
			return false, false, nil
		}
		return s.agentMarkLegacyInputVisible(r, held)
	}
	_, person, ok := s.ownAgentMarkPerson(r)
	if !ok || held.sourceID != r.PathValue("id") || held.status == nil || !held.kept {
		return true, false, nil
	}
	var point agentMarkRecovery
	if !agentMarkDecodeExact(held.recovery, &point) || point.Version != 1 || point.Login != held.login || point.Person != person || point.Key != held.key ||
		point.Digest != held.digest || point.Attempt != held.attempt || point.Method != held.method || point.Method != r.Method ||
		point.Path != held.path || point.Path != r.URL.Path || point.Route != agentMarkRecoveryRoute || point.Kind != "agent" || point.ID != held.sourceID ||
		(point.Observation == nil) == (point.Refusal == nil) {
		return true, false, nil
	}
	if point.Refusal != nil {
		return true, agentMarkRefusalVisible(r, held, point.Refusal), nil
	}
	if *held.status != http.StatusOK {
		return true, false, nil
	}
	columns, metadata, err := agentMarkProtectionColumns()
	if err != nil {
		return true, false, err
	}
	if !agentMarkObservationValid(point.Observation, point.Person, point.ID, columns) {
		return true, false, nil
	}
	var members map[string]json.RawMessage
	if !agentMarkDecodeExact(held.response, &members) || members == nil {
		return true, false, nil
	}
	delete(members, "write_recipients")
	encoded, err := json.Marshal(members)
	if err != nil {
		return true, false, err
	}
	var mark markV2
	if !agentMarkDecodeExact(encoded, &mark) || !reflect.DeepEqual(mark, point.Observation.Mark) {
		return true, false, nil
	}
	ctx := r.Context()
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return true, false, err
	}
	defer tx.Rollback(ctx)
	ctx, _, err = snapshotViewerOf(ctx, tx)
	if err != nil {
		return true, false, err
	}
	predicate, err := store.RowSecurityPredicate(store.RowSecurityClasses, "messages", "m", store.RowSecurityViewer{
		Projects: "(select public.dispatch_viewer_projects())", Open: "(select public.dispatch_viewer_open())", Parties: "(select public.dispatch_viewer_parties())",
	})
	if err != nil {
		return true, false, err
	}
	dependencies, err := json.Marshal(point.Observation.Dependencies)
	if err != nil {
		return true, false, err
	}
	var admissible bool
	err = tx.QueryRow(ctx, `with evidence as materialized (
		select * from jsonb_to_recordset($1::jsonb) as d(id text, parent text, author_kind text, author_id text, target text, issue_key text, created_at timestamptz, protection jsonb)
	)
	select not exists (
		select 1 from evidence e
		where not exists (
			select 1 from messages m
			where m.id::text=e.id and m.in_reply_to::text is not distinct from e.parent
			  and m.author->>'kind'=e.author_kind and m.author->>'id'=e.author_id and m.target is not distinct from e.target
			  and m.issue_key is not distinct from e.issue_key and m.created_at=e.created_at
			  and `+agentMarkProtectionSQL("m", columns)+` = e.protection
			  and coalesce((`+predicate+`), false)
			  and coalesce((select `+metadata.Complete+` from (select m.*) original), false)
		)
	)`, dependencies).Scan(&admissible)
	if err != nil {
		return true, false, fmt.Errorf("authorize the agent mark's original dependencies: %w", err)
	}
	return true, admissible, nil
}

func agentMarkRefusalVisible(r *http.Request, held heldRequestKey, refusal *agentMarkInputRefusal) bool {
	if *held.status != http.StatusBadRequest || held.committed || refusal == nil {
		return false
	}
	decoded, ok := decodedV2(r)
	if !ok || !decoded.bodyRead {
		return false
	}
	input, ok := decoded.body.(agentMarkV2Input)
	if !ok {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, refusal.ValidatedAt)
	if err != nil {
		return false
	}
	_, verdict := parseUserAgentStateInput(at, r.PathValue("id"), userAgentStateInput(input))
	var failure *apiError
	if !errors.As(verdict, &failure) || failure.code != apicode.InvalidState {
		return false
	}
	name, status := refusalPair(r, failure.code)
	want := agentMarkRefusalBody{Code: name, Error: failure.message}
	var saved agentMarkRefusalBody
	return status == *held.status && refusal.Body == want && agentMarkDecodeExact(held.response, &saved) && saved == want
}

func (s *server) agentMarkLegacyInputVisible(r *http.Request, held heldRequestKey) (bool, bool, error) {
	if held.status == nil || *held.status != http.StatusBadRequest || held.committed || !held.kept {
		return false, false, nil
	}
	decoded, ok := decodedV2(r)
	if !ok || !decoded.bodyRead {
		return false, false, nil
	}
	input, ok := decoded.body.(agentMarkV2Input)
	if !ok {
		return false, false, nil
	}
	clockFree := true
	for _, cutoff := range []*string{input.ClearedBefore, input.ReadThrough} {
		if cutoff == nil {
			continue
		}
		if _, err := time.Parse(time.RFC3339, *cutoff); err == nil {
			clockFree = false
		}
		break
	}
	if !clockFree {
		return false, false, nil
	}
	at := time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)
	refusal := &agentMarkInputRefusal{ValidatedAt: timestampValue(at)}
	_, verdict := parseUserAgentStateInput(at, r.PathValue("id"), userAgentStateInput(input))
	var failure *apiError
	if !errors.As(verdict, &failure) || failure.code != apicode.InvalidState {
		return false, false, nil
	}
	name, _ := refusalPair(r, failure.code)
	refusal.Body = agentMarkRefusalBody{Code: name, Error: failure.message}
	return true, agentMarkRefusalVisible(r, held, refusal), nil
}
