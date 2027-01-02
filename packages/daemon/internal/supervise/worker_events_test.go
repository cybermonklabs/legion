package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type storedResult struct {
	sent     fake.Prompt
	facts    []string
	attempts int
	joined   []string
	ids      []string
}

type imageRuntime struct {
	*fake.Runtime
	images map[string]string
}

func (r imageRuntime) WorkerImageReference(issue string) (string, bool) {
	image, found := r.images[issue]
	return image, found
}

func TestRegistrationKeepsThePodsWorkerImageAndTakesAnUnreadOne(t *testing.T) {
	for _, tc := range []struct {
		name   string
		images map[string]string
		want   string
	}{
		{"read", map[string]string{"LEGION-209": "worker:v1"}, "worker:v1"},
		{"unread", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			h.deps.Runtime = imageRuntime{Runtime: h.rt, images: tc.images}
			c := queuedClaim()
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.launch()
			h.connect()
			h.register()
			if got := h.store.load(h.token).SessionRun.WorkerImage; got != tc.want {
				t.Fatalf("the registered launch's image = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLaunchMetadataSurvivesDaemonRestartBeforeRegistration(t *testing.T) {
	h := newBareHarness(t)
	h.deps.WorkerRelease = "v1"
	c := queuedClaim()
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.launch()
	h.restart()
	h.connect()
	h.register()
	stored := h.store.load(h.token)
	if stored.SessionRun.WorkerRelease != "v1" || stored.SessionRun.WorkerModel != "@default" {
		t.Fatalf("registered launch metadata = %+v", stored.SessionRun)
	}
}

func TestAPlanDefinedRolesLaunchKeepsItsModel(t *testing.T) {
	const planned claim.Role = "code-checker"
	h := newBareHarness(t)
	h.deps.WorkerRelease = "v1"
	h.token = claim.Token("legion-legion-legion-209-" + planned)
	h.specs.runsPlanRole("claude-opus-4-5")
	c := queuedClaim()
	c.Token, c.Role = h.token, planned
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	if run := h.claim().SessionRun; run.WorkerModel != "claude-opus-4-5" || run.WorkerRelease != "v1" {
		t.Fatalf("the launch kept %+v, want the plan's model claude-opus-4-5 and the daemon's release", run)
	}
}
func factsOf(events []workerevent.Event, send string) []string {
	var facts []string
	for _, event := range events {
		if event.Send == send {
			facts = append(facts, event.Kind+":"+event.Reason+event.Outcome)
		}
	}
	return facts
}

const (
	readDelivered    = "delivered"
	readNotDelivered = "not delivered"
	readUnknown      = "unknown"
)

func sendReading(events []workerevent.Event, send string) string {
	var took, refused bool
	for _, fact := range factsOf(events, send) {
		switch {
		case fact == "prompt_result:sent", fact == "prompt_confirmed:":
			took = true
		case fact == "prompt_result:timeout", fact == "prompt_result:closed", strings.HasPrefix(fact, "prompt:"):
		case strings.HasPrefix(fact, "prompt_result:"), strings.HasPrefix(fact, "prompt_refused:"):
			refused = true
		}
	}
	switch {
	case refused:
		return readNotDelivered
	case took:
		return readDelivered
	}
	return readUnknown
}

func delivered(events []workerevent.Event, send string) bool {
	return sendReading(events, send) == readDelivered
}

func unknown(events []workerevent.Event, send string) bool {
	return len(factsOf(events, send)) > 0 && sendReading(events, send) == readUnknown
}
