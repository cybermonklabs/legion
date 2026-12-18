package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// ForwardMergeWorker is the conflict-worker client shared by the API and the merge window.
// The route assembler passes this API dependency through without importing its implementation.
type ForwardMergeWorker = conflicts.Client

type forwardMergesQuery struct {
	Base string `query:"base" required:"true"`
	From string `query:"from" required:"true"`
	To   string `query:"to" required:"true"`
}

// forwardMergesResponse distinguishes a negative worker answer from a failed read. Base is the
// immutable commit resolved for this request, never the supplied branch or a cached window head.
// A read answer always includes the worker's complete conflict inventory, even when it is empty,
// and both of its rules: forward_merge_only for clean merges of the base alone, base_merges_only
// for merges of the base that change only conflicted files from the re-merge's tree.
// Older readers ignore base_merges_only and still read clean carry from forward_merge_only.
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

func (s *server) getForwardMerges(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	owner, repo, err := githubRepoPath(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := v2Query[forwardMergesQuery](r)
	if strings.TrimSpace(query.Base) == "" || !resultCommitSHA.MatchString(query.From) || !resultCommitSHA.MatchString(query.To) {
		writeError(w, r, apicode.InvalidQuery, "base must name a branch and from and to must each name a full lowercase 40-hex commit")
		return
	}
	answer := forwardMergesResponse{From: query.From, To: query.To}
	// No credential, including one a far side repeats in an error, enters the response.
	var token string
	scrub := func(msg string) string {
		if token == "" {
			return msg
		}
		return strings.ReplaceAll(msg, token, "[redacted]")
	}
	notRead := func(reason string) {
		answer.Reason = scrub(reason)
		WriteJSON(w, http.StatusOK, answer)
	}
	if s.deps.ConflictWorker == nil {
		notRead("the conflict worker is not configured")
		return
	}
	token, _, err = s.deps.GitHub.RepositoryContentsToken(r.Context(), owner, repo)
	if err != nil {
		notRead("Dispatch could not obtain repository contents access: " + gitHubReason(err))
		return
	}
	answer.Base, err = s.deps.GitHub.Branch(r.Context(), token, owner, repo, query.Base)
	if err != nil {
		notRead("Dispatch could not resolve the base branch: " + gitHubReason(err))
		return
	}
	pair := conflicts.ForwardMergePair{From: query.From, To: query.To}
	response, err := s.deps.ConflictWorker.ForwardMerges(r.Context(), conflicts.ForwardMergeRequest{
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
	WriteJSON(w, http.StatusOK, answer)
}

// forwardMergeWorkerReason bounds an already scrubbed worker diagnostic at a whole character.
func forwardMergeWorkerReason(reason string) string {
	head, cut := text.HeadBytes(reason, gitHubReasonBytes)
	if !cut {
		return reason
	}
	return fmt.Sprintf("%s… (conflict worker's error, cut to its first %d of %d bytes)", head, len(head), len(reason))
}
