//go:build e2e

package daemon

// Task E (INFRA-9487) c-silence automatic-copy fixture driver, work-slot-free arm. Test only.
// Ported from the 3e03774f blocker kit. The restored producer (admit wakeForFreeSlot in endPass) runs
// on the slots that the pass's own promoteHolds released, and wakes the controller only for an issue
// whose task-admission read in that pass is positional. A person's blocked_by on an in-progress
// positional root makes admit.Recover read that root and release its slot for link_wait in one pass.
// The driver reads that exact pass from the daemon's own log (the "a pass moved slots" line naming
// the root and link_wait, and the "admission: pass" line that closes it) instead of waiting for a
// separate processed dispatch fact, which that path does not write.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type slotFreePass struct {
	fact     string
	began    string
	reads    int
	released int
}

// slotFreeReleasePass reads the daemon's log for the pass that took issue's slot for link_wait.
func slotFreeReleasePass(log, issue string) (slotFreePass, bool) {
	moved := false
	for _, line := range strings.Split(log, "\n") {
		var entry struct {
			Msg      string `json:"msg"`
			Fact     string `json:"fact"`
			Began    string `json:"began"`
			Reads    int    `json:"reads"`
			Released int    `json:"released"`
			Taken    []struct {
				Issue  string `json:"issue"`
				Reason string `json:"reason"`
			} `json:"taken"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		switch entry.Msg {
		case "admission: a pass moved slots":
			moved = slices.ContainsFunc(entry.Taken, func(taken struct {
				Issue  string `json:"issue"`
				Reason string `json:"reason"`
			}) bool {
				return taken.Issue == issue && taken.Reason == "link_wait"
			})
		case "admission: pass":
			if moved && entry.Released > 0 {
				return slotFreePass{fact: entry.Fact, began: entry.Began, reads: entry.Reads, released: entry.Released}, true
			}
			moved = false
		}
	}
	return slotFreePass{}, false
}

//nolint:paralleltest // The live controller rig changes the process environment.
func TestAReleasedPositionalWorkSlotDoesNotWakeTheControllerLive(t *testing.T) {
	r := startControllerInboundRigWithSetup(t, controllerInboundScript, "SLOT", nil, func(r *controllerInboundRig) {
		issue := r.rootIssue
		plan := workflow.PlanID(issue, 1)
		writer := controllerInboundClient{rigDispatch{base: r.scratch.base, token: r.scratch.token}}
		writer.request(t, http.MethodPut, "/api/v1/issues/"+issue+"/plans/"+plan, map[string]any{
			"actor":  map[string]string{"kind": "session", "id": dispatch.DaemonSession(issue)},
			"source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer"}, "needs": []string{}}},
		}, http.StatusOK, nil)
		if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			seed, err := r.records.Issue(ctx, tx, issue)
			if err != nil || seed == nil {
				return fmt.Errorf("read the admitted fixture root %s: %v", issue, err)
			}
			_, err = seedIssueAt(ctx, tx, r.records, *seed, phase.Implementing)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		t.Logf("Dispatch accepted positional plan %s on %s before daemon boot", plan, issue)
	})
	session, issue := r.controllerSession(), r.rootIssue
	plan := workflow.PlanID(issue, 1)
	readPlan := func(blockers []string) {
		t.Helper()
		var snapshot dispatch.WorkflowSnapshot
		r.person.request(t, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK, &snapshot)
		if snapshot.Issue != issue || snapshot.Project != r.cfg.Project || snapshot.Status != "in_progress" ||
			!snapshot.PositionalPlan() || snapshot.Plan.ID != plan || snapshot.Plan.Generation != 1 ||
			!slices.Equal(snapshot.Admission.BlockedBy, blockers) {
			t.Fatalf("work-slot fixture: Dispatch's in-progress workflow of %s must have positional plan %s and blockers %v, got %+v", issue, plan, blockers, snapshot)
		}
	}
	slotCount := func() int {
		t.Helper()
		var count int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from slots where issue=$1`, issue).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	marker := "capacity-proof-" + randomSuffix(t)
	r.boardQuietBarrier(r.controller, session, marker+"-before")
	r.awaitInboundIdle(r.controller)
	readPlan(nil)
	if got := slotCount(); got != 1 {
		t.Fatalf("before adding an open blocker to %s, found %d work slots, want one", issue, got)
	}
	if pass, found := slotFreeReleasePass(r.d.logs.String(), issue); found {
		t.Fatalf("before the blocker, the daemon's log already names a link_wait release of %s in pass %+v", issue, pass)
	}

	db, err := pgxpool.New(t.Context(), r.scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	var blocker struct{ Key string }
	r.person.request(t, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": r.cfg.Project, "title": "An open blocker", "status": "backlog", "force": true,
	}, http.StatusCreated, &blocker)
	if blocker.Key == "" || blocker.Key == issue {
		t.Fatalf("Dispatch did not create a separate blocker of %s", issue)
	}
	var before int64
	if err := db.QueryRow(t.Context(), `select max(id) from events where issue_key=$1`, issue).Scan(&before); err != nil {
		t.Fatal(err)
	}
	r.person.request(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"blocked_by": []string{blocker.Key}}, http.StatusOK, nil)
	var event int64
	var actor, login string
	if err := db.QueryRow(t.Context(), `select id, actor->>'kind', actor->>'id' from events
		where issue_key=$1 and type='issue.updated' and id>$2 and (payload->'blocked_by') ? $3`, issue, before, blocker.Key).
		Scan(&event, &actor, &login); err != nil {
		t.Fatalf("read the person's exact blocked-by event: %v", err)
	}
	if event <= before || actor != "user" || login != controllerInboundPerson {
		t.Fatalf("blocked-by event %d on %s: actor %s:%s, want user:%s", event, issue, actor, login, controllerInboundPerson)
	}
	readPlan([]string{blocker.Key})
	var pass slotFreePass
	r.await("the daemon's admission pass to release the work slot for its link wait", paneReady, func() bool {
		var released bool
		if err := r.st.Pool().QueryRow(t.Context(), `select released_for_wait_at is not null from issues where key=$1`, issue).Scan(&released); err != nil {
			t.Fatal(err)
		}
		var found bool
		pass, found = slotFreeReleasePass(r.d.logs.String(), issue)
		return found && released && slotCount() == 0
	})
	t.Logf("admission pass %s began %s with %d task-admission reads released %d slots, %s's for link_wait on %s",
		pass.fact, pass.began, pass.reads, pass.released, issue, blocker.Key)
	kind := "slot-free"
	r.await("the old work-slot notice to settle", paneReady, func() bool {
		var pending bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists (select 1 from outbox where issue=$1
			and kind='controller_notice' and payload->>'kind'=$2)`, issue, kind).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return !pending
	})
	r.boardQuietBarrier(r.controller, session, marker+"-after")
	r.awaitInboundIdle(r.controller)
	if r.standin.turnsHolding(marker+"-after") == 0 {
		t.Fatal("the final addressed barrier did not reach the controller model")
	}
	readPlan([]string{blocker.Key})
	t.Logf("released one work slot on %s in pass %s after blocked-by event %d from %s:%s, same positional plan %s before and after, controller %s",
		issue, pass.fact, event, actor, login, plan, session)
	slotFreeReceipts(t, r, session, kind, issue, "restored slot-free notice")
	t.Logf("completed slot-free notice audience check in %s", session)
}

// slotFreeReceipts enumerates one automatic notice kind for one issue in the controller
// session's stored inbox (the listener's stream), its transcript cards and its model requests, and
// logs each count, zero included. A stored notice that reached no model request fails at once.
func slotFreeReceipts(t *testing.T, r *controllerInboundRig, session, kind, issue, label string) {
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
