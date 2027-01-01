package delivery

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reponame"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

type forwardMergesQuery struct {
	Base string `query:"base" required:"true"`
	From string `query:"from" required:"true"`
	To   string `query:"to" required:"true"`
}

type forwardMergesResponse struct {
	Read             bool     `json:"read"`
	Base             string   `json:"base"`
	From             string   `json:"from"`
	To               string   `json:"to"`
	ForwardMergeOnly bool     `json:"forward_merge_only"`
	BaseMergesOnly   bool     `json:"base_merges_only"`
	ConflictMerges   []string `json:"conflict_merges"`
	Reason           string   `json:"reason,omitempty"`
}

func (s *Server) getForwardMerges(w http.ResponseWriter, r *http.Request) {
	httpanswer.DeclareReadBound(w, s.forwardMergeBound())
	owner, repo, err := reponame.Path(r.PathValue("owner"), r.PathValue("repo"))
	if err != nil {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidRepository, "%v", err))
		return
	}
	query := core.V2Query[forwardMergesQuery](r)
	if strings.TrimSpace(query.Base) == "" || !commitid.Valid(query.From) || !commitid.Valid(query.To) {
		core.WriteError(w, r, apicode.InvalidQuery, "base must name a branch and from and to must each name a commit of "+commitid.Words)
		return
	}
	answer := forwardMergesResponse{From: query.From, To: query.To}
	var token string
	scrub := func(msg string) string {
		if token == "" {
			return msg
		}
		return strings.ReplaceAll(msg, token, "[redacted]")
	}
	notRead := func(reason string) {
		answer.Reason = scrub(reason)
		routing.WriteJSON(w, http.StatusOK, answer)
	}
	if s.Deps.ConflictWorker == nil {
		notRead("the conflict worker is not configured")
		return
	}
	token, _, err = s.Deps.GitHub.RepositoryContentsToken(r.Context(), owner, repo)
	if err != nil {
		notRead("Dispatch could not obtain repository contents access: " + githubapp.Reason(err))
		return
	}
	answer.Base, err = s.Deps.GitHub.Branch(r.Context(), token, owner, repo, query.Base)
	if err != nil {
		notRead("Dispatch could not resolve the base branch: " + githubapp.Reason(err))
		return
	}
	pair := conflicts.ForwardMergePair{From: query.From, To: query.To}
	httpanswer.DeclareReadBound(w, s.forwardMergeBound())
	response, err := s.Deps.ConflictWorker.ForwardMerges(r.Context(), conflicts.ForwardMergeRequest{
		Repo: owner + "/" + repo, FetchToken: token, Base: answer.Base, Pairs: []conflicts.ForwardMergePair{pair},
	})
	if err != nil {
		notRead("the conflict worker could not read the pair: " + forwardMergeWorkerReason(scrub(err.Error())))
		return
	}
	got := response.Answers[0]
	switch {
	case got.Error != "":
		notRead("the conflict worker could not read the pair: " + forwardMergeWorkerReason(scrub(got.Error)))
		return
	case got.Pair != pair:
		notRead("the conflict worker answered a different pair")
		return
	case got.ConflictMerges == nil:
		notRead("the conflict worker omitted the conflict inventory; it needs an upgrade")
		return
	}
	answer.Read = true
	answer.ForwardMergeOnly = got.ForwardMergeOnly
	answer.BaseMergesOnly = got.BaseMergesOnly
	answer.ConflictMerges = got.ConflictMerges
	routing.WriteJSON(w, http.StatusOK, answer)
}

func forwardMergeWorkerReason(reason string) string {
	head, cut := text.HeadBytes(reason, githubapp.ReasonBytes)
	if !cut {
		return reason
	}
	return fmt.Sprintf("%s… (conflict worker's error, cut to its first %d of %d bytes)", head, len(head), len(reason))
}
