package supervise_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAMergersTextKeepsAQueuedHeadInPlaceWithoutASecondEntry(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"with a handoff": supervise.MergingTask("Merge it.", "LEGION-7", false),
		"by command":     supervise.MergingTaskByCommand("Merge it.", "LEGION-7", false),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, rule := range []string{
				"Leave queued entries in place.",
				"A head that left the queue goes in again only in the cases below",
			} {
				if !strings.Contains(text, rule) {
					t.Errorf("the merger's text %s does not keep a queued head in place: it lacks %q:\n%s", name, rule, text)
				}
			}
		})
	}
}
