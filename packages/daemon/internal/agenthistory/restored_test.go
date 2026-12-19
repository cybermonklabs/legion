package agenthistory

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A claim the daemon loads at boot with a recorded session is the daemon's own record of an agent
// it ran, before it recorded registrations among them: Recorder.Restore records it as a scanned
// conversation of that agent where the table holds none of the session, started when the claim was
// last ready, so the mirror's boot batch writes its registry entry. The controls: a session the
// table already holds as a registration keeps the row its registration wrote, a claim with no
// session records nothing, and a second restore of the same claims writes nothing more.
func TestTheRecorderRestoresTheSessionOfALoadedClaimTheTableLacks(t *testing.T) {
	st, _ := migratedStore(t)
	registered := registerFirst(t, st)
	ready := backfillNow.Add(-3 * time.Hour)
	recorder := Recorder{Store: st, Harness: func(claim.Role) runtime.Backend { return runtime.BackendOmp },
		Now: func() time.Time { return backfillNow }, Log: (&logs{}).logger()}
	ctx := context.Background()

	reviewer := supervise.Claim{Token: token(t, "LEGION-9", claim.RoleReviewer), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-9",
		Role: claim.RoleReviewer, Session: "ses-reviewer", SessionFile: "/sessions/ses-reviewer.jsonl", LastReady: ready}
	controller := supervise.Claim{Token: claim.ControllerToken(legionProject), Project: legionProject, Role: claim.RoleController,
		Session: "ses-controller", SessionFile: "/sessions/ses-controller.jsonl"}
	again := supervise.Claim{Token: registered.Token, Project: legionProject, Tree: "LEGION-1", Issue: registered.Issue, Role: registered.Role,
		Session: registered.Session, SessionFile: "/elsewhere.jsonl", LastReady: ready}
	unregistered := supervise.Claim{Token: token(t, "LEGION-10", claim.RoleTester), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-10", Role: claim.RoleTester}
	claims := []supervise.Claim{reviewer, controller, again, unregistered}
	recorder.Restore(ctx, legionProject, claims)
	recorder.Now = func() time.Time { return backfillNow.Add(time.Hour) }
	recorder.Restore(ctx, legionProject, claims)

	rows, err := st.AgentConversations(ctx, legionProject)
	if err != nil {
		t.Fatal(err)
	}
	bySession := map[string]store.AgentConversation{}
	for _, row := range rows {
		bySession[row.Session] = row
	}
	if len(rows) != 3 {
		t.Fatalf("conversations = %+v; want the registered one, the reviewer's and the controller's", rows)
	}
	if got := bySession["ses-reviewer"]; got.Source != store.ConversationScanned || got.Token != reviewer.Token || !got.StartedAt.Equal(ready) ||
		got.Location != reviewer.SessionFile {
		t.Fatalf("the reviewer's conversation = %+v; want it scanned under its token, started when it was last ready, at its file", got)
	}
	if got := bySession["ses-controller"]; got.Source != store.ConversationScanned || got.Token != controller.Token || got.Issue != "" ||
		!got.StartedAt.Equal(backfillNow) {
		t.Fatalf("the controller's conversation = %+v; want it scanned under its token on no issue, started now since it was never ready", got)
	}
	if got := bySession[registered.Session]; got.Source != store.ConversationRegistered || got.Location != registered.Location ||
		!got.StartedAt.Equal(registered.StartedAt) {
		t.Fatalf("the registered conversation = %+v; want it as its registration wrote it, %+v", got, registered)
	}
}
