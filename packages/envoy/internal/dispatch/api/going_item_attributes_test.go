package api

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGoingDocumentPassagesOmitPlanBindingsBeforeCutting(t *testing.T) {
	for _, attribute := range []string{"needs", "issue"} {
		t.Run(attribute, func(t *testing.T) {
			var passages []string
			for _, value := range []string{"umbraflint", "brackenstone"} {
				db := storetest.Open(t)
				opening := ":::plan_task{#build "+attribute+"=\"dispatch://PRIV-1/"+strings.Repeat(value, 40)+"\"}\n"
				body := "Build the cinnabar compass."
				seeded := seedBlockDocument(t, db.Pool, opening+body+"\n:::\n", len([]rune(opening)), len([]rune(body)))
				hit := seeded.blockHit(body)
				texts, _, err := goingItemText(t.Context(), db.Pool, goingTestViewer, []going.Hit{hit}, 600)
				if err != nil {
					t.Fatal(err)
				}
				passages = append(passages, texts[hit.Key()].Passage)
				if strings.Contains(passages[len(passages)-1], value) || !strings.Contains(passages[len(passages)-1], body) {
					t.Errorf("passage %q must hold its body and no plan binding", passages[len(passages)-1])
				}
			}
			if passages[0] != passages[1] {
				t.Errorf("passages differ: %q and %q", passages[0], passages[1])
			}
		})
	}
}
