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
// and the complete ConflictMerges inventory. Clean is the sole predicate from which the writer
// records the frozen ForwardRead.Clean verdict once when an answer is stored. BaseMergesOnly is
// the worker's second rule: From is an ancestor of To and every commit From..To that the base
// lacks is a merge of the base, whatever tree it records. BaseMergesOnly is nil where Dispatch's
// response holds no base_merges_only field, which a Dispatch built before the field sends: such an
// answer does not say. A Dispatch that has the field always sends it; behind it, a conflict worker
// built before the field reaches the daemon as an explicit false, so this daemon relies on a
// conflict worker that computes base_merges_only.
type ForwardMergeAnswer struct {
	Read             bool     `json:"read"`
	Base             string   `json:"base"`
	From             string   `json:"from"`
	To               string   `json:"to"`
	ForwardMergeOnly bool     `json:"forward_merge_only"`
	BaseMergesOnly   *bool    `json:"base_merges_only,omitempty"`
	ConflictMerges   []string `json:"conflict_merges"`
	Reason           string   `json:"reason,omitempty"`
}

func (a ForwardMergeAnswer) Clean() bool {
	return a.Read && a.Reason == "" && a.Base != "" && a.ForwardMergeOnly && a.ConflictMerges != nil && len(a.ConflictMerges) == 0
}

// Carries says whether the read found that only merges of the base lead From..To, whatever each
// changes, and whether the answer decides it (decided). It carries on BaseMergesOnly, or on
// ForwardMergeOnly, the stricter rule an older worker alone answers. It does not carry on a
// BaseMergesOnly of false. An answer that did not read the pair, or whose response holds no
// base_merges_only field and a ForwardMergeOnly of false, decides nothing.
func (a ForwardMergeAnswer) Carries() (carries, decided bool) {
	switch {
	case !a.Read || a.Reason != "":
		return false, false
	case a.ForwardMergeOnly || a.BaseMergesOnly != nil && *a.BaseMergesOnly:
		return true, true
	case a.BaseMergesOnly != nil:
		return false, true
	default:
		return false, false
	}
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
