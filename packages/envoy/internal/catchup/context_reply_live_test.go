//go:build natslive

package catchup_test

import (
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type contextResult interface {
	listenerwire.CatchupRegisterResult | native.ContextCommitAnswer
}

type contextReply[R contextResult] struct {
	Change    string
	Result    *R
	Refusal   *native.ContextRefusal
	Challenge *native.ContextChallenge
	Error     string
}

type registrationReply = contextReply[listenerwire.CatchupRegisterResult]
type changeReply = contextReply[native.ContextCommitAnswer]

func decodeContextReply[R contextResult](msg *nats.Msg) (contextReply[R], error) {
	if code := msg.Header.Get(micro.ErrorCodeHeader); code != "" {
		word := msg.Header.Get(micro.ErrorHeader)
		if code != "400" || word != "bad_request" && word != "private_subject" && word != "restricted_lane" {
			return contextReply[R]{}, fmt.Errorf("unexpected services error %s %s", code, word)
		}
		return contextReply[R]{Error: word}, nil
	}
	if refusal, err := native.DecodeContextRefusal(msg.Data); err == nil {
		return contextReply[R]{Change: refusal.Change, Refusal: &refusal}, nil
	}
	if challenge, err := native.DecodeContextChallenge(msg.Data); err == nil {
		return contextReply[R]{Change: challenge.Change, Challenge: &challenge}, nil
	}
	var result R
	var change string
	switch any(result).(type) {
	case listenerwire.CatchupRegisterResult:
		registered, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](msg.Data)
		if err != nil {
			return contextReply[R]{}, err
		}
		result = any(registered).(R)
		change = registered.Commit.Change
	case native.ContextCommitAnswer:
		committed, err := native.DecodeContextCommitAnswer(msg.Data)
		if err != nil {
			return contextReply[R]{}, err
		}
		result = any(committed).(R)
		change = committed.Change
	}
	return contextReply[R]{Change: change, Result: &result}, nil
}

func askContext[R contextResult](c *contextClient, verb listenerwire.CatchupVerb, body []byte) contextReply[R] {
	c.t.Helper()
	msg, err := c.conn.RequestWithContext(testnats.Context(c.t), c.subject(verb), body)
	if err != nil {
		c.t.Fatalf("send a %s request: %v", verb, err)
	}
	answer, err := decodeContextReply[R](msg)
	if err != nil {
		c.t.Fatalf("decode bare %s answer %q: %v", verb, msg.Data, err)
	}
	return answer
}

func askContextAsync[R contextResult](c *contextClient, verb listenerwire.CatchupVerb, body []byte) <-chan asked[contextReply[R]] {
	c.t.Helper()
	subject, ctx := c.subject(verb), testnats.Context(c.t)
	out := make(chan asked[contextReply[R]], 1)
	go func() {
		msg, err := c.conn.RequestWithContext(ctx, subject, body)
		if err != nil {
			out <- asked[contextReply[R]]{err: err}
			return
		}
		answer, err := decodeContextReply[R](msg)
		out <- asked[contextReply[R]]{answer: answer, err: err}
	}()
	return out
}

func contextRefusedAs(t *testing.T, what, word string, result *native.ContextCommitAnswer, refusal *native.ContextRefusal) *native.ContextRefusal {
	t.Helper()
	if result != nil || refusal == nil || refusal.Refused != word {
		t.Fatalf("%s answered result %+v, refusal %+v; want native refusal %s", what, result, refusal, word)
	}
	return refusal
}
