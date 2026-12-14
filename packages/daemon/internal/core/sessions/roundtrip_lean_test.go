package sessions_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
	"github.com/sjawhar/legion/daemon/internal/core/sessions/leancopy"
)

const roundTripSeed = 6532

func linkedAvailable() bool { return leanlink.Available }

func linked(t *testing.T) {
	t.Helper()
	if !linkedAvailable() {
		t.Skip("built without the tags leancopy and cgo: no Lean copy is linked")
	}
}

func TestCodecAgreesWithLean(t *testing.T) {
	linked(t)
	for _, ty := range leancopy.Types {
		t.Run(ty.Name, func(t *testing.T) {
			if err := ty.Check(leancopy.Copy, 200, roundTripSeed); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A Go writer and reader of Agent that agree with each other and swap Key and Issue: only the marks
// tell them from the copy, and the round trip names the first value.
func TestCodecAgreesWithLean_PlantedFault(t *testing.T) {
	linked(t)
	kind := -1
	for i, ty := range leancopy.Types {
		if ty.Name == "Agent" {
			kind = i
		}
	}
	put := func(w *leancodec.Writer, a sessions.Agent) {
		a.Key, a.Issue = a.Issue, a.Key
		leancopy.PutAgent(w, a)
	}
	get := func(r *leancodec.Reader) sessions.Agent {
		a := leancopy.GetAgent(r)
		a.Key, a.Issue = a.Issue, a.Key
		return a
	}
	agents := []sessions.Agent{{Key: "c1", Issue: "INFRA-1", Proc: sessions.ProcReady}}
	err := leancodec.RoundTrip(leancopy.Copy, uint32(kind), agents, put, get, leancopy.MarkAgent)
	if err == nil {
		t.Fatal("the round trip passed an Agent writer and reader that swap Key and Issue")
	}
	if !strings.Contains(err.Error(), "value 0 of type") || !strings.Contains(err.Error(), "Key:c1#3") {
		t.Fatalf("the round trip failed as %q, want it to name value 0 and the swapped field", err)
	}
}
