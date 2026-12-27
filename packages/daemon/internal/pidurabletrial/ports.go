package pidurabletrial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/answerloop"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type stoppedAgent struct{}

func (stoppedAgent) Running(claim.Token, string) bool { return false }

func (stoppedAgent) Released(claim.Token, string) bool { return false }

func (stoppedAgent) Write(_ claim.Token, _ string, write func() error) (bool, error) {
	return true, write()
}

func (stoppedAgent) Facts(context.Context, string) (answerloop.IssueFacts, error) {
	return issueFacts(), nil
}

type ports struct{ to *destination }

func (p ports) write(ctx context.Context, kind, key, body string) error {
	_, err := p.to.post(ctx, kind, key, body)
	return err
}

func attemptKey(target string, attempt int) string {
	return fmt.Sprintf("%s/attempt/%d", target, attempt)
}

func (p ports) ReplyToMessage(ctx context.Context, messageID string, attempt int, _, body string) error {
	return p.write(ctx, effectReply, attemptKey(messageID, attempt), body)
}

func (p ports) ReplyToComment(ctx context.Context, commentID, _ string, attempt int, _, body string) error {
	return p.write(ctx, effectReply, attemptKey(commentID, attempt), body)
}

func (p ports) ReplyToDirectPost(ctx context.Context, commentID, _ string, attempt int, _, body string) error {
	return p.write(ctx, effectReply, attemptKey(commentID, attempt), body)
}

func (p ports) ReplyOnAsk(ctx context.Context, _, askID, _, body string) error {
	return p.write(ctx, effectReply, askID, body)
}

func (p ports) ReplyInThread(ctx context.Context, _, commentID, _, body string) error {
	return p.write(ctx, effectReply, commentID, body)
}

var errNoThreads = errors.New("the trial asks its questions as messages, so its Dispatch holds no ask and no comment thread")

func (p ports) AskThread(context.Context, string) (dispatch.AskThread, error) {
	return dispatch.AskThread{}, errNoThreads
}

func (p ports) Thread(context.Context, string) (dispatch.Thread, error) {
	return dispatch.Thread{}, errNoThreads
}

func (p ports) PassOn(ctx context.Context, q store.AnswerQuestion, reason answerloop.Reason, origin answerloop.Origin) error {
	return p.write(ctx, effectPassOn, q.ID, string(reason)+": "+origin.Text)
}

func (p ports) Decide(ctx context.Context, d answerloop.Decision) error {
	return p.write(ctx, effectDecision, d.ID, d.Text)
}

func (p ports) Relayed(context.Context, answerloop.Decision) (bool, error) { return false, nil }

func (p ports) Pass(ctx context.Context, d answerloop.Decision) error {
	return p.write(ctx, effectDecision, d.ID, d.Text)
}

func (p ports) Wake(ctx context.Context, w answerloop.Wake) error {
	return p.write(ctx, effectWake, w.Key, w.Text)
}

func (p ports) Send(ctx context.Context, m notify.Message) error {
	return p.write(ctx, effectEnvoySend, m.IdempotencyKey, m.Text)
}

func (p ports) Publish(ctx context.Context, _, message string, payload any, dedupeKey string) (string, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return "", p.write(ctx, effectEnvoyPublish, dedupeKey, message+"\n"+string(encoded))
}
