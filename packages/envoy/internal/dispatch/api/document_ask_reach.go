package api

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func (s *server) prepareDocumentAskReach(ctx context.Context, sessionIDs []string) (docs.AskBlockReachCheck, error) {
	ids := slices.Compact(slices.Sorted(slices.Values(sessionIDs)))
	facts := make([]recipientReach, len(ids))
	var group errgroup.Group
	group.SetLimit(broadcastResolveConcurrency)
	for i, id := range ids {
		group.Go(func() error {
			fact, err := s.readReachFacts(ctx, id)
			if followerReachUnproved(err) {
				return nil
			}
			facts[i] = fact
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	return func(ctx context.Context, tx pgx.Tx, sessionID string, credential []byte) (bool, error) {
		index, prepared := slices.BinarySearch(ids, sessionID)
		if !prepared {
			return false, docs.ErrAskBlockReachNotPrepared
		}
		fact := facts[index]
		if fact.registration.SessionID == "" || len(credential) == 0 {
			return false, nil
		}
		viewer, err := (storedReachSource{credential: credential}).viewer(ctx, tx)
		if err != nil {
			return false, err
		}
		if viewer.Session != sessionID {
			return false, nil
		}
		return s.checkRecipientReach(ctx, tx, viewer, fact, "")
	}, nil
}
