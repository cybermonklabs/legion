package leancopy

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

const seed = 6532

func TestCodecRoundTrip(t *testing.T) {
	for _, ty := range Types {
		t.Run(ty.Name, func(t *testing.T) {
			if err := ty.Local(200, seed); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A writer that drops one nested field: the values fill every field, so the round trip sees it.
func TestCodecRoundTrip_PlantedFault(t *testing.T) {
	put := func(w *leancodec.Writer, a sessions.Agent) {
		a.Told.Owner = ""
		PutAgent(w, a)
	}
	err := localRoundTrip(Values[sessions.Agent](50, seed), put, GetAgent)
	if err == nil || !strings.Contains(err.Error(), "read back") {
		t.Fatalf("the round trip gave %v for a writer that drops Agent.Told.Owner", err)
	}
}
