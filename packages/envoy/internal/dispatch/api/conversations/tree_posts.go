package conversations

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// TreePosts is the core.TreePosts of the request r, which writes node operations on issue as writer.
func (s *Server) TreePosts(r *http.Request, issue string, writer model.Actor) core.TreePosts {
	return &treePosts{s: s, r: r, issue: issue, writer: writer}
}

type treePosts struct {
	s        *Server
	r        *http.Request
	issue    string
	writer   model.Actor
	appended []*model.Event
}

func (p *treePosts) Appended() []model.Event { return core.AppendedEvents(p.appended...) }

func (p *treePosts) sent(ctx context.Context, tx pgx.Tx, write func(joined context.Context, ledger *docs.Ledger) ([]*model.Event, error)) error {
	joined, ledger := p.s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	appended, err := write(joined, ledger)
	if err == nil {
		err = ledger.Send(ctx)
	}
	if err == nil {
		p.appended = append(p.appended, appended...)
	}
	return err
}

func (p *treePosts) Comment(ctx context.Context, tx pgx.Tx, body string) (string, error) {
	var id string
	err := p.sent(ctx, tx, func(_ context.Context, ledger *docs.Ledger) ([]*model.Event, error) {
		lock, _, err := core.HoldOwnerForWrite(ctx, tx, core.IssueOwner(p.issue), core.RefusedWhenClosed)
		if err != nil {
			return nil, err
		}
		comment, appended, err := conversationkit.Of(p.s.Server).QueueTreeComment(ctx, tx, ledger, lock, p.issue, p.writer, body)
		id = comment.ID
		return appended, err
	})
	return id, err
}

func (p *treePosts) DeleteComment(ctx context.Context, tx pgx.Tx, id string) error {
	return p.sent(ctx, tx, func(joined context.Context, ledger *docs.Ledger) ([]*model.Event, error) {
		comment, _, err := p.s.lockedCommentAllowingClosed(ctx, tx, id)
		if err == nil {
			err = p.s.claimMarked(ctx, tx, comment)
		}
		if err == nil {
			err = LockSuggestionPlanHolder(ctx, tx, comment)
		}
		if err == nil {
			err = CommentCorrectionRefusal(ctx, comment, p.writer, "delete")
		}
		if err != nil {
			return nil, err
		}
		_, appended, err := p.s.queueCommentDelete(p.r, joined, tx, ledger, comment, p.writer, true)
		return appended, err
	})
}

func (p *treePosts) Ask(ctx context.Context, tx pgx.Tx, question string, op conversationnodes.NodeOperation) (string, error) {
	ask, err := askroutes.NewAskOf(askroutes.CreateAskInput{Question: question, Options: op.Options, Multiple: op.Multiple, Urgency: op.Urgency}, true)
	if err != nil {
		return "", err
	}
	uses := conversationkit.Of(p.s.Server).AskUses()
	ask.Owner, ask.Quiet = asking.Owner{IssueKey: &p.issue}, true
	if op.AskedOf != nil {
		login, err := issuekit.AllowedProjectLogin(ctx, tx, *op.AskedOf, func() (string, error) {
			return uses.Reads.OwnerProject(ctx, &p.issue, nil)
		})
		if err != nil {
			return "", err
		}
		ask.AskedOf = &login
	}
	var id string
	err = p.sent(ctx, tx, func(_ context.Context, ledger *docs.Ledger) ([]*model.Event, error) {
		lock, _, err := core.HoldOwnerForWrite(ctx, tx, core.IssueOwner(p.issue), core.RefusedWhenClosed)
		if err != nil {
			return nil, err
		}
		opened, appended, err := uses.OpenIn(ctx, tx, ledger, lock, ask, p.writer)
		id = opened.ID
		return appended, err
	})
	var unread asks.Unread
	if errors.As(err, &unread) {
		err = issuekit.MayNotBeAsked(ctx, op.AskedOf, unread.Person)
	}
	return id, err
}

func (p *treePosts) RetractAsk(ctx context.Context, tx pgx.Tx, id, movedTo string) error {
	return p.sent(ctx, tx, func(_ context.Context, ledger *docs.Ledger) ([]*model.Event, error) {
		retracted, err := conversationkit.Of(p.s.Server).AskUses().RetractIn(ctx, tx, ledger, id, movedTo, p.writer)
		return []*model.Event{retracted}, err
	})
}
