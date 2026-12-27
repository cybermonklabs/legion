package api

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	standInLeadingDigits = 4
	standInOrderDraws    = 1000
	standInCollisions    = 5
)

type ForwardMergeWorker = conflicts.Client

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
	if strings.TrimSpace(query.Base) == "" || !commitid.Valid(query.From) || !commitid.Valid(query.To) {
		writeError(w, r, apicode.InvalidQuery, "base must name a branch and from and to must each name a commit of "+commitid.Words)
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
		WriteJSON(w, http.StatusOK, answer)
	}
	if s.deps.ConflictWorker == nil {
		notRead("the conflict worker is not configured")
		return
	}
	noAccess := func(err error) {
		notRead("Dispatch could not obtain repository contents access: " + gitHubReason(err))
	}
	noBranch := func(err error) {
		notRead("Dispatch could not resolve the base branch: " + gitHubReason(err))
	}
	// The caller's access can end during each of the reads below, so each is followed by the gate again
	// before its answer is used. The late refusal drops the base already read, which a repository the
	// App is not installed on never answers. A server with no App key says so whatever the repository.
	admitted := func() bool {
		if s.deps.GitHub == nil {
			return true
		}
		use, err := s.repositoryUse(r.Context(), s.requestReader(r), owner+"/"+repo)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
		if use.Hidden() {
			answer.Base = ""
			noAccess(fmt.Errorf("%w on %s/%s", githubapp.ErrNoInstallation, owner, repo))
			return false
		}
		return true
	}
	itemHidden := func(kind RepositoryItemKind, id string) (hidden, ok bool) {
		use, err := s.repositoryItemUse(r.Context(), s.requestReader(r), owner+"/"+repo, RepositoryItem{Kind: kind, ID: id})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return false, false
		}
		return use.Hidden, true
	}
	var defaultBranch string
	// Every reader of the repository knows its default branch, so a hidden pull request from that
	// branch does not hide it.
	baseAdmitted := func() bool {
		if query.Base == defaultBranch {
			return true
		}
		hidden, ok := itemHidden(RepositoryItemBranch, query.Base)
		if hidden {
			answer.Base = ""
			noBranch(fmt.Errorf("%w: %s on %s/%s", githubapp.ErrNoBranch, query.Base, owner, repo))
		}
		return ok && !hidden
	}
	if !admitted() {
		return
	}
	token, defaultBranch, err = s.deps.GitHub.RepositoryContentsTokenWithDefaultBranch(r.Context(), owner, repo)
	if !admitted() {
		return
	}
	if err != nil {
		noAccess(err)
		return
	}
	if !baseAdmitted() {
		return
	}
	answer.Base, err = s.deps.GitHub.Branch(r.Context(), token, owner, repo, query.Base)
	if !admitted() || !baseAdmitted() {
		return
	}
	if err != nil {
		noBranch(err)
		return
	}
	pair := conflicts.ForwardMergePair{From: query.From, To: query.To}
	hidden := make(map[string]bool, 2)
	hide := func() (found, ok bool) {
		for _, commit := range []string{pair.From, pair.To} {
			if hidden[commit] {
				continue
			}
			if hidden[commit], ok = itemHidden(RepositoryItemCommit, commit); !ok {
				return false, false
			}
			found = found || hidden[commit]
		}
		return found, true
	}
	if _, ok := hide(); !ok {
		return
	}
	for collisions := 0; ; {
		sent := forwardMergeStandIns(pair, hidden)
		response, err := s.deps.ConflictWorker.ForwardMerges(r.Context(), conflicts.ForwardMergeRequest{
			Repo: owner + "/" + repo, FetchToken: token, Base: answer.Base, Pairs: []conflicts.ForwardMergePair{sent},
		})
		if !admitted() || !baseAdmitted() {
			return
		}
		found, ok := hide()
		if !ok {
			return
		}
		if found {
			continue
		}
		// The requested IDs go back before the reason is cut: a cut inside a stand-in leaves digits that
		// no longer match it.
		workerFailed := func(reason string) {
			reason = strings.NewReplacer(sent.From, pair.From, sent.To, pair.To).Replace(scrub(reason))
			notRead("the conflict worker could not read the pair: " + forwardMergeWorkerReason(reason))
		}
		if err != nil {
			workerFailed(err.Error())
			return
		}
		got := response.Answers[0]
		switch {
		case got.Error != "":
			workerFailed(got.Error)
			return
		case got.Pair != sent:
			notRead("the conflict worker answered a different pair")
			return
		case sent != pair:
			// The worker read a stand-in as a commit, so its verdict is of commits nobody asked about.
			if collisions++; collisions == standInCollisions {
				notRead("the conflict worker answered a different pair")
				return
			}
			continue
		case got.ConflictMerges == nil:
			notRead("the conflict worker omitted the conflict inventory; it needs an upgrade")
			return
		}
		answer.Read = true
		answer.ForwardMergeOnly = got.ForwardMergeOnly
		answer.BaseMergesOnly = got.BaseMergesOnly
		answer.ConflictMerges = got.ConflictMerges
		WriteJSON(w, http.StatusOK, answer)
		return
	}
}

// forwardMergeStandIns is pair with a random ID in the place of each hidden commit. The missing commit
// that git names depends on how the two IDs sort, so they sort as pair's do. IDs that share their
// leading digits sort by their random tails, which takes more than one draw.
func forwardMergeStandIns(pair conflicts.ForwardMergePair, hidden map[string]bool) conflicts.ForwardMergePair {
	sent := pair
	for range standInOrderDraws {
		if hidden[pair.From] {
			sent.From = standInCommit(pair.From)
		}
		if hidden[pair.To] {
			sent.To = standInCommit(pair.To)
		}
		if pair.From == pair.To {
			sent.To = sent.From
		}
		if cmp.Compare(sent.From, sent.To) == cmp.Compare(pair.From, pair.To) {
			break
		}
	}
	return sent
}

func standInCommit(commit string) string {
	random := make([]byte, len(commit)/2)
	for {
		_, _ = rand.Read(random)
		if id := commit[:standInLeadingDigits] + hex.EncodeToString(random)[standInLeadingDigits:]; id != commit {
			return id
		}
	}
}

func forwardMergeWorkerReason(reason string) string {
	head, cut := text.HeadBytes(reason, gitHubReasonBytes)
	if !cut {
		return reason
	}
	return fmt.Sprintf("%s… (conflict worker's error, cut to its first %d of %d bytes)", head, len(head), len(reason))
}
