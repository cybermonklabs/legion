package conflicts

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchsettings"
)

// ReviewSubject is the exact authorized repository and graph inputs to a review.
type ReviewSubject struct {
	Repo         string `json:"repo"`
	RepositoryID int64  `json:"repository_id"`
	Base         string `json:"base"`
	Head         string `json:"head"`
	Previous     string `json:"previous,omitempty"`
}

// ReviewRequest is sent by Dispatch with its existing repository-scoped contents access.
type ReviewRequest struct {
	ReviewSubject
	FetchToken string `json:"fetch_token"`
}

func (r ReviewRequest) secrets() []string { return []string{r.FetchToken} }

// ReviewAnswer proves a unique merge base and, independently, the previous revision's ancestry.
type ReviewAnswer struct {
	Subject          ReviewSubject `json:"subject"`
	MergeBase        string        `json:"merge_base,omitempty"`
	Ambiguous        bool          `json:"ambiguous,omitempty"`
	PreviousAncestor *bool         `json:"previous_is_ancestor,omitempty"`
}

// ErrReviewComparisonUnsupported indicates a worker image without review comparison support.
var ErrReviewComparisonUnsupported = errors.New("the conflict worker does not support review comparison")

func (c *Client) ReviewComparison(ctx context.Context, req ReviewRequest) (ReviewAnswer, error) {
	var answer ReviewAnswer
	if err := c.post(ctx, "/v1/review-comparison", req, &answer); err != nil {
		return ReviewAnswer{}, err
	}
	if answer.Subject != req.ReviewSubject || answer.Ambiguous && answer.MergeBase != "" ||
		answer.MergeBase != "" && !reviewCommit(answer.MergeBase, req.Head) || req.Previous == "" && answer.PreviousAncestor != nil {
		return ReviewAnswer{}, errors.New("the conflict worker returned inconsistent review evidence")
	}
	return answer, nil
}

func reviewCommit(id, head string) bool {
	return len(id) == len(head) && commitid.Valid(id) && !commitid.Zero(id)
}

func (h *handler) reviewComparison(w http.ResponseWriter, r *http.Request) {
	var req ReviewRequest
	if !decode(w, r, &req) {
		return
	}
	if dispatchsettings.CheckRepo(req.Repo) != nil || req.RepositoryID <= 0 || !reviewCommit(req.Head, req.Head) ||
		!reviewCommit(req.Base, req.Head) || req.Previous != "" && !reviewCommit(req.Previous, req.Head) {
		http.Error(w, "the review requires an exact repository and full commit IDs of one format", http.StatusBadRequest)
		return
	}
	missing := ReviewAnswer{Subject: req.ReviewSubject}
	select {
	case h.reviewSlots <- struct{}{}:
	default:
		respond(w, missing)
		return
	}
	done := make(chan ReviewAnswer, 1)
	h.deadlineWork.Go(func() {
		// Finish a cold fetch even if launch confirmation stops waiting for it.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
		defer cancel()
		answer := h.compareReview(ctx, req)
		<-h.reviewSlots
		done <- answer
	})
	select {
	case answer := <-done:
		respond(w, answer)
	case <-r.Context().Done():
	}
}

func (h *handler) compareReview(ctx context.Context, req ReviewRequest) ReviewAnswer {
	answer := ReviewAnswer{Subject: req.ReviewSubject}
	repo, err := h.repositoryByIdentity(req.Repo, req.RepositoryID)
	if err != nil {
		return answer
	}
	via := remote{token: req.FetchToken}
	if err := repo.prepare(ctx, via, []string{req.Base, req.Head}); err != nil {
		return answer
	}
	previousReady := req.Previous != "" && repo.prepare(ctx, via, []string{req.Previous}) == nil
	if err := h.acquire(ctx); err != nil {
		return answer
	}
	defer h.release()
	repo.objects.RLock()
	defer repo.objects.RUnlock()
	git := gitRunner{repo: repo, dir: repo.dir}
	mergeBases, err := git.local(ctx, "--no-replace-objects", "--no-lazy-fetch", "merge-base", "--all", "--", req.Base, req.Head)
	if err != nil {
		return answer
	}
	bases := strings.Fields(string(mergeBases))
	for _, id := range bases {
		if !reviewCommit(id, req.Head) {
			return answer
		}
	}
	switch len(bases) {
	case 0:
		return answer
	case 1:
		answer.MergeBase = bases[0]
	default:
		answer.Ambiguous = true
		return answer
	}
	if previousReady {
		_, err := git.local(ctx, "--no-replace-objects", "--no-lazy-fetch", "merge-base", "--is-ancestor", "--", req.Previous, req.Head)
		switch {
		case err == nil:
			answer.PreviousAncestor = new(true)
		case ExitedOne(err):
			answer.PreviousAncestor = new(false)
		}
	}
	return answer
}
