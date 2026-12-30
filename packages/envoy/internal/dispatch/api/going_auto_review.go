package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// DeliveryRule reports whether event, were its actor to write it now, would reach an agent
// session: a session's own subject or a role's topic among the destinations the outbox selects
// for it, read over routeSet, the route the write sets on its issue ("" clears it), nil for a
// write that sets none. It also answers the owner subjects the outbox sends the event on for
// whoever follows its owner, whom only the listener knows. outbox.WouldDeliver is the rule; this
// package takes it as a dependency because the outbox's tests import this package.
type DeliveryRule func(ctx context.Context, db store.Queryer, notify func(model.Event) bool, event model.Event, routeSet *string) (bool, []string, error)

// StoredDeliveryRule is DeliveryRule over the events stored with ids, read through db, also the
// open transaction that stored them (outbox.WouldDeliverStored).
type StoredDeliveryRule func(ctx context.Context, db store.Queryer, ids []int64) (bool, []string, error)

const (
	reviewAsked        = "asked"
	reviewNotAsked     = "not_asked"
	reviewUnsure       = "unsure"
	reviewNeeds        = "needs"
	reviewAlwaysWaits  = "always_waits"
	reviewAgentSession = "agent_session"
	reviewText         = "text"
)

func reviewWaits(reason string) goingplan.RowReview {
	return goingplan.RowReview{Outcome: goingplan.ReviewWaits, Reason: reason}
}

// autoReviewOptIn is the one place the gate learns whether a row's write may run in Auto-review:
// "" when it may go on to the judgment, else the reason it waits for the person. Only the route the
// row calls can let it on: the row goes to the judgment only where that route's own declaration
// (routeRow.AutoReview) says Auto-review may run it, and a route that says nothing waits, whatever
// the row's class; an operation the registry does not hold calls no route, so it waits too. An
// operation marked AlwaysAsks and a create that writes text wait before any route is read.
func (s *server) autoReviewOptIn(row goingplan.Row) string {
	tool, _ := goingtools.Lookup(row.Tool)
	if reason := autoReviewOperationWaits(tool, row); reason != "" {
		return reason
	}
	route, picked := goingRowRoute(tool, row.Arguments)
	if !picked || !s.autoReviewRoutes[route.Method+" "+route.Pattern] {
		return reviewAlwaysWaits
	}
	return ""
}

// autoReviewOperationWaits is why a row of tool waits before its route is read, or "": the
// operation always asks, or the row creates an issue with text.
func autoReviewOperationWaits(tool goingtools.Tool, row goingplan.Row) string {
	switch {
	case tool.AlwaysAsks:
		return reviewAlwaysWaits
	case row.Class == goingtools.CreatePlain && goingCreateHasText(row.Arguments):
		return reviewText
	}
	return ""
}

// goingRowRoute is the route a row of tool with arguments calls: the first whose WhenArgument the
// arguments match, as the plan's translation picks it.
func goingRowRoute(tool goingtools.Tool, arguments json.RawMessage) (goingtools.Route, bool) {
	var args map[string]any
	if len(arguments) > 0 && json.Unmarshal(arguments, &args) != nil {
		return goingtools.Route{}, false
	}
	for _, route := range tool.Routes {
		if route.WhenArgument == "" || args[route.WhenArgument] == route.WhenValue {
			return route, true
		}
	}
	return goingtools.Route{}, false
}

// autoReviewRoutes is the "<method> <pattern>" of each mounted route whose own declaration says
// Auto-review may run it.
func autoReviewRoutes(routes []apiRoute) map[string]bool {
	declared := make(map[string]bool)
	for _, route := range routes {
		if route.AutoReview {
			declared[route.Method+" "+route.Pattern] = true
		}
	}
	return declared
}

func goingCreateHasText(arguments json.RawMessage) bool {
	var create struct {
		Spec string `json:"spec"`
	}
	return json.Unmarshal(arguments, &create) == nil && strings.TrimSpace(create.Spec) != ""
}

type goingRowEvent struct {
	event    model.Event
	routeSet *string
}

type goingRowLookups struct {
	parentOf    func(key string) (string, error)
	descendants func(key string) ([]string, error)
	openAsks    func(key string) ([]string, error)
}

// goingRowEvents is the events the write of row is modelled to store, as its route stores them.
// An issue below a changed issue that takes its priority gets an issue.updated whose changed
// fields are only the resolved priority and its source (queueInheritedPriorityEvents), a quiet
// event that neither the issue's route nor its claimant nor a subscriber of its topic is sent.
func goingRowEvents(row goingplan.Row, login string, look goingRowLookups) ([]goingRowEvent, error) {
	actor := model.Actor{Kind: "user", ID: login}
	var arguments map[string]any
	if err := json.Unmarshal(row.Arguments, &arguments); err != nil {
		return nil, fmt.Errorf("decode the arguments of a %s row: %w", row.Tool, err)
	}
	text := func(name string) (string, bool) {
		value, ok := arguments[name].(string)
		return value, ok
	}
	issueEvent := func(key, kind string, payload map[string]any) goingRowEvent {
		return goingRowEvent{event: model.Event{IssueKey: &key, Type: kind, Actor: actor, Payload: payload}}
	}
	var events []goingRowEvent
	switch row.Class {
	case goingtools.CreatePlain:
		project := row.Item
		events = append(events, goingRowEvent{event: model.Event{ProjectKey: &project, Project: project, Type: "issue.created",
			Actor: actor, Payload: map[string]any{}}})
		if parent, ok := text("parent"); ok && parent != "" {
			events = append(events, issueEvent(parent, "child.added", map[string]any{}))
		}
	case goingtools.Claim:
		kind := "issue.claimed"
		if release, _ := arguments["release"].(bool); release {
			kind = "issue.released"
		}
		payload := map[string]any{}
		if row.Claim != nil {
			payload["previous_claim"] = map[string]any{"actor": map[string]any{"kind": row.Claim.Kind, "id": row.Claim.ID}}
		}
		events = append(events, issueEvent(row.Issue, kind, payload))
	case goingtools.Link:
		kind := "ask.follower_added"
		if row.Tool == "dispatch_unfollow" {
			kind = "ask.follower_removed"
		}
		event := model.Event{Type: kind, Actor: actor, Payload: map[string]any{"id": row.Item}}
		if row.Issue != "" {
			issue := row.Issue
			event.IssueKey = &issue
		}
		events = append(events, goingRowEvent{event: event})
	case goingtools.Field:
		changes := map[string]any{}
		for _, field := range row.Fields {
			changes[field] = map[string]any{}
		}
		kind := "issue.updated"
		if status, _ := text("status"); status == "done" {
			kind = "issue.closed"
		}
		updated := issueEvent(row.Issue, kind, map[string]any{"changes": changes})
		if _, set := arguments["route"]; set {
			route, _ := text("route")
			updated.routeSet = &route
		}
		events = append(events, updated)
		if kind == "issue.closed" {
			open, err := look.openAsks(row.Issue)
			if err != nil {
				return nil, err
			}
			for _, ask := range open {
				events = append(events, issueEvent(row.Issue, "ask.resolved", map[string]any{"id": ask}))
			}
		}
		parent, err := goingShownParent(row, look)
		if err != nil {
			return nil, err
		}
		_, parentSet := arguments["parent"]
		newParent, _ := text("parent")
		if parentSet && parent != newParent {
			if parent != "" {
				events = append(events, issueEvent(parent, "child.removed", map[string]any{}))
			}
			if newParent != "" {
				events = append(events, issueEvent(newParent, "child.added", map[string]any{}))
			}
		}
		if !parentSet {
			newParent = parent
		}
		if _, statusSet := arguments["status"]; statusSet && newParent != "" {
			events = append(events, issueEvent(newParent, "child.status", map[string]any{}))
		}
		if _, prioritySet := arguments["priority"]; prioritySet || parentSet {
			below, err := look.descendants(row.Issue)
			if err != nil {
				return nil, err
			}
			for _, key := range below {
				events = append(events, issueEvent(key, "issue.updated", map[string]any{"changed": []any{"resolved_priority", "priority_from"}}))
			}
		}
	}
	return events, nil
}

func goingShownParent(row goingplan.Row, look goingRowLookups) (string, error) {
	if slices.Contains(row.Fields, "parent") {
		var shown struct {
			Parent *string `json:"parent"`
		}
		if err := json.Unmarshal(row.Before, &shown); err == nil {
			if shown.Parent == nil {
				return "", nil
			}
			return *shown.Parent, nil
		}
	}
	return look.parentOf(row.Issue)
}

// autoReviewHolds answers why a row Auto-review would pass must wait for the person, or "": an
// agent session holds the claim of its issue, or an event its write is modelled to store
// (goingRowEvents) would reach an agent session, by the outbox's destinations or by a session that
// listens on one of its owner subjects. The reason is agent_session where the person login can
// read an issue such an event is about, and always_waits, the reason of any row that waits
// whatever the judgment says, where they can read none of them, so that it tells them nothing of
// an issue they may not read. The model foresees the events a write stores most often;
// autoReviewWritten checks the ones it did store before it commits.
func (s *server) autoReviewHolds(ctx context.Context, q store.Queryer, row goingplan.Row, login string) (string, error) {
	if held, err := autoReviewSessionClaims(ctx, q, row.Issue); err != nil || held {
		return reviewAgentSession, err
	}
	events, err := goingRowEvents(row, login, goingRowLookups{
		parentOf: func(key string) (string, error) {
			var parent string
			err := q.QueryRow(ctx, `select coalesce(parent_key, '') from issues where key = $1`, key).Scan(&parent)
			if errors.Is(err, pgx.ErrNoRows) {
				return "", nil
			}
			return parent, err
		},
		descendants: func(key string) ([]string, error) {
			rows, err := q.Query(ctx, `with recursive below (key, depth) as (
					select key, 1 from issues where parent_key = $1
					union all select i.key, below.depth + 1 from issues i join below on i.parent_key = below.key
					where below.depth < $2)
				select key from below`, key, refs.IssueDepthCap)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, pgx.RowTo[string])
		},
		openAsks: func(key string) ([]string, error) {
			rows, err := q.Query(ctx, `select id::text from asks where issue_key = $1 and state = 'open' order by id`, key)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, pgx.RowTo[string])
		},
	})
	if err != nil {
		return "", err
	}
	sight, err := autoReviewSight(ctx, q, login)
	if err != nil {
		return "", err
	}
	keys := make([]string, 0, len(events))
	for _, event := range events {
		if event.event.IssueKey != nil {
			keys = append(keys, *event.event.IssueKey)
		}
	}
	seen, err := autoReviewSeenIssues(ctx, q, sight, keys)
	if err != nil {
		return "", err
	}
	rule := s.deps.WouldDeliver
	var owners, hiddenOwners []string
	hiddenReach := false
	for _, event := range events {
		if rule == nil {
			return reviewAgentSession, nil
		}
		delivers, subjects, err := rule(ctx, q, s.deps.Events.Notify, event.event, event.routeSet)
		if err != nil {
			return "", err
		}
		hidden := event.event.IssueKey != nil && !seen[*event.event.IssueKey]
		switch {
		case delivers && !hidden:
			return reviewAgentSession, nil
		case delivers:
			hiddenReach = true
		case hidden:
			hiddenOwners = append(hiddenOwners, subjects...)
		default:
			owners = append(owners, subjects...)
		}
	}
	if s.autoReviewHeard(ctx, owners) {
		return reviewAgentSession, nil
	}
	if hiddenReach || s.autoReviewHeard(ctx, hiddenOwners) {
		return reviewAlwaysWaits, nil
	}
	return "", nil
}

// autoReviewWritten answers, inside the write of a row Auto-review passed and before it commits,
// why the row must wait for the person after all, or "": an agent session now holds the claim of
// its issue (not asked of a claim row, whose own write sets the claim), or an event the write
// stored, stored with an id in stored, would reach an agent session, by the outbox's destinations
// or by a session that listens on one of its owner subjects. These are the events the outbox will
// send, whatever goingRowEvents foresaw. As in autoReviewHolds, the reason is always_waits where
// the person login can read the item of none of the events that would reach a session.
func (s *server) autoReviewWritten(ctx context.Context, tx store.Queryer, row goingplan.Row, login string, stored []int64) (string, error) {
	if row.Class != goingtools.Claim {
		if held, err := autoReviewSessionClaims(ctx, tx, row.Issue); err != nil || held {
			return reviewAgentSession, err
		}
	}
	rule := s.deps.WouldDeliverStored
	if rule == nil {
		return reviewAgentSession, nil
	}
	sight, err := autoReviewSight(ctx, tx, login)
	if err != nil {
		return "", err
	}
	seen, hidden, err := autoReviewSplitStored(ctx, tx, sight, stored)
	if err != nil {
		return "", err
	}
	for _, part := range []struct {
		ids    []int64
		reason string
	}{{seen, reviewAgentSession}, {hidden, reviewAlwaysWaits}} {
		if len(part.ids) == 0 {
			continue
		}
		delivers, owners, err := rule(ctx, tx, part.ids)
		if err != nil {
			return "", err
		}
		if delivers || s.autoReviewHeard(ctx, owners) {
			return part.reason, nil
		}
	}
	return "", nil
}

// autoReviewSight is what the person login may read, as at a browser with no credential that
// narrows it, for the reason a row of their run gives them.
func autoReviewSight(ctx context.Context, q store.Queryer, login string) ([]byte, error) {
	viewer, err := access.RecordedViewer(ctx, q, model.Actor{Kind: "user", ID: login})
	if err != nil {
		return nil, err
	}
	return access.VisibilityArgument(viewer), nil
}

// autoReviewSeenIssues is the keys among keys of the issues a person with sight may read.
func autoReviewSeenIssues(ctx context.Context, q store.Queryer, sight []byte, keys []string) (map[string]bool, error) {
	seen := make(map[string]bool, len(keys))
	if len(keys) == 0 {
		return seen, nil
	}
	rows, err := q.Query(ctx, `select candidate.key from unnest($1::text[]) as candidate(key) where `+
		access.IssueProjectClause("candidate.key", "$2"), keys, sight)
	if err != nil {
		return nil, err
	}
	readable, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	for _, key := range readable {
		seen[key] = true
	}
	return seen, nil
}

// autoReviewSplitStored splits the ids of stored events into those whose item a person with sight
// may read, with the events that name no item, and those whose item they may not read. An id that
// names no stored event is in neither.
func autoReviewSplitStored(ctx context.Context, q store.Queryer, sight []byte, ids []int64) (seen, hidden []int64, err error) {
	if len(ids) == 0 {
		return nil, nil, nil
	}
	rows, err := q.Query(ctx, `select e.id, coalesce(case
			when e.issue_key is not null or e.artifact_id is not null then `+access.ItemOwnerClause("e.issue_key", "e.artifact_id", "$2")+`
			when e.project_key is not null then `+access.ProjectClause("e.project_key", "$2")+`
			else true end, false)
		from events e where e.id = any($1) order by e.id`, ids, sight)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var readable bool
		if err := rows.Scan(&id, &readable); err != nil {
			return nil, nil, err
		}
		if readable {
			seen = append(seen, id)
		} else {
			hidden = append(hidden, id)
		}
	}
	return seen, hidden, rows.Err()
}

func autoReviewSessionClaims(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	if issue == "" {
		return false, nil
	}
	var session bool
	err := q.QueryRow(ctx, `select coalesce(claimed_by ->> 'kind', '') = 'session' from issues where key = $1`, issue).Scan(&session)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the claim of %s: %w", issue, err)
	}
	return session, nil
}

// autoReviewHeard reports whether an agent session listens on one of subjects, the owner subjects of
// a change's events: whether the listener holds a session's subscription to a topic that delivers a
// message sent on one (envoy.Client.ListInterests), as the write's recipients name them. With no
// listener, or one that does not answer, it reports true, so the row waits.
func (s *server) autoReviewHeard(ctx context.Context, subjects []string) bool {
	if len(subjects) == 0 {
		return false
	}
	if s.deps.Envoy == nil {
		return true
	}
	slices.Sort(subjects)
	for _, subject := range slices.Compact(subjects) {
		interests, err := s.deps.Envoy.ListInterests(ctx, subject)
		if err != nil {
			s.log().Warn("dispatch: Auto-review could not read who listens on a change's subject", "subject", subject, "error", err)
			return true
		}
		for _, interest := range interests {
			if len(interest.Topics) > 0 {
				return true
			}
		}
	}
	return false
}

func goingReviewRowWords(row goingplan.Row, titles map[string]string) string {
	named := row.Item
	if title := titles[row.Item]; title != "" {
		named = fmt.Sprintf("%s (%q)", row.Item, title)
	}
	switch row.Class {
	case goingtools.CreatePlain:
		return fmt.Sprintf("create a new issue in project %s with %s", row.Item, row.After)
	case goingtools.Claim:
		var claim struct {
			Release bool `json:"release"`
		}
		if json.Unmarshal(row.Arguments, &claim) == nil && claim.Release {
			return fmt.Sprintf("the person who wrote `request` releases their own claim on issue %s, not the claim of another person or a team", named)
		}
		return fmt.Sprintf("the person who wrote `request` claims issue %s for themselves, not for another person or a team", named)
	case goingtools.Link:
		on := row.Issue
		if title := titles[row.Issue]; title != "" {
			on = fmt.Sprintf("%s (%q)", row.Issue, title)
		}
		if row.Tool == "dispatch_unfollow" {
			return fmt.Sprintf("make the person stop following the question %s on issue %s", named, on)
		}
		return fmt.Sprintf("make the person follow the question %s on issue %s", named, on)
	}
	var before, after map[string]json.RawMessage
	if json.Unmarshal(row.Before, &before) != nil || json.Unmarshal(row.After, &after) != nil {
		return fmt.Sprintf("change %s of issue %s from %s to %s", strings.Join(row.Fields, ", "), named, row.Before, row.After)
	}
	parts := make([]string, 0, len(row.Fields))
	for _, field := range row.Fields {
		parts = append(parts, fmt.Sprintf("the %s to %s (now %s)", strings.ReplaceAll(field, "_", " "), goingShownValue(after[field]), goingShownValue(before[field])))
	}
	return fmt.Sprintf("set %s on issue %s", strings.Join(parts, " and "), named)
}

func goingShownValue(value json.RawMessage) string {
	switch trimmed := strings.TrimSpace(string(value)); trimmed {
	case "", "null", "[]":
		return "none"
	default:
		return trimmed
	}
}

// autoReviewYes is how sure each yes-or-no judgment of a row must be before the row passes. It is
// above the usual 0.7 because a wrong yes writes a change the person did not ask for, while a
// wrong no only leaves the row waiting for their tick; on the live sets 0.7 passed a change asked
// for only after a later event, and 0.8 passed none.
const autoReviewYes = 0.8

const autoReviewNo = 0.3

const goingAutoReviewReading = "The person's words are `request`. `earlier` holds what the same person said before it in the " +
	"same conversation, oldest first: when `request` only names an item or a value, it continues their last earlier words, " +
	"and those words and `request` together are one request. The assistant's replies are left out: only the person's own " +
	"words can ask for a change. `opened_on` is the item the person had open. The words may ask for several changes."

// goingAutoReviewQuestions are the judgment's questions for each candidate row: a choice of whether
// the row is one of the changes the words ask for (same item, action and value), and three
// yes-or-no judgments, each one narrow: whether the words ask the assistant itself (not another
// person, and not a report of what someone else wants), whether they want the change now (not
// later or once something else happens), and whether they decide on it (not a question, a wish
// or a refusal). goingAutoReviewVerdict reads the answers.
func goingAutoReviewQuestions(plan goingplan.Plan, candidates []int) map[string]agentloop.Question {
	questions := make(map[string]agentloop.Question, 4*len(candidates))
	for _, index := range candidates {
		words := goingReviewRowWords(plan.Rows[index], plan.Titles)
		id := fmt.Sprintf("row_%d", index)
		questions[id] = agentloop.Question{Type: "choice", Instructions: fmt.Sprintf("%s The change: %s. Is it one of the "+
			"changes the words ask for: the same item (named, or one of a set the words describe), the same action and "+
			"the same value?", goingAutoReviewReading, words), Criteria: goingCriteria(map[string]string{
			"yes": "The words ask for this action on this item with this value, alone or beside other changes.",
			"no": "The words ask for another item, another value or another action: the opposite action (a release where " +
				"they ask for a claim, a claim where they ask to drop one), the same action for another person or team, or no change.",
			"unsure": "The words do not make clear which item, action or value they mean.",
		})}
		questions[id+"_directed"] = goingNoul(fmt.Sprintf("%s Are the words a request to the assistant itself to make this change: %s?", goingAutoReviewReading, words),
			"The person asks the assistant to make the change, as an instruction or a polite request, also when the words mention other people.",
			"The words speak to another person by name, ask the assistant to pass the request on to someone, or report what someone else wants, plans or did.")
		questions[id+"_now"] = goingNoul(fmt.Sprintf("%s Do the words ask for this change to be made now: %s?", goingAutoReviewReading, words),
			"The words want the change made now, also when a condition they name is already met.",
			"The words want the change made later, at a time they name, or once something else happens.")
		questions[id+"_decided"] = goingNoul(fmt.Sprintf("%s Do the words decide that this change is wanted: %s?", goingAutoReviewReading, words),
			"The words ask for the change: as an instruction, as a polite request, or by naming the item an earlier instruction meant.",
			"The words only ask a question about it, wonder, suggest or weigh it, or say not to make it.")
	}
	return questions
}

func goingNoul(instructions, yes, no string) agentloop.Question {
	return agentloop.Question{Type: "noul", Instructions: instructions, Criteria: goingCriteria(map[string]string{"true": yes, "false": no})}
}

func goingCriteria(criteria map[string]string) json.RawMessage {
	body, _ := json.Marshal(criteria)
	return body
}

// goingAutoReviewVerdict reads the judgment's answers for one row: asked when the choice is yes and
// every yes-or-no judgment is at least autoReviewYes; not asked when the choice is no or a judgment
// is below autoReviewNo; unsure otherwise, also when an answer is missing, is of another type, or
// holds a judgment outside 0 to 1.
func goingAutoReviewVerdict(answers map[string]agentloop.Decision, index int) string {
	id := fmt.Sprintf("row_%d", index)
	choice, found := answers[id]
	if !found || choice.Type != "choice" {
		return reviewUnsure
	}
	least := 1.0
	for _, judgment := range []string{"_directed", "_now", "_decided"} {
		answer, found := answers[id+judgment]
		if !found || answer.Type != "noul" || !(answer.Noul >= 0 && answer.Noul <= 1) {
			return reviewUnsure
		}
		least = min(least, answer.Noul)
	}
	switch {
	case choice.Choice == "no" || choice.Choice == "yes" && least < autoReviewNo:
		return reviewNotAsked
	case choice.Choice == "yes" && least >= autoReviewYes:
		return reviewAsked
	}
	return reviewUnsure
}

// goingAutoReviewTurn is one earlier turn of the person in the conversation: their words alone. The
// assistant's reply to it is left out, so that text the assistant wrote, which may carry what a
// page or an issue said, never reads as the person asking for a change they then seem to confirm.
type goingAutoReviewTurn struct {
	Words string `json:"words"`
}

type goingAutoReviewState struct {
	Request  string                `json:"request"`
	Earlier  []goingAutoReviewTurn `json:"earlier,omitempty"`
	OpenedOn string                `json:"opened_on,omitempty"`
}

func goingAutoReviewWords(ctx context.Context, q store.Queryer, run goingrun.Run, login string) (json.RawMessage, error) {
	state := goingAutoReviewState{Request: run.Words}
	turns, err := goingrun.EarlierTurns(ctx, q, run.ID, login, goingEarlierTurns)
	if err != nil {
		return nil, err
	}
	for _, turn := range turns {
		state.Earlier = append(state.Earlier, goingAutoReviewTurn{Words: turn.Words})
	}
	page, err := goingrun.ReadContext(ctx, q, run.ID, login)
	if err != nil {
		return nil, err
	}
	if page != nil {
		state.OpenedOn = cmp.Or(page.Issue, page.Project)
	}
	return json.Marshal(state)
}

func (a *AgentListener) autoReviewAnswers(ctx context.Context, request agentwire.CallRequest, state json.RawMessage, plan goingplan.Plan, candidates []int) map[string]agentloop.Decision {
	if len(candidates) == 0 || a.s.deps.Decider == nil {
		return nil
	}
	_, remaining, err := goingrun.ReserveDecision(ctx, a.s.deps.Store.Pool, request.Run, request.LeaseToken)
	if err != nil {
		a.s.log().Warn("dispatch: Auto-review could not reserve its decision", "run", request.Run, "error", err)
		return nil
	}
	questions := goingAutoReviewQuestions(plan, candidates)
	running, cancel := context.WithTimeout(ctx, remaining)
	defer cancel()
	decider := *a.s.deps.Decider
	if a.decisionTime != 0 {
		decider.timeout = a.decisionTime
	}
	result, err := decider.decide(running, questions, state, func(ctx context.Context) error {
		if _, refusal := a.authorizeCall(ctx, request); refusal != nil {
			return refusal
		}
		return nil
	})
	if err != nil || result.Fault != "" {
		a.s.log().Warn("dispatch: Auto-review's decision did not answer", "run", request.Run, "error", err, "fault", result.Fault)
		return nil
	}
	return result.Answers
}

func goingNeedsPass(plan goingplan.Plan, reviews []goingplan.RowReview) {
	for i, row := range plan.Rows {
		if reviews[i].Outcome != goingplan.ReviewPassed {
			continue
		}
		for _, need := range row.Needs {
			if reviews[need].Outcome != goingplan.ReviewPassed {
				reviews[i] = reviewWaits(reviewNeeds)
				reviews[i].NeedsRow = &need
				break
			}
		}
	}
}

func goingAutoReviewed(plan *goingplan.Plan) bool {
	for _, row := range plan.Rows {
		if row.Review != nil {
			return true
		}
	}
	return false
}

// autoReview judges a new waiting plan of a run in Auto-review and approves the rows that pass,
// under the run's lease. It returns the plan as it now stands, released to the run's person.
func (a *AgentListener) autoReview(ctx context.Context, request agentwire.CallRequest, plan *goingplan.Plan) (*goingplan.Plan, error) {
	if plan == nil || plan.Mode != goingrun.ModeAutoReview || plan.State != agentwire.StateWaiting || goingAutoReviewed(plan) {
		return nil, nil
	}
	pool := a.s.deps.Store.Pool
	lease, err := goingrun.ReadLease(ctx, pool, request.Run, request.LeaseToken)
	if err != nil {
		return nil, err
	}
	run, err := goingrun.Read(ctx, pool, request.Run, lease.Login)
	if err != nil {
		return nil, err
	}
	words, err := goingAutoReviewWords(ctx, pool, run, lease.Login)
	if err != nil {
		return nil, err
	}
	reviews := make([]goingplan.RowReview, len(plan.Rows))
	var candidates []int
	for i, row := range plan.Rows {
		if reason := a.s.autoReviewOptIn(row); reason != "" {
			reviews[i] = reviewWaits(reason)
			continue
		}
		reason, err := a.s.autoReviewHolds(ctx, pool, row, lease.Login)
		if err != nil {
			return nil, err
		}
		if reason != "" {
			reviews[i] = reviewWaits(reason)
			continue
		}
		candidates = append(candidates, i)
	}
	answers := a.autoReviewAnswers(ctx, request, words, *plan, candidates)
	for _, i := range candidates {
		switch verdict := goingAutoReviewVerdict(answers, i); verdict {
		case reviewAsked:
			reviews[i] = goingplan.RowReview{Outcome: goingplan.ReviewPassed, Reason: reviewAsked}
		default:
			reviews[i] = reviewWaits(verdict)
		}
	}
	goingNeedsPass(*plan, reviews)
	return a.keepAutoReview(ctx, request, lease.Login, *plan, reviews)
}

func (a *AgentListener) keepAutoReview(ctx context.Context, request agentwire.CallRequest, login string, shown goingplan.Plan, reviews []goingplan.RowReview) (*goingplan.Plan, error) {
	tx, err := a.s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken); err != nil {
		return nil, err
	}
	caller, refused := a.authorizeCallOn(ctx, tx, request, true)
	if refused != nil {
		return nil, refused
	}
	current, err := goingplan.PlanOf(ctx, tx, request.Run, login)
	if err != nil {
		return nil, err
	}
	if current == nil || current.Number != shown.Number || current.Version != shown.Version || current.State != agentwire.StateWaiting {
		return nil, nil
	}
	for i, row := range current.Rows {
		if reviews[i].Outcome != goingplan.ReviewPassed {
			continue
		}
		reason, err := a.s.autoReviewHolds(ctx, tx, row, login)
		if err != nil {
			return nil, err
		}
		if reason != "" {
			reviews[i] = reviewWaits(reason)
		}
	}
	goingNeedsPass(*current, reviews)
	next := *current
	next.Rows = append([]goingplan.Row(nil), current.Rows...)
	passed := false
	for i := range next.Rows {
		review := reviews[i]
		next.Rows[i].Review = &review
		if review.Outcome == goingplan.ReviewPassed {
			next.Rows[i].State, passed = goingRowApproved, true
		}
	}
	if passed {
		next.State = goingRowApproved
	}
	next.Version, err = goingplan.Version(next)
	if err != nil {
		return nil, err
	}
	if err := goingplan.UpdateReview(ctx, tx, next); err != nil {
		return nil, err
	}
	if passed {
		if _, err := tx.Exec(ctx, `update going_plans set approver_kind = $3, approver_generation = null,
			approver_expires_at = null where run_id = $1::uuid and plan = $2`, request.Run, next.Number, goingApproverAutoReview); err != nil {
			return nil, err
		}
	}
	if err := goingrun.PlanFrame(ctx, tx, request.Run, next.Number, next.State); err != nil {
		return nil, err
	}
	reader, err := a.s.goingPlanReader(ctx, tx, caller.actor)
	if err != nil {
		return nil, err
	}
	if err := reader.release(ctx, &next); err != nil {
		return nil, err
	}
	if err := goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken); err != nil {
		return nil, err
	}
	return &next, tx.Commit(ctx)
}

const (
	goingApproverAutoReview = "auto_review"
	goingRowApproved        = "approved"
)

// autoReviewWaitsAgain puts a row Auto-review passed back to waiting, with every row still
// approved, where its claim or its delivery changed before its write, and parks the run.
func (a *AgentListener) autoReviewWaitsAgain(ctx context.Context, req agentwire.CallRequest, plan goingplan.Plan, index int, reason string) *agentwire.Error {
	tx, err := a.s.begin(ctx)
	if err != nil {
		return goingWorkerError(agentwire.CallCall, req.Run, err)
	}
	defer tx.Rollback(ctx)
	if err := goingrun.LockLease(ctx, tx, req.Run, req.LeaseToken); err != nil {
		return goingWorkerError(agentwire.CallCall, req.Run, err)
	}
	if _, refusal := a.authorizeCallOn(ctx, tx, req, true); refusal != nil {
		return refusal
	}
	plan.State = agentwire.StateWaiting
	plan.Rows = append([]goingplan.Row(nil), plan.Rows...)
	for i := range plan.Rows {
		if plan.Rows[i].State == goingRowApproved {
			plan.Rows[i].State = agentwire.StateWaiting
		}
	}
	waits := reviewWaits(reason)
	plan.Rows[index].Review = &waits
	plan.Version, err = goingplan.Version(plan)
	if err == nil {
		err = goingplan.UpdateReview(ctx, tx, plan)
	}
	if err == nil {
		err = goingrun.PlanFrame(ctx, tx, req.Run, plan.Number, plan.State)
	}
	if err == nil {
		err = goingrun.ResumePlan(ctx, tx, req.Run, agentwire.StateWaiting)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return goingWorkerError(agentwire.CallCall, req.Run, err)
	}
	return goingAgentRefusal(agentwire.CodeRowWaits, "an agent session now holds the change's item or would be told of it; review the plan")
}

func errAutoReviewWaits() error {
	return errorf(apicode.GoingPlanChanged, "an agent session now holds the change's item or would be told of it")
}
