package daemon

import (
	"regexp"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestATaskDisplayNameThatIsNoVolumeNameRunsInASlotOfAValidName(t *testing.T) {
	t.Parallel()
	volumeName := regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	for _, display := range []string{"Data Prober", "data_prober"} {
		slot := claim.Agent(taskSlotName(display))
		for _, prefix := range claim.SlotVolumePrefixes {
			if volume := claim.SlotVolume(prefix, slot); !volumeName.MatchString(volume) {
				t.Errorf("the task display name %q names the volume %q, which is not a valid volume name", display, volume)
			}
		}
		if _, err := claim.AgentToken("legion", "LEGION-1", slot); err != nil {
			t.Errorf("the task display name %q gives the slot %q, which no claim can name: %v", display, slot, err)
		}
	}
	if slot := taskSlotName("prober"); slot != "prober" {
		t.Errorf("the valid agent key prober runs in the slot %q, want prober", slot)
	}
}
