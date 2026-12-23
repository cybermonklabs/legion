package catchup

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// checkReplyPrefix asks whether the hub lets answer, the answering client, take answers under the
// reply prefix of the catch-up identity (IdentitySetting): a ping of the service that waits for no
// answer, whose reply inbox, or publish, the server refuses where the deployed grant names another
// identity (bus.ErrPingRefused). A refusal stops the replica serving and logs the identity it tried
// (refuseReplyPrefix); a ping the server took lets it serve. A ping that failed otherwise decides
// nothing and is made again every storeRetryWait, until ctx ends, whose error it answers.
func (s *Service) checkReplyPrefix(ctx context.Context, answer *bus.Client) error {
	for {
		_, err := answer.PingService(ctx, ServiceName, 0)
		switch {
		case err == nil:
			s.setServing(servingReplyPrefix, true, "")
			return nil
		case errors.Is(err, bus.ErrPingRefused):
			s.refuseReplyPrefix(err)
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		}
		s.logger.Warn("catch-up checks its answering connection's reply prefix again", "error", err)
		wait := time.NewTimer(storeRetryWait)
		select {
		case <-wait.C:
		case <-ctx.Done():
			wait.Stop()
			return ctx.Err()
		}
	}
}

// watchReplyPrefix checks the reply prefix again (checkReplyPrefix) each time answer is connected
// again after a connection event, until ctx ends: a reconnect can reach a server whose grant of the
// answering user differs.
func (s *Service) watchReplyPrefix(ctx context.Context, answer *bus.Client) {
	for {
		changed := answer.ConnectionChanged()
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
		if answer.Connected() && s.checkReplyPrefix(ctx, answer) != nil {
			return
		}
	}
}

// refuseReplyPrefix stops the replica serving because the server refused the answering connection's
// reply prefix, which the catch-up identity names, or its ping: no request of that connection could
// take an answer, and a replica that counted only itself would take a single replica's share of
// the rate slots. It logs the refusal with the identity it tried.
func (s *Service) refuseReplyPrefix(err error) {
	reason := fmt.Sprintf("the hub refused the answering connection's reply prefix %s of %s %q: %v", catchupReplyPrefix(s.settings.Identity), IdentitySetting, s.settings.Identity, err)
	s.logger.Error("catch-up serves nothing: the hub refuses the reply prefix of its catch-up identity", "identity", s.settings.Identity, "reply_prefix", catchupReplyPrefix(s.settings.Identity), "error", err.Error())
	s.setServing(servingReplyPrefix, false, reason)
}
