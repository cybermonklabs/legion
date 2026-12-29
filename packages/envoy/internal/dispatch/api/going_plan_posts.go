package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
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
		return goingplan.Words{Item: issue.Key, Issue: issue.Key, Fields: []string{"comment"}, After: map[string]string{"body": body},
			Call: goingplan.Call{Method: http.MethodPost, Path: "/api/v2/issues/" + url.PathEscape(issue.Key) + "/comments",
				Body: goingValue(map[string]string{"body": body})}}, nil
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
	case "dispatch_artifact":
		return b.newDocumentWords(ctx, args)
	default:
		return goingplan.Words{}, goingplan.Refusal{Reason: "the command bar cannot write this change"}
	}
}

func goingPost(class goingtools.WriteClass) bool {
	return class == goingtools.Text || class == goingtools.Send
}

func goingPostUndo(effect *goingplan.Effect, line *goingplan.UndoLine) (goingplan.Call, bool) {
	switch effect.Kind {
	case "comment":
		line.Fields = append(line.Fields, undoneGoingField("comment"))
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
