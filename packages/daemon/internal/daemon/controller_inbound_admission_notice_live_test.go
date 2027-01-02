//go:build e2e

package daemon

// Task E (INFRA-9487) c-silence automatic-copy fixture driver, triage and todo arms. Test only.
// Ported from the 3e03774f kit (controller-inbound-admission-notice-live-test.go): the kinds are named
// as strings, because main #18622 removed record.TriageNotice and record.TodoNotice, and the inbox, card
// and model receipts are enumerated and logged here with their counts, zero included.

import (
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // startControllerInboundRig owns the process environment through fixtureenv.Live.
func TestAnAdmissionActDoesNotSendItsOldControllerWakeLive(t *testing.T) {
	mode := os.Getenv("CONTROLLER_BOARD_NOTICE_CASE")
	if mode != "triage" && mode != "todo" {
		t.Fatal("select the triage or todo admission proof")
	}
	kind := mode
	r := startControllerInboundRig(t, controllerInboundScript, "BOARD", nil)
	session := r.controllerSession()
	marker := "admission-notice-proof-" + randomSuffix(t)
	r.boardQuietBarrier(r.controller, session, marker+"-before")
	r.awaitInboundIdle(r.controller)

	var issue struct{ Key string }
	r.person.request(t, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": r.cfg.Project, "title": marker, "repo": liveRepo, "status": "triage", "force": true,
	}, http.StatusCreated, &issue)
	if issue.Key == "" {
		t.Fatal("Dispatch did not return the exact issue key for the admission proof")
	}
	db, err := pgxpool.New(t.Context(), r.scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	var before int64
	if err := db.QueryRow(t.Context(), `select max(id) from events where issue_key=$1`, issue.Key).Scan(&before); err != nil {
		t.Fatal(err)
	}

	var expectedActor, actorSession string
	switch mode {
	case "triage":
		expectedActor = "session"
		actorSession = r.inboundRoleSession(r.architect)
		r.agent(actorSession).request(t, http.MethodPatch, "/api/v2/issues/"+issue.Key,
			map[string]any{"labels": []string{"legion"}}, http.StatusOK, nil)
	case "todo":
		expectedActor = "user"
		r.person.request(t, http.MethodPatch, "/api/v2/issues/"+issue.Key,
			map[string]string{"status": "todo"}, http.StatusOK, nil)
	}
	var event int64
	var gotActor, gotID, state string
	if err := db.QueryRow(t.Context(), `select id, actor->>'kind', actor->>'id' from events
		where issue_key=$1 and type='issue.updated' and id > $2 order by id desc limit 1`, issue.Key, before).
		Scan(&event, &gotActor, &gotID); err != nil {
		t.Fatalf("read the exact Dispatch update for the %s fixture: %v", mode, err)
	}
	if err := db.QueryRow(t.Context(), `select status from issues where key=$1`, issue.Key).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if event == 0 || gotActor != expectedActor || (actorSession != "" && gotID != actorSession) || state != mode {
		t.Fatalf("admission action %s: event=%d actor=%s:%s status=%s", issue.Key, event, gotActor, gotID, state)
	}
	admission := &personHandoverRig{t: t, pool: r.st.Pool()}
	fact := fmt.Sprintf("dispatch-%d", event)
	r.await("the daemon to commit the exact Dispatch admission fact", paneReady, func() bool {
		return admission.processed("dispatch", fact)
	})
	r.await("the old admission notification to settle", paneReady, func() bool {
		var pending bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists (select 1 from outbox where issue=$1
			and kind='controller_notice' and payload->>'kind'=$2)`, issue.Key, kind).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return !pending
	})
	r.boardQuietBarrier(r.controller, session, marker+"-after")
	r.awaitInboundIdle(r.controller)
	if r.standin.turnsHolding(marker+"-after") == 0 {
		t.Fatal("the final addressed barrier did not reach the controller model")
	}
	t.Logf("admission %s applied %s from %s:%s for issue %s before its model barrier in %s", mode, fact, gotActor, gotID, issue.Key, session)
	silenceAutomaticReceipts(t, r, session, kind, issue.Key, "restored admission notice")
	t.Logf("completed the %s admission notice audience check in %s", mode, session)
}

// silenceAutomaticReceipts enumerates one automatic notice kind for one issue in the controller
// session's stored inbox (the listener's stream), its transcript cards and its model requests, and
// logs each count, zero included. A stored notice that reached no model request fails at once.
func silenceAutomaticReceipts(t *testing.T, r *controllerInboundRig, session, kind, issue, label string) {
	t.Helper()
	transcript := r.boardQuietTranscript(r.controller, session)
	received := r.noticesFor(session, kind)
	summary := kind + " on " + issue
	kindLine := regexp.MustCompile(`(?m)^\s*kind: ` + regexp.QuoteMeta(kind) + `\s*$`)
	ids := make([]string, 0, len(received))
	for _, notice := range received {
		ids = append(ids, rigEventID(notice.data))
	}
	matches := func(card string) bool {
		if strings.Contains(card, summary) || kindLine.MatchString(card) {
			return true
		}
		for _, id := range ids {
			if id != "" && strings.Contains(card, id) {
				return true
			}
		}
		return false
	}
	var cards []string
	testwait.Holds(paneReady, time.Second, func() bool {
		cards = cards[:0]
		for _, card := range rigCards(transcript, "") {
			if matches(card) {
				cards = append(cards, card)
			}
		}
		return len(cards) >= len(received)
	})
	t.Logf("controller inbox holds %d %s notices for %s: session=%s", len(received), kind, issue, session)
	for _, notice := range received {
		t.Errorf("controller received %s: session=%s event=%s seq=%d", kind, session, rigEventID(notice.data), notice.seq)
	}
	t.Logf("controller transcript holds %d %s cards: session=%s", len(cards), kind, session)
	if len(cards) != 0 {
		t.Errorf("found %d transcript cards of the %s notice on %s", len(cards), kind, issue)
	}
	requests := r.standin.turnsHolding(summary)
	t.Logf("controller model saw %d requests with the %s notice kind: summary=%q session=%s", requests, kind, summary, session)
	if requests != 0 {
		t.Errorf("found %d model requests holding %q", requests, summary)
	}
	for _, notice := range received {
		id := rigEventID(notice.data)
		if id == "" || r.standin.turnsHolding(`id: `+id+`\n`) == 0 {
			t.Fatalf("%s %s at inbox sequence %d did not reach the controller model", label, id, notice.seq)
		}
		t.Logf("%s %s at sequence %d reached the controller model in %s", label, id, notice.seq, session)
	}
}
