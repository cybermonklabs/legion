package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const carryRefusedRemedy = "the secrets broker refused the question, so nothing was freed. A broker from before this release has no POST /v1/enrollments/carried and answers it 404 or 405: while the broker rolls, a run again may reach a replica that has it; otherwise a run again answers the same until that refusal is fixed"

const releaseRefusedRemedy = "nothing was freed, and a run again answers the same until that refusal is fixed"

const releaseUnansweredRemedy = "nothing was freed, run it again. A broker from before POST /v1/oauth/exchange/pod-sessions/release answers it 404 or 405: while the broker rolls, a run again may reach a replica that has it; otherwise the broker has to be upgraded first"

// ReleasedNames is the answer of `POST /legion/v1/operator/claims/{token}/release-names` (`legion
// claims release-names`): every name of the claim's other sessions the release freed, in kind and
// then name order, how it knew no grant follows one of them (supervise.CheckedByBroker,
// supervise.CheckedNoBroker, or supervise.CheckedNothing when it had no name to free), and the
// session the claim last abandoned whose names it freed, if any, which the claim's record now
// marks released.
type ReleasedNames struct {
	Claim     claim.Token    `json:"claim"`
	Freed     []ReleasedName `json:"freed"`
	Checked   string         `json:"checked"`
	Abandoned string         `json:"abandoned,omitempty"`
}

// ReleasedName is one name a release freed: its kind (supervise.HoldKind) and the name.
type ReleasedName struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

func (s *server) releaseNames(w http.ResponseWriter, r *http.Request) {
	token := claim.Token(r.PathValue("token"))
	m, release, ok := s.operatorMachine(w, r, token)
	if !ok {
		return
	}
	defer release()
	ctx, decided := s.decision(r, token)
	defer decided()
	if s.stopped(w, r, "release-names") {
		return
	}
	released, err := m.ReleaseNames(ctx)
	switch {
	case errors.Is(err, supervise.ErrCarryRefused):
		s.logFailure("api: an operator request failed", "request", "release-names", "claim", token, "error", err)
		s.refuse(w, r, http.StatusBadGateway, "release-names refused: "+err.Error()+"; "+carryRefusedRemedy)
		return
	case errors.Is(err, supervise.ErrCarryUnanswered):
		s.logFailure("api: an operator request failed", "request", "release-names", "claim", token, "error", err)
		s.refuse(w, r, http.StatusServiceUnavailable, "release-names refused: "+err.Error()+"; nothing was freed, run it again")
		return
	case errors.Is(err, supervise.ErrReleaseRefused):
		s.logFailure("api: an operator request failed", "request", "release-names", "claim", token, "error", err)
		s.refuse(w, r, http.StatusBadGateway, "release-names refused: "+err.Error()+"; "+releaseRefusedRemedy)
		return
	case errors.Is(err, supervise.ErrReleaseUnanswered):
		s.logFailure("api: an operator request failed", "request", "release-names", "claim", token, "error", err)
		s.refuse(w, r, http.StatusServiceUnavailable, "release-names refused: "+err.Error()+"; "+releaseUnansweredRemedy)
		return
	case err != nil:
		s.operationFailure(w, r, supervise.SuspendedByOperator, "release-names", token, err)
		return
	}
	answer := ReleasedNames{Claim: token, Freed: make([]ReleasedName, len(released.Freed)), Checked: released.Checked, Abandoned: released.Abandoned}
	for i, h := range released.Freed {
		answer.Freed[i] = ReleasedName{Kind: string(h.Kind), Name: h.Name}
	}
	s.log.Info("api: operator released a claim's names", "claim", token, "freed", len(answer.Freed), "checked", answer.Checked, "abandoned", answer.Abandoned)
	s.operatorDone(r, token)
	s.writeUnparsedAnswer(w, r, http.StatusOK, answer)
}
