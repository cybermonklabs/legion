package dispatch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ForwardMergeAnswer is Dispatch's read of one pair through the merge window's conflict worker.
// Read distinguishes a valid false verdict from a failure; a read requires the resolved Base
// and the complete ConflictMerges inventory.
type ForwardMergeAnswer struct {
	Read             bool     `json:"read"`
	Base             string   `json:"base"`
	From             string   `json:"from"`
	To               string   `json:"to"`
	ForwardMergeOnly bool     `json:"forward_merge_only"`
	BaseMergesOnly   bool     `json:"base_merges_only"`
	ConflictMerges   []string `json:"conflict_merges"`
	Reason           string   `json:"reason,omitempty"`
}

// Carries says whether an approval of From stands at To: every commit To adds over From that the
// base lacks merges the base forward, with or without a resolved conflict. Either rule proves it,
// as the merge window's carry reads them, so a Dispatch or a worker that predates
// base_merges_only still carries a clean merge through forward_merge_only.
func (a ForwardMergeAnswer) Carries() bool {
	return a.Read && (a.ForwardMergeOnly || a.BaseMergesOnly)
}

// forwardMergeTimeout leaves one minute for the App's access and branch reads around the
// conflict client's five-minute bound. The caller's shorter deadline still wins. Other calls
// keep requestTimeout; the copy preserves transport, authentication and request headers.
const forwardMergeTimeout = 6 * time.Minute

func (c *HTTPClient) ForwardMerges(ctx context.Context, repo, base, from, to string) (ForwardMergeAnswer, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return ForwardMergeAnswer{}, fmt.Errorf("read forward merges: %q is not owner/repo", repo)
	}
	query := url.Values{"base": {base}, "from": {from}, "to": {to}}
	path := "/api/v2/repositories/" + url.PathEscape(owner) + "/" + url.PathEscape(name) + "/forward-merge?" + query.Encode()
	local := *c
	local.timeout = forwardMergeTimeout
	var answer ForwardMergeAnswer
	if err := local.request(ctx, http.MethodGet, path, nil, &answer); err != nil {
		return ForwardMergeAnswer{}, err
	}
	if answer.From != from || answer.To != to {
		return ForwardMergeAnswer{}, errors.New("Dispatch's forward-merge answer did not name the requested pair")
	}
	if (answer.Read && (answer.Base == "" || answer.ConflictMerges == nil || answer.Reason != "")) || (!answer.Read && answer.Reason == "") {
		return ForwardMergeAnswer{}, errors.New("Dispatch's forward-merge answer omitted its resolved base, inventory or not-read reason")
	}
	return answer, nil
}
