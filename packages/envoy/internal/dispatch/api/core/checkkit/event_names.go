package checkkit

import (
	"context"

	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ReadEventNames lists the agents that the events of a page name beside their authors, for the caller to ask about, reads which of
// the check results, of the answered messages, of the cited items and of the deliveries viewer may read, and counts the attempts of the
// runs that the events tell of. Where a part of that cannot be read, it answers the rest and the failure. q is as in ReadablePosts.
func (s *Server) ReadEventNames(ctx context.Context, q core.Queryer, viewer model.Viewer, events []model.Event) (sessions []string, names core.EventNames, err error) {
	var failures []error
	cuts := make([]core.EventCut, 0, len(events))
	for index := range events {
		cut, cuttable, err := core.EventCutOf(&events[index])
		failures = append(failures, err)
		if cuttable {
			cuts = append(cuts, cut)
		}
	}
	sessions, unnamed := core.SessionsNamedIn(cuts)
	names, unread := s.ReadablePosts(ctx, q, viewer, sessions, cuts)
	return sessions, names, errors.Join(append(failures, unnamed, unread)...)
}
