package daemon

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAPauseStopsAndHoldsAClaimOfAnotherProjectsIssue(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	X := r.issue(1)
	r.seed(r.root(X, phase.Planning), r.running(X, claim.RoleArchitect, supervise.StateIdle))
	r.boot()
	r.controllerUp()

	const foreignIssue = "OTHERPROJECT-5"
	r.board.place(foreignIssue, "todo", "", false)
	foreign := r.d.spawn(api.SpawnRequest{Tree: foreignIssue, Issue: foreignIssue, Role: claim.RoleArchitect, Prompt: "Reply ready and wait."})
	testwait.Eventually(t, "the spawn of another project's issue to launch", func() bool { return len(r.rt.launchesOf(foreign)) == 1 })
	launched := r.claim(foreign)
	session := "ses-other-project"
	r.handle(foreign, supervise.StreamHello{Claim: foreign, Generation: launched.Generation})
	r.handle(foreign, supervise.RequestRegister{Claim: foreign, Generation: launched.Generation, Session: session,
		SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()})
	r.handle(foreign, supervise.RequestReady{Claim: foreign, Generation: launched.Generation, Session: session})
	testwait.Eventually(t, "the spawn's agent to be ready", func() bool {
		state := r.claim(foreign).State
		return state == supervise.StateReady || state == supervise.StateIdle
	})

	r.pauseProject()
	r.awaitState(r.token(X, claim.RoleArchitect), supervise.StateSuspended, "the pause stops the project's own idle architect")
	if !testwait.Holds(testwait.Bounded(t, 10*time.Second, time.Second), testwait.Poll, func() bool {
		return r.claim(foreign).State == supervise.StateSuspended
	}) {
		c := r.claim(foreign)
		t.Fatalf("the spawn of %s is %s ten seconds into the pause, want it stopped: the daemon runs it, so the pause stops it (R2)", foreignIssue, c.State)
	}

	launches := len(r.rt.launches())
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims",
		api.SpawnRequest{Tree: "OTHERPROJECT-6", Issue: "OTHERPROJECT-6", Role: claim.RoleArchitect, Prompt: "Reply ready and wait."}, true)
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &refusal)
	if status != http.StatusConflict || refusal.Code != "PROJECT_PAUSED" {
		t.Fatalf("a spawn of another project's issue while the project is paused = %d %s, want 409 PROJECT_PAUSED", status, strings.TrimSpace(string(body)))
	}
	// The pause's refusal comes before the spawn creates its claim or its machine
	// (api's refusedWhilePaused), and no launch comes without a claim's machine: so the refused
	// spawn left no machine and no claim behind it, and nothing can launch it.
	for _, m := range r.supervisor().supervised() {
		if c := m.Published(); c.Issue == "OTHERPROJECT-6" {
			t.Fatalf("the daemon supervises %s after the refused spawn, want no machine of OTHERPROJECT-6 while the project is paused", c.Token)
		}
	}
	if rows := r.count(`select count(*) from claims where issue = 'OTHERPROJECT-6'`); rows != 0 {
		t.Fatalf("%d claims of OTHERPROJECT-6 after the refused spawn, want none while the project is paused", rows)
	}
	if got := r.rt.launches()[launches:]; len(got) != 0 {
		t.Fatalf("%d launches after the refused spawn (%+v), want none while the project is paused", len(got), got)
	}

	status, body = r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(foreign)+"/deliver", api.DeliverRequest{Task: "while paused"}, true)
	refusal.Code = ""
	_ = json.Unmarshal(body, &refusal)
	if status != http.StatusConflict || refusal.Code != "PROJECT_PAUSED" {
		t.Fatalf("a delivery to the stopped claim of another project's issue while paused = %d %s, want 409 PROJECT_PAUSED", status, strings.TrimSpace(string(body)))
	}
}
