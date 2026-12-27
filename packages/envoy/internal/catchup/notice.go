package catchup

import (
	"context"
	"slices"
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

// sendNotice sends the notice of stored's record under the nonce it holds (publishNotice) until the stream
// holds it, and answers the channel its outcome comes on and forget, which a caller whose wait ends
// first calls to take that channel from the sender's waiters. The sender runs on a goroutine of its
// own until the replica stops, not for the request that asked, so a request whose wait ends first
// answers unavailable and the notice still lands: the notice's write answers no caller. A caller
// of a nonce whose sender runs waits for that sender. Stop waits for each sender as it waits for
// the request handlers (goTracked); once Stop has begun no sender starts, and the outcome is
// unavailable.
func (s *Service) sendNotice(stored storedDeadLetter, eventID string) (<-chan noticeOutcome, func()) {
	out := make(chan noticeOutcome, 1)
	nonce := stored.record.NoticeNonce
	forget := func() { s.notices.forget(nonce, out) }
	s.notices.mu.Lock()
	defer s.notices.mu.Unlock()
	if waiting, running := s.notices.waiting[nonce]; running {
		s.notices.waiting[nonce] = append(waiting, out)
		return out, forget
	}
	started := s.goTracked(func() {
		ctx, cancel := serviceboot.FromStop(context.Background(), s.stop)
		defer cancel()
		held, err := s.publishNotice(ctx, stored, eventID)
		if err != nil {
			s.logger.Warn("catch-up stopped sending a dead letter's notice before it landed", "subject", stored.record.NoticeSubject, "error", err)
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
		return out, forget
	}
	if s.notices.waiting == nil {
		s.notices.waiting = make(map[string][]chan noticeOutcome)
	}
	s.notices.waiting[nonce] = []chan noticeOutcome{out}
	return out, forget
}

// forget takes out from the waiters of nonce's sender, if it still runs, and keeps the sender's
// entry while it runs, so a later caller of nonce still waits for it.
func (n *noticeSenders) forget(nonce string, out chan noticeOutcome) {
	n.mu.Lock()
	defer n.mu.Unlock()
	waiting, running := n.waiting[nonce]
	if !running {
		return
	}
	n.waiting[nonce] = slices.DeleteFunc(waiting, func(w chan noticeOutcome) bool { return w == out })
}
