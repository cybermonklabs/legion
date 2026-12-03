package prompts

import (
	"strings"
	"testing"
)

// The notice of a failed owner of an acceptance carries the daemon's restart as a field alone
// (owner_restart, texts.WorkerDiedRecord), so what each reader does where the owner fails at each
// start for a cause that stays is its prompt's. The architect above a child stops its task
// (stop_task) or, where stop_task answers PLAN_NOT_TAKEN, asks a person whether to park the child,
// since an architect writes backlog only when a person asked for it. The controller asks whether to
// park a root, since it writes a root's backlog only on a person's word. Neither prompt orders a
// backlog write for it.
func TestAFailingOwnerIsStoppedByAskingAPersonWhetherToParkIt(t *testing.T) {
	architect, err := goParts.ReadFile("go/architect-common.md")
	if err != nil {
		t.Fatalf("read the architect's common part: %v", err)
	}
	for _, tc := range []struct {
		name, text, asks, orders string
	}{
		{"the architect above a child", string(architect), "ask a person whether to park the child", "move the child to `backlog`"},
		{"the controller of a root", rolePart(t, "controller-root.md"), "ask whether to park the root", "move the root to `backlog`"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var paragraph string
			for line := range strings.Lines(tc.text) {
				if strings.Contains(line, "`owner_restart: queued`") {
					paragraph = line
				}
			}
			if paragraph == "" {
				t.Fatal("no paragraph says what owner_restart: queued means")
			}
			if !strings.Contains(paragraph, tc.asks) || strings.Contains(paragraph, tc.orders) {
				t.Errorf("the paragraph on owner_restart = %q, want it to say %q and never %q", paragraph, tc.asks, tc.orders)
			}
		})
	}
}
