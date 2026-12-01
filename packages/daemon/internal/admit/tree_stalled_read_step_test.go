package admit

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// No operation of the controller's `legion` tool moves an issue back a phase, so the tree-stalled
// notice offers no such move, and R8 of dispatch://INFRA-3686 ("a fact or a step that it has the
// text give stays as a field") keeps the read step and the two choices as fields: the step to
// take first in `first` (texts.TreeStalledFirst), and in `decide` the choices to ask a role what
// it waits on and to move the tree's root to backlog (texts.TreeStalledChoices).
func TestATreeStalledNoticeTellsTheControllerToReadTheTreeAsAField(t *testing.T) {
	members := []record.Issue{
		{Key: "LEGION-1230", Tree: "LEGION-1230", Phase: phase.Reviewing},
		{Key: "LEGION-1231", Tree: "LEGION-1230", Phase: phase.Testing},
	}
	notice := TreeStalledNotice("LEGION-1230", record.TreeQuiet{Quiet: 6 * time.Hour}, members, nil)
	if !slices.Equal(notice.Decide, []string{texts.DecideAskRole, texts.DecideBacklog}) {
		t.Fatalf("the tree-stalled notice decides among %q; want the two choices main keeps since #4622: ask a role what it waits on, move the tree's root to backlog", notice.Decide)
	}
	encoded, err := json.Marshal(notice)
	if err != nil {
		t.Fatalf("encode the tree-stalled notice: %v", err)
	}
	var payload any
	if err := json.Unmarshal(encoded, &payload); err != nil {
		t.Fatalf("decode %s: %v", encoded, err)
	}
	for _, value := range readStepValues(payload) {
		if strings.Contains(value, "read") && strings.Contains(value, "tree") {
			return
		}
	}
	t.Errorf("the tree-stalled notice is %s: its fields name the choices R5 gives (`decide`) and nothing says to read the tree first, "+
		"which R5 has the notice tell the controller (\"read the tree and decide\") and main's notice said (\"Read the tree and decide what it needs.\")",
		encoded)
}

// readStepValues is every string a decoded JSON payload holds, in its values and in the elements of
// its lists, at any depth.
func readStepValues(payload any) []string {
	switch value := payload.(type) {
	case string:
		return []string{value}
	case []any:
		var all []string
		for _, element := range value {
			all = append(all, readStepValues(element)...)
		}
		return all
	case map[string]any:
		var all []string
		for _, element := range value {
			all = append(all, readStepValues(element)...)
		}
		return all
	}
	return nil
}
