package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/frameprojects"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type EventCut struct {
	event   *model.Event
	stored  json.RawMessage
	payload map[string]json.RawMessage
}

func EventCutOf(event *model.Event) (cut EventCut, cuttable bool, err error) {
	stored, ok := event.Payload.(json.RawMessage)
	if !ok {
		return EventCut{}, false, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
	if !bytes.HasPrefix(bytes.TrimSpace(stored), []byte("{")) {
		return EventCut{}, false, nil
	}
	cut = EventCut{event: event, stored: stored}
	if err := json.Unmarshal(stored, &cut.payload); err != nil {
		return EventCut{}, false, fmt.Errorf("decode event %d: %w", event.ID, err)
	}
	return cut, true, nil
}

func (cut EventCut) text(field string) (value string) {
	_ = json.Unmarshal(cut.payload[field], &value)
	return value
}

// EventNames is what the reader of a page of events may see of the agents that the events name beside their authors, of the check
// results, of the messages of direct conversations that they answer, of the cited items whose project the events do not tell, and of the
// pull requests that they are about. Attempts holds the attempt of each run of a step, counted among the runs that the reader sees. The
// zero value shows none, and gives each run the attempt 1.
type EventNames struct {
	SeesSession  func(session string) bool
	Results      map[string]string
	Answered     map[string]bool
	Cited        map[string]bool
	PullRequests map[delivery.PullRequestKey]bool
	Attempts     map[string]int
}

func (names EventNames) seesSession(session string) bool {
	return names.SeesSession != nil && names.SeesSession(session)
}

// ReadablePosts reads what viewer may see of the results, messages, cited items, pull requests and runs that the events of cuts name.
// q is the server's pool, or the request pool under viewer.
func (s *Server) ReadablePosts(ctx context.Context, q Queryer, viewer model.Viewer, cuts []EventCut) (EventNames, error) {
	results, unread := s.readableResultRoles(ctx, q, viewer, cuts)
	answered, unasked := s.readableAnsweredMessages(ctx, q, viewer, cuts)
	cited, unplaced := s.readableCitedItems(ctx, q, viewer, cuts)
	pulls, unjudged := s.readablePullRequests(ctx, viewer, cuts)
	attempts, uncounted := attemptsSeen(ctx, q, viewer, cuts)
	return EventNames{Results: results, Answered: answered, Cited: cited, PullRequests: pulls, Attempts: attempts},
		errors.Join(unread, unasked, unplaced, unjudged, uncounted)
}

func (s *Server) cutEventPayloads(ctx context.Context, viewer model.Viewer, cuts []EventCut, seesEveryProject func() bool) error {
	names, err := s.ReadablePosts(ctx, s.Deps.Store.Pool, viewer, cuts)
	if err != nil {
		return err
	}
	named, err := SessionsNamedIn(cuts)
	if err != nil {
		return err
	}
	sessions, err := s.ProjectVisibleSessions(ctx, s.Database(), named, viewer)
	if err != nil {
		return err
	}
	hides := AgentsHiddenFrom(viewer, sessions)
	names.SeesSession = func(session string) bool {
		return !hides(contracts.DispatchWorkflowActor{Kind: "session", ID: session})
	}
	for _, cut := range cuts {
		if err := cut.apply(viewer, seesEveryProject, names); err != nil {
			return fmt.Errorf("cut what event %d names: %w", cut.event.ID, err)
		}
	}
	return nil
}

// SessionsNamedIn lists the agents that the events of cuts name beside their authors, and those that gave the reason of a failure.
func SessionsNamedIn(cuts []EventCut) ([]string, error) {
	named := map[string]bool{}
	for _, cut := range cuts {
		if _, err := frameprojects.HideSessions(cut.event.Type, maps.Clone(cut.payload), func(string) bool { return true }, func(session string) bool {
			named[session] = true
			return true
		}, func(string, string) bool { return true }); err != nil {
			return nil, fmt.Errorf("read the agents that event %d names: %w", cut.event.ID, err)
		}
		if session := cut.gaveReason(); session != "" {
			named[session] = true
		}
	}
	return slices.Collect(maps.Keys(named)), nil
}

func (cut EventCut) apply(viewer model.Viewer, seesEveryProject func() bool, names EventNames) error {
	kind := cut.event.Type
	if contracts.DispatchPullRequestEvent(kind) && !names.PullRequests[cut.pullRequest()] {
		cut.event.Payload = json.RawMessage(`{}`)
		return nil
	}
	sees := func(project string) bool { return slices.Contains(viewer.Sees, project) }
	seesCited := func(reference contracts.DispatchReference) bool {
		id, _ := citedItem(reference)
		return names.Cited[id]
	}
	shown, err := contracts.ProjectableDispatchEvent(kind).Apply(cut.stored, cut.payload, sees, seesEveryProject, seesEveryProject, seesCited)
	if err != nil {
		return err
	}
	resultsHidden, err := cut.hideResults(sees, names.Results)
	if err != nil {
		return err
	}
	sessionsHidden, err := frameprojects.HideSessions(kind, cut.payload, sees, names.seesSession, func(target, session string) bool {
		return access.ReadsDelivery(viewer, target, session)
	})
	if err != nil {
		return err
	}
	answeredHidden, reasonHidden := cut.hideAnswered(names.Answered), cut.hideReason(names.seesSession)
	recounted := cut.recountAttempt(names.Attempts, seesEveryProject)
	prioritiesHidden := !viewer.Open && hidePriorities(kind, cut.payload)
	if answeredHidden || reasonHidden || recounted || resultsHidden || sessionsHidden || prioritiesHidden {
		if shown, err = contracts.EncodeInStoredOrder(cut.stored, cut.payload); err != nil {
			return err
		}
	}
	if shown == nil {
		shown = cut.stored
	}
	if contracts.DispatchArtifactAttributionEvent(kind) {
		if shown, _, err = contracts.RedactDispatchActors(shown, cut.event.Project, sees, func(string) bool { return true }); err != nil {
			return err
		}
	}
	cut.event.Payload = json.RawMessage(shown)
	return nil
}

// gaveReason is the session that said in the event of a direct post why its delivery failed. It need not be the one that the
// delivery names: another agent that took its place reports for it. The event of an attempt that a retry replaced names the one that
// tried again, but its reason is Dispatch's own.
func (cut EventCut) gaveReason() (session string) {
	delivery := cut.event.Type == model.MessageDeliveryEvent.Type() || cut.event.Type == model.CommentDeliveryEvent.Type()
	if !delivery || !DirectConversationEvent(*cut.event) || cut.event.Actor.Kind != "session" {
		return ""
	}
	switch cut.text("error") {
	case "", UntriedReplacedText, PossiblySentReplacedText, SupersededText("post", true), SupersededText("post", false):
		return ""
	}
	return cut.event.Actor.ID
}

func (cut EventCut) hideReason(seesSession func(string) bool) bool {
	session := cut.gaveReason()
	if session == "" || seesSession(session) {
		return false
	}
	reason, _ := json.Marshal(contracts.HiddenDeliveryCause)
	cut.payload["error"] = reason
	return true
}

func (cut EventCut) hideResults(sees func(project string) bool, results map[string]string) (bool, error) {
	kind := cut.event.Type
	if kind == model.CheckStateChangedEventType {
		return contracts.KeepDispatchCheckResults(cut.payload, func(_ int, id string) (string, bool) {
			if strings.HasPrefix(id, CiResultIDPrefix) {
				return CiResultRole, true
			}
			role, readable := results[id]
			return role, readable
		})
	}
	hidden := false
	switch {
	case kind == resultSuperseded:
		_, later := results[cut.text("result_id")]
		_, earlier := results[cut.text("supersedes")]
		hidden = !later || !earlier
	case contracts.IsDispatchResultEvent(kind):
		project, named := contracts.IssueProject(cut.text(contracts.DispatchSecondIssueField(kind)))
		hidden = named && !sees(project)
	}
	return hidden && contracts.HideDispatchResult(cut.payload), nil
}

// DirectConversationEvent reports whether event is of a direct conversation: a message event of no issue, or a comment event of no
// issue and no document, which is how a build that keeps a direct message as a comment writes one.
func DirectConversationEvent(event model.Event) bool {
	return event.IssueKey == nil && (strings.HasPrefix(event.Type, "message.") || event.ArtifactID == nil && strings.HasPrefix(event.Type, "comment."))
}

func (cut EventCut) answered() (message string, repeated bool) {
	if !DirectConversationEvent(*cut.event) {
		return "", false
	}
	_, body := cut.payload["reply_body"]
	block := cut.payload["reply_block"]
	answered := cut.text("in_reply_to")
	if strings.HasPrefix(cut.event.Type, "comment.") {
		answered = cmp.Or(cut.text("answers"), cut.text("reply_to"))
	}
	return answered, body || block != nil && string(block) != "null"
}

func (cut EventCut) hideAnswered(readable map[string]bool) bool {
	message, repeated := cut.answered()
	if !repeated || readable[message] {
		return false
	}
	delete(cut.payload, "reply_body")
	cut.payload["reply_block"] = json.RawMessage("null")
	return true
}

func (cut EventCut) recountAttempt(attempts map[string]int, seesEveryProject func() bool) bool {
	stored := cut.payload["attempt"]
	if cut.event.Type != model.StepRecordedEventType || stored == nil {
		return false
	}
	seen := strconv.AppendInt(nil, int64(max(attempts[cut.text("id")], 1)), 10)
	if bytes.Equal(stored, seen) || seesEveryProject() {
		return false
	}
	cut.payload["attempt"] = seen
	return true
}

func attemptsSeen(ctx context.Context, q Queryer, viewer model.Viewer, cuts []EventCut) (map[string]int, error) {
	runs := map[string]string{}
	for _, cut := range cuts {
		if cut.event.Type == model.StepRecordedEventType {
			runs[cut.text("id")] = cut.text("issue")
		}
	}
	if len(runs) == 0 {
		return nil, nil
	}
	ctx = WithHeldViewer(asof.WithoutCut(ctx), viewer)
	steps, err := workflowstore.IssuesStepReads(ctx, q, slices.Compact(slices.Sorted(maps.Values(runs))))
	if err != nil {
		return nil, fmt.Errorf("count the attempts that the events name: %w", err)
	}
	visible := RunSeen(ctx)
	attempts := make(map[string]int, len(runs))
	for id, issue := range runs {
		attempts[id] = workflowstore.AttemptSeen(steps[issue], id, visible)
	}
	return attempts, nil
}

func (s *Server) readableAnsweredMessages(ctx context.Context, q Queryer, viewer model.Viewer, cuts []EventCut) (map[string]bool, error) {
	var ids []string
	for _, cut := range cuts {
		if message, repeated := cut.answered(); repeated && apiform.CanonicalUUID(message) {
			ids = append(ids, message)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	readable, err := s.readableIDs(ctx, q, `select c.id::text from comments c where c.id = any($1::uuid[]) and `+access.PostClause("c", "$2"),
		ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read the messages that the events answer: %w", err)
	}
	return readable, nil
}

func (cut EventCut) pullRequest() delivery.PullRequestKey {
	pull := delivery.PullRequestKey{Repo: cut.text("repository")}
	_ = json.Unmarshal(cut.payload["number"], &pull.Number)
	return pull
}

func (s *Server) readablePullRequests(ctx context.Context, viewer model.Viewer, cuts []EventCut) (map[delivery.PullRequestKey]bool, error) {
	var pulls []delivery.PullRequestKey
	for _, cut := range cuts {
		if pull := cut.pullRequest(); contracts.DispatchPullRequestEvent(cut.event.Type) && pull.Number > 0 {
			pulls = append(pulls, pull)
		}
	}
	return s.pullRequestsSeenBy(ctx, viewer, pulls)
}

func (s *Server) pullRequestsSeenBy(ctx context.Context, viewer model.Viewer, named []delivery.PullRequestKey) (map[delivery.PullRequestKey]bool, error) {
	if len(named) == 0 {
		return nil, nil
	}
	seen := make(map[delivery.PullRequestKey]bool, len(named))
	for _, pull := range named {
		seen[pull] = false
	}
	ctx = asof.WithoutCut(ctx)
	defer AuthTimeOf(ctx).Span()()
	pulls := slices.Collect(maps.Keys(seen))
	if err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		misses, err := MissesProject(ctx, tx, viewer)
		if err != nil {
			return err
		}
		uses, err := delivery.ReadPullRequestItemUses(ctx, tx, pulls, viewer.Sees, !misses, viewer.Open)
		for index, use := range uses {
			seen[pulls[index]] = !use.Hidden && !use.UnobservedKind
		}
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the pull requests that the events name: %w", err)
	}
	return seen, nil
}

func citedItem(reference contracts.DispatchReference) (id, table string) {
	switch {
	case reference.Kind == "ask":
		return reference.ID, "asks"
	case reference.Kind == "artifact":
		return reference.ID, "artifacts"
	case reference.Kind == "block" && reference.ArtifactID != nil:
		return *reference.ArtifactID, "artifacts"
	}
	return "", ""
}

func (cut EventCut) references() (references []contracts.DispatchReference, err error) {
	raw := cut.payload["references_changed"]
	if raw == nil {
		return nil, nil
	}
	if err := json.Unmarshal(raw, &references); err != nil {
		return nil, fmt.Errorf("decode the items that event %d cites: %w", cut.event.ID, err)
	}
	return references, nil
}

func (s *Server) readableCitedItems(ctx context.Context, q Queryer, viewer model.Viewer, cuts []EventCut) (map[string]bool, error) {
	cited := map[string][]string{}
	for _, cut := range cuts {
		references, err := cut.references()
		if err != nil {
			return nil, err
		}
		for _, reference := range references {
			if !slices.Contains(reference.NamedProjects(), "") {
				continue
			}
			if id, table := citedItem(reference); apiform.CanonicalUUID(id) {
				cited[table] = append(cited[table], id)
			}
		}
	}
	if len(cited) == 0 {
		return nil, nil
	}
	readable, err := s.readableIDs(ctx, q, `select a.id::text from `+askrows.Seen("$3", askrows.ID)+` a where a.id = any($1::uuid[])
		union all
		select d.id::text from artifacts d where d.id = any($2::uuid[]) and `+access.DocumentClause("d", "$3"),
		cited["asks"], cited["artifacts"], access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read the items that the events cite: %w", err)
	}
	return readable, nil
}

func (s *Server) readableIDs(ctx context.Context, q Queryer, query string, arguments ...any) (map[string]bool, error) {
	defer AuthTimeOf(ctx).Span()()
	rows, err := q.Query(ctx, query, arguments...)
	if err != nil {
		return nil, err
	}
	readable := map[string]bool{}
	var id string
	_, err = pgx.ForEachRow(rows, []any{&id}, func() error {
		readable[id] = true
		return nil
	})
	return readable, err
}

func (cut EventCut) results() (named []string, err error) {
	switch cut.event.Type {
	case model.CheckStateChangedEventType:
		if raw := cut.payload["results"]; raw != nil {
			if err := json.Unmarshal(raw, &named); err != nil {
				return nil, fmt.Errorf("decode the results that event %d names: %w", cut.event.ID, err)
			}
		}
	case resultSuperseded:
		named = []string{cut.text("result_id"), cut.text("supersedes")}
	}
	return named, nil
}

func (s *Server) readableResultRoles(ctx context.Context, q Queryer, viewer model.Viewer, cuts []EventCut) (map[string]string, error) {
	var ids []string
	for _, cut := range cuts {
		named, err := cut.results()
		if err != nil {
			return nil, err
		}
		for _, id := range named {
			if apiform.CanonicalUUID(id) {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	defer AuthTimeOf(ctx).Span()()
	rows, err := q.Query(ctx, `select r.id::text, r.role from check_results r where r.id = any($1::uuid[]) and `+access.ResultClause("r", "$2"),
		ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read the results that the events name: %w", err)
	}
	roles := make(map[string]string, len(ids))
	var id, role string
	if _, err := pgx.ForEachRow(rows, []any{&id, &role}, func() error {
		roles[id] = role
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the results that the events name: %w", err)
	}
	return roles, nil
}
