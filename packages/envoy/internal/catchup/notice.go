package catchup

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
)

// noticeOutcome is how a sender of a dead letter's notice ended: held once the stream holds the
// notice under its record's nonce, false once another message took that nonce, and err where it
// ended before either was known, at the replica's stop or at a refusal that no resend changes.
type noticeOutcome struct {
	held bool
	err  error
}

// noticeSenders are a replica's senders of dead letters' notices that run, at most one for each
// nonce, each with the channel of every caller that waits for its outcome.
type noticeSenders struct {
	mu      sync.Mutex
	waiting map[string][]chan noticeOutcome
}

// sendNotice sends record's notice under the nonce record holds (publishNotice) until the stream
// holds it, and answers the channel its outcome comes on. The sender runs on a goroutine of its own
// until the replica stops, not for the request that asked, so a request whose wait ends first
// answers unavailable and the notice still lands: the notice's write answers no caller. A caller
// of a nonce whose sender runs waits for that sender. Stop waits for each sender as it waits for
// the request handlers (goTracked); once Stop has begun no sender starts, and the outcome is
// unavailable.
func (s *Service) sendNotice(record listenerwire.CatchupDeadLetterRecord, eventID string) <-chan noticeOutcome {
	out := make(chan noticeOutcome, 1)
	nonce := record.NoticeNonce
	s.notices.mu.Lock()
	defer s.notices.mu.Unlock()
	if waiting, running := s.notices.waiting[nonce]; running {
		s.notices.waiting[nonce] = append(waiting, out)
		return out
	}
	started := s.goTracked(func() {
		ctx, cancel := serviceboot.FromStop(context.Background(), s.stop)
		defer cancel()
		held, err := s.publishNotice(ctx, record, eventID)
		if err != nil {
			s.logger.Warn("catch-up stopped sending a dead letter's notice before it landed", "subject", record.NoticeSubject, "error", err)
		}
		s.notices.mu.Lock()
		waiting := s.notices.waiting[nonce]
		delete(s.notices.waiting, nonce)
		s.notices.mu.Unlock()
		for _, w := range waiting {
			w <- noticeOutcome{held: held, err: err}
		}
	})
	if !started {
		out <- noticeOutcome{err: refusedWith(listenerwire.CatchupRefusalUnavailable)}
		return out
	}
	if s.notices.waiting == nil {
		s.notices.waiting = make(map[string][]chan noticeOutcome)
	}
	s.notices.waiting[nonce] = []chan noticeOutcome{out}
	return out
}
