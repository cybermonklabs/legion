package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

const serviceEnded = "the operator has ended the pod or the account that this call's authority comes from: call from another pod, or with a token that was made since"

func callerOrigin(who identity.Caller) serviceends.Origin {
	return serviceends.Origin{Pod: who.Pod, Account: who.Account.Address, Issued: who.IssuedAt}
}

func accountOrigin(account machine.ServiceAccount) serviceends.Origin {
	return serviceends.Origin{Pod: account.PodUID, Account: account.Subject, Issued: account.IssuedAt}
}

// refuseServiceEnded asks whether the caller that a token just named has ended, and writes the refusal where
// it has, or where the broker's database cannot say. Else the answer of r closes once that caller ends.
func (s *server) refuseServiceEnded(w http.ResponseWriter, r *http.Request, origin serviceends.Origin) (refused bool) {
	return refuseJudged(w, s.deps.OpenAnswers.Check(r.Context(), origin))
}

// refuseServiceEndedAtHold is refuseServiceEnded in the words of the hold's and the session paths' routes.
func (s *server) refuseServiceEndedAtHold(w http.ResponseWriter, r *http.Request, who identity.Caller) (refused bool) {
	err := s.deps.OpenAnswers.Check(r.Context(), callerOrigin(who))
	return refuseHoldEnded(w, err) || refuseJudged(w, err)
}

// refuseJudged writes the refusal of work that stopped because the operator has ended the pod or the account
// that it comes from, or because nobody could read whether that is so, and reports whether err was that.
func refuseJudged(w http.ResponseWriter, err error) (refused bool) {
	switch {
	case errors.Is(err, serviceends.ErrEnded):
		writeError(w, http.StatusForbidden, "service_ended", serviceEnded)
	case errors.Is(err, serviceends.ErrUnjudged):
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "read whether the caller's pod or account has ended", err)
	default:
		return false
	}
	return true
}

// refuseHoldEnded writes the hold routes' refusal of a write that was not committed because its caller has
// ended. Each of these routes has its own answer for an end that could not be read.
func refuseHoldEnded(w http.ResponseWriter, err error) (refused bool) {
	if !errors.Is(err, serviceends.ErrEnded) {
		return false
	}
	writeHoldRefusal(w, http.StatusForbidden, "service_ended", serviceEnded, nil)
	return true
}
