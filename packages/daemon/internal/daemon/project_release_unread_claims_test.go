package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

// TestAReleaseThatCannotReadItsClaimsAtItsEndCannotTellWhetherTheBootStartsThem reads the controller's line of a
// release whose every read of the claims at its end failed. The release cannot tell how the claim stands, so it
// cannot tell whether the next boot starts it either, and the line says so with bootStartUnknown. Where the read
// answers, the same line says the boot starts the controller, and the release knows it.
func TestAReleaseThatCannotReadItsClaimsAtItsEndCannotTellWhetherTheBootStartsThem(t *testing.T) {
	t.Parallel()
	controller := claim.ControllerToken("legion")
	for _, tc := range []struct {
		name                    string
		fails                   int
		wantEnded               api.ReleasedClaimEnd
		wantStarts, wantUnknown bool
	}{
		{name: "every read of the claims at the end fails", fails: projectReleaseTries, wantUnknown: true},
		{name: "the read of the claims at the end answers", wantEnded: api.ReleasedClaimStopped, wantStarts: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			records := &releaseRecord{claimsFails: tc.fails}
			release := releaseTheController(t, records, controllerPods())
			line := releaseClaimLine(t, release, controller)
			if line.Ended != tc.wantEnded || line.BootStarts != tc.wantStarts || line.BootStartUnknown != tc.wantUnknown {
				t.Fatalf("the controller's line is %+v, want it ended %q, the next boot starting it %t, and that not known %t",
					line, tc.wantEnded, tc.wantStarts, tc.wantUnknown)
			}
			if tc.wantUnknown && !strings.Contains(line.Detail, "how it stands is not known") {
				t.Fatalf("the controller's line has the detail %q, want it to say how the claim stands is not known", line.Detail)
			}
			if reads := records.claimReads(); reads != max(tc.fails, 1) {
				t.Fatalf("the claims were read %d times at the end, want %d", reads, max(tc.fails, 1))
			}
		})
	}
}
