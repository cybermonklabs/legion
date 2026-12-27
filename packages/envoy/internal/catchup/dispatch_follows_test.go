package catchup

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestFollowsPageUsesTheEncodedByteBound(t *testing.T) {
	for _, text := range []string{strings.Repeat("x", 4000), strings.Repeat("\\", 4000), strings.Repeat("é", 2000), strings.Repeat("<", 4000)} {
		t.Run(text[:2], func(t *testing.T) {
			entries := make([]listenerwire.CatchupDispatchFollower, 200)
			for i := range entries {
				entries[i] = listenerwire.CatchupDispatchFollower{SessionID: fmt.Sprintf("ses_%04d", i), Removable: true, Topics: []string{"notifications." + text}}
			}
			page, err := followsPage(strings.Repeat("a", 32), entries)
			if err != nil {
				t.Fatal(err)
			}
			answer := listenerwire.CatchupDispatchFollowsAnswer{RequestID: strings.Repeat("a", 32), Result: page}
			body, err := listenerwire.EncodeCatchup(answer)
			if err != nil || len(body) > 524288 {
				t.Fatalf("page encoded %d bytes (%v), want at most 524288", len(body), err)
			}
			if len(page.Followers) == 0 || page.Cursor == "" {
				t.Fatalf("large list was not paged: %d entries", len(page.Followers))
			}
			n := len(page.Followers)
			larger := *page
			larger.Followers = append(slices.Clone(page.Followers), entries[n])
			larger.Cursor = entries[n].SessionID
			answer.Result = &larger
			if body, err := listenerwire.EncodeCatchup(answer); err == nil && len(body) <= 524288 {
				t.Fatalf("another entry fits in %d bytes", len(body))
			}
		})
	}
}
