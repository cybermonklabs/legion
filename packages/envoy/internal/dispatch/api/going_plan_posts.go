package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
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
		after := map[string]any{"body": body}
		reaches, err := b.commentReaches(ctx, body)
		if err != nil {
			return goingplan.Words{}, err
		}
		if len(reaches) != 0 {
			after["reaches"], after["delivery"] = reaches, "steer"
		}
		return goingplan.Words{Item: issue.Key, Issue: issue.Key, Fields: []string{"comment"}, After: after,
			Call: goingplan.Call{Method: http.MethodPost, Path: "/api/v2/issues/" + url.PathEscape(issue.Key) + "/comments",
				Body: goingValue(map[string]string{"body": body})}}, nil
	case "dispatch_send_to_agent":
		if err := args.only("session", "issue", "delivery", "body"); err != nil {
			return goingplan.Words{}, err
		}
		session, body, mode := strings.TrimSpace(args.text("session")), args.text("body"), args.text("delivery")
		if args.text("issue") == "" && b.viewer.Restricted {
			return goingplan.Words{}, goingplan.Refusal{Reason: "a restricted member sends a message to an agent only on an issue"}
		}
		if err := itemblocks.Check("body", body); err != nil {
			return goingplan.Words{}, goingplan.Refusal{Reason: err.Error()}
		}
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
	default:
		return goingplan.Words{}, goingplan.Refusal{Reason: "the command bar cannot write this change"}
	}
}

// commentReaches names the agents and roles a comment's dispatch links send it to, as the comment
// route reads them, each session by its title where it has one.
func (b *planBackend) commentReaches(ctx context.Context, body string) ([]string, error) {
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
	titles, err := delivery.ResolveSessionTitles(ctx, b.q, sessions)
	if err != nil {
		return nil, err
	}
	reaches := make([]string, 0, len(parties.targets))
	for _, target := range parties.targets {
		if title := titles[strings.TrimPrefix(target, "session:")]; title != "" {
			target = title + " (" + target + ")"
		}
		reaches = append(reaches, target)
	}
	return reaches, nil
}

func goingPost(class goingtools.WriteClass) bool {
	return class == goingtools.Text || class == goingtools.Send
}

func goingPostUndo(effect *goingplan.Effect, line *goingplan.UndoLine) (goingplan.Call, bool) {
	switch effect.Kind {
	case "comment":
		field := undoneGoingField("comment")
		if len(effect.Delivered) != 0 {
			field.Message = "deleted; " + strings.Join(effect.Delivered, ", ") + " had already been sent it"
		}
		line.Fields = append(line.Fields, field)
		return goingplan.Call{Method: http.MethodDelete, Path: "/api/v2/comments/" + url.PathEscape(effect.Comment)}, true
	default:
		return goingplan.Call{}, false
	}
}

func (m *goingRouteMutation) keepMessage(ctx context.Context, tx pgx.Tx, issue, target *string, id string) error {
	if m.post != "dispatch_send_to_agent" || target == nil || *target != m.target ||
		issue != nil && m.item != *issue || issue == nil && "session:"+m.item != m.target {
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
