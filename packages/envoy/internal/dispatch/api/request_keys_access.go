package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) execRequestKey(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	var tag pgconn.CommandTag
	err := store.AsOwnerIn(ctx, s.deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
		rows, err := q.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		rows.Close()
		tag = rows.CommandTag()
		return rows.Err()
	})
	return tag, err
}

func keyedSourceColumn(relation string) string {
	switch relation {
	case "issues", "projects":
		return "key"
	case "messages", "comments", "asks", "broadcasts", "artifacts", "definitions", "check_results", "handoffs", "going_requests", "going_runs", "search_records", "agent_sessions":
		return "id"
	}
	return ""
}

func keyedSourceExists(ctx context.Context, q store.Queryer, relation, id string) (bool, error) {
	column, argument := keyedSourceColumn(relation), "$1"
	switch {
	case column == "":
		return false, fmt.Errorf("a keyed answer names the source relation %q, which has no stored source rule", relation)
	case column == "id" && relation != "agent_sessions":
		canonical, addressed := postgresUUID(id)
		if !addressed {
			return false, nil
		}
		id, argument = canonical, "$1::uuid"
	}
	var exists bool
	if err := q.QueryRow(ctx, `select exists (select 1 from `+pgx.Identifier{relation}.Sanitize()+
		` where `+pgx.Identifier{column}.Sanitize()+` = `+argument+`)`, id).Scan(&exists); err != nil {
		return false, fmt.Errorf("read the row that a keyed answer names: %w", err)
	}
	return exists, nil
}

func keyedPathSource(r *http.Request) (relation, id string) {
	route, mounted := mountedRoute(r.Context())
	if !mounted {
		return "", ""
	}
	if strings.Contains(route.Pattern, "/going-runs/{id}") {
		return "going_runs", r.PathValue("id")
	}
	if strings.Contains(route.Pattern, "/going-requests/{id}") {
		return "going_requests", r.PathValue("id")
	}
	if strings.Contains(route.Pattern, "/search-records/{id}/opened-hits") {
		return "search_records", r.PathValue("id")
	}
	switch route.ProjectOf {
	case projectPathIssue:
		return "issues", r.PathValue("key")
	case projectPathProject:
		return "projects", r.PathValue("key")
	case projectPathArtifact:
		return "artifacts", r.PathValue("id")
	case projectPathAsk:
		return "asks", r.PathValue("id")
	case projectPathComment:
		return "comments", r.PathValue("id")
	case projectPathMessage:
		return "messages", r.PathValue("id")
	case projectPathResult:
		return "check_results", r.PathValue("id")
	case projectPathHandoff:
		return "handoffs", r.PathValue("id")
	case projectPathBroadcast:
		return "broadcasts", r.PathValue("id")
	}
	return "", ""
}

// keyedMarkWrites is the write of one mark, or the agent marks among the writes of several. An item that does not
// decode counts as a mark that changes nothing: the handler refuses it.
func keyedMarkWrites(r *http.Request) []markWrite {
	if kind := r.PathValue("kind"); kind != "" {
		return []markWrite{{kind: kind, id: r.PathValue("id"), arm: v2BodyArm(r)}}
	}
	var writes []markWrite
	for _, item := range v2Body[marksPatchV2Input](r).Items {
		if item.Kind != "agent" {
			continue
		}
		write, err := markItemWrite(item)
		if err != nil {
			write = markWrite{kind: item.Kind, id: item.ID}
		}
		writes = append(writes, write)
	}
	return writes
}

// ownKeyRan reports whether a write under the caller's key is running or has succeeded.
func (s *server) ownKeyRan(r *http.Request) (bool, error) {
	login, _, ok := s.ownAgentMarkPerson(r)
	key, _, err := requestKeyHeader(r)
	if !ok || err != nil {
		return false, nil
	}
	held, found, err := s.readHeldRequestKey(r.Context(), login, key)
	if err != nil || !found || held.expired {
		return false, err
	}
	if held.status == nil {
		return held.committed || !held.lapsed, nil
	}
	return *held.status >= http.StatusOK && *held.status < http.StatusMultipleChoices, nil
}

// keyedMarksVisible judges the object that a write of one mark names, and the agents that a write of several names.
// It runs before the key is read: an answer that was kept while the caller saw an agent would tell them that a hidden
// agent exists. An unpin that ran took away the pin that admitted it, so its repeat is left to the key.
func (s *server) keyedMarksVisible(w http.ResponseWriter, r *http.Request) bool {
	writes := keyedMarkWrites(r)
	if slices.ContainsFunc(writes, markWrite.onlyUnpins) {
		ran, err := s.ownKeyRan(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
		if ran {
			writes = slices.DeleteFunc(writes, markWrite.onlyUnpins)
		}
	}
	for _, write := range writes {
		if !s.requireMarkTarget(w, r, write) {
			return false
		}
	}
	return true
}

func (s *server) keyedPathVisible(w http.ResponseWriter, r *http.Request, handler http.HandlerFunc) bool {
	relation, id := keyedPathSource(r)
	route, mounted := mountedRoute(r.Context())
	mark := mounted && strings.HasPrefix(route.Pattern, "/api/v2/me/marks")
	if (relation == "" || id == "") && !mark {
		return true
	}
	r, viewer, resolved, err := s.requestViewerOf(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	if !resolved || access.SeesEveryRow(viewer) || receivedOnly(r.Context()) {
		return true
	}
	if mark {
		return s.keyedMarksVisible(w, r)
	}
	if relation == "asks" {
		if _, addressed := postgresUUID(id); !addressed {
			return true
		}
	}
	if mounted && relation == "projects" {
		if rule := s.keyedMetadataRule(r, *route, viewer); rule != "" {
			visible, err := s.keyedMetadataProjectVisible(r.Context(), rule, id)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return false
			}
			if !visible {
				s.writeKeyedPathMissing(w, r)
			}
			return visible
		}
	}
	visible, err := keyedSourceExists(r.Context(), s.deps.Store.Pool, relation, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if !visible && admittedIssueWriteProject(r.Context()) != "" {
		if err := pgx.BeginFunc(r.Context(), s.deps.Store.Pool, func(tx pgx.Tx) error {
			var err error
			visible, err = keyedSourceExists(r.Context(), tx, relation, id)
			return err
		}); err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
	}
	if !visible {
		var err error
		visible, err = s.keyedRemovedArtifactReplay(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
	}
	if visible {
		return true
	}
	if mounted {
		if _, hidden := s.seenTargetOf(*route, handler); hidden != nil {
			hidden(w, r)
			return false
		}
	}
	s.writeKeyedPathMissing(w, r)
	return false
}

func (s *server) keyedRemovedArtifactReplay(r *http.Request) (bool, error) {
	route, mounted := mountedRoute(r.Context())
	if !mounted || r.Method != http.MethodDelete || route.Pattern != "/api/v2/artifacts/{id}" {
		return false, nil
	}
	key, present, err := requestKeyHeader(r)
	if !present || err != nil {
		return false, nil
	}
	actor, human, admitted := admittedCallerOf(r)
	if !admitted {
		return false, errNoAdmittedCaller
	}
	held, found, err := s.readHeldRequestKey(r.Context(), requestKeyLogin(actor, human), key)
	if err != nil || !found || held.expired || !held.committed || !held.kept || held.status == nil ||
		*held.status != http.StatusNoContent || held.method != r.Method || held.path != r.URL.Path {
		return false, err
	}
	relation, id := keyedRecoverySource(held)
	if relation != "artifacts" || id != r.PathValue("id") {
		return false, nil
	}
	r, viewer, resolved, err := s.requestViewerOf(r)
	if err != nil || !resolved {
		return false, err
	}
	return s.keyedAnswerVisible(r, held, viewer)
}

func (s *server) keyedRemovedArtifactVisible(ctx context.Context, id string) (bool, error) {
	var visible bool
	err := s.deps.Store.Pool.QueryRow(ctx, `select exists (
		select 1 from events where type = 'artifact.removed'
		  and id = any(array(select found.id from public.dispatch_artifact_deleted_event_keys(array[$1::text]) found))
	)`, id).Scan(&visible)
	if err != nil {
		return false, fmt.Errorf("read a removed document's visible deletion record: %w", err)
	}
	return visible, nil
}

func (s *server) keyedMetadataRule(r *http.Request, route apiRoute, viewer model.Viewer) store.OwnerRule {
	if route.ProjectOf != projectPathProject {
		return ""
	}
	caller, _, _ := admittedCallerOf(r)
	switch {
	case route.AdminsReach && s.adminReaches(r, viewer, r.PathValue("key")):
		return store.OwnerManagesProjectAccess
	case route.PrivacyStoresReach && s.privacyStoreOf(caller) != "":
		return store.OwnerManagesProjectPrivacyState
	case route.AccessAccountsReach && listsServiceAccount(caller, s.deps.AccessAccounts):
		return store.OwnerAnswersProjectMembership
	}
	return ""
}

func (s *server) keyedMetadataProjectVisible(ctx context.Context, rule store.OwnerRule, key string) (bool, error) {
	var found bool
	err := store.AsOwnerIn(ctx, s.deps.Store.Pool, rule, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select exists (select 1 from projects where key = $1)`, key).Scan(&found)
	})
	return found, err
}

func (s *server) writeKeyedPathMissing(w http.ResponseWriter, r *http.Request) {
	relation, id := keyedPathSource(r)
	if relation == "going_runs" {
		writeGoingRunNotFound(w, r)
		return
	}
	if relation == "going_requests" {
		writeGoingRequestNotFound(w, r)
		return
	}
	if relation == "search_records" {
		s.writeHandlerError(w, r, errorf(apicode.SearchRecordNotFound,
			"no search record has the id %s: a search stores its record once it has answered, so a hit opened at once may be sent again a moment later", id))
		return
	}
	code, noun := apicode.NotFound, "row"
	if route, mounted := mountedRoute(r.Context()); mounted {
		code, noun = sightNotFound(*route)
	}
	writeError(w, r, code, noun+" not found")
}

func keyedRecoverySource(held heldRequestKey) (string, string) {
	if held.sourceRelation == agentMarkRecoverySource {
		return held.sourceRelation, held.sourceID
	}
	var point struct {
		MessageID    string `json:"message_id"`
		CommentID    string `json:"comment_id"`
		BroadcastID  string `json:"broadcast_id"`
		ArtifactID   string `json:"artifact_id"`
		DefinitionID string `json:"definition_id"`
		Issue        struct {
			Key string `json:"key"`
		} `json:"issue"`
		Answer struct {
			Issue string `json:"issue"`
		} `json:"answer"`
	}
	if json.Unmarshal(held.recovery, &point) == nil {
		for _, source := range []struct{ relation, id string }{
			{"messages", point.MessageID}, {"comments", point.CommentID},
			{"broadcasts", point.BroadcastID}, {"artifacts", point.ArtifactID},
			{"definitions", point.DefinitionID}, {"issues", point.Issue.Key}, {"issues", point.Answer.Issue},
		} {
			if source.id != "" {
				return source.relation, source.id
			}
		}
	}
	return held.sourceRelation, held.sourceID
}

func (held heldRequestKey) changesStatus() bool {
	var point struct {
		Events *[]int64 `json:"events"`
	}
	return held.finished || json.Unmarshal(held.recovery, &point) == nil && point.Events != nil
}

func keyedResponseSource(r *http.Request, status int, body []byte) (relation, id string) {
	route, mounted := mountedRoute(r.Context())
	if !mounted || status < 200 || status > 299 || len(body) == 0 {
		return "", ""
	}
	var answer struct {
		ID       string `json:"id"`
		Key      string `json:"key"`
		SearchID string `json:"search_id"`
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Issue struct {
			Key string `json:"key"`
		} `json:"issue"`
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return "", ""
	}
	switch {
	case answer.Artifact.ID != "":
		return "artifacts", answer.Artifact.ID
	case answer.Issue.Key != "":
		return "issues", answer.Issue.Key
	case answer.Ask.ID != "":
		return "asks", answer.Ask.ID
	case answer.Message.ID != "":
		return "messages", answer.Message.ID
	}
	switch {
	case strings.Contains(route.Pattern, "/search-records/{id}/opened-hits"):
		return "search_records", answer.SearchID
	case strings.HasSuffix(route.Pattern, "/going/requests"), strings.HasSuffix(route.Pattern, "/going-requests"):
		return "going_requests", answer.ID
	case strings.HasSuffix(route.Pattern, "/going-runs"), strings.Contains(route.Pattern, "/going-runs/{id}"):
		return "going_runs", answer.ID
	}
	relation = route.Resource
	if keyedSourceColumn(relation) == "" {
		for _, segment := range strings.Split(route.Pattern, "/") {
			if keyedSourceColumn(segment) != "" {
				relation = segment
			}
		}
	}
	if relation != "" && !strings.HasSuffix(route.Pattern, "/"+relation) && !strings.HasSuffix(route.Pattern, "/"+relation+"/{id}") {
		return "", ""
	}
	switch keyedSourceColumn(relation) {
	case "key":
		return relation, answer.Key
	case "id":
		return relation, answer.ID
	}
	return "", ""
}

func (s *server) authorizeKeyedAnswer(w http.ResponseWriter, r *http.Request, held heldRequestKey) bool {
	if held.authorized {
		return true
	}
	r, viewer, resolved, err := s.requestViewerOf(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return false
	}
	if !resolved {
		return true
	}
	visible, err := s.keyedAnswerVisible(r, held, viewer)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if visible {
		return true
	}
	if route, mounted := mountedRoute(r.Context()); mounted && route.Scope == scopeProject {
		covers, scoped, err := s.callerProject(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
		if scoped {
			w.Header().Del(contracts.IdempotencyKeyHeader)
			w.Header().Del(contracts.IdempotencyReplayedHeader)
			s.writeHandlerError(w, r, projectScopeRefusal(r, *route, covers))
			return false
		}
	}
	relation, source := keyedRecoverySource(held)
	if relation == "going_runs" {
		writeGoingRunNotFound(w, r)
		return false
	}
	if relation == "going_requests" {
		if pathRelation, _ := keyedPathSource(r); pathRelation == "going_requests" {
			writeGoingRequestNotFound(w, r)
			return false
		}
		s.writeHandlerError(w, r, errProjectNotFound())
		return false
	}
	if relation == "search_records" {
		s.writeHandlerError(w, r, errorf(apicode.SearchRecordNotFound,
			"no search record has the id %s: a search stores its record once it has answered, so a hit opened at once may be sent again a moment later", source))
		return false
	}
	// The path of a create names no issue, so a missing one would read as a create that was never made.
	if pathRelation, _ := keyedPathSource(r); relation == "issues" && pathRelation == "" && held.status != nil {
		withholdStoredAnswer(w, r, *held.status)
		return false
	}
	code, noun := apicode.NotFound, "row"
	if route, mounted := mountedRoute(r.Context()); mounted {
		code, noun = sightNotFound(*route)
	}
	writeError(w, r, code, noun+" not found")
	return false
}

// callerMissesRows reports whether a row can be hidden from the caller of r. Only such a caller's repeat is
// judged again: for everybody else the kept answer stands, whatever became of the rows that it names.
func (s *server) callerMissesRows(r *http.Request) bool {
	_, viewer, resolved, err := s.requestViewerOf(r)
	return err != nil || resolved && !access.SeesEveryRow(viewer)
}

// withholdStoredAnswer answers a repeat whose first answer, a success of status, names a row that its caller
// cannot read now. It is the same for a hidden row and for one that is gone, and it says that the write was
// made, so that nobody makes it again.
func withholdStoredAnswer(w http.ResponseWriter, r *http.Request, status int) {
	w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	writeErrorAt(w, r, apicode.AnswerNotKept, status, fmt.Sprintf(
		"Dispatch ran this request and answered %d, but that answer is not replayed, since something that it names is not readable now: what the request wrote stands, and it is not run again", status))
}

func (s *server) keyedAnswerVisible(r *http.Request, held heldRequestKey, viewer model.Viewer) (bool, error) {
	if access.SeesEveryRow(viewer) {
		return true, nil
	}
	if handled, visible, err := s.agentMarkAnswerVisible(r, held); handled {
		return visible, err
	}
	ctx := r.Context()
	if receivedOnly(ctx) && held.method == r.Method && held.path == r.URL.Path {
		return true, nil
	}
	relation, id := keyedRecoverySource(held)
	legacy := relation == "" && held.recovery == nil
	if legacy {
		relation, id = s.legacyKeyedSource(ctx, held)
	}
	if relation == "search_records" {
		return s.keyedSearchRecordVisible(ctx, id)
	}
	if relation == "projects" && id != "" && held.method == r.Method && held.path == r.URL.Path {
		if route, mounted := mountedRoute(ctx); mounted && r.PathValue("key") == id {
			if rule := s.keyedMetadataRule(r, *route, viewer); rule != "" {
				return s.keyedMetadataProjectVisible(ctx, rule, id)
			}
		}
	}
	if relation == "issues" && id != "" && held.changesStatus() {
		return keyedSourceExists(ctx, s.deps.Store.Pool, relation, id)
	}
	if relation == "" && held.recovery == nil && (answersOwnMarks(r, held) || !s.legacyKeyedContent(held)) {
		return true, nil
	}
	if legacy && relation != "" && id != "" {
		return keyedSourceExists(ctx, s.deps.Store.Pool, relation, id)
	}
	visible, err := s.keyedCopyReadable(ctx, held, viewer)
	if err != nil || !visible || relation == "" || id == "" {
		return visible, err
	}
	visible, err = keyedSourceExists(ctx, s.deps.Store.Pool, relation, id)
	if err != nil {
		return false, err
	}
	if !visible && relation == "artifacts" && held.committed && held.method == http.MethodDelete &&
		held.status != nil && *held.status == http.StatusNoContent {
		return s.keyedRemovedArtifactVisible(ctx, id)
	}
	return visible, nil
}

func (s *server) keyedCopyReadable(ctx context.Context, held heldRequestKey, viewer model.Viewer) (bool, error) {
	predicate, err := store.RowSecuritySourcePredicate(store.RowSecurityClasses, "request_keys", "k", store.RowSecurityViewer{
		Projects: access.ViewerProjects("$3"), Open: "$4", Parties: "$5",
	})
	if err != nil {
		return false, err
	}
	parties := []string{}
	if viewer.Person != "" {
		parties = append(parties, "person:"+model.CanonicalLogin(viewer.Person))
	}
	var visible bool
	if err := store.AsOwnerIn(ctx, s.deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select coalesce(`+predicate+`, false) from request_keys k
			where k.login = $1 and k.idempotency_key = $2
		`, held.login, held.key, access.VisibilityArgument(viewer), viewer.Open, parties).Scan(&visible)
	}); err != nil {
		return false, fmt.Errorf("read whether the caller sees what a keyed answer holds: %w", err)
	}
	return visible, nil
}

func (s *server) readsKeptRefusal(ctx context.Context, held heldRequestKey) (bool, error) {
	readable, err := s.readsRefusalItems(ctx, held.refusalItems)
	if err != nil || !readable || !held.changesStatus() || !viewerHidesRows(ctx) {
		return readable, err
	}
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return false, err
	}
	return s.keyedCopyReadable(ctx, held, viewer)
}

func (s *server) replayGoingRunState(w http.ResponseWriter, r *http.Request, held heldRequestKey) bool {
	route, mounted := mountedRoute(r.Context())
	if !mounted || !strings.HasSuffix(route.Pattern, "/going-runs/{id}/state") {
		return false
	}
	id, caller, ok := s.callGoingRun(w, r)
	if ok {
		var previous struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}
		_ = json.Unmarshal(held.response, &previous)
		s.nameWriteRecipients(func(w http.ResponseWriter, r *http.Request) {
			s.writeGoingRun(w, r, id, caller)
		}, s.visibleReplayRecipients(r.Context(), previous.Recipients))(w, r)
	}
	return true
}

func (s *server) keyedSearchRecordVisible(ctx context.Context, id string) (bool, error) {
	canonical, addressed := postgresUUID(id)
	if !addressed {
		return false, nil
	}
	var kind, caller string
	err := s.deps.Store.Pool.QueryRow(ctx, `select caller_kind, caller_id from search_records where id = $1::uuid`, canonical).Scan(&kind, &caller)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read a keyed hit's search record: %w", err)
	}
	currentKind, currentID := searchorigin.Caller(ctx)
	return kind == currentKind && caller == currentID, nil
}

func (s *server) legacyKeyedContent(held heldRequestKey) bool {
	route, _, found := s.legacyKeyedRoute(held)
	return !found || route.Scope != scopeSession && route.Scope != scopeDeployment ||
		route.Sight != sightOwn && route.Resource != "" && !route.storesNothing
}

// answersOwnMarks reports whether held answers this same write of the caller's marks. The answer holds their own state
// alone, and keyedPathVisible has read whether they still see the object that the path names. An agent's mark also
// holds a count of messages, so agentMarkAnswerVisible judges it.
func answersOwnMarks(r *http.Request, held heldRequestKey) bool {
	route, mounted := mountedRoute(r.Context())
	return mounted && route.Resource == "marks" && !ownAgentMarkRoute(r) && held.method == r.Method && held.path == r.URL.Path
}

func (s *server) visibleReplayRecipients(ctx context.Context, stored *model.WriteRecipients) *model.WriteRecipients {
	if stored == nil || len(stored.EventIDs) == 0 {
		return stored
	}
	if viewer, err := s.requestViewer(ctx); err == nil && access.SeesEveryRow(viewer) {
		return stored
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `select id from events where id = any($1::bigint[]) order by id`, stored.EventIDs)
	if err != nil {
		return &model.WriteRecipients{Known: false, Items: []model.WriteRecipient{}, EventIDs: []int64{}}
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return &model.WriteRecipients{Known: false, Items: []model.WriteRecipient{}, EventIDs: []int64{}}
	}
	projected := *stored
	projected.EventIDs = ids
	projected.Known = stored.Known && len(ids) == len(stored.EventIDs)
	return &projected
}

func (s *server) refreshKeyedRecipients(ctx context.Context, body []byte) []byte {
	start, end, found := topLevelMember(body, "write_recipients")
	if !found {
		return body
	}
	var stored *model.WriteRecipients
	if json.Unmarshal(body[start:end], &stored) != nil || stored == nil {
		return body
	}
	fresh, err := json.Marshal(s.replayedWriteRecipients(ctx, s.visibleReplayRecipients(ctx, stored)))
	if err != nil {
		return body
	}
	return append(append(append([]byte(nil), body[:start]...), fresh...), body[end:]...)
}

func (s *server) keyedAnswerReadable(r *http.Request, held heldRequestKey) (bool, error) {
	r, viewer, resolved, err := s.requestViewerOf(r)
	if err != nil || !resolved {
		return !resolved && err == nil, err
	}
	return s.keyedAnswerVisible(r, held, viewer)
}

func (s *server) legacyKeyedRoute(held heldRequestKey) (apiRoute, *http.Request, bool) {
	request, err := http.NewRequest(held.method, held.path, nil)
	if err != nil {
		return apiRoute{}, nil, false
	}
	var selected apiRoute
	var matched *http.Request
	for _, route := range s.routes() {
		if route.Method != held.method || !keyedMethod(route) {
			continue
		}
		pattern := strings.Split(strings.Trim(route.Pattern, "/"), "/")
		path := strings.Split(strings.Trim(request.URL.Path, "/"), "/")
		if len(pattern) != len(path) {
			continue
		}
		candidate := request.Clone(request.Context())
		matches := true
		for i, segment := range pattern {
			if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
				candidate.SetPathValue(strings.TrimSuffix(strings.TrimPrefix(segment, "{"), "}"), path[i])
			} else if segment != path[i] {
				matches = false
				break
			}
		}
		if matches {
			if matched != nil {
				return apiRoute{}, nil, false
			}
			selected, matched = route, candidate
		}
	}
	return selected, matched, matched != nil
}

func (s *server) legacyKeyedSource(ctx context.Context, held heldRequestKey) (string, string) {
	route, request, found := s.legacyKeyedRoute(held)
	if !found {
		return "", ""
	}
	request = request.WithContext(ctx)
	var relation, id string
	withMountedRoute(route, loneCRWarner{}, func(_ http.ResponseWriter, r *http.Request) {
		if held.status != nil {
			relation, id = keyedResponseSource(r, *held.status, held.response)
		}
		if relation == "" || id == "" {
			relation, id = keyedPathSource(r)
		}
	})(&keyedAnswer{}, request)
	return relation, id
}
