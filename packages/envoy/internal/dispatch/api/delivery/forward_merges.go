package delivery

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reponame"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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
	notRead := func(reason string) {
		answer.Reason = reason
		routing.WriteJSON(w, http.StatusOK, answer)
	}
	token, commit, unread := s.forwardMergeBase(r.Context(), owner, repo, query.Base)
	if answer.Base = commit; unread != "" {
		notRead(unread)
		return
	}
	pair := conflicts.ForwardMergePair{From: query.From, To: query.To}
	httpanswer.DeclareReadBound(w, s.forwardMergeBound())
	response, err := s.Deps.ConflictWorker.ForwardMerges(r.Context(), conflicts.ForwardMergeRequest{
		Repo: owner + "/" + repo, FetchToken: token, Base: answer.Base, Pairs: []conflicts.ForwardMergePair{pair},
	})
	if err != nil {
		notRead(unreadForwardMergePair + forwardMergeWorkerReason(redactToken(err.Error(), token)))
		return
	}
	got := response.Answers[0]
	if reason := unreadForwardMerge(got, pair, token); reason != "" {
		notRead(reason)
		return
	}
	answer.Read = true
	answer.ForwardMergeOnly = got.ForwardMergeOnly
	answer.BaseMergesOnly = got.BaseMergesOnly
	answer.ConflictMerges = got.ConflictMerges
	routing.WriteJSON(w, http.StatusOK, answer)
}

const unreadForwardMergePair = "the conflict worker could not read the pair: "

func (s *Server) forwardMergeBase(ctx context.Context, owner, repo, branch string) (token, commit, unread string) {
	if s.Deps.ConflictWorker == nil {
		return "", "", "the conflict worker is not configured"
	}
	token, _, err := s.Deps.GitHub.RepositoryContentsToken(ctx, owner, repo)
	if err != nil {
		return "", "", redactToken("Dispatch could not obtain repository contents access: "+githubapp.Reason(err), token)
	}
	commit, err = s.Deps.GitHub.Branch(ctx, token, owner, repo, branch)
	if err != nil {
		return "", "", redactToken("Dispatch could not resolve the base branch: "+githubapp.Reason(err), token)
	}
	return token, commit, ""
}

func unreadForwardMerge(answer conflicts.ForwardMergeAnswer, pair conflicts.ForwardMergePair, token string) string {
	switch {
	case answer.Error != "":
		return unreadForwardMergePair + forwardMergeWorkerReason(redactToken(answer.Error, token))
	case answer.Pair != pair:
		return "the conflict worker answered a different pair"
	case answer.ConflictMerges == nil:
		return "the conflict worker omitted the conflict inventory; it needs an upgrade"
	}
	return ""
}

func redactToken(reason, token string) string {
	if token == "" {
		return reason
	}
	return strings.ReplaceAll(reason, token, "[redacted]")
}

func forwardMergeWorkerReason(reason string) string {
	head, cut := text.HeadBytes(reason, githubapp.ReasonBytes)
	if !cut {
		return reason
	}
	return fmt.Sprintf("%s… (conflict worker's error, cut to its first %d of %d bytes)", head, len(head), len(reason))
}
