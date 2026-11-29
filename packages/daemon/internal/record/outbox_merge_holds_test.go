package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// A change of the merge holds reaches the architect as a merge-holds-changed notice and the
// merger as a merger-holds-changed message, and both name the same facts: the project and its
// document, which the role reads again (what it does with a hold or with none is its prompt's). The
// merger's message names its own issue. Neither record carries a word of prose, so none names
// READY, which no merger prompt may name.
func TestAMergeHoldsChangeTellsTheRoleToReadTheDocumentAgain(t *testing.T) {
	const document = "dispatch://LEGION/artifact/merge-holds-md"
	if got := MergeHoldsDocumentRef("LEGION"); got != document {
		t.Fatalf("the document of project LEGION is %q, want %q", got, document)
	}
	message := MergeHoldsChanged{Project: "LEGION"}.Record("LEGION-208")
	want := texts.MergerHoldsChangedRecord{RoleHead: texts.RoleHead{Kind: texts.MergerHoldsChanged, Issue: "LEGION-208"}, Project: "LEGION", Document: document}
	if message != want {
		t.Fatalf("the merger's message = %+v, want %+v", message, want)
	}
	notice, err := NoticeOf(texts.MergeHoldsChangedRecord{NoticeHead: texts.NoticeHead{Kind: texts.MergeHoldsChanged, Issue: "LEGION-208"},
		Phase: phase.Accepting, Project: "LEGION", Document: MergeHoldsDocumentRef("LEGION")})
	if err != nil {
		t.Fatalf("the architect's notice does not read as a notice: %v", err)
	}
	if notice.Kind != texts.MergeHoldsChanged || notice.Project != "LEGION" || notice.Document != document || notice.Phase != phase.Accepting {
		t.Fatalf("the architect's notice = %+v, want kind %s, project LEGION, document %s and phase accepting", notice, texts.MergeHoldsChanged, document)
	}
	if notice.Reason != "" {
		t.Errorf("the architect's notice carries the reason %q, want none: its facts are its fields", notice.Reason)
	}
}
