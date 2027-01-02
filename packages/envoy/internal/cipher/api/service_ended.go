package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/serviceends"
)

const (
	readCallerEnd      = "read whether the caller's pod or account has ended"
	callerEndedMessage = "the operator has ended the pod or the account that this call's authority comes from: call from another pod, or with a token that was made since"
)

func callerOrigin(who identity.Caller) serviceends.Origin {
	return serviceends.Origin{Pod: who.Pod, Account: who.Account.Address, Issued: who.IssuedAt}
}

func (s *server) serviceEnded(ctx context.Context, origin serviceends.Origin) (bool, error) {
	ended, err := serviceends.Store{Pool: s.deps.Enroll.Store.Pool}.Ended(ctx, origin)
	return err == nil && ended[0], err
}

func (s *server) refuseServiceEnded(w http.ResponseWriter, r *http.Request, origin serviceends.Origin) (refused bool) {
	ended, err := s.serviceEnded(r.Context(), origin)
	return writeServiceEnded(w, ended, err)
}

func writeServiceEnded(w http.ResponseWriter, ended bool, err error) (refused bool) {
	switch {
	case err != nil:
		writeUnavailable(w, "DATABASE_UNAVAILABLE", readCallerEnd, err)
	case ended:
		writeError(w, http.StatusForbidden, "service_ended", callerEndedMessage)
	default:
		return false
	}
	return true
}

func refuseEndedRight(w http.ResponseWriter, err error) (refused bool) {
	return writeServiceEnded(w, errors.Is(err, serviceends.ErrEnded), nil)
}
