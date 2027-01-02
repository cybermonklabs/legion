package conflicts

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchsettings"
)

// AncestryRequest asks whether Commit's history holds Ancestor in Repo, a commit holding itself.
type AncestryRequest struct {
	Repo     string `json:"repo"`
	Ancestor string `json:"ancestor"`
	Commit   string `json:"commit"`
}

func (AncestryRequest) secrets() []string { return nil }

// AncestryStatus is the worker's answer to an AncestryRequest. AncestryMissing says the worker's
// store cannot answer: it holds no store of the repository, is shallow, lacks either commit or an
// object of the history between them, or git failed. AncestryBusy says the worker read nothing: it
// had no free slot, or the store was being written. The caller then asks GitHub.
type AncestryStatus string

const (
	AncestryHolds       AncestryStatus = "holds"
	AncestryDoesNotHold AncestryStatus = "does_not_hold"
	AncestryMissing     AncestryStatus = "missing"
	AncestryBusy        AncestryStatus = "busy"
)

type ancestryAnswer struct {
	AncestryRequest
	Status AncestryStatus `json:"status"`
}

const ancestryBound = 5 * time.Second

// Ancestry answers req from the worker's store of the repository, which the merge window's own
// fetches fill. The worker never fetches objects for this request. A request the worker refuses, one
// with no exact repository or with ids that are not two full commit ids of one format, answers
// AncestryMissing with no call.
func (c *Client) Ancestry(ctx context.Context, req AncestryRequest) (AncestryStatus, error) {
	if dispatchsettings.CheckRepo(req.Repo) != nil || !reviewCommit(req.Commit, req.Commit) || !reviewCommit(req.Ancestor, req.Commit) {
		return AncestryMissing, nil
	}
	var got ancestryAnswer
	if err := c.post(ctx, "/v1/ancestry", req, &got); err != nil {
		return "", err
	}
	if got.AncestryRequest != req {
		return "", fmt.Errorf("the conflict worker returned ancestry for a different pair")
	}
	switch got.Status {
	case AncestryHolds, AncestryDoesNotHold, AncestryMissing, AncestryBusy:
		return got.Status, nil
	default:
		return "", fmt.Errorf("the conflict worker returned an unknown ancestry status")
	}
}

func (h *handler) ancestry(w http.ResponseWriter, r *http.Request) {
	var req AncestryRequest
	if !decode(w, r, &req) {
		return
	}
	if dispatchsettings.CheckRepo(req.Repo) != nil || !reviewCommit(req.Commit, req.Commit) || !reviewCommit(req.Ancestor, req.Commit) {
		http.Error(w, "an ancestry request needs an exact repository and two full commit ids of one format", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ancestryBound)
	defer cancel()
	repo, err := h.repository(req.Repo)
	if err != nil {
		http.Error(w, "the conflict worker cannot read this Git store now", http.StatusServiceUnavailable)
		return
	}
	busy := ancestryAnswer{AncestryRequest: req, Status: AncestryBusy}
	select {
	case h.slots <- struct{}{}:
	default:
		respond(w, busy)
		return
	}
	defer h.release()
	if !repo.objects.TryRLock() {
		respond(w, busy)
		return
	}
	defer repo.objects.RUnlock()
	status := repo.storedAncestry(ctx, req.Ancestor, req.Commit)
	if ctx.Err() != nil {
		http.Error(w, "the conflict worker ran out of time to read the Git store", http.StatusServiceUnavailable)
		return
	}
	respond(w, ancestryAnswer{AncestryRequest: req, Status: status})
}

func (r *repository) storedAncestry(ctx context.Context, ancestor, commit string) AncestryStatus {
	if _, err := os.Stat(filepath.Join(r.dir, "HEAD")); err != nil {
		return AncestryMissing
	}
	git := gitRunner{repo: r, dir: r.dir}
	if shallow, err := git.fileListGraph(ctx, "rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(string(shallow)) != "false" {
		return AncestryMissing
	}
	_, err := git.fileListGraph(ctx, "merge-base", "--is-ancestor", "--", ancestor, commit)
	switch {
	case err == nil:
		return AncestryHolds
	case ExitedOne(err):
		return AncestryDoesNotHold
	default:
		return AncestryMissing
	}
}
