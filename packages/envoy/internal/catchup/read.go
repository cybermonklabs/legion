package catchup

import (
	"context"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/search"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	readLimit   = 18 * time.Second
	cleanUpOnly = 3 * time.Second
)

type readAnswer struct {
	page *native.SessionReadPageResult
	one  *native.SessionReadOneResult
}

func (s *Service) serveRead(ctx context.Context, p *logins, msg *nats.Msg) (outcome string, cause lists.Cause) {
	judged := p.connectionsUnlessEnded(ctx)
	ctx, end := context.WithCancel(ctx)
	defer end()
	defer context.AfterFunc(s.running, end)()
	var searched sync.Once
	cleanup := search.Cleanup(func(context.Context) {})
	outcome, cause = serveCall(ctx, s, p, msg, callForm[native.SessionReadRequest, readAnswer]{
		verb:   native.SessionCallVerbRead,
		decode: native.DecodeSessionReadRequest,
		id:     func(request native.SessionReadRequest) string { return request.RequestID },
		carryOut: func(ctx context.Context, caller calls.Caller, request native.SessionReadRequest) (answer readAnswer, err error) {
			if !s.knowsEnd(ctx, p.answer, judged.answer) {
				return readAnswer{}, errNoKnownEnd
			}
			if request.One != nil {
				return s.readOne(ctx, p, caller, *request.One)
			}
			err = ctx.Err()
			searched.Do(func() { answer, cleanup, err = s.readPage(ctx, p, caller, request) })
			return answer, err
		},
		encode:  encodeRead,
		outcome: readOutcome,
		send:    func(reply string, text []byte) bool { return s.sendText(p, reply, text, judged) },
	})
	searched.Do(func() {})
	s.cleanUp(p, cleanup)
	return outcome, cause
}

func (s *Service) readPage(ctx context.Context, p *logins, caller calls.Caller, request native.SessionReadRequest) (readAnswer, search.Cleanup, error) {
	page, cleanup, err := s.calls.ReadPage(ctx, p.conns(), s.searcher, caller, request)
	s.series.readTexts(page.Texts)
	if err != nil {
		return readAnswer{}, cleanup, err
	}
	for why, n := range page.LeftOut {
		s.series.leftOut.Add(int64(n), string(why))
	}
	return readAnswer{page: &page.Result}, cleanup, nil
}

func (s *Service) readOne(ctx context.Context, p *logins, caller calls.Caller, asked native.SessionReadOneRequest) (readAnswer, error) {
	one, err := s.calls.ReadOne(ctx, p.conns(), caller, asked)
	s.series.readTexts(one.Texts)
	return readAnswer{one: &one.Result}, err
}

func (s *Service) cleanUp(p *logins, cleanup search.Cleanup) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-p.leaving:
			_ = s.clock.Sleep(ctx, cleanUpOnly)
			cancel()
		case <-ctx.Done():
		}
	}()
	cleanup(ctx)
}

func encodeRead(answer native.SessionCallAnswer[readAnswer]) ([]byte, error) {
	if answer.Result != nil && answer.Result.one != nil {
		return native.EncodeSessionReadOneAnswer(native.SessionCallAnswer[native.SessionReadOneResult]{RequestID: answer.RequestID, Result: answer.Result.one})
	}
	page := native.SessionCallAnswer[native.SessionReadPageResult]{RequestID: answer.RequestID, Refusal: answer.Refusal}
	if answer.Result != nil {
		page.Result = answer.Result.page
	}
	return native.EncodeSessionReadPageAnswer(page)
}

func readOutcome(answer readAnswer) string {
	if answer.one != nil {
		return answer.one.Status
	}
	return answer.page.Status
}
