package prompts

import (
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func composed(t *testing.T, composer *Composer, role claim.Role, isRoot bool) string {
	t.Helper()
	parts, err := composer.Compose(role, isRoot)
	if err != nil || len(parts.RolePromptPaths) != 1 {
		t.Fatalf("compose %s = %+v, %v; want one assembled text", role, parts, err)
	}
	body, err := os.ReadFile(parts.RolePromptPaths[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestEachModeKeepsOnlyItsOwnLinesAndTheA2ComposerComposesTheA2Texts(t *testing.T) {
	t.Parallel()
	composer, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a1Merger, a2Merger := composed(t, composer, claim.RoleMerger, false), composed(t, composer.ForMode(modeA2), claim.RoleMerger, false)
	a1Architect, a2Architect := composed(t, composer, claim.RoleArchitect, true), composed(t, composer.ForMode(modeA2), claim.RoleArchitect, true)
	for name, text := range map[string]string{"A1 merger": a1Merger, "A2 merger": a2Merger, "A1 architect": a1Architect, "A2 architect": a2Architect} {
		if strings.Contains(text, "<!-- mode:") {
			t.Errorf("the %s text keeps a mode marker", name)
		}
	}
	if !strings.Contains(a1Merger, "handoff_complete") || strings.Contains(a1Merger, "pull_request.finalized") {
		t.Error("the A1 merger text lacks its handoff or holds the A2 finalized wait")
	}
	if strings.Contains(a2Merger, "call `handoff_complete` with a summary naming") || !strings.Contains(a2Merger, "pull_request.finalized") {
		t.Error("the A2 merger text holds the A1 handoff or lacks the finalized wait")
	}
	if !strings.Contains(a2Architect, "You hold custody of an A2 issue") || strings.Contains(a1Architect, "custody of an A2 issue") {
		t.Error("the A2 architect text is not architect-a2.md, or the A1 architect text holds it")
	}
	if composer.ForMode("a1") != composer || composer.ForMode("") != composer {
		t.Error("ForMode of a1 or of no mode is not the A1 composer")
	}
	if _, err := composer.ForMode(modeA2).Compose(claim.RoleRetro, false); err != nil {
		t.Errorf("the A2 composer composes no retro: %v", err)
	}
	if _, err := composer.Compose(claim.RoleRetro, false); err == nil {
		t.Error("the A1 composer composes a retro, which only a plan defines in A1")
	}
}
