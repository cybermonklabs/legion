package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A reply is stored in one form for words that a hidden item holds and for words it does not, so
// the form tells its reader nothing of the item.
func TestAReplysLinkSaysNothingOfAnItemItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	hidden := rig.issue(t, privateTestProject, "Rotate the harbour keys", nil)
	visible := rig.issue(t, brokerTestProject, "Parent of the change", nil)
	created := func(path string, body map[string]any) string {
		response := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+hidden+path, body)
		if response.Code != http.StatusCreated {
			t.Fatalf("POST %s on the hidden issue: %d %s", path, response.Code, response.Body)
		}
		return decodeBody[struct{ ID string }](t, response).ID
	}
	created("/artifacts", map[string]any{"name": "tide tables.md", "content": "The tides."})
	seedExec(t, rig.database, "the document's new name, which its address does not hold", `
		update artifacts set name = 'Moorings by depth.md' where ref_key = $1`, hidden+"/tide-tables-md")
	status := storeLegacyStatusComment(t, rig, visible, "Dispatch reopened "+visible+" because "+hidden+" waits.")
	links := []struct{ kind, ref, words string }{
		{"issue", hidden, "harbour keys"},
		{"document", hidden + "/artifact/tide-tables-md", "Moorings by depth"},
		{"ask", hidden + "/ask/" + created("/asks", map[string]any{"question": "Which lighthouse first?"}), "Which lighthouse"},
		{"comment", hidden + "/comment/" + created("/comments", map[string]any{"body": "The ferry is late."}), "ferry is late"},
		{"message", hidden + "/message/" + created("/messages", map[string]any{"body": "Bring the spare anchor."}), "spare anchor"},
		{"status comment", visible + "/comment/" + status, hidden + " waits"},
		{"status comment by a message's address", visible + "/message/" + status, hidden + " waits"},
	}
	rig.makePrivate(t)

	stored := func(t *testing.T, login, words, ref string) string {
		t.Helper()
		run := uuid.NewString()
		caller := goingBarCaller(model.Actor{Kind: "user", ID: login, Credential: personCredential, Proven: true}, true, run)
		viewer, err := rig.served.viewerOf(t.Context(), goingVisibilityActor(caller.actor))
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(map[string]string{"text": "See [" + words + "](dispatch://" + ref + ")."})
		if err != nil {
			t.Fatal(err)
		}
		frames := []goingrun.Frame{{Name: goingReplyFrame, Data: data}}
		if err := goingKeepLinkWords(t.Context(), rig.database.Pool, run, caller.actor, viewer, frames); err != nil {
			t.Fatal(err)
		}
		var reply struct{ Text string }
		if err := json.Unmarshal(frames[0].Data, &reply); err != nil {
			t.Fatal(err)
		}
		return reply.Text
	}
	const others = "words of no item"
	for _, link := range links {
		t.Run(link.kind, func(t *testing.T) {
			held, other := stored(t, brokerTestPerson, link.words, link.ref), stored(t, brokerTestPerson, others, link.ref)
			if want := "See [" + link.words + "](dispatch://" + link.ref + ")."; held != want || strings.HasPrefix(other, "See [") {
				t.Errorf("for a reader who sees the item, its own words are stored as %q, want %q, and others as %q", held, want, other)
			}
			held, other = stored(t, "bob", link.words, link.ref), stored(t, "bob", others, link.ref)
			if want := strings.Replace(other, others, link.words, 1); held != want || !strings.HasPrefix(held, "See "+link.words+" ([") {
				t.Errorf("for a reader who does not, the item's words are stored as %q, want %q", held, want)
			}
		})
	}
}

func TestAStepStoresItsReplyAsThePersonWhoAskedReadsTheLink(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	private := rig.issue(t, privateTestProject, "Rotate the harbour keys", nil)
	rig.makePrivate(t)
	listener, err := rig.served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	for login, want := range map[string]string{
		brokerTestPerson: "See [harbour keys](dispatch://" + private + ").",
		unlistedPerson:   "See harbour keys ([" + private + "](dispatch://" + private + ")).",
	} {
		run := startCommandBarRun(t, rig.handler, login)
		claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "links-of-" + login})
		if err != nil || claim.Run == nil || claim.Run.ID != run {
			t.Fatalf("claim %s's run: %+v, %v", login, claim.Run, err)
		}
		reply, err := json.Marshal(map[string]string{"text": "See [harbour keys](dispatch://" + private + ")."})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Step(t.Context(), agentwire.StepRequest{
			Run: run, LeaseToken: claim.Run.LeaseToken, Step: 1, Kind: agentwire.StepModel, Body: json.RawMessage(`{}`),
			Frames: []agentwire.Frame{{Name: goingReplyFrame, Data: reply}},
		}); err != nil {
			t.Fatalf("store the reply of %s's run: %v", login, err)
		}
		var stored string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select data->>'text' from going_run_events where run_id = $1 and name = $2`, run, goingReplyFrame).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if stored != want {
			t.Errorf("the reply of %s's run is stored as %q, want %q", login, stored, want)
		}
	}
}
