package api

import (
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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
