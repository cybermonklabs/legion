package launcher

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A stop whose generation is not done once its kill is sent — its wait never closes done, as a
// generation whose last output line waits on a container log that takes no write never does —
// answers once generationKillWait has passed, with an error naming the generation, so the role's
// command loop goes on and the daemon is answered (endGeneration). The answer is not remembered
// under the stop's id: the same stop sent again asks again rather than reading a refusal that the
// generation's later end made false. The process here is a real one, ended by the stop's SIGTERM
// and never reaped, so nothing but the bound can end the wait.
func TestAStopWhoseGenerationOutlivesItsKillAnswersNamingIt(t *testing.T) {
	// Not parallel: it writes the package variable generationKillWait, which every stop reads.
	previous := generationKillWait
	generationKillWait = 50 * time.Millisecond
	t.Cleanup(func() { generationKillWait = previous })
	cmd := exec.Command("sleep", "300")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	m := &manager{role: "tester", namespaced: true, requests: map[string]request{}}
	m.child = &child{generation: 7, pid: cmd.Process.Pid, process: cmd.Process, done: make(chan struct{})}
	stop := shimwire.LauncherStop{ID: "stop-7", Generation: 7, GraceMs: 10}

	answered := make(chan shimwire.LauncherStopResult, 1)
	go func() { answered <- m.stop(stop) }()
	result := testwait.ReceiveWithin(t, 10*time.Second, "the stop's answer",
		"the stop waits without bound on a generation whose wait never ends", answered)
	if result.OK || !strings.Contains(result.Error, "generation 7") || !strings.Contains(result.Error, "did not end") {
		t.Fatalf("the stop answered %+v, want a refusal naming generation 7 that did not end after its kill", result)
	}
	m.mu.Lock()
	_, remembered := m.requests[stop.ID]
	still := m.child
	m.mu.Unlock()
	if remembered {
		t.Errorf("the refusal is remembered under %s, want the same stop to ask again", stop.ID)
	}
	if still == nil || still.generation != 7 {
		t.Errorf("the role records %+v, want generation 7 still: its wait has not reported its end", still)
	}
}
