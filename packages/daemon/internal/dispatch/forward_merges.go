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
