package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type goingPostArguments map[string]any

func (a goingPostArguments) text(name string) string {
	value, _ := a[name].(string)
	return value
}

// texts reads a list of words, as the sessions of a broadcast are given.
func (a goingPostArguments) texts(name string) []string {
	listed, _ := a[name].([]any)
	words := make([]string, 0, len(listed))
	for _, one := range listed {
		if word, ok := one.(string); ok {
			words = append(words, strings.TrimSpace(word))
		}
	}
	return words
}

func (a goingPostArguments) only(names ...string) error {
	for name := range a {
		if !slices.Contains(names, name) {
			return goingplan.Refusal{Reason: fmt.Sprintf("the command bar does not send %q with this change yet", name)}
		}
	}
	return nil
}

func (b *planBackend) words(ctx context.Context, tool string, raw map[string]any) (goingplan.Words, error) {
	args := goingPostArguments(raw)
	switch tool {
	case "dispatch_comment":
		if err := args.only("issue", "body"); err != nil {
			return goingplan.Words{}, err
		}
		if args.text("issue") == "" {
			return goingplan.Words{}, goingplan.Refusal{Reason: "a comment names its issue"}
		}
		issue, err := b.issue(ctx, args.text("issue"))
		if err != nil {
			return goingplan.Words{}, err
		}
		body := args.text("body")
		if err := itemblocks.Check("body", body); err != nil {
			return goingplan.Words{}, goingplan.Refusal{Reason: err.Error()}
		}
		if strings.TrimSpace(body) == "" {
			return goingplan.Words{}, goingplan.Refusal{Reason: "the comment has no words"}
		}
		after := map[string]any{"body": body}
		reaches, err := b.commentReaches(ctx, issue.Key, body)
		if err != nil {
			return goingplan.Words{}, err
		}
		if len(reaches) != 0 {
			after["reaches"] = reaches
		}
		if slices.ContainsFunc(reaches, func(reach string) bool { return !strings.HasPrefix(reach, "person:") }) {
			after["delivery"] = "steer"
		}
		return goingplan.Words{Item: issue.Key, Issue: issue.Key, Fields: []string{"comment"}, After: after,
			Call: goingplan.Call{Method: http.MethodPost, Path: "/api/v2/issues/" + url.PathEscape(issue.Key) + "/comments",
				Body: goingValue(map[string]string{"body": body})}}, nil
	case "dispatch_send_to_agent":
		if err := args.only("session", "sessions", "issue", "delivery", "body"); err != nil {
			return goingplan.Words{}, err
		}
		session, body, mode := strings.TrimSpace(args.text("session")), args.text("body"), args.text("delivery")
		if args.text("issue") == "" && b.viewer.Restricted {
			return goingplan.Words{}, goingplan.Refusal{Reason: "a restricted member sends a message to an agent only on an issue"}
		}
		if err := itemblocks.Check("body", body); err != nil {
			return goingplan.Words{}, goingplan.Refusal{Reason: err.Error()}
		}
		if strings.TrimSpace(body) == "" {
			return goingplan.Words{}, goingplan.Refusal{Reason: "the message has no words"}
		}
		if sessions := args.texts("sessions"); len(sessions) != 0 {
			if session != "" {
				return goingplan.Words{}, goingplan.Refusal{Reason: "a message names one agent in session or several in sessions, not both"}
			}
			return b.broadcastWords(ctx, sessions, args.text("issue"), mode, body)
		}
		if session == "" {
			return goingplan.Words{}, goingplan.Refusal{Reason: "a message names the agent it goes to"}
		}
		// The issue is read before the agent is named: a row on an issue the person may not see is
		// refused for the issue, and no name of an agent is worked out for it.
		if args.text("issue") == "" {
			names, err := b.sessionNames(ctx, []string{session}, "")
			if err != nil {
				return goingplan.Words{}, err
			}
			return goingplan.Words{Item: session, Fields: []string{"message"},
				After: map[string]string{"to": names[session], "session": session, "delivery": mode, "body": body},
				Call: goingplan.Call{Method: http.MethodPost, Path: "/api/v2/agents/" + url.PathEscape(session) + "/messages",
					Body: goingValue(map[string]string{"body": body, "delivery": mode})}}, nil
		}
		issue, err := b.issue(ctx, args.text("issue"))
		if err != nil {
			return goingplan.Words{}, err
		}
		names, err := b.sessionNames(ctx, []string{session}, issue.Key)
		if err != nil {
			return goingplan.Words{}, err
		}
		shown := map[string]string{"to": names[session], "session": session, "delivery": mode, "body": body}
		return goingplan.Words{Item: issue.Key, Issue: issue.Key, Fields: []string{"message"}, After: shown,
			Call: goingplan.Call{Method: http.MethodPost, Path: "/api/v2/issues/" + url.PathEscape(issue.Key) + "/messages",
				Body: goingValue(map[string]string{"body": body, "target": "session:" + session, "delivery": mode})}}, nil
	default:
		return goingplan.Words{}, goingplan.Refusal{Reason: "the command bar cannot write this change"}
	}
}

// broadcastWords plans one row for the same words to several agents at once. Dispatch sends a copy
// to each of them and keeps the send in the deployment's list of broadcasts. A message on an issue
// is never a broadcast: it is posted on its issue, where its replies stay with it.
func (b *planBackend) broadcastWords(ctx context.Context, sessions []string, issue, mode, body string) (goingplan.Words, error) {
	if issue != "" {
		return goingplan.Words{}, goingplan.Refusal{Reason: "a message on an issue goes to one agent, since it is posted on that issue"}
	}
	if len(sessions) < 2 {
		return goingplan.Words{}, goingplan.Refusal{Reason: "a message to several agents at once names two of them or more"}
	}
	if len(sessions) != len(slices.Compact(slices.Sorted(slices.Values(sessions)))) {
		return goingplan.Words{}, goingplan.Refusal{Reason: "a message to several agents at once names each of them once"}
	}
	names, err := b.sessionNames(ctx, sessions, "")
	if err != nil {
		return goingplan.Words{}, err
	}
	named := make([]string, 0, len(sessions))
	for _, session := range sessions {
		named = append(named, names[session])
	}
	return goingplan.Words{Item: goingBroadcastItem, Fields: []string{"message"},
		After: map[string]any{"to": strings.Join(named, ", "), "sessions": sessions, "delivery": mode, "body": body},
		Call: goingplan.Call{Method: http.MethodPost, Path: "/api/v2/broadcasts",
			Body: goingValue(map[string]any{"body": body, "delivery": mode, "session_ids": sessions})}}, nil
}

// goingBroadcastItem is the item of a row that sends to several agents at once: the send belongs to
// the deployment's list of broadcasts, not to one agent or one issue.
const goingBroadcastItem = "broadcast"

// commentReaches names whom a comment's dispatch links send it to, as the comment route reads
// them: the agents and roles, each session by its title where the person may see it, then the
// people it mentions whom the route will tell.
func (b *planBackend) commentReaches(ctx context.Context, issue, body string) ([]string, error) {
	var parties commentParties
	if unroutable, found := readBodyParties(&parties, map[string]struct{}{}, pmdoc.ReadBodyReferences(body, b.server.deps.Origins)); found {
		return nil, goingplan.Refusal{Reason: "the comment links to " + unroutable + ", which no agent or role receives"}
	}
	if len(parties.targets) > maxCommentMentions {
		return nil, goingplan.Refusal{Reason: fmt.Sprintf("a comment reaches at most %d agents and roles", maxCommentMentions)}
	}
	var sessions []string
	for _, target := range parties.targets {
		if id, session := strings.CutPrefix(target, "session:"); session {
			sessions = append(sessions, id)
		}
	}
	names, err := b.sessionNames(ctx, sessions, "")
	if err != nil {
		return nil, err
	}
	reaches := make([]string, 0, len(parties.targets)+len(parties.people))
	for _, target := range parties.targets {
		if id, session := strings.CutPrefix(target, "session:"); session && names[id] != id {
			target = names[id] + " (" + target + ")"
		}
		reaches = append(reaches, target)
	}
	told, err := b.peopleTold(ctx, issue, parties.people)
	if err != nil {
		return nil, err
	}
	for _, login := range told {
		reaches = append(reaches, "person:"+login)
	}
	return reaches, nil
}

// peopleTold keeps, in the order the comment names them, the people its mentions will reach: a
// person Dispatch knows, who is not the writer, and, for a restricted member, one the member may
// name in the issue's project. The comment route skips the others, so the row does not name them.
func (b *planBackend) peopleTold(ctx context.Context, issue string, logins []string) ([]string, error) {
	if len(logins) == 0 {
		return nil, nil
	}
	// The comment route tells a mentioned person only when that person sees the issue's project,
	// so the row names the same people it will reach and no others.
	read, err := b.issue(ctx, issue)
	if err != nil {
		return nil, err
	}
	rows, err := b.q.Query(ctx, `select person.email from people person
		join projects project on project.key = $3::text
		where person.email = any($1::text[]) and person.email <> $2
		  and `+accessrule.PersonSeesProjectSQL("person.email", "person.member_kind", "project"),
		logins, model.CanonicalLogin(b.writer.actor.ID), read.Project)
	if err != nil {
		return nil, fmt.Errorf("read which mentioned people are known: %w", err)
	}
	known, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which mentioned people are known: %w", err)
	}
	if b.viewer.Restricted {
		if known, err = projectNamedPeople(ctx, b.q, b.viewer, read.Project, known); err != nil {
			return nil, err
		}
	}
	slices.Sort(known)
	return slices.DeleteFunc(slices.Clone(logins), func(login string) bool {
		_, told := slices.BinarySearch(known, login)
		return !told
	}), nil
}

// sessionNames names sessions on a row as the person sees them. A session the person may see, by
// the rule of the agent list, takes the title the listener last gave the agent list, else the title
// Dispatch stored; any other session, and one with no title, is its bare id. When another session
// the person sees has the same title, the name adds what tells them apart: the role, else being on
// the row's issue, else the id. Every read goes through b.q, since a review names the rows again
// inside its transaction, and it never waits for the listener: a plan refreshes the listener's
// answer before it opens its transaction (freshenRouteRoster), so a review of the same plan reads
// the stored answer that the plan showed.
func (b *planBackend) sessionNames(ctx context.Context, ids []string, issue string) (map[string]string, error) {
	names := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return names, nil
	}
	listed, err := b.server.listedSessions(ctx, b.q)
	if err != nil {
		return nil, err
	}
	all := slices.Clone(ids)
	for id := range listed {
		if !slices.Contains(all, id) {
			all = append(all, id)
		}
	}
	visibility, err := b.server.agentRosterVisibilityOf(ctx, b.q, b.viewer, all, false)
	if err != nil {
		return nil, err
	}
	stored, err := delivery.ResolveSessionTitles(ctx, b.q, ids)
	if err != nil {
		return nil, err
	}
	var onIssue map[string]bool
	for _, id := range ids {
		title := strings.TrimSpace(cmp.Or(listed[id].Title, stored[id]))
		if !visibility.seen[id] || title == "" {
			names[id] = id
			continue
		}
		var alike []envoy.Session
		for other, session := range listed {
			if other != id && visibility.seen[other] && strings.EqualFold(strings.TrimSpace(session.Title), title) {
				alike = append(alike, session)
			}
		}
		roles := strings.Join(listed[id].Roles, ", ")
		switch {
		case len(alike) == 0:
			names[id] = title
		case roles != "" && !slices.ContainsFunc(alike, func(other envoy.Session) bool { return strings.Join(other.Roles, ", ") == roles }):
			names[id] = title + " (" + roles + ")"
		default:
			if onIssue == nil && issue != "" {
				if onIssue, err = sessionsOnIssue(ctx, b.q, issue); err != nil {
					return nil, err
				}
			}
			if onIssue[id] && !slices.ContainsFunc(alike, func(other envoy.Session) bool { return onIssue[other.SessionID] }) {
				names[id] = title + " (on " + issue + ")"
			} else {
				names[id] = title + " (" + id + ")"
			}
		}
	}
	return names, nil
}

// sessionsOnIssue names the agent sessions that work on an issue, as its collaborators list them,
// leaving out a role holder another session replaced.
func sessionsOnIssue(ctx context.Context, q queryer, issue string) (map[string]bool, error) {
	_, sessions, held, err := tallyIssueCollaborators(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	agents := chooseCollaboratorAgents(sessions, roleHolderAgentsOf(issue, held))
	on := make(map[string]bool, len(agents))
	for _, agent := range agents {
		if agent.Legion == nil || agent.Legion.ReplacedBy == nil {
			on[agent.SessionID] = true
		}
	}
	return on, nil
}

// listedSessions gives the sessions of the listener's last answer that Dispatch stored, read
// through q without asking the listener. A process that keeps no answer asks the listener.
func (s *server) listedSessions(ctx context.Context, q queryer) (map[string]envoy.Session, error) {
	listed := map[string]envoy.Session{}
	var sessions []envoy.Session
	switch {
	case s.deps.Envoy == nil:
	case s.deps.ListenerRosterUncached:
		sessions = s.listRouteRoster(ctx).sessions
	default:
		var answered bool
		var stored []byte
		err := q.QueryRow(ctx, `select answered, sessions from route_roster`).Scan(&answered, &stored)
		if errors.Is(err, pgx.ErrNoRows) {
			return listed, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read the stored listener answer: %w", err)
		}
		if answered && stored != nil {
			if err := json.Unmarshal(stored, &sessions); err != nil {
				return nil, fmt.Errorf("read the stored listener answer: %w", err)
			}
		}
	}
	for _, session := range sessions {
		listed[session.SessionID] = session
	}
	return listed, nil
}

func goingPost(class goingtools.WriteClass) bool {
	return class == goingtools.Text || class == goingtools.Send
}

func goingPostUndo(effect *goingplan.Effect, line *goingplan.UndoLine) (goingplan.Call, bool) {
	switch effect.Kind {
	case "comment":
		field := undoneGoingField("comment")
		if len(effect.Delivered) != 0 {
			field.Message = "deleted; whether " + listedTargets(effect.Delivered) + " had it cannot be known"
		}
		line.Fields = append(line.Fields, field)
		return goingplan.Call{Method: http.MethodDelete, Path: "/api/v2/comments/" + url.PathEscape(effect.Comment)}, true
	default:
		return goingplan.Call{}, false
	}
}

// deliveredWords says what an Undo's delete of a comment did to each target the comment named,
// from the comment's delivery attempts as the delete read them under the comment's lock: a target
// the listener took (sent or queued) had already been sent it, one still pending and never tried
// is stopped by the delete, one whose attempts failed never got it, and of one with no attempt it
// cannot be known. Of a pending attempt that Dispatch had tried, in tried, and of a failure whose
// reason leaves the arrival open, it cannot be known either: the send is on its way, and between
// retries an attempt stays pending for as long as model.IntentMaxRetryAge. It also gives the
// targets that had been sent it.
func deliveredWords(named []string, attempts []model.CommentDelivery, tried map[string]bool) (string, []string) {
	targets := slices.Clone(named)
	state, attempt := map[string]string{}, map[string]int{}
	for _, one := range attempts {
		if !slices.Contains(targets, one.Target) {
			targets = append(targets, one.Target)
		}
		held := one.State
		switch {
		case held == model.DeliveryStatePending && tried[one.Target]:
			held = "unknown"
		case held == model.DeliveryStateFailed && one.Error != nil && deliveryMayHaveArrived(*one.Error):
			held = "unknown"
		}
		switch {
		case state[one.Target] == "took":
		case one.State == model.DeliveryStateSent || one.State == model.DeliveryStateQueued:
			state[one.Target] = "took"
		case held == "unknown" && state[one.Target] == "unknown":
		case one.Attempt >= attempt[one.Target]:
			state[one.Target], attempt[one.Target] = held, one.Attempt
		}
	}
	var reached, stopped, never, unknown []string
	for _, target := range targets {
		switch state[target] {
		case "took":
			reached = append(reached, target)
		case model.DeliveryStatePending:
			stopped = append(stopped, target)
		case model.DeliveryStateFailed:
			never = append(never, target)
		default:
			unknown = append(unknown, target)
		}
	}
	var parts []string
	if len(reached) != 0 {
		parts = append(parts, listedTargets(reached)+" had already been sent it")
	}
	if len(stopped) != 0 {
		parts = append(parts, "it was deleted before it reached "+listedTargets(stopped))
	}
	if len(never) != 0 {
		parts = append(parts, listedTargets(never)+" never got it")
	}
	if len(unknown) != 0 {
		parts = append(parts, "whether "+listedTargets(unknown)+" had it cannot be known")
	}
	if len(parts) == 0 {
		return "reversed", nil
	}
	return "deleted; " + strings.Join(parts, "; "), reached
}

// deliveryMayHaveArrived says that the stored reason of a failed attempt leaves open that the
// message reached its session: the listener's own causes that say so
// (rolesend.PossiblyDeliveredCauses), a retry in another mode that replaced a try already sent
// (model.MessageSupersededByModeChange), and an intent the relay could not settle within its
// retry age. All of them end in those words, which are a stored format.
func deliveryMayHaveArrived(reason string) bool {
	return strings.Contains(reason, "may already have been delivered")
}

func listedTargets(targets []string) string {
	if last := len(targets) - 1; last > 0 {
		return strings.Join(targets[:last], ", ") + " and " + targets[last]
	}
	return strings.Join(targets, "")
}

func (m *goingRouteMutation) keepMessage(ctx context.Context, tx pgx.Tx, issue, target *string, id string) error {
	if m.post != "dispatch_send_to_agent" || target == nil || *target != m.target ||
		issue != nil && m.item != *issue || issue == nil && "session:"+m.item != m.target {
		return errGoingMutation
	}
	m.answerBody = goingValue(map[string]string{"id": id})
	return m.keep(ctx, tx, nil, http.StatusCreated)
}

// keepBroadcast records the outcome of a row that sent the same words to several agents at once.
// The row named those agents and no single one, so the broadcast's recipients must be exactly them.
func (m *goingRouteMutation) keepBroadcast(ctx context.Context, tx pgx.Tx, id string, sent []string) error {
	if m.post != "dispatch_send_to_agent" || m.item != goingBroadcastItem || m.target != "" ||
		!slices.Equal(sent, m.targets) {
		return errGoingMutation
	}
	m.answerBody = goingValue(map[string]string{"id": id})
	return m.keep(ctx, tx, nil, http.StatusCreated)
}

// deletePost checks, under the comment's lock, that an Undo deletes the comment its row posted
// and that no one edited it since, which keeps it.
func (m *goingRouteMutation) deletePost(ctx context.Context, tx pgx.Tx, comment model.Comment) (func(context.Context, pgx.Tx) error, error) {
	if m == nil {
		return nil, nil
	}
	if m.deletes == "" || m.deletes != comment.ID {
		return nil, errGoingMutation
	}
	if comment.EditedAt != nil {
		return nil, errorf(apicode.IssueChanged, "the comment was edited after the run")
	}
	if err := m.prepareIssueWrite(ctx, tx); err != nil {
		return nil, err
	}
	return func(ctx context.Context, tx pgx.Tx) error { return m.keep(ctx, tx, nil, http.StatusOK) }, nil
}
