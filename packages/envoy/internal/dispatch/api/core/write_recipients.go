package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/listenerwire"
)

const canonicalWriteValueHeader = "Dispatch-Canonical-Write-Value"

const StoredWriteRecipients = StoredSuccessorValue + "write recipients"

type writeRecipientFields struct {
	Recipients *model.WriteRecipients `json:"write_recipients,omitempty"`
}

type writeEmptyResponse struct {
	Value *struct{} `json:"value"`
	writeRecipientFields
}

type writeValueResponse struct {
	Value any `json:"value"`
	writeRecipientFields
}

type WriteEventCapture struct {
	mu       sync.Mutex
	ids      []int64
	closed   bool
	complete bool
}

func (capture *WriteEventCapture) observe(id int64) {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	if capture.closed {
		return
	}
	if !slices.Contains(capture.ids, id) {
		capture.ids = append(capture.ids, id)
	}
}

func (capture *WriteEventCapture) finish() []int64 {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	capture.closed = true
	return capture.ids
}

type WriteCaptureKey struct{}

func (capture *WriteEventCapture) MarkPartial() {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	capture.complete = false
}

func WithholdWriteRecipients(ctx context.Context) {
	if capture, ok := ctx.Value(WriteCaptureKey{}).(*WriteEventCapture); ok {
		capture.withhold()
	}
}

func (capture *WriteEventCapture) withhold() {
	capture.mu.Lock()
	defer capture.mu.Unlock()
	capture.ids, capture.closed, capture.complete = nil, true, false
}

func ReportsWriteRecipients(route ApiRoute) bool {
	return route.Method != http.MethodGet && !route.StoresNothing && !route.NoWriteRecipients && !strings.Contains(route.Pattern, "/_test")
}

func (s *Server) NameWriteRecipients(next http.HandlerFunc, previous ...*model.WriteRecipients) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		capture := &WriteEventCapture{complete: w.Header().Get(contracts.IdempotencyReplayedHeader) != "?1"}
		if len(previous) > 0 && previous[0] != nil {
			capture.ids, capture.complete = previous[0].EventIDs, previous[0].Known
		}
		r = r.WithContext(context.WithValue(events.WithCommittedObserver(r.Context(), capture.observe), WriteCaptureKey{}, capture))
		defer capture.finish()
		next(&WriteRecipientWriter{ResponseWriter: w, server: s, request: r, capture: capture}, r)
	}
}

type WriteRecipientWriter struct {
	http.ResponseWriter
	server  *Server
	request *http.Request
	capture *WriteEventCapture
}

func (w *WriteRecipientWriter) WriteHeader(status int) {
	if status == http.StatusNoContent {
		w.WriteJSON(status, nil)
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

// Unwrap gives http.ResponseController and accesslog.MarkClosedByClient the writer this one
// names recipients for, so a handler's flush reaches the connection and a request its client
// closed is logged as one.
func (w *WriteRecipientWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func WritePrivateAssigneeReceipt(w http.ResponseWriter, status int, body any) {
	if routing, ok := w.(*WriteRecipientWriter); ok {
		w = routing.Unwrap()
	}
	WriteJSON(w, status, body)
}

func wantsWriteRecipients(r *http.Request) bool {
	for _, value := range r.Header.Values("Prefer") {
		for _, preference := range strings.Split(value, ",") {
			if strings.TrimSpace(preference) == routing.RecipientPreference {
				return true
			}
		}
	}
	return false
}

func (w *WriteRecipientWriter) WriteJSON(status int, body any) {
	if status < 200 || status >= 300 {
		routing.WriteJSON(w.ResponseWriter, status, body)
		return
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		w.server.WriteHandlerError(w.ResponseWriter, w.request, err)
		return
	}
	ids := w.capture.finish()
	if w.Header().Get(contracts.IdempotencyReplayedHeader) == "?1" {
		var hydrated struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}
		if json.Unmarshal(encoded, &hydrated) == nil && hydrated.Recipients != nil {
			routing.WriteJSON(w.ResponseWriter, status, body)
			return
		}
	}
	object := len(encoded) > 0 && encoded[0] == '{'
	keyed, keepsAnswer := w.ResponseWriter.(*KeyedAnswer)
	keepsAnswer = keepsAnswer && !keyed.Unkeyed
	preferred := wantsWriteRecipients(w.request)
	if !object && !keepsAnswer && !preferred {
		mergeWriteVary(w.Header(), []string{"Prefer"})
		if status == http.StatusNoContent {
			w.ResponseWriter.WriteHeader(status)
		} else {
			routing.WriteJSON(w.ResponseWriter, status, body)
		}
		return
	}
	recipients := w.server.writeRecipientAudience(w.request.Context(), ids, func() (model.Viewer, error) {
		ctx := accesslog.Detached(w.request.Context())
		caller, _, err := w.server.OptionalActor(w.request.WithContext(ctx))
		if err != nil {
			return model.Viewer{}, err
		}
		return w.server.ViewerOf(ctx, caller)
	})
	if !w.capture.complete {
		recipients.Known = false
	}
	if object {
		routing.WriteJSON(w.ResponseWriter, status, RecipientJSON{Body: encoded, Recipients: recipients})
		return
	}
	mergeWriteVary(w.Header(), []string{"Prefer"})
	if keepsAnswer {
		keyed.Recipients = recipients
		if status == http.StatusNoContent {
			w.ResponseWriter.WriteHeader(status)
		} else {
			w.Header().Set("Content-Type", "application/json")
			w.ResponseWriter.WriteHeader(status)
			if _, err := w.ResponseWriter.Write(append(encoded, '\n')); err != nil {
				slog.Warn("dispatch: write json failed", "error", err)
			}
		}
		return
	}
	if preferred {
		w.Header().Set("Preference-Applied", routing.RecipientPreference)
	}
	if status == http.StatusNoContent {
		status = http.StatusOK
	}
	routing.WriteJSON(w.ResponseWriter, status, writeValueResponse{Value: body, writeRecipientFields: writeRecipientFields{Recipients: recipients}})
}

type RecipientJSON struct {
	Body       json.RawMessage        `json:"-" dispatch:"private"`
	Recipients *model.WriteRecipients `json:"-" dispatch:"private"`
}

func (answer RecipientJSON) MarshalJSON() ([]byte, error) {
	encoded, err := json.Marshal(answer.Recipients)
	if err != nil {
		return nil, err
	}
	key := `"write_recipients":`
	if len(answer.Body) > 2 {
		key = "," + key
	}
	return slices.Concat(answer.Body[:len(answer.Body)-1], []byte(key), encoded, []byte("}")), nil
}

const (
	writeRecipientsWait = time.Second
	writeSubjectsAtOnce = 8
)

func startedOnce(ctx context.Context, limit time.Duration) (start func() context.Context, end func()) {
	cancel := context.CancelFunc(func() {})
	start = sync.OnceValue(func() context.Context {
		var limited context.Context
		limited, cancel = context.WithTimeout(ctx, limit)
		return limited
	})
	return start, func() { cancel() }
}

func (s *Server) subjectInterests(envoy func() context.Context, selected []model.WriteEventDestinations) map[string][]listenerwire.InterestRow {
	var subjects []string
	for _, event := range selected {
		for _, subject := range event.Subjects {
			if !slices.Contains(subjects, subject) {
				subjects = append(subjects, subject)
			}
		}
	}
	if s.Deps.Envoy == nil || len(subjects) == 0 {
		return nil
	}
	limited := envoy()
	var mu sync.Mutex
	answered := make(map[string][]listenerwire.InterestRow, len(subjects))
	group, _ := duty.NewGroup(limited, writeSubjectsAtOnce)
	for _, subject := range subjects {
		group.Go(func() error {
			interests, err := s.Deps.Envoy.ListInterests(limited, subject)
			if err == nil {
				mu.Lock()
				defer mu.Unlock()
				answered[subject] = interests
			}
			return nil
		})
	}
	_ = group.Wait()
	return answered
}

// WriteRecipients names whom the events ids of a write reach, as the reader that ctx carries, its
// caller or its viewer, may see them. A context that carries neither answers for no reader, so it
// hides nothing, as a read that holds no viewer hides no row.
func (s *Server) WriteRecipients(ctx context.Context, ids []int64) *model.WriteRecipients {
	caller, decided := ctx.Value(ResolvedCallerKey{}).(ResolvedCaller)
	if _, viewed := ctx.Value(RequestViewerKey{}).(*LazyViewer); !decided && !viewed {
		return s.writeRecipientAudience(ctx, ids, nil)
	}
	return s.writeRecipientAudience(ctx, ids, func() (model.Viewer, error) {
		if caller.Err != nil {
			return model.Viewer{}, caller.Err
		}
		return s.ViewerOf(ctx, caller.Actor)
	})
}

func (s *Server) visibleCommittedWriteIDs(ctx context.Context, ids []int64, viewer model.Viewer, viewerErr error) []int64 {
	if viewerErr != nil || s.Deps.Store == nil {
		return []int64{}
	}
	allRows := access.SeesEveryRow(viewer)
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select e.id, coalesce(e.project_key, i.project_key, a.project_key, ''),
		       e.type, coalesce(e.payload->>'`+contracts.DispatchChildKeyField+`', '')
		from unnest($1::bigint[]) with ordinality as wanted(id, position)
		join events e on e.id = wanted.id
		left join issues i on i.key = e.issue_key
		left join artifacts a on a.id = e.artifact_id
		where e.type <> $2
		order by wanted.position`, ids, model.ControllerFeedEventType)
	if err != nil {
		return []int64{}
	}
	defer rows.Close()
	visible := make([]int64, 0, len(ids))
	for rows.Next() {
		var id int64
		var project, kind, child string
		if err := rows.Scan(&id, &project, &kind, &child); err != nil {
			return []int64{}
		}
		if allRows || writeEventVisible(viewer, project, kind, child) {
			visible = append(visible, id)
		}
	}
	if rows.Err() != nil {
		return []int64{}
	}
	return visible
}

func writeEventVisible(viewer model.Viewer, project, kind, child string) bool {
	if kind == model.ControllerFeedEventType {
		return false
	}
	if project != "" && !viewer.Reads(project) {
		return false
	}
	if !contracts.IsDispatchChildEvent(kind) {
		return true
	}
	childProject, ok := contracts.IssueProject(child)
	return ok && (childProject == project || viewer.Reads(childProject))
}

func (s *Server) subscribersWithoutLogin(ctx context.Context, interests []listenerwire.InterestRow, event model.WriteEventDestinations) (map[access.SessionCopy]bool, error) {
	if event.Login == "" {
		return nil, nil
	}
	copies := make([]access.SessionCopy, len(interests))
	for index, interest := range interests {
		copies[index] = access.SessionCopy{Session: interest.SessionID, Login: event.Login}
	}
	return access.CopiesOutOfSight(ctx, s.Deps.Store.Pool, copies)
}

const writeEventProjects = `select e.id, coalesce(e.project_key, i.project_key, ar.project_key, '')` + eventFrom + ` where e.id = any($1)`

func (s *Server) seenWriteEvents(ctx context.Context, ids []int64) ([]int64, error) {
	if len(ids) == 0 || !ViewerHidesRows(ctx) {
		return ids, nil
	}
	defer AuthTimeOf(ctx).Span()()
	rows, err := s.Deps.Store.Pool.Query(ctx, writeEventProjects, ids)
	if err != nil {
		return nil, err
	}
	var id int64
	var project string
	sees, seen := ProjectSeen(ctx), make(map[int64]bool, len(ids))
	if _, err := pgx.ForEachRow(rows, []any{&id, &project}, func() error {
		seen[id] = sees(project)
		return nil
	}); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id int64) bool { return !seen[id] }), nil
}

func (s *Server) writeRecipientAudience(ctx context.Context, ids []int64, readViewer func() (model.Viewer, error)) *model.WriteRecipients {
	answer := &model.WriteRecipients{Known: true, Items: []model.WriteRecipient{}, EventIDs: []int64{}}
	visible, err := s.seenWriteEvents(ctx, ids)
	if err != nil {
		slog.Warn("dispatch: read which of a write's events its caller sees", "events", ids, "error", err)
		answer.Known = false
	}
	if len(visible) < len(ids) {
		answer.Known = false
	}
	if len(visible) == 0 {
		return answer
	}
	ids, answer.EventIDs = visible, visible
	reader := readViewer != nil
	audienceViewer, carried := cachedViewerFrom(ctx, false)
	var viewerErr error
	if reader && !carried {
		audienceViewer, viewerErr = readViewer()
	}
	if s.Deps.ResolveWriteDestinations == nil {
		answer.Known = false
		if reader && (!keptWriteEvents(ctx) || viewerErr != nil || !access.SeesEveryRow(audienceViewer)) {
			answer.EventIDs = s.visibleCommittedWriteIDs(ctx, ids, audienceViewer, viewerErr)
		}
		return answer
	}
	envoy, end := startedOnce(ctx, writeRecipientsWait)
	defer end()
	selected, resolveErr := s.Deps.ResolveWriteDestinations(ctx, envoy, ids)
	if resolveErr != nil {
		slog.Warn("dispatch: read whom a write's events reach", "events", ids, "error", resolveErr)
	}
	if reader && carried && slices.ContainsFunc(selected, func(selection model.WriteEventDestinations) bool {
		event := selection.Event
		return contracts.IsDispatchChildEvent(event.Type) ||
			event.Project != "" && !audienceViewer.Reads(event.Project)
	}) {
		audienceViewer, viewerErr = readViewer()
	}
	subscribed := s.subjectInterests(envoy, selected)
	viewer, unread := s.RequestViewer(ctx)
	limited := unread != nil || !viewer.Open
	answer.Known = answer.Known && resolveErr == nil && viewerErr == nil && !limited
	if reader && resolveErr != nil {
		answer.EventIDs = s.visibleCommittedWriteIDs(ctx, ids, audienceViewer, viewerErr)
	}
	var hidden map[int64]bool
	var gathered []gatheredRecipient
	filter := namedPeopleFilter{ctx: ctx, q: s.Deps.Store.Pool, viewer: viewer}
	var pendingPeople []model.WriteRecipient
	for _, event := range selected {
		child := model.StoredPayloadString(event.Event.Payload, contracts.DispatchChildKeyField)
		if reader && (viewerErr != nil || !writeEventVisible(audienceViewer, event.Event.Project, event.Event.Type, child)) {
			if hidden == nil {
				hidden = make(map[int64]bool)
			}
			hidden[event.Event.ID] = true
			if event.Event.Type != model.ControllerFeedEventType {
				answer.Known = false
			}
			continue
		}
		if event.AwaitingArchitect {
			answer.Known = false
		}
		byCaller := event.Event.Actor.Kind != "system"
		gather := func(item model.WriteRecipient) {
			gathered = append(gathered, gatheredRecipient{WriteRecipient: item, addressed: byCaller && len(item.Attempts) != 0})
		}
		addRecipient := gather
		if limited {
			addRecipient = func(item model.WriteRecipient) {
				if item.Kind == "person" {
					pendingPeople = append(pendingPeople, item)
					return
				}
				gather(item)
			}
		}
		for _, item := range event.Items {
			addRecipient(item)
		}
		for _, subject := range event.Subjects {
			interests, answered := subscribed[subject]
			if !answered {
				answer.Known = false
				continue
			}
			unreached, err := s.subscribersWithoutLogin(ctx, interests, event)
			if err != nil {
				slog.Warn("dispatch: read which subscribers have used a login that an event goes to", "event", event.Event.ID, "type", event.Event.Type, "error", err)
				answer.Known = false
				continue
			}
			for _, interest := range interests {
				if event.Event.Actor.Kind == "session" && interest.SessionID == event.Event.Actor.ID {
					continue
				}
				if len(interest.Topics) > 0 && !unreached[access.SessionCopy{Session: interest.SessionID, Login: event.Login}] {
					gather(model.WriteRecipient{Kind: "session", ID: interest.SessionID, State: "subscribed"})
				}
			}
		}
		if err := s.AddRecordedWriteRecipients(ctx, event.Event, addRecipient); err != nil {
			slog.Warn("dispatch: read whom a write's event reached", "event", event.Event.ID, "type", event.Event.Type, "error", err)
			answer.Known = false
		}
		if len(pendingPeople) != 0 {
			names, err := filter.names(event.Event.Project)
			if err != nil {
				answer.Known = false
			} else {
				for _, item := range pendingPeople {
					if _, seen := slices.BinarySearch(names, item.ID); seen {
						gather(item)
					}
				}
			}
			clear(pendingPeople)
			pendingPeople = pendingPeople[:0]
		}
	}
	if len(hidden) != 0 {
		visible := make([]int64, 0, len(answer.EventIDs))
		for _, id := range answer.EventIDs {
			if !hidden[id] {
				visible = append(visible, id)
			}
		}
		answer.EventIDs = visible
	}
	shown, err := s.recipientsShown(ctx, gathered)
	if err != nil {
		slog.Warn("dispatch: a write's recipients lack agents, since it could not be read which of them its caller sees", "events", ids, "error", err)
		answer.Known = false
	}
	places := map[string]int{}
	for _, item := range shown {
		for _, attempt := range item.Attempts {
			if item.Kind == "role" && attempt.SessionID == nil && !attempt.Kept {
				answer.Known = false
			}
		}
		key := item.Kind + ":" + item.ID
		if index, exists := places[key]; exists {
			answer.Items[index].Attempts = mergeWriteRecipientAttempts(answer.Items[index].Attempts, item.Attempts)
			continue
		}
		places[key] = len(answer.Items)
		answer.Items = append(answer.Items, item.WriteRecipient)
	}
	holders := map[string]int{}
	for index, item := range answer.Items {
		if item.Kind != "role" {
			continue
		}
		if item.SessionID != nil && item.State != "skipped" {
			holders[*item.SessionID] = index
		}
		for _, attempt := range item.Attempts {
			if attempt.SessionID != nil {
				holders[*attempt.SessionID] = index
			}
		}
	}
	for _, item := range answer.Items {
		if item.Kind != "session" {
			continue
		}
		if index, found := holders[item.ID]; found {
			role := &answer.Items[index]
			role.Attempts = mergeWriteRecipientAttempts(role.Attempts, item.Attempts)
			if role.State == "attempted" && (item.State == "routed" || item.State == "subscribed") {
				role.State = item.State
			}
		}
	}
	answer.Items = slices.DeleteFunc(answer.Items, func(item model.WriteRecipient) bool {
		_, held := holders[item.ID]
		return item.Kind == "session" && held
	})
	return answer
}

type gatheredRecipient struct {
	model.WriteRecipient
	addressed bool
}

func (s *Server) recipientsShown(ctx context.Context, gathered []gatheredRecipient) ([]gatheredRecipient, error) {
	if len(gathered) == 0 {
		return nil, nil
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	if access.SeesEveryRow(viewer) {
		return gathered, nil
	}
	agent := func(id string) contracts.DispatchWorkflowActor {
		return contracts.DispatchWorkflowActor{Kind: "session", ID: id}
	}
	var agents []contracts.DispatchWorkflowActor
	for _, item := range gathered {
		if item.Kind == "session" {
			agents = append(agents, agent(item.ID))
		}
		if item.SessionID != nil {
			agents = append(agents, agent(*item.SessionID))
		}
		for _, attempt := range item.Attempts {
			if attempt.SessionID != nil {
				agents = append(agents, agent(*attempt.SessionID))
			}
		}
	}
	hides, err := s.HiddenAgents(ctx, viewer, agents)
	shown := make([]gatheredRecipient, 0, len(gathered))
	for _, item := range gathered {
		untold := func(session *string) bool {
			return !access.ReadsDelivery(viewer, item.Kind+":"+item.ID, Deref(session))
		}
		hidden := item.Kind == "session" && hides(agent(item.ID))
		if (hidden || untold(nil)) && !item.addressed {
			continue
		}
		unnamed := func(session *string) bool {
			return session != nil && (hidden || untold(session) || hides(agent(*session)))
		}
		if unnamed(item.SessionID) {
			item.SessionID = nil
			if len(item.Attempts) == 0 {
				item.State = "will_keep"
			}
		}
		for index := range item.Attempts {
			attempt := &item.Attempts[index]
			if untold(attempt.SessionID) {
				attempt.State, attempt.Kept = model.DeliveryStateQueued, true
			}
			if unnamed(attempt.SessionID) {
				attempt.SessionID = nil
			}
		}
		shown = append(shown, item)
	}
	return shown, err
}

var inboxRecipientPersonQuery = `select a.person from ` + askrows.Judged(askrows.ID, askrows.Person, askrows.Open, askrows.IssueOpen) + ` a
	where a.id = $1 and a.open and a.issue_open`

var inboxRecipientVisibleQuery = `select exists (select 1 from ` +
	askrows.Seen("$3", askrows.ID, askrows.ProjectKey, askrows.Person, askrows.Open, askrows.IssueOpen) + ` a
	where a.id = $2 and a.open and a.issue_open and ($1 = '' or a.project_key = $1) and a.person = $4)`

func (s *Server) AddRecordedWriteRecipients(ctx context.Context, event model.Event, add func(model.WriteRecipient)) error {
	post, err := model.EventPostOf(event)
	if err != nil {
		return err
	}
	if (event.Type == "comment.created" && post.ID != "") || event.Type == "comment.delivery" {
		commentID, filter := post.ID, ""
		args := []any{post.ID}
		if event.Type == "comment.delivery" {
			if post.DeliveredID == "" || post.Target == "" || post.Attempt == 0 {
				return errors.New("comment delivery event has no attempt identity")
			}
			commentID = post.DeliveredID
			filter, args = " and target = $2 and attempt = $3", []any{commentID, post.Target, post.Attempt}
		}
		rows, err := s.Deps.Store.Pool.Query(ctx, `select target, session_id, state, attempt, delivery from comment_deliveries where comment_id = $1`+filter+` order by target, attempt`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			attempt := model.WriteRecipientAttempt{ItemID: commentID}
			if err := rows.Scan(&attempt.Target, &attempt.SessionID, &attempt.State, &attempt.Attempt, &attempt.Delivery); err != nil {
				rows.Close()
				return err
			}
			attempt.Kept = attempt.State == "queued"
			recipient := model.WriteRecipient{Kind: "session", ID: strings.TrimPrefix(attempt.Target, "session:"), State: "attempted", Attempts: []model.WriteRecipientAttempt{attempt}}
			if role, ok := strings.CutPrefix(attempt.Target, "role:"); ok {
				recipient.Kind, recipient.ID, recipient.SessionID = "role", role, attempt.SessionID
			}
			add(recipient)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	if (event.Type == "message.created" && post.ID != "") || event.Type == "message.delivery" {
		messageID, filter := post.ID, ""
		args := []any{post.ID}
		if event.Type == "message.delivery" {
			if post.DeliveredID == "" || post.Attempt == 0 {
				return errors.New("message delivery event has no attempt identity")
			}
			messageID = post.DeliveredID
			filter, args = " and d.attempt = $2", []any{messageID, post.Attempt}
		}
		rows, err := s.Deps.Store.Pool.Query(ctx, `select coalesce(m.target, ''), d.session_id, d.state, d.attempt, d.delivery from messages m join message_deliveries d on d.message_id = m.id where m.id = $1`+filter+` order by d.attempt`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			attempt := model.WriteRecipientAttempt{ItemID: messageID}
			var session string
			if err := rows.Scan(&attempt.Target, &session, &attempt.State, &attempt.Attempt, &attempt.Delivery); err != nil {
				rows.Close()
				return err
			}
			if session != "" {
				attempt.SessionID = new(session)
			}
			attempt.Kept = attempt.State == "queued"
			recipient := model.WriteRecipient{Kind: "session", ID: strings.TrimPrefix(attempt.Target, "session:"), State: "attempted", Attempts: []model.WriteRecipientAttempt{attempt}}
			if role, ok := strings.CutPrefix(attempt.Target, "role:"); ok {
				recipient.Kind, recipient.ID, recipient.SessionID = "role", role, attempt.SessionID
			}
			add(recipient)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	if err := s.addHumanWriteRecipients(ctx, event, post, add); err != nil {
		return err
	}
	askID := post.AskID
	if strings.HasPrefix(event.Type, "ask.") {
		askID = post.ID
	}
	if askID == "" {
		return nil
	}
	pool := s.Deps.Store.Pool
	var person *string
	err = pool.QueryRow(ctx, inboxRecipientPersonQuery, askID).Scan(&person)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if person == nil {
		return nil
	}
	viewer, err := access.RecordedViewer(ctx, pool, model.Actor{Kind: "user", ID: *person})
	if err != nil {
		return err
	}
	var visible bool
	if err := pool.QueryRow(ctx, inboxRecipientVisibleQuery,
		"", askID, access.VisibilityArgument(viewer), *person).Scan(&visible); err != nil {
		return err
	}
	if visible {
		add(model.WriteRecipient{Kind: "person", ID: *person, State: "inbox"})
	}
	return nil
}

func mergeWriteVary(header http.Header, lines []string) {
	var members []string
	for _, group := range [2][]string{header.Values("Vary"), lines} {
		for _, line := range group {
			for member := range strings.SplitSeq(line, ",") {
				member = strings.TrimSpace(member)
				if member != "" && !slices.ContainsFunc(members, func(existing string) bool {
					return strings.EqualFold(existing, member)
				}) {
					members = append(members, member)
				}
			}
		}
	}
	if len(members) > 0 {
		header.Set("Vary", strings.Join(members, ", "))
	}
}

// ServiceDescRel is the relation of the link that names the document of the API that a request calls.
const ServiceDescRel = `; rel="service-desc"`

// CopyAnswerHeaders puts the headers of an answer on the one in hand. The link to the document stays
// the one of the request in hand, because a kept answer may come from the write's other address.
func CopyAnswerHeaders(to, answer http.Header) {
	for key, values := range answer {
		switch {
		case strings.EqualFold(key, canonicalWriteValueHeader), key == StoredWriteRecipients:
		case strings.EqualFold(key, "Vary"):
			mergeWriteVary(to, values)
		case key == "Link":
			isOther := func(link string) bool { return !strings.HasSuffix(link, ServiceDescRel) }
			links := slices.DeleteFunc(slices.Clone(to.Values(key)), isOther)
			to.Del(key)
			for _, link := range values {
				if isOther(link) {
					links = append(links, link)
				}
			}
			for _, link := range links {
				to.Add(key, link)
			}
		default:
			to[key] = values
		}
	}
	to.Del(canonicalWriteValueHeader)
}

func deliverWriteAnswer(w http.ResponseWriter, r *http.Request, status int, headers http.Header, body []byte, recipients *model.WriteRecipients) error {
	CopyAnswerHeaders(w.Header(), headers)
	nonObject := status >= 200 && status < 300 &&
		(status == http.StatusNoContent || recipients != nil || bytes.HasPrefix(bytes.TrimSpace(body), []byte("[")))
	if nonObject {
		mergeWriteVary(w.Header(), []string{"Prefer"})
		w.Header().Del("Preference-Applied")
		if wantsWriteRecipients(r) {
			if recipients == nil {
				recipients = &model.WriteRecipients{Items: []model.WriteRecipient{}, EventIDs: []int64{}}
			}
			value := json.RawMessage(body)
			if status == http.StatusNoContent {
				status, value = http.StatusOK, json.RawMessage("null")
			}
			encoded, err := json.Marshal(writeValueResponse{Value: value, writeRecipientFields: writeRecipientFields{Recipients: recipients}})
			if err != nil {
				return err
			}
			body = append(encoded, '\n')
			w.Header().Set("Content-Type", "application/json")
			w.Header().Del("Content-Length")
			w.Header().Set("Preference-Applied", routing.RecipientPreference)
		}
	}
	w.WriteHeader(status)
	if status == http.StatusNoContent {
		return nil
	}
	_, err := w.Write(body)
	return err
}

// RefreshWriteRecipients is a kept answer whose top-level write_recipients holds whom its events reach now, in place of
// whom they reached when it was kept; an answer without that member is answered as it is.
func (s *Server) RefreshWriteRecipients(ctx context.Context, body []byte) []byte {
	start, end, found := TopLevelMember(body, "write_recipients")
	if !found {
		return body
	}
	var stored *model.WriteRecipients
	if json.Unmarshal(body[start:end], &stored) != nil || stored == nil {
		return body
	}
	fresh, err := json.Marshal(s.replayedWriteRecipients(ctx, stored))
	if err != nil {
		return body
	}
	return slices.Concat(body[:start], fresh, body[end:])
}

type keptWriteEventsKey struct{}

func keptWriteEvents(ctx context.Context) bool {
	kept, _ := ctx.Value(keptWriteEventsKey{}).(bool)
	return kept
}

func (s *Server) replayedWriteRecipients(ctx context.Context, stored *model.WriteRecipients) *model.WriteRecipients {
	recipients := s.WriteRecipients(context.WithValue(ctx, keptWriteEventsKey{}, true), stored.EventIDs)
	if !stored.Known {
		recipients.Known = false
	}
	return recipients
}

func TopLevelMember(body []byte, name string) (start, end int, found bool) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return 0, 0, false
	}
	var value json.RawMessage
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil || decoder.Decode(&value) != nil {
			return 0, 0, false
		}
		if key == name {
			offset := int(decoder.InputOffset())
			return offset - len(value), offset, true
		}
	}
	return 0, 0, false
}

// WithProtectedProjects is frame, a delivery that holds an event, with what protected says in that event
// (access.ProtectedProjects.AddTo). A frame of an item that nothing protects stays as it is.
func WithProtectedProjects(frame []byte, protected access.ProtectedProjects) ([]byte, error) {
	if !protected.Protects() {
		return frame, nil
	}
	start, end, found := TopLevelMember(frame, "event")
	if !found {
		return nil, errors.New("name the projects that protect a delivery: its frame holds no event")
	}
	return slices.Concat(frame[:start], []byte(protected.AddTo(string(frame[start:end]))), frame[end:]), nil
}

func (s *Server) recoveredPostRecipients(ctx context.Context, fresh any, current map[string]json.RawMessage) *model.WriteRecipients {
	kind := ""
	switch fresh.(type) {
	case displaymodel.ShapedComment, model.Comment, ReplayedComment:
		kind = "comment.created"
	case ShapedMessage, model.Message:
		kind = "message.created"
	default:
		return nil
	}
	var id string
	var issue, artifact *string
	_ = json.Unmarshal(current["id"], &id)
	_ = json.Unmarshal(current["issue_key"], &issue)
	_ = json.Unmarshal(current["artifact_id"], &artifact)
	var eventID int64
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select id from events where issue_key is not distinct from $2
		  and artifact_id is not distinct from $3::uuid and type = $4 and payload->>'id' = $1
		order by id desc limit 1
	`, id, issue, artifact, kind).Scan(&eventID)
	if err != nil {
		return &model.WriteRecipients{Known: false, Items: []model.WriteRecipient{}, EventIDs: []int64{}}
	}
	return s.WriteRecipients(ctx, []int64{eventID})
}

func (s *Server) addHumanWriteRecipients(ctx context.Context, event model.Event, post model.EventPost, add func(model.WriteRecipient)) error {
	if post.ID == "" {
		return nil
	}
	comment := model.Comment{ID: post.ID}
	if post.AskID != "" {
		comment.AskID = &post.AskID
	}
	if post.ReplyTo != "" {
		comment.ReplyTo = &post.ReplyTo
	}
	thread := CommentThread(comment)
	message := event.Type == "message.created" || event.Type == "message.answered"
	if event.Type == "comment.created" || event.Type == "comment.answered" || event.Type == "ask.answered" || message {
		writer := ""
		if event.Actor.Kind == "user" {
			writer = model.CanonicalLogin(event.Actor.ID)
		}
		if post.AnsweredBy != "" {
			writer = model.CanonicalLogin(post.AnsweredBy)
		}
		prefix, threadID := "", "$1::uuid"
		if message {
			prefix, threadID, thread = MessageThreadCTE, "(select id from thread where in_reply_to is null)", post.ID
		}
		rows, err := s.Deps.Store.Pool.Query(ctx, prefix+`
			select u.login
			from user_threads u
			join projects project on project.key = u.project_key
			left join people person on person.email = u.login
			where u.thread_id = `+threadID+` and u.replied_at is not null
			  and u.login <> $2 and u.dismissed_at is null
			  and (u.assignee_enrollment_private is null or (not u.assignee_enrollment_private and exists (
				select from events e where e.id = $3 and e.payload->'thread_logins' ? u.login
			  )))
			  and `+accessrule.PersonSeesProjectSQL("u.login", "person.member_kind", "project")+`
			order by u.login
		`, thread, writer, event.ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var login string
			if err := rows.Scan(&login); err != nil {
				rows.Close()
				return err
			}
			add(model.WriteRecipient{Kind: "person", ID: login, State: "inbox"})
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	if event.IssueKey == nil && event.Actor.Kind == "session" && message {
		rootFilter := strings.NewReplacer("$1", "lower(root.author->>'id')", "$3", "null").Replace(inboxsql.MyAgentRootFilter("root"))
		rows, err := s.Deps.Store.Pool.Query(ctx, MessageThreadCTE+`, asked as materialized (
				select root.*, `+access.RecordedPersonSQL("lower(root.author->>'id')")+` as asker
				from messages root join thread on thread.id = root.id
				where `+rootFilter+`
			)
			select lower(asked.author->>'id') from asked join messages reply on reply.id = $1
			where `+inboxsql.ReplyFound("asked", "reply", "asked.asker")+`
		`, post.ID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var login string
			if err := rows.Scan(&login); err != nil {
				rows.Close()
				return err
			}
			add(model.WriteRecipient{Kind: "person", ID: login, State: "inbox"})
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func mergeWriteRecipientAttempts(existing, incoming []model.WriteRecipientAttempt) []model.WriteRecipientAttempt {
	for _, next := range incoming {
		index := slices.IndexFunc(existing, func(prior model.WriteRecipientAttempt) bool {
			return prior.ItemID == next.ItemID && prior.Target == next.Target && prior.Attempt == next.Attempt
		})
		if index >= 0 {
			existing[index] = next
		} else {
			existing = append(existing, next)
		}
	}
	return existing
}

var _ routing.JSONWriter = (*WriteRecipientWriter)(nil)
