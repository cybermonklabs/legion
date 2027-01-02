//go:build testhooks

package conversations_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/agentstream"
	apiaccess "github.com/cybermonklabs/legion/dispatch/internal/api/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/horizontest"
)

func TestAnAgentViewEndsWithoutTheNoticeWhileTheDatabaseAnswers(t *testing.T) {
	t.Parallel()
	rig := newPrivacyRig(t, nil, true)
	client := rig.DialBuild(t, "dev", apitest.AsUser(bob))
	rig.Sockets(t, 1)
	rig.passAccessRefresh(t)
	rig.openAgentView(t, client, vaultAgent)
	rig.unlist(t, access.PrincipalPerson, bob)
	rig.passAccessRefresh(t)
	if reason := client.EndedAs(t, "agent"); reason != apiaccess.LiveEndedBehindForTest {
		t.Errorf("the view ended as %q, want %q", reason, apiaccess.LiveEndedBehindForTest)
	}
	apitest.WaitUntil(t, "the view to leave the agent's frames", func() bool { return rig.source.Viewers(vaultAgent) == 0 })
	client.SubscribeAgent(t, "agent", vaultAgent)
	if got := client.AgentFrame(t, "agent", apiaccess.AgentEventResponderForTest); got != noResponder {
		t.Errorf("the view opened again with %s, want %s", got, noResponder)
	}
}

func TestAPageGetsNothingWhileItsAccessCannotBeReadAndThenWhatItMissed(t *testing.T) {
	t.Parallel()
	database := &brokenDatabase{}
	rig := newPrivacyRig(t, database, true)
	pages := map[string]*feedPage{}
	for _, login := range []string{bob, "alice"} {
		pages[login] = rig.open(t, login)
		pages[login].subscribe(t, nil)
	}
	rig.Sockets(t, 2)
	rig.passAccessRefresh(t)
	before := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
	for _, page := range pages {
		page.through(t, before)
		page.forget()
	}
	rig.unlist(t, access.PrincipalPerson, bob)
	database.broken.Store(true)
	rig.passAccessRefresh(t)
	hidden := apitest.SeedEvents(t, rig.Database, rig.vault, 1, 0)
	last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
	for login, page := range pages {
		for range 2 {
			arrived := horizontest.WaitInProcess(t, "the end of "+login+"'s subscription while its access cannot be read", page.client.Arrival(), rig.Database)
			if arrived.Ended {
				t.Fatalf("%s's socket ended: %v", login, arrived.Err)
			}
			if ended, is := testserver.DecodeSocketFrame(t, arrived.Data).(apiaccess.LiveEnded); !is || ended.Reason != apiaccess.LiveEndedBehindForTest {
				t.Fatalf("%s's page got %s while its access could not be read", login, arrived.Data)
			}
			testserver.SendEventsSubscribe(t, page.client, "events", &page.cursor)
		}
	}
	database.broken.Store(false)
	for login, page := range pages {
		got := page.through(t, last)
		if slices.Contains(got, hidden) != (login == "alice") || !slices.Contains(got, last) {
			t.Errorf("%s got %v after the outage, want %d: %t and %d", login, got, hidden, login == "alice", last)
		}
		if login == bob && page.names("VAULT") {
			t.Errorf("bob's page names VAULT: %s", page.frames)
		}
	}
}

func TestNothingEndsWhileEverythingIsPublicAndItsAccessCannotBeRead(t *testing.T) {
	t.Parallel()
	database := &brokenDatabase{}
	rig := newPublicRig(t, database, true)
	page := rig.open(t, bob)
	page.subscribe(t, nil)
	page.forget()
	view := rig.DialBuild(t, "dev", apitest.AsUser(bob))
	rig.Sockets(t, 2)
	rig.openAgentView(t, view, openAgent)
	database.broken.Store(true)
	for range 3 {
		due := rig.fake.Now().Add(apiaccess.SocketAccessRefreshIntervalForTest)
		rig.fake.AwaitArmedAt(t, "the check of open sockets' access", due)
		rig.fake.Set(due)
		rig.fake.AwaitArmedAt(t, "the check after this one", due.Add(apiaccess.SocketAccessRefreshIntervalForTest))
	}
	last := apitest.SeedEvents(t, rig.Database, rig.public, 2, 0)
	got := page.through(t, last)
	rig.source.Publish(openAgent, agentstream.Frame(`{"v":1,"kind":"turn","from":"while the access cannot be read"}`))
	if frame := view.AgentFrame(t, "agent", "frame"); !strings.Contains(frame, "while the access cannot be read") {
		t.Errorf("the agent's view got %s", frame)
	}
	if page.ends != 0 || page.rereads != 0 || !slices.Contains(got, last-1) || !slices.Contains(got, last) {
		t.Errorf("the page got %v with %d ends and %d rereads, want %d and %d and nothing ended", got, page.ends, page.rereads, last-1, last)
	}
}
