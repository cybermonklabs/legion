package api

import (
	"errors"
	"net/http"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const carryRefusedRemedy = "the secrets broker refused the question, so nothing was freed. A broker from before this release has no POST /v1/enrollments/carried and answers it 404 or 405: while the broker rolls, a run again may reach a replica that has it; otherwise a run again answers the same until that refusal is fixed"

const releaseRefusedRemedy = "nothing was freed, and a run again answers the same until that refusal is fixed"

const releaseUnansweredRemedy = "nothing was freed, run it again. A broker from before POST /v1/oauth/exchange/pod-sessions/release answers it 404 or 405: while the broker rolls, a run again may reach a replica that has it; otherwise the broker has to be upgraded first"

type ReleasedNames struct {
	Claim     claim.Token    `json:"claim"`
	Freed     []ReleasedName `json:"freed"`
	Checked   string         `json:"checked"`
	Abandoned string         `json:"abandoned,omitempty"`
}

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
		s.operationFailure(w, r, supervise.AskedByOperator, "release-names", token, err)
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
