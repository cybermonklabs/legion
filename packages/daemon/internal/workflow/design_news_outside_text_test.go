package workflow

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestNewsNamesTheTextOutsideEverySectionWithoutPlacingItBeforeTheFirstSection(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"moved", "changed"} {
		t.Run(change, func(t *testing.T) {
			text := RenderNews(News{
				Audience: record.AudienceHolder, Tree: "LEGION-208", Issue: "LEGION-208", Phase: phase.Reviewing,
				Items: []NewsChange{{Step: record.DesignStepSpec, Changes: record.DesignChanges{
					VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: 3, To: 5}, State: record.DesignChangesRead,
					Sections: []record.SectionChange{{Heading: "", Occurrence: 0, Change: change}, {Heading: "Design", Occurrence: 0, Change: "changed"}},
				}}},
			})
			t.Logf("the news of the text outside every section %s:\n%s", change, text)
			if !strings.Contains(text, `"Design" changed`) {
				t.Fatalf("the news does not name the Design section (the control):\n%s", text)
			}
			if strings.Contains(text, "before the first section") {
				t.Fatalf("the news places the text outside every `##` section before the first section, where a `#` heading's run can stand anywhere:\n%s", text)
			}
		})
	}
}
