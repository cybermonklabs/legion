package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type goingPostArguments map[string]any

func (a goingPostArguments) text(name string) string {
	value, _ := a[name].(string)
	return value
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
		return b.comment(ctx, args)
	case "dispatch_send_to_agent":
		if err := args.only("session", "issue", "delivery", "body"); err != nil {
			return goingplan.Words{}, err
		}
		session, body, mode := strings.TrimSpace(args.text("session")), args.text("body"), args.text("delivery")
		titles, err := delivery.ResolveSessionTitles(ctx, b.q, []string{session})
		if err != nil {
			return goingplan.Words{}, err
		}
		to := titles[session]
		if to == "" {
			to = session
		}
		shown := map[string]string{"to": to, "session": session, "delivery": mode, "body": body}
		if args.text("issue") == "" {
			return goingplan.Words{Item: session, Fields: []string{"message"}, After: shown,
				Call: goingplan.Call{Method: http.MethodPost, Path: "/api/v2/agents/" + url.PathEscape(session) + "/messages",
					Body: goingValue(map[string]string{"body": body, "delivery": mode})}}, nil
		}
		issue, err := b.issue(ctx, args.text("issue"))
		if err != nil {
			return goingplan.Words{}, err
		}
		return goingplan.Words{Item: issue.Key, Issue: issue.Key, Fields: []string{"message"}, After: shown,
			Call: goingplan.Call{Method: http.MethodPost, Path: "/api/v2/issues/" + url.PathEscape(issue.Key) + "/messages",
				Body: goingValue(map[string]string{"body": body, "target": "session:" + session, "delivery": mode})}}, nil
	case "dispatch_ask":
		return b.question(ctx, args, raw)
	case "dispatch_answer", "dispatch_resolve_ask":
		return b.askState(ctx, tool, args, raw)
	case "dispatch_resolve_comment":
		if err := args.only("comment"); err != nil {
			return goingplan.Words{}, err
		}
		comment, issue, err := b.issueComment(ctx, args.text("comment"))
		if err != nil {
			return goingplan.Words{}, err
		}
		switch {
		case comment.ReplyTo != nil || comment.AskID != nil:
			return goingplan.Words{}, goingplan.Refusal{Reason: "only the first comment of a thread is resolved"}
		case comment.Suggestion != nil:
			return goingplan.Words{}, goingplan.Refusal{Reason: "a suggestion is accepted or rejected, not resolved"}
		case comment.Resolved:
			return goingplan.Words{}, goingplan.Refusal{Reason: "the comment is already resolved"}
		}
		return goingplan.Words{Item: issue.Key, Issue: issue.Key, Fields: []string{"resolved"},
			Before: map[string]string{"comment": comment.ID, "by": b.postAuthor(ctx, comment.Author), "says": goingExcerpt(comment.Body), "state": "open"},
			After:  map[string]string{"state": "resolved"},
			Call: goingplan.Call{Method: http.MethodPut, Path: "/api/v2/comments/" + url.PathEscape(comment.ID) + "/state",
				Body: json.RawMessage(`{"state":"resolved"}`)}}, nil
	default:
		return goingplan.Words{}, goingplan.Refusal{Reason: "the command bar cannot write this change"}
	}
}

func (b *planBackend) target(ctx context.Context, tool string, raw map[string]any) (string, string, error) {
	args := goingPostArguments(raw)
	switch tool {
	case "dispatch_send_to_agent":
		if args.text("issue") == "" {
			return strings.TrimSpace(args.text("session")), "", nil
		}
		fallthrough
	case "dispatch_comment", "dispatch_ask":
		issue, err := b.issue(ctx, args.text("issue"))
		return issue.Key, issue.Key, err
	case "dispatch_answer", "dispatch_resolve_ask":
		_, issue, err := b.issueAsk(ctx, args.text("ask"))
		return issue.Key, issue.Key, err
	case "dispatch_resolve_comment":
		_, issue, err := b.issueComment(ctx, args.text("comment"))
		return issue.Key, issue.Key, err
	default:
		return "", "", goingplan.Refusal{Reason: "the command bar cannot write this change"}
	}
}

const goingExcerptRunes = 300

func goingExcerpt(words string) string {
	if runes := []rune(words); len(runes) > goingExcerptRunes {
		return string(runes[:goingExcerptRunes]) + "…"
	}
	return words
}

func (b *planBackend) comment(ctx context.Context, args goingPostArguments) (goingplan.Words, error) {
	if err := args.only("issue", "body", "reply_to", "reply_to_ask"); err != nil {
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
	words := goingplan.Words{Item: issue.Key, Issue: issue.Key, Fields: []string{"comment"}, After: map[string]string{"body": body}}
	call := map[string]string{"body": body}
	switch comment, ask := args.text("reply_to"), args.text("reply_to_ask"); {
	case comment != "" && ask != "":
		return goingplan.Words{}, goingplan.Refusal{Reason: "a reply goes to one comment or one ask"}
	case comment != "":
		root, on, err := b.issueComment(ctx, comment)
		if err != nil {
			return goingplan.Words{}, err
		}
		if on.Key != issue.Key {
			return goingplan.Words{}, goingplan.Refusal{Reason: "the comment is not on " + issue.Key}
		}
		words.Fields, call["reply_to"] = []string{"reply"}, root.ID
		words.Before = map[string]string{"comment": root.ID, "by": b.postAuthor(ctx, root.Author), "says": goingExcerpt(root.Body)}
	case ask != "":
		asked, on, err := b.issueAsk(ctx, ask)
		if err != nil {
			return goingplan.Words{}, err
		}
		if on.Key != issue.Key {
			return goingplan.Words{}, goingplan.Refusal{Reason: "the ask is not on " + issue.Key}
		}
		words.Fields, call["ask_id"] = []string{"reply"}, asked.ID
		words.Before = map[string]string{"ask": asked.ID, "by": b.postAuthor(ctx, asked.Author), "says": goingExcerpt(asked.Question)}
	}
	words.Call = goingplan.Call{Method: http.MethodPost, Path: "/api/v2/issues/" + url.PathEscape(issue.Key) + "/comments", Body: goingValue(call)}
	return words, nil
}

func (b *planBackend) question(ctx context.Context, args goingPostArguments, raw map[string]any) (goingplan.Words, error) {
	if err := args.only("issue", "question", "asked_of", "options"); err != nil {
		return goingplan.Words{}, err
	}
	issue, err := b.issue(ctx, args.text("issue"))
	if err != nil {
		return goingplan.Words{}, err
	}
	if issue.ClosedAt != nil {
		return goingplan.Words{}, goingplan.Refusal{Reason: "a closed issue takes no new question"}
	}
	question := strings.TrimSpace(args.text("question"))
	if question == "" {
		return goingplan.Words{}, goingplan.Refusal{Reason: "a question needs its words"}
	}
	body := map[string]any{"question": question}
	shown := map[string]any{"question": question}
	if to := strings.TrimSpace(args.text("asked_of")); to != "" {
		body["asked_of"], shown["to"] = to, to
	}
	if listed, given := raw["options"]; given {
		items, ok := listed.([]any)
		if !ok {
			return goingplan.Words{}, goingplan.Refusal{Reason: "a question's options are a list"}
		}
		options := make([]map[string]string, 0, len(items))
		labels := make([]string, 0, len(items))
		for _, item := range items {
			option, _ := item.(map[string]any)
			label, _ := option["label"].(string)
			if strings.TrimSpace(label) == "" || len(option) != 1 {
				return goingplan.Words{}, goingplan.Refusal{Reason: "each option of a question is a label"}
			}
			options, labels = append(options, map[string]string{"label": label}), append(labels, label)
		}
		body["options"], shown["options"] = options, labels
	}
	return goingplan.Words{Item: issue.Key, Issue: issue.Key, Fields: []string{"ask"}, After: shown,
		Call: goingplan.Call{Method: http.MethodPost, Path: "/api/v2/issues/" + url.PathEscape(issue.Key) + "/asks", Body: goingValue(body)}}, nil
}

func (b *planBackend) askState(ctx context.Context, tool string, args goingPostArguments, raw map[string]any) (goingplan.Words, error) {
	allowed := []string{"ask", "kind", "reason"}
	if tool == "dispatch_answer" {
		allowed = []string{"ask", "options", "text", "edited_at"}
	}
	if err := args.only(allowed...); err != nil {
		return goingplan.Words{}, err
	}
	ask, issue, err := b.issueAsk(ctx, args.text("ask"))
	if err != nil {
		return goingplan.Words{}, err
	}
	if ask.State != "open" {
		return goingplan.Words{}, goingplan.Refusal{Reason: "the ask is already " + ask.State}
	}
	if ask.Kind != "question" {
		return goingplan.Words{}, goingplan.Refusal{Reason: "the command bar answers and closes only questions"}
	}
	var labels []string
	for _, option := range ask.Options {
		labels = append(labels, option.Label)
	}
	before := map[string]any{"ask": ask.ID, "question": ask.Question, "by": b.postAuthor(ctx, ask.Author), "state": ask.State}
	if len(labels) != 0 {
		before["options"] = labels
	}
	path := "/api/v2/asks/" + url.PathEscape(ask.ID) + "/state"
	if tool == "dispatch_resolve_ask" {
		kind, reason := args.text("kind"), strings.TrimSpace(args.text("reason"))
		if kind != "resolved" && kind != "retracted" || reason == "" {
			return goingplan.Words{}, goingplan.Refusal{Reason: "closing an ask needs its kind, resolved or retracted, and a reason"}
		}
		return goingplan.Words{Item: issue.Key, Issue: issue.Key, Fields: []string{"closed"}, Before: before,
			After: map[string]string{"state": kind, "reason": reason},
			Call:  goingplan.Call{Method: http.MethodPut, Path: path, Body: goingValue(map[string]string{"state": kind, "reason": reason})}}, nil
	}
	var selected []string
	if listed, given := raw["options"]; given {
		items, ok := listed.([]any)
		if !ok {
			return goingplan.Words{}, goingplan.Refusal{Reason: "an answer's options are a list"}
		}
		for _, item := range items {
			label, _ := item.(string)
			if !slices.Contains(labels, label) {
				return goingplan.Words{}, goingplan.Refusal{Reason: fmt.Sprintf("%q is not an option of the ask", label)}
			}
			selected = append(selected, label)
		}
	}
	if len(selected) > 1 && !ask.Multiple {
		return goingplan.Words{}, goingplan.Refusal{Reason: "the ask takes one option"}
	}
	text := strings.TrimSpace(args.text("text"))
	if len(selected) == 0 && text == "" {
		return goingplan.Words{}, goingplan.Refusal{Reason: "an answer chooses an option or gives words"}
	}
	edited := "null"
	if ask.EditedAt != nil {
		edited = *ask.EditedAt
	}
	if args.text("edited_at") != edited {
		return goingplan.Words{}, goingplan.Refusal{Reason: "the ask was edited after the plan read it"}
	}
	body := map[string]any{"state": "answered", "expected_edited_at": nil}
	if ask.EditedAt != nil {
		body["expected_edited_at"] = *ask.EditedAt
	}
	after := map[string]any{"state": "answered"}
	if len(selected) != 0 {
		body["selected"], after["selected"] = selected, selected
	}
	if text != "" {
		body["text"], after["text"] = text, text
	}
	return goingplan.Words{Item: issue.Key, Issue: issue.Key, Fields: []string{"answer"}, Before: before, After: after,
		Call: goingplan.Call{Method: http.MethodPut, Path: path, Body: goingValue(body)}}, nil
}

func (b *planBackend) issueAsk(ctx context.Context, ref string) (model.Ask, model.Issue, error) {
	found, err := b.ask(ctx, ref)
	if err != nil {
		return model.Ask{}, model.Issue{}, err
	}
	if found.IssueKey == nil {
		return model.Ask{}, model.Issue{}, goingplan.Refusal{Reason: "the command bar reaches only asks on issues"}
	}
	issue, err := b.issue(ctx, *found.IssueKey)
	if err != nil {
		return model.Ask{}, model.Issue{}, err
	}
	ask, err := b.server.loadAsk(ctx, b.q, found.ID)
	return ask, issue, err
}

func (b *planBackend) issueComment(ctx context.Context, ref string) (model.Comment, model.Issue, error) {
	id, whole := postgresUUID(ref)
	if !whole {
		return model.Comment{}, model.Issue{}, planTargetRefusal()
	}
	comment, err := b.server.loadComment(ctx, b.q, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Comment{}, model.Issue{}, planTargetRefusal()
	}
	if err != nil {
		return model.Comment{}, model.Issue{}, err
	}
	if comment.IssueKey == nil || comment.DeletedAt != nil {
		return model.Comment{}, model.Issue{}, planTargetRefusal()
	}
	issue, err := b.issue(ctx, *comment.IssueKey)
	return comment, issue, err
}

func (b *planBackend) postAuthor(ctx context.Context, author model.Actor) string {
	if author.Kind != "session" {
		return author.ID
	}
	titles, err := delivery.ResolveSessionTitles(ctx, b.q, []string{author.ID})
	if err != nil || titles[author.ID] == "" {
		return author.ID
	}
	return titles[author.ID]
}

func goingPost(class goingtools.WriteClass) bool {
	return class == goingtools.Text || class == goingtools.Send
}

const goingRetraction = "Withdrawn with Undo in the command bar."

func goingPostUndo(effect *goingplan.Effect, line *goingplan.UndoLine) (goingplan.Call, bool) {
	switch effect.Kind {
	case "comment":
		line.Fields = append(line.Fields, undoneGoingField(effect.Fields[0]))
		return goingplan.Call{Method: http.MethodDelete, Path: "/api/v2/comments/" + url.PathEscape(effect.Comment)}, true
	case "ask":
		line.Fields = append(line.Fields, undoneGoingField("ask"))
		return goingplan.Call{Method: http.MethodPut, Path: "/api/v2/asks/" + url.PathEscape(effect.Ask) + "/state",
			Body: goingValue(map[string]string{"state": "retracted", "reason": goingRetraction})}, true
	case "resolve":
		line.Fields = append(line.Fields, undoneGoingField("resolved"))
		return goingplan.Call{Method: http.MethodPut, Path: "/api/v2/comments/" + url.PathEscape(effect.Comment) + "/state",
			Body: json.RawMessage(`{"state":"open"}`)}, true
	default:
		return goingplan.Call{}, false
	}
}

// goingAskLanding keeps a bar row's landing in the transaction of the ask write it made: the ask
// the row opened on its issue for the person it named, the ask it answered or closed, or the ask
// an Undo withdraws.
func (s *server) goingAskLanding(m *goingRouteMutation, readBack askReadBack, opened bool) askReadBack {
	if m == nil {
		return readBack
	}
	return func(ctx context.Context, q queryer, id string) error {
		if err := readBack.read(ctx, q, id); err != nil {
			return err
		}
		tx, ok := q.(pgx.Tx)
		if !ok {
			return errGoingMutation
		}
		ask, err := s.loadAsk(ctx, tx, id)
		if err != nil {
			return err
		}
		if ask.IssueKey == nil || *ask.IssueKey != m.item {
			return errGoingMutation
		}
		switch {
		case opened && m.post == "dispatch_ask":
			if m.target != "" && (ask.AskedOf == nil || "person:"+model.CanonicalLogin(*ask.AskedOf) != m.target) {
				return errGoingMutation
			}
			m.answerBody = goingValue(map[string]string{"id": ask.ID})
			return m.keep(ctx, tx, &goingplan.Effect{Kind: "ask", Item: *ask.IssueKey, Ask: ask.ID, Fields: []string{"ask"}}, http.StatusCreated)
		case opened:
			return errGoingMutation
		case m.retracts != "":
			if m.retracts != ask.ID || ask.Resolution == nil || ask.Resolution.Kind != "retracted" {
				return errGoingMutation
			}
			if err := m.prepareIssueWrite(ctx, tx); err != nil {
				return err
			}
			return m.keep(ctx, tx, nil, http.StatusOK)
		case m.target != "ask:"+ask.ID:
			return errGoingMutation
		case m.post == "dispatch_answer" && ask.State == "answered", m.post == "dispatch_resolve_ask" && ask.State == "resolved":
			return m.keep(ctx, tx, nil, http.StatusOK)
		}
		return errGoingMutation
	}
}

// commentState checks that a bar row resolves the comment it named, or that an Undo reopens the
// comment its row resolved, and returns what keeps the landing with the write.
func (m *goingRouteMutation) commentState(ctx context.Context, tx pgx.Tx, comment model.Comment, state string) (func(context.Context, pgx.Tx) error, error) {
	if m == nil {
		return nil, nil
	}
	if comment.IssueKey == nil || *comment.IssueKey != m.item || comment.DeletedAt != nil {
		return nil, errGoingMutation
	}
	switch {
	case state == "open" && m.reopens == comment.ID:
		if err := m.prepareIssueWrite(ctx, tx); err != nil {
			return nil, err
		}
		return func(ctx context.Context, tx pgx.Tx) error { return m.keep(ctx, tx, nil, http.StatusOK) }, nil
	case state == "resolved" && m.post == "dispatch_resolve_comment" && m.target == "comment:"+comment.ID && !comment.Resolved &&
		comment.Suggestion == nil && comment.ReplyTo == nil && comment.AskID == nil:
		return func(ctx context.Context, tx pgx.Tx) error {
			return m.keep(ctx, tx, &goingplan.Effect{Kind: "resolve", Item: m.item, Comment: comment.ID, Fields: []string{"resolved"}}, http.StatusOK)
		}, nil
	}
	return nil, errGoingMutation
}

func (m *goingRouteMutation) keepMessage(ctx context.Context, tx pgx.Tx, issue, target *string, id string) error {
	if m.post != "dispatch_send_to_agent" || target == nil || *target != m.target ||
		issue != nil && m.item != *issue || issue == nil && "session:"+m.item != m.target {
		return errGoingMutation
	}
	m.answerBody = goingValue(map[string]string{"id": id})
	return m.keep(ctx, tx, nil, http.StatusCreated)
}

func (m *goingRouteMutation) deletePost(ctx context.Context, tx pgx.Tx, id string) (func(context.Context, pgx.Tx) error, error) {
	if m == nil {
		return nil, nil
	}
	if m.deletes == "" || m.deletes != id {
		return nil, errGoingMutation
	}
	if err := m.prepareIssueWrite(ctx, tx); err != nil {
		return nil, err
	}
	return func(ctx context.Context, tx pgx.Tx) error { return m.keep(ctx, tx, nil, http.StatusOK) }, nil
}

func (s *server) prepareGoingRetraction(ctx context.Context, reader *planBackend, effect *goingplan.Effect, line *goingplan.UndoLine, m *goingRouteMutation) (goingplan.Call, *goingRouteMutation, error) {
	issue, err := reader.issue(ctx, effect.Item)
	if err != nil {
		return goingplan.Call{}, nil, err
	}
	m.sequence, m.retracts = &issue.LastSeq, effect.Ask
	ask, err := s.loadAsk(ctx, reader.q, effect.Ask)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		line.Fields = append(line.Fields, goingplan.UndoField{Field: "ask", Message: "the ask no longer exists"})
		return goingplan.Call{}, m, nil
	case err != nil:
		return goingplan.Call{}, nil, err
	case ask.State == "answered":
		line.Fields = append(line.Fields, goingplan.UndoField{Field: "ask", Message: "kept; the ask was answered after the run"})
		return goingplan.Call{}, m, nil
	case ask.State != "open":
		line.Fields = append(line.Fields, goingplan.UndoField{Field: "ask", Message: "the ask was already closed"})
		return goingplan.Call{}, m, nil
	}
	call, _ := goingPostUndo(effect, line)
	return call, m, nil
}
