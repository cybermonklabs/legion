package daemon

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestAPauseKeepsAClaimOfAnotherProjectsIssueAndHoldsItsNewWork(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	X := r.issue(1)
	r.seed(r.root(X, phase.Planning), r.running(X, claim.RoleArchitect, supervise.StateIdle))
	r.boot()
	r.controllerUp()

	const foreignIssue = "OTHERPROJECT-5"
	r.board.place(foreignIssue, "todo", "", false)
	foreign := r.d.spawn(api.SpawnRequest{Tree: foreignIssue, Issue: foreignIssue, Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait."})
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

	local := r.token(X, claim.RoleArchitect)
	original := map[claim.Token]supervise.Claim{local: r.claim(local), foreign: r.claim(foreign)}
	paused := r.pauseProject()
	for token, before := range original {
		r.settled(token)
		after := r.claim(token)
		if before.Locator == nil || !reflect.DeepEqual(after.Locator, before.Locator) ||
			after.Session != before.Session || after.Generation != before.Generation || r.rt.suspendedOf(token) != 0 {
			t.Fatalf("pause of %s changed %s's process: before %+v, after %+v", r.project, token, before, after)
		}
	}
	if stops := r.count(`select count(*) from project_pause_stops where pause_id = $1`, paused.ID); stops != 0 {
		t.Fatalf("fresh Pause wrote %d stops, want none", stops)
	}

	launches := len(r.rt.launches())
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims",
		api.SpawnRequest{Tree: "OTHERPROJECT-6", Issue: "OTHERPROJECT-6", Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait."}, true)
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &refusal)
	if status != http.StatusConflict || refusal.Code != "PROJECT_PAUSED" {
		t.Fatalf("a spawn of another project's issue while the project is paused = %d %s, want 409 PROJECT_PAUSED", status, strings.TrimSpace(string(body)))
	}
	for _, m := range r.supervisor().supervised() {
		if c := m.Published(); c.Issue == "OTHERPROJECT-6" {
			t.Fatalf("the daemon supervises %s after the refused spawn, want no machine of OTHERPROJECT-6 while the project is paused", c.Token)
		}
	}
	if rows := r.count(`select count(*) from claims where issue = 'OTHERPROJECT-6'`); rows != 0 {
		t.Fatalf("%d claims of OTHERPROJECT-6 after the refused spawn, want none while the project is paused", rows)
	}
	var got []waveLaunch
	if testwait.Holds(time.Second, testwait.Poll, func() bool {
		got = r.rt.launches()[launches:]
		return len(got) != 0
	}) {
		t.Fatalf("%d launches after the refused spawn (%+v), want none while the project is paused", len(got), got)
	}

	status, body = r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(foreign)+"/deliver", api.DeliverRequest{Task: "while paused"}, true)
	refusal.Code = ""
	_ = json.Unmarshal(body, &refusal)
	if status != http.StatusConflict || refusal.Code != "PROJECT_PAUSED" {
		t.Fatalf("a delivery to the live claim of another project's issue while paused = %d %s, want 409 PROJECT_PAUSED", status, strings.TrimSpace(string(body)))
	}
}
