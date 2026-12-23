//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// relayBuildVariable names the directory build-dispatch-build.sh wrote for the relay build,
// relayRelease, the earlier build of TestAnEarlierBuildsRelayRenewsAndAdoptsBesideThisBuildsWrites.
const relayBuildVariable = "DISPATCH_RELAY_BUILD"

// relayRelease is main's eb88584d, a build whose delivery relay waits for its rows inside its
// transactions: its claim renewal is one statement over every due attempt row and its intent, and
// its adoption one statement over an attempt. A roll of this tree runs it beside this tree's
// processes. RELAY_COMMIT in packages/envoy/scripts/dispatch-build-pins.txt holds the same commit.
const relayRelease = "eb88584d821cf375683b79372cff98bf39e1c0ec"

// openRelayBuild reads DISPATCH_RELAY_BUILD (openPinnedBuild).
func openRelayBuild(t *testing.T) previousBuild {
	t.Helper()
	return openPinnedBuild(t, relayBuildVariable, relayRelease, "relay", "relayRelease")
}

// The relay build's relay keeps working beside this tree's processes during a roll: it holds the
// outbox's publisher hold, and this tree's processes write deliveries and leave the relaying to
// it. Here the relay build starts first and takes the hold, and this tree's process starts beside
// it; an attempt with no intent, as a build before the intents leaves one, is owed on the issue's
// list, and this tree writes a mention and an issue message. The relay build adopts the owed
// attempt and relays all three, each send held at the listener; while they are held, its claim
// renewal keeps every claim fresh and mirrored onto the attempt row that build and the builds
// before it read. Once the sends are answered it settles them, and each key is stored once.
func TestAnEarlierBuildsRelayRenewsAndAdoptsBesideThisBuildsWrites(t *testing.T) {
	t.Parallel()
	build := openRelayBuild(t)
	// Two processes of this row serve at once, so both slots are reserved before the first start.
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuildsOf(t, build)
	listener := startIntentListener(t)
	previous := builds.startPrevious(t, listener.quickSweepEnv())
	current := builds.startCurrent(t, listener.env())
	listener.holdSends()

	current.call(t, http.MethodPost, "/api/v1/projects", `{"key":"TWR","name":"Relay across a roll"}`, http.StatusCreated)
	var issue struct {
		Key string `json:"key"`
	}
	created := current.call(t, http.MethodPost, "/api/v1/issues",
		`{"project":"TWR","title":"Deliveries across a roll","spec":"The relay build relays them."}`, http.StatusCreated)
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		t.Fatalf("create the issue: %v: %s", err, created)
	}
	owed := current.mention(t, issue.Key, "The mention a build before the intents left.")
	ctx := context.Background()
	if _, err := builds.database.Pool.Exec(ctx, `
		with mentioned as (
			insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
		)
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
		values ($1, $2, 1, 'steer', 'pending', now())
	`, owed, "session:"+intentSessionOne); err != nil {
		t.Fatalf("leave the attempt an earlier build left: %v", err)
	}
	ageOwedDeliveryAttempts(t, builds)

	mentioned := current.mention(t, issue.Key, "The mention this tree writes during the roll.", "session:"+intentSessionOne)
	var message struct {
		ID string `json:"id"`
	}
	answer := current.send(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		jsonBody(t, map[string]any{
			"body": "The message this tree writes during the roll.", "delivery": "aside",
			"target": "session:" + intentSessionOne,
		}), asUser(dispatchTestLogin))
	if answer.status != http.StatusCreated {
		t.Fatalf("this tree's message: %s", answer)
	}
	if err := json.Unmarshal(answer.body, &message); err != nil || message.ID == "" {
		t.Fatalf("decode this tree's message: %v: %s", err, answer.body)
	}
	posts := map[string]string{owed: "the adopted mention", mentioned: "this tree's mention", message.ID: "this tree's message"}
	listener.awaitSends(t, len(posts), intentRelayWait, "the relay build's sends of the adopted mention and of this tree's two posts")

	// Each claim as the relay took it for its send; the renewal runs every intentClaimRenewEvery
	// (outbox, a sixth of model.DeliveryClaimLapse) on the claims older than that.
	claims := func() map[string][2]*time.Time {
		read := map[string][2]*time.Time{}
		rows, err := builds.database.Pool.Query(ctx, `
			select i.post_id::text, i.claimed_at,
			       coalesce(c.claimed_at, m.claimed_at)
			from delivery_intents i
			left join comment_deliveries c on i.post_kind = 'comment' and c.comment_id = i.post_id and c.target = i.target and c.attempt = i.attempt
			left join message_deliveries m on i.post_kind <> 'comment' and m.message_id = i.post_id and m.attempt = i.attempt
			where i.post_id::text = any($1) and i.state = 'pending'
		`, []string{owed, mentioned, message.ID})
		if err != nil {
			t.Fatalf("read the pending claims: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var post string
			var intent, attempt *time.Time
			if err := rows.Scan(&post, &intent, &attempt); err != nil {
				t.Fatalf("read a pending claim: %v", err)
			}
			read[post] = [2]*time.Time{intent, attempt}
		}
		return read
	}
	first := claims()
	if len(first) != len(posts) {
		t.Fatalf("the relay build holds %d pending intents of the three posts, want one each (the adopted attempt among them): %v", len(first), first)
	}
	testwait.Until(t, "the relay build's renewal to renew every held claim on its intent and its attempt row alike", func() (map[string][2]*time.Time, bool) {
		now := claims()
		for post, was := range first {
			claim := now[post]
			if claim[0] == nil || claim[1] == nil || !claim[0].Equal(*claim[1]) || !claim[0].After(*was[0]) {
				return now, false
			}
		}
		return now, true
	})

	listener.letSendsAnswer()
	testwait.Until(t, "the relay build to settle the three posts", func() ([]intentSend, bool) {
		stored := 0
		for id := range posts {
			stored += len(listener.storedOf(id))
		}
		return listener.sends(), stored >= len(posts)
	})
	testwait.Span(t, 3*intentSweep, "No test state can show that neither build stores a second copy: each "+
		"build's relay and sweep run in its own process, outside synctest, and a second store would show only "+
		"at the listener. The span is three of the relay build's sweep passes (intentSweep).")
	for id, what := range posts {
		if stored := listener.storedOf(id); len(stored) != 1 {
			t.Errorf("%s (%s) was stored %d times, want once: %+v", what, id, len(stored), listener.sendsOf(id))
		}
	}
	if t.Failed() {
		t.Logf("%s output:\n%s\n%s output:\n%s",
			builds.previousName(), previous.Output.String(), builds.currentName(), current.Output.String())
	}
}
