//go:build e2e

package daemon

import (
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const controllerFeedProof = "scripts/e2e/controller-feeds.sh"

func TestControllerFeedsLive(t *testing.T) {
	a := startControllerInboundRig(t, controllerFeedProof, "FEEDA", nil, "notifications.dispatch.issue.FEEDA.*.controller.feed")
	b := startControllerInboundRig(t, controllerFeedProof, "FEEDB", a, "notifications.dispatch.issue.FEEDB.*.controller.feed")
	db, err := pgxpool.New(t.Context(), a.scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	publicationA := requireControllerFeedPublication(t, a, "FEEDA")
	requireControllerFeedPublication(t, b, "FEEDB")

	const shared = "shared-priority"
	const moved = "moved-priority"
	const retired = "retired-priority"
	for _, priority := range [][2]string{{shared, "Original title"}, {moved, "Both boards"}, {retired, "Completed work"}} {
		a.person.request(t, http.MethodPost, "/api/v2/priorities", map[string]any{"id": priority[0], "title": priority[1]}, http.StatusCreated, nil)
	}
	seed := func(r *controllerInboundRig, project, title string, fields map[string]any) string {
		t.Helper()
		after := controllerFeedHorizon(t, db)
		key := createControllerFeedIssue(t, r, project, title, fields)
		drainControllerFeed(t, r, db, after, project, "fixture")
		return key
	}
	const memberATitle = "Review the shared priority"
	const memberBTitle = "Measure the shared priority"
	const parentTitle = "Set the report schedule"
	const childTitle = "Follow the report schedule"
	memberA := seed(a, "FEEDA", memberATitle, map[string]any{"advances": []string{shared}})
	memberB := seed(b, "FEEDB", memberBTitle, map[string]any{"advances": []string{shared}})
	parent := seed(a, "FEEDA", parentTitle, map[string]any{"priority": 3})
	child := seed(a, "FEEDA", childTitle, map[string]any{"parent": parent})
	seed(a, "FEEDA", "Finish the report", map[string]any{"advances": []string{retired}})
	seed(b, "FEEDB", "Finish the measurements", map[string]any{"advances": []string{retired}})
	baseline := controllerFeedHorizon(t, db)

	const createdTitle = "Publish the integration report"
	created := createControllerFeedIssue(t, a, "FEEDA", createdTitle, nil)
	drainControllerFeed(t, a, db, baseline, "FEEDA", "creation")
	patchControllerFeedIssue(t, a, created, "status", "in_progress")
	a.person.request(t, http.MethodPost, "/api/v2/issues/"+created+"/comments", map[string]any{"body": "Review the first draft."}, http.StatusCreated, nil)
	var plan struct {
		Artifact struct{ ID string } `json:"artifact"`
	}
	a.person.request(t, http.MethodPost, "/api/v2/issues/"+created+"/artifacts", map[string]any{
		"name": "plan.md", "content": "## Plan\n\nPublish the report.\n",
	}, http.StatusCreated, &plan)
	if plan.Artifact.ID == "" {
		t.Fatal("plan upload returned no artifact identifier")
	}
	a.person.request(t, http.MethodPost, "/api/v2/artifacts/"+plan.Artifact.ID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "Publish the report.", "with": "Publish the checked report."}},
	}, http.StatusOK, nil)
	after := controllerFeedHorizon(t, db)
	patchControllerFeedIssue(t, a, created, "status", "done")
	drainControllerFeed(t, a, db, after, "FEEDA", "close")
	after = controllerFeedHorizon(t, db)
	patchControllerFeedIssue(t, a, memberA, "priority", 2)
	drainControllerFeed(t, a, db, after, "FEEDA", "own-level")
	after = controllerFeedHorizon(t, db)
	patchControllerFeedIssue(t, a, parent, "priority", 1)
	drainControllerFeed(t, a, db, after, "FEEDA", "inherited-level")
	after = controllerFeedHorizon(t, db)
	a.person.request(t, http.MethodPatch, "/api/v2/priorities/"+shared, map[string]any{"title": "Revised title"}, http.StatusOK, nil)
	drainControllerFeed(t, a, db, after, "FEEDA", "title")
	drainControllerFeed(t, b, db, after, "FEEDB", "title")
	after = controllerFeedHorizon(t, db)
	a.person.request(t, http.MethodPatch, "/api/v2/priorities/"+shared, map[string]any{"rank": map[string]string{"after": moved}}, http.StatusOK, nil)
	drainControllerFeed(t, a, db, after, "FEEDA", "rank")
	drainControllerFeed(t, b, db, after, "FEEDB", "rank")
	a.person.request(t, http.MethodPatch, "/api/v2/priorities/"+shared, map[string]any{"owner": "reviewer"}, http.StatusOK, nil)
	after = controllerFeedHorizon(t, db)
	patchControllerFeedIssue(t, b, memberB, "advances", []string{shared, moved})
	drainControllerFeed(t, b, db, after, "FEEDB", "joining")
	after = controllerFeedHorizon(t, db)
	patchControllerFeedIssue(t, a, memberA, "advances", []string{shared, moved})
	drainControllerFeed(t, a, db, after, "FEEDA", "joining")
	after = controllerFeedHorizon(t, db)
	patchControllerFeedIssue(t, a, memberA, "advances", []string{shared})
	drainControllerFeed(t, a, db, after, "FEEDA", "leaving")
	a.person.request(t, http.MethodDelete, "/api/v2/priorities/"+retired, nil, http.StatusNoContent, nil)

	aWant := []controllerFeedExpected{
		{"created", created, "", []string{created, createdTitle, "created"}},
		{"closed", created, "", []string{created, createdTitle, "closed"}},
		{"level", memberA, "priority", []string{memberA, memberATitle, "Own priority", "none to P2"}},
		{"level", parent, "priority", []string{"Resolved priority of " + child, childTitle, "P3 to P1"}},
		{"priority", shared, "title", []string{shared, "title", "Original title", "Revised title"}},
		{"priority", shared, "rank", []string{shared, "rank", "changed"}},
		{"membership", memberA, moved, []string{memberA, memberATitle, moved, "now serves"}},
		{"membership", memberA, moved, []string{memberA, memberATitle, moved, "no longer serves"}},
		{"priority", retired, "deleted", []string{retired, "Completed work", "deleted"}},
	}
	bWant := []controllerFeedExpected{
		{"priority", shared, "title", []string{shared, "title", "Original title", "Revised title"}},
		{"priority", shared, "rank", []string{shared, "rank", "changed"}},
		{"membership", memberB, moved, []string{memberB, memberBTitle, moved, "now serves"}},
		{"priority", retired, "deleted", []string{retired, "Completed work", "deleted"}},
	}
	assertControllerFeedProof(t, a, db, baseline, "FEEDA", aWant, false)
	assertControllerFeedProof(t, b, db, baseline, "FEEDB", bWant, false)
	if t.Failed() {
		return
	}

	previous := a.controllerSession()
	controllerFeedOperator(t, a, "suspend", nil)
	if !testwait.Holds(paneReady, time.Second, func() bool {
		held, found := a.heldClaim(a.controller)
		holder, state, err := a.roleHolder(a.controller)
		return found && held.State == string(supervise.StateSuspended) && !held.SuspensionHeld &&
			holder == "" && state != notify.StateUnresponsive && err == nil
	}) {
		t.Fatal("release: the suspended controller's role did not become unclaimed")
	}
	if got := requireControllerFeedPublication(t, a, "FEEDA"); got < publicationA {
		t.Fatalf("release: controller publication revision fell from %d to %d", publicationA, got)
	}
	baseline = controllerFeedHorizon(t, db)
	const keptTitle = "Record work while the role is empty"
	kept := createControllerFeedIssue(t, a, "FEEDA", keptTitle, nil)
	awaitControllerFeedRow(t, db, baseline, "FEEDA", "unclaimed-role", true)
	// Forget the stopped session without launching another. Retiring the claim lets
	// the daemon's keeper start its replacement instead of resuming the old session.
	controllerFeedOperator(t, a, "forget-session", map[string]string{"session": previous})
	if held, found := a.heldClaim(a.controller); !found || held.State != string(supervise.StateSuspended) || held.Session != "" {
		t.Fatalf("release: forgetting the old session did not leave a suspended claim with no session: %+v", held)
	}
	controllerFeedOperator(t, a, "stop", nil)
	if !testwait.Holds(paneReady, time.Second, func() bool {
		holder, state, err := a.roleHolder(a.controller)
		return err == nil && holder != "" && holder != previous && state == notify.StateLive
	}) {
		t.Fatalf("release: no new controller took the role from %s", previous)
	}
	t.Run("kept-role-copy", func(t *testing.T) {
		assertControllerFeedProof(t, a, db, baseline, "FEEDA", []controllerFeedExpected{{"created", kept, "", []string{kept, keptTitle, "created"}}}, true)
	})
	a.awaitInboundIdle(a.controller)

	session := a.controllerSession()
	launch := a.rt.current(a.controller)
	if launch == nil || !launch.running() {
		t.Fatal("restart: no running controller process")
	}
	pid := rigChildRunning(launch.pid, a.omp)
	if pid == 0 {
		t.Fatal("restart: no Oh My Pi process in the controller launch")
	}
	started, _, err := startTicks(pid)
	if err != nil {
		t.Fatalf("restart: read the Oh My Pi process start: %v", err)
	}
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	stopped := true
	t.Cleanup(func() {
		if current, _, _ := startTicks(pid); stopped && current == started {
			_ = syscall.Kill(pid, syscall.SIGCONT)
		}
	})
	if !testwait.Holds(12*time.Minute, time.Second, func() bool {
		_, state, _ := a.roleHolder(a.controller)
		return state == notify.StateUnresponsive
	}) {
		t.Fatalf("restart: stopping %s did not leave an unresponsive role holder", session)
	}
	baseline = controllerFeedHorizon(t, db)
	const waitingTitle = "Record work while the holder cannot answer"
	waiting := createControllerFeedIssue(t, a, "FEEDA", waitingTitle, nil)
	awaitControllerFeedRow(t, db, baseline, "FEEDA", "unresponsive-holder", false)
	if current, _, err := startTicks(pid); err != nil || current != started {
		t.Fatalf("restart: stopped process %d changed identity: %v", pid, err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	stopped = false
	if !testwait.Holds(paneReady, time.Second, func() bool {
		holder, state, err := a.roleHolder(a.controller)
		return err == nil && holder == session && state == notify.StateLive && a.rt.current(a.controller) != launch
	}) {
		t.Fatalf("restart: no replacement process made the same holder %s live", session)
	}
	t.Run("unresponsive-holder-copy", func(t *testing.T) {
		assertControllerFeedProof(t, a, db, baseline, "FEEDA", []controllerFeedExpected{{"created", waiting, "", []string{waiting, waitingTitle, "created"}}}, true)
	})
}

func requireControllerFeedPublication(t *testing.T, r *controllerInboundRig, project string) int64 {
	t.Helper()
	var response struct {
		Revision *int64  `json:"revision"`
		Session  *string `json:"session"`
	}
	if !testwait.Holds(paneReady, time.Second, func() bool {
		r.person.request(t, http.MethodGet, "/api/v2/projects/"+project+"/controller", nil, http.StatusOK, &response)
		return response.Revision != nil
	}) {
		t.Fatalf("%s has no published Dispatch controller record", project)
	}
	if response.Session != nil {
		t.Fatalf("%s published a controller session with controller_p0 off: %q", project, *response.Session)
	}
	return *response.Revision
}

func createControllerFeedIssue(t *testing.T, r *controllerInboundRig, project, title string, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	for key, value := range fields {
		body[key] = value
	}
	var created struct{ Key string }
	r.person.request(t, http.MethodPost, "/api/v2/issues", body, http.StatusCreated, &created)
	if !strings.HasPrefix(created.Key, project+"-") {
		t.Fatalf("created issue %q is not in %s", created.Key, project)
	}
	return created.Key
}

func patchControllerFeedIssue(t *testing.T, r *controllerInboundRig, key, field string, value any) {
	t.Helper()
	r.person.request(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{field: value}, http.StatusOK, nil)
}

func controllerFeedOperator(t *testing.T, r *controllerInboundRig, action string, body any) {
	t.Helper()
	status, raw := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.controller)+"/"+action, body, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("controller %s answered %d: %s", action, status, raw)
	}
}

func controllerFeedHorizon(t *testing.T, db *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(t.Context(), "select max(id) from events").Scan(&id); err != nil {
		t.Fatalf("read the fixture's event horizon: %v", err)
	}
	return id
}

func awaitControllerFeedRow(t *testing.T, db *pgxpool.Pool, after int64, project, step string, settled bool) {
	t.Helper()
	var id int64
	err := db.QueryRow(t.Context(), `
		select id from events where id > $1 and project_key = $2 and type = 'controller.feed' order by id limit 1`,
		after, project).Scan(&id)
	if err != nil {
		t.Fatalf("feed audience: %s %s copy missing after %d: %v", project, step, after, err)
	}
	if !testwait.Holds(paneReady, time.Second, func() bool {
		var found bool
		err := db.QueryRow(t.Context(), `
			select case when $2 then published_at is not null else published_at is null and next_attempt_at is not null end
			from events where id = $1`, id, settled).Scan(&found)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}) {
		t.Fatalf("feed delivery: %s %s copy did not reach the expected outbox state (settled=%t)", project, step, settled)
	}
}

type controllerFeedExpected struct {
	kind, record, detail string
	text                 []string
}

type controllerFeedProofRow struct {
	id   int64
	text string
}

func (row controllerFeedProofRow) eventID() string {
	return "dispatch-" + strconv.FormatInt(row.id, 10)
}

func drainControllerFeed(t *testing.T, r *controllerInboundRig, db *pgxpool.Pool, after int64, project, step string) {
	t.Helper()
	var row controllerFeedProofRow
	err := db.QueryRow(t.Context(), `
		select id, payload->>'text' from events where id > $1 and project_key = $2 and type = 'controller.feed'
		order by id limit 1`, after, project).Scan(&row.id, &row.text)
	if err != nil {
		t.Fatalf("feed audience: %s %s copy missing after %d: %v", project, step, after, err)
	}
	observer := r.observe(r.controller)
	if !testwait.Holds(paneReady, time.Second, func() bool {
		for _, input := range observer.snapshot(t) {
			if input.EventID == row.eventID() && input.StartedTurn {
				return true
			}
		}
		return false
	}) {
		for _, input := range observer.snapshot(t) {
			if input.EventID == row.eventID() {
				t.Fatalf("feed delivery: %s %s copy %s started no turn", project, step, row.eventID())
			}
		}
		t.Fatalf("feed delivery: %s %s copy %s reached no controller input", project, step, row.eventID())
	}
	r.awaitInboundIdle(r.controller)
}

func assertControllerFeedProof(t *testing.T, r *controllerInboundRig, db *pgxpool.Pool, after int64, project string, want []controllerFeedExpected, replayed bool) {
	t.Helper()
	rows, err := db.Query(t.Context(), `
		select id, payload->>'text',
			payload->'changes'->0->>'kind', coalesce(payload->'changes'->0->>'issue', payload->'changes'->0->>'priority'),
			coalesce(payload->'changes'->0->>'field', case when payload->'changes'->0->>'kind' = 'membership' then payload->'changes'->0->>'priority' end, '')
		from events where id > $1 and project_key = $2 and type = 'controller.feed' order by id`, after, project)
	if err != nil {
		t.Fatal(err)
	}
	var feeds []controllerFeedProofRow
	var got []controllerFeedExpected
	for rows.Next() {
		var feed controllerFeedProofRow
		var change controllerFeedExpected
		if err := rows.Scan(&feed.id, &feed.text, &change.kind, &change.record, &change.detail); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		feeds = append(feeds, feed)
		got = append(got, change)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Errorf("feed audience: %s has %d copies, want %d: %+v", project, len(got), len(want), got)
		return
	}
	observer := r.observe(r.controller)
	for i, change := range got {
		if want[i].kind != change.kind || want[i].record != change.record || (want[i].detail != "" && want[i].detail != change.detail) {
			t.Fatalf("feed audience: %s copy %d = %+v, want %+v", project, i+1, change, want[i])
		}
		feed := feeds[i]
		if feed.text == "" {
			t.Fatalf("feed %d has no text", feed.id)
		}
		observer.await(t, func(input controllerInboundInput) bool {
			if input.EventID != feed.eventID() || !input.Card || controllerInboundFeedText(input.Text) != feed.text {
				return false
			}
			if replayed {
				// A retained card can be read in the startup turn without starting a separate turn.
				return r.standin.turnsHolding("id: "+feed.eventID()+`\n`) > 0
			}
			return input.StartedTurn
		})
		for _, part := range want[i].text {
			if !strings.Contains(feed.text, part) {
				t.Fatalf("feed content: %s copy %d is missing %q: %q", project, i+1, part, feed.text)
			}
		}
	}
	r.awaitInboundIdle(r.controller)
	transcriptCopies := make(map[string]int, len(feeds))
	for _, input := range observer.snapshot(t) {
		transcriptCopies[input.EventID]++
	}
	ordinaryCopies := make(map[string]bool)
	for _, message := range r.nats.storedOn("notifications.dispatch.>") {
		ordinaryCopies[rigEventID(message.data)] = true
	}
	inboxCopies := make(map[string]int, len(feeds))
	for _, message := range r.storedFor(observer.session) {
		inboxCopies[rigEventID(message.data)]++
	}
	for _, feed := range feeds {
		id := feed.eventID()
		if ordinaryCopies[id] {
			t.Fatalf("ordinary issue route: %s also carried feed %d", project, feed.id)
		}
		if count := inboxCopies[id]; count != 1 {
			t.Fatalf("feed publication: %s controller inbox contains %d copies of %s, want one", project, count, id)
		}
		if count := transcriptCopies[id]; count != 1 {
			t.Fatalf("feed copies: %s controller read feed %d %d times, want once", project, feed.id, count)
		}
	}
	if replayed {
		t.Logf("%s: %d retained feed messages reached the model, once each in the transcript", project, len(feeds))
		return
	}
	t.Logf("%s: %d controller feed messages started one turn each", project, len(feeds))
}
