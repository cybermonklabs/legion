//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"time"
)

type rankAcross struct {
	Order []struct {
		Issue      string `json:"issue"`
		Inherits   bool   `json:"inherits"`
		RankSource string `json:"rank_source"`
	} `json:"order"`
	Unread *struct {
		Reason string `json:"reason"`
	} `json:"unread"`
	ReadAt time.Time `json:"read_at"`
}

func (a rankAcross) keys() []string {
	keys := make([]string, 0, len(a.Order))
	for _, entry := range a.Order {
		keys = append(keys, entry.Issue)
	}
	return keys
}

func (b *rankBoardRig) across(keys ...string) rankAcross {
	b.t.Helper()
	const path = "/api/v1/delivery-rank"
	status, body := dispatchAnswerWith(b.t, b.server.base, http.MethodPost, path, map[string][]string{"issues": keys}, bearing(b.server.token))
	var answer rankAcross
	if err := json.Unmarshal(body, &answer); status != http.StatusOK || err != nil || answer.ReadAt.IsZero() {
		b.t.Fatalf("POST %s for %v: HTTP %d %s (%v)", path, keys, status, body, err)
	}
	b.note("POST %s for %v: %s", path, keys, body)
	return answer
}

func (b *rankBoardRig) ordered(answer rankAcross, want []scratchIssue) []string {
	b.t.Helper()
	got, keys := answer.keys(), issueKeys(want)
	if answer.Unread != nil || !slices.Equal(got, keys) {
		b.t.Fatalf("the answer across projects lists %v (unread %+v), want %v", got, answer.Unread, keys)
	}
	for _, entry := range answer.Order {
		if entry.Inherits || entry.RankSource != "" {
			b.t.Fatalf("the answer across projects says %s inherits %v from %q, want its own rank", entry.Issue, entry.Inherits, entry.RankSource)
		}
	}
	return got
}

func legionPlanted92() {
	x := 92
	x = x // planted 92
	_ = x
}
