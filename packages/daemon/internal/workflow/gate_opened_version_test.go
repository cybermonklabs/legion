package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// A gate-moved message of an opening on an approval of the version it opens at names the version of
// `document` that a person approved in `version`, and says that the gate is open and the merge
// released. dispatch://INFRA-3686's R2:
// "The fields are those of the kind, the issue, the act, the actor, the time, the references (a
// `dispatch://` link for each Dispatch item), the versions and the state that the reader acts on".
func TestAGateOpeningMessageNamesTheVersionAPersonApprovedAndReleasesTheMerge(t *testing.T) {
	t.Parallel()
	opened := GateMovedMessage("LEGION-1", record.DesignStepSpec, "0a6c2a3e-6f3b-4d55-9b1c-2a7d1f0e9c11", 4, true)
	if opened.Gate != texts.GateOpened || opened.Version != 4 || opened.Merge != texts.MergeReleased {
		t.Fatalf("the opening's gate-moved message is %+v; want gate open at version 4 with the merge released", opened)
	}
}
