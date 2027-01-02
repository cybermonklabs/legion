package core

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/listenerwire"
)

func ReportsWriteRecipients(route ApiRoute) bool {
	return route.Method != http.MethodGet && !route.StoresNothing && !route.NoWriteRecipients && !strings.Contains(route.Pattern, "/_test")
}

func (s *Server) NameWriteRecipients(next http.HandlerFunc, previous ...*model.WriteRecipients) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		capture := &WriteEventCapture{Complete: w.Header().Get(contracts.IdempotencyReplayedHeader) != "?1"}
		if len(previous) > 0 && previous[0] != nil {
			capture.Ids, capture.Complete = previous[0].EventIDs, previous[0].Known
		}
		r = r.WithContext(context.WithValue(events.WithCommittedObserver(r.Context(), capture.Observe), WriteCaptureKey{}, capture))
		defer capture.Finish()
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
	ids := w.capture.Finish()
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
	recipients := w.server.WriteRecipients(w.request.Context(), ids)
	if !w.capture.Complete {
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
	routing.WriteJSON(w.ResponseWriter, status, writeValueResponse{Value: body, WriteRecipientFields: writeRecipientFields{Recipients: recipients}})
}

// subjectFollowers is who Envoy says follows one subject. A session on both of Envoy's paths has a row of
// each. At whole, Envoy left out no follower that it knows of.
type subjectFollowers struct {
	rows  []listenerwire.InterestRow
	whole bool
}

func (s *Server) followersOf(ctx context.Context, subject string) subjectFollowers {
	var rows []listenerwire.InterestRow
	var unanswered error
	// The listener's failure ends no question here, since a write still names whom fan-out knows of.
	answers, _ := s.BesideFanout(ctx, []string{subject}, func() error {
		rows, unanswered = s.Deps.Envoy.ListInterests(ctx, subject)
		return nil
	})
	followers := subjectFollowers{rows: rows, whole: unanswered == nil}
	for _, answer := range answers {
		for _, session := range slices.Sorted(maps.Keys(answer.Topics)) {
			followers.rows = append(followers.rows, listenerwire.InterestRow{SessionID: session, Topics: answer.Topics[session]})
		}
		followers.whole = followers.whole && answer.Gap() == nil
	}
	return followers
}

func (s *Server) subjectInterests(envoy func() context.Context, selected []model.WriteEventDestinations) map[string]subjectFollowers {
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
	answered := make(map[string]subjectFollowers, len(subjects))
	group, _ := duty.NewGroup(limited, writeSubjectsAtOnce)
	for _, subject := range subjects {
		group.Go(func() error {
			followers := s.followersOf(limited, subject)
			mu.Lock()
			defer mu.Unlock()
			answered[subject] = followers
			return nil
		})
	}
	_ = group.Wait()
	return answered
}

func subscriberCopy(subscriber listenerwire.InterestRow, event model.WriteEventDestinations) access.SessionCopy {
	return access.SessionCopy{Session: subscriber.SessionID, Project: event.MissedProject, Login: event.Login}
}

func (s *Server) subscribersOutOfSight(ctx context.Context, interests []listenerwire.InterestRow, event model.WriteEventDestinations) (map[access.SessionCopy]bool, error) {
	if event.Login == "" && event.MissedProject == "" {
		return nil, nil
	}
	copies := make([]access.SessionCopy, len(interests))
	for index, interest := range interests {
		copies[index] = subscriberCopy(interest, event)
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

func (s *Server) WriteRecipients(ctx context.Context, ids []int64) *model.WriteRecipients {
	answer := &model.WriteRecipients{Known: true, Items: []model.WriteRecipient{}, EventIDs: []int64{}}
	visible, err := s.seenWriteEvents(ctx, ids)
	if err != nil {
		slog.Warn("dispatch: read which of a write's events its caller sees", "events", ids, "error", err)
		answer.Known = false
	}
	if len(visible) == 0 {
		return answer
	}
	ids, answer.EventIDs = visible, visible
	if s.Deps.ResolveWriteDestinations == nil {
		answer.Known = false
		return answer
	}
	envoy, end := startedOnce(ctx, writeRecipientsWait)
	defer end()
	selected, err := s.Deps.ResolveWriteDestinations(ctx, envoy, ids)
	if err != nil {
		slog.Warn("dispatch: read whom a write's events reach", "events", ids, "error", err)
	}
	subscribed := s.subjectInterests(envoy, selected)
	viewer, unread := s.RequestViewer(ctx)
	limited := unread != nil || !viewer.Open
	answer.Known = err == nil && !limited
	var gathered []gatheredRecipient
	filter := namedPeopleFilter{ctx: ctx, q: s.Deps.Store.Pool, viewer: viewer}
	var pendingPeople []model.WriteRecipient
	for _, event := range selected {
		byCaller := event.Event.Actor.Kind != "system"
		gather := func(item model.WriteRecipient) {
			gathered = append(gathered, gatheredRecipient{WriteRecipient: item, Addressed: byCaller && len(item.Attempts) != 0})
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
			followers := subscribed[subject]
			if !followers.whole {
				answer.Known = false
			}
			unreached, err := s.subscribersOutOfSight(ctx, followers.rows, event)
			if err != nil {
				slog.Warn("dispatch: read which subscribers an event goes to", "event", event.Event.ID, "type", event.Event.Type, "error", err)
				answer.Known = false
				continue
			}
			for _, interest := range followers.rows {
				if event.Event.Actor.Kind == "session" && interest.SessionID == event.Event.Actor.ID {
					continue
				}
				if len(interest.Topics) > 0 && !unreached[subscriberCopy(interest, event)] {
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
	untoldSubscriber := func(gatheredRecipient) bool { return false }
	if !viewer.Open {
		var subscribers []string
		for _, item := range gathered {
			if item.Kind == "session" && item.State == "subscribed" {
				subscribers = append(subscribers, item.ID)
			}
		}
		told, _, unread := s.ListenerVisibleSessions(ctx, s.Database(), subscribers, viewer)
		untoldSubscriber = func(item gatheredRecipient) bool { return item.State == "subscribed" && !told[item.ID] }
		err = errors.Join(err, unread)
	}
	shown := make([]gatheredRecipient, 0, len(gathered))
	for _, item := range gathered {
		untold := func(session *string) bool {
			return !access.ReadsDelivery(viewer, item.Kind+":"+item.ID, Deref(session))
		}
		hidden := item.Kind == "session" && (hides(agent(item.ID)) || untoldSubscriber(item))
		if (hidden || untold(nil)) && !item.Addressed {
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

func (s *Server) replayedWriteRecipients(ctx context.Context, stored *model.WriteRecipients) *model.WriteRecipients {
	recipients := s.WriteRecipients(ctx, stored.EventIDs)
	if !stored.Known {
		recipients.Known = false
	}
	return recipients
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
			  and `+accessrule.PersonSeesProjectSQL("u.login", "person.member_kind", "project")+`
			order by u.login
		`, thread, writer)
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

var _ routing.JSONWriter = (*WriteRecipientWriter)(nil)
