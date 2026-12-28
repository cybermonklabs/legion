package daemon

import "github.com/sjawhar/legion/daemon/internal/claim"

func (s *supervision) bootRelaunch(unfinished, deaths []claim.Token, reconciled bool) {
	s.relaunchUnfinished(unfinished, deaths, reconciled)
}
