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
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const controllerFeedProof = "scripts/e2e/controller-feeds.sh"

//nolint:paralleltest // startRig calls fixtureenv.Live, which changes the process environment.
func TestControllerFeedsLive(t *testing.T) {
	// Not parallel: fixtureenv.Live changes the process environment.
	a := startControllerInboundRig(t, controllerFeedProof, "FEEDA", nil, "notifications.dispatch.issue.FEEDA.*.controller.feed")
	b := startControllerInboundRig(t, controllerFeedProof, "FEEDB", a, "notifications.dispatch.issue.FEEDB.*.controller.feed")
	for _, r := range []*controllerInboundRig{a, b} {
		session := r.controllerSession()
		var refusal struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		r.agent(session).request(t, http.MethodPatch, "/api/v2/issues/"+r.rootIssue, map[string]any{
			"priority": 0,
			"actor":    map[string]string{"kind": "session", "id": session},
		}, http.StatusForbidden, &refusal)
		if refusal.Code != "OAUTH_SCOPE_REQUIRED" || !strings.Contains(refusal.Error, "p0 scope") {
			t.Fatalf("feed credentials: %s role holder %s received %+v, want a refusal naming the missing p0 scope", r.cfg.Project, session, refusal)
		}
	}
	db, err := pgxpool.New(t.Context(), a.scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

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
	aObserver, bObserver := a.observe(a.controller), b.observe(b.controller)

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
	beforeDelete := controllerFeedHorizon(t, db)
	a.person.request(t, http.MethodDelete, "/api/v2/priorities/"+retired, nil, http.StatusNoContent, nil)
	for _, project := range []string{"FEEDA", "FEEDB"} {
		var count int
		err := db.QueryRow(t.Context(), `
			select count(*) from events where id > $1 and project_key = $2 and type = 'controller.feed'
			and payload->'changes' @> jsonb_build_array(jsonb_build_object('kind', 'priority', 'field', 'deleted', 'priority', $3::text))`,
			beforeDelete, project, retired).Scan(&count)
		if err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Errorf("feed deletion: %s has %d copies for priority %s, want one", project, count, retired)
		}
	}

	aWant := []controllerFeedExpected{
		{"created", created, "", []string{created, createdTitle, "created"}},
		{"closed", created, "", []string{created, createdTitle, "closed"}},
		{"level", memberA, "priority", []string{memberA, memberATitle, "Own priority", "none to P2"}},
		{"level", child, "resolved_priority", []string{"Resolved priority of " + child, childTitle, "P3 to P1"}},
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
	through := controllerFeedHorizon(t, db)
	awaitControllerFeedPublicationThrough(t, db, baseline, through)
	assertControllerFeedProof(t, a, aObserver, db, baseline, through, "FEEDA", aWant, false)
	assertControllerFeedProof(t, b, bObserver, db, baseline, through, "FEEDB", bWant, false)
	if t.Failed() {
		return
	}

	previous := aObserver.session
	a.cfg.ControllerLaunch = config.ControllerLaunchOperator
	a.restartDaemon()
	if !testwait.Holds(paneReady, time.Second, func() bool {
		holder, state, err := a.roleHolder(a.controller)
		return err == nil && holder == "" && state == ""
	}) {
		t.Fatalf("release: switching project A to an operator-started controller did not leave the role of %s unclaimed", previous)
	}
	baseline = controllerFeedHorizon(t, db)
	const keptTitle = "Record work while the role is empty"
	kept := createControllerFeedIssue(t, a, "FEEDA", keptTitle, nil)
	awaitPendingControllerFeed(t, db, baseline, "FEEDA", "unclaimed-role")
	through = controllerFeedHorizon(t, db)
	maxAge := a.cfg.ControllerSessionMaxAge
	a.cfg.ControllerSessionMaxAge = time.Millisecond
	a.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	a.restartDaemon()
	var successor string
	if !testwait.Holds(paneReady, time.Second, func() bool {
		holder, state, err := a.roleHolder(a.controller)
		successor = holder
		return err == nil && holder != "" && holder != previous && state == notify.StateLive
	}) {
		t.Fatalf("release: no new controller took the role from %s", previous)
	}
	t.Run("kept-role-copy", func(t *testing.T) {
		observer := a.observe(a.controller)
		if observer.session != successor {
			t.Fatalf("release: keeper started %s, but the observer found %s", successor, observer.session)
		}
		assertControllerFeedProof(t, a, observer, db, baseline, through, "FEEDA", []controllerFeedExpected{{"created", kept, "", []string{kept, keptTitle, "created"}}}, true)
		awaitControllerFeedPublicationThrough(t, db, baseline, through)
		assertControllerFeedProof(t, b, bObserver, db, baseline, through, "FEEDB", nil, false)
	})
	a.awaitInboundIdle(a.controller)
	a.cfg.ControllerSessionMaxAge = maxAge
	a.restartDaemon()
	session := a.controllerSession()
	if session != successor {
		t.Fatalf("restart: restoring the session age limit changed the holder from %s to %s", successor, session)
	}
	a.awaitInboundIdle(a.controller)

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
		holder, state, err := a.roleHolder(a.controller)
		return err == nil && holder == session && state == notify.StateUnresponsive
	}) {
		t.Fatalf("restart: stopping %s did not leave an unresponsive role holder", session)
	}
	baseline = controllerFeedHorizon(t, db)
	const waitingTitle = "Record work while the holder cannot answer"
	waiting := createControllerFeedIssue(t, a, "FEEDA", waitingTitle, nil)
	awaitPendingControllerFeed(t, db, baseline, "FEEDA", "unresponsive-holder")
	through = controllerFeedHorizon(t, db)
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
		observer := a.observe(a.controller)
		if observer.session != session {
			t.Fatalf("restart: expected the same holder %s, but found %s", session, observer.session)
		}
		assertControllerFeedProof(t, a, observer, db, baseline, through, "FEEDA", []controllerFeedExpected{{"created", waiting, "", []string{waiting, waitingTitle, "created"}}}, true)
		awaitControllerFeedPublicationThrough(t, db, baseline, through)
		assertControllerFeedProof(t, b, bObserver, db, baseline, through, "FEEDB", nil, false)
	})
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

func controllerFeedHorizon(t *testing.T, db *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(t.Context(), "select max(id) from events").Scan(&id); err != nil {
		t.Fatalf("read the fixture's event horizon: %v", err)
	}
	return id
}

func awaitControllerFeedPublicationThrough(t *testing.T, db *pgxpool.Pool, after, through int64) {
	t.Helper()
	var pending []int64
	if !testwait.Holds(paneReady, time.Second, func() bool {
		err := db.QueryRow(t.Context(), `
			select coalesce(array_agg(id order by id), '{}') from events where id > $1 and id <= $2
			and published_at is null and (payload->>'pending') is distinct from 'true'`,
			after, through).Scan(&pending)
		if err != nil {
			t.Fatal(err)
		}
		return len(pending) == 0
	}) {
		t.Fatalf("feed audience: Dispatch did not settle events %v before the audience check", pending)
	}
}

func awaitPendingControllerFeed(t *testing.T, db *pgxpool.Pool, after int64, project, step string) {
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
			select published_at is null and next_attempt_at is not null
			from events where id = $1`, id).Scan(&found)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}) {
		t.Fatalf("feed delivery: %s %s copy was not pending retry", project, step)
	}
}

type controllerFeedExpected struct {
	kind, record, detail string
	text                 []string
}

type controllerFeedProofChange struct {
	Kind, Issue, Priority, Field, Before, After string
}

func (c controllerFeedProofChange) matches(want controllerFeedExpected) bool {
	record, detail := c.Issue, c.Field
	if c.Kind == "priority" {
		record = c.Priority
	}
	if c.Kind == "membership" {
		detail = c.Priority
	}
	if c.Field == "rank" && (c.Before == "" || c.After <= c.Before) {
		return false
	}
	return c.Kind == want.kind && record == want.record && detail == want.detail
}

type controllerFeedProofRow struct {
	id      int64
	text    string
	changes []controllerFeedProofChange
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
			if input.EventID == row.eventID() && input.Turns > 0 {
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

func assertControllerFeedProof(t *testing.T, r *controllerInboundRig, observer controllerInboundObserver, db *pgxpool.Pool, after, through int64, project string, want []controllerFeedExpected, replayed bool) {
	t.Helper()
	rows, err := db.Query(t.Context(), `
		select id, payload->>'text', payload->'changes' from events
		where id > $1 and id <= $2 and project_key = $3 and type = 'controller.feed' order by id`,
		after, through, project)
	if err != nil {
		t.Fatal(err)
	}
	var feeds []controllerFeedProofRow
	for rows.Next() {
		var feed controllerFeedProofRow
		if err := rows.Scan(&feed.id, &feed.text, &feed.changes); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		feeds = append(feeds, feed)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(feeds) != len(want) {
		t.Errorf("feed audience: %s has %d copies, want %d", project, len(feeds), len(want))
	}
	expectedIDs := make(map[string]bool, len(feeds))
	for i, feed := range feeds[:min(len(feeds), len(want))] {
		expectedIDs[feed.eventID()] = true
		matches := false
		for _, change := range feed.changes {
			matches = matches || change.matches(want[i])
		}
		if !matches {
			t.Fatalf("feed audience: %s copy %d has changes %+v, want %+v", project, i+1, feed.changes, want[i])
		}
		if feed.text == "" {
			t.Fatalf("feed %d has no text", feed.id)
		}
		observer.await(t, func(input controllerInboundInput) bool {
			if input.EventID != feed.eventID() || !input.Card || controllerInboundFeedText(input.Text) != feed.text {
				return false
			}
			return (replayed || input.Turns > 0) && r.standin.turnsHolding("id: "+feed.eventID()+`\n`) > 0
		})
		match := false
		for line := range strings.SplitSeq(feed.text, "\n") {
			all := true
			for _, part := range want[i].text {
				if !strings.Contains(line, part) {
					all = false
					break
				}
			}
			if all {
				match = true
				break
			}
		}
		if !match {
			for _, part := range want[i].text {
				if !strings.Contains(feed.text, part) {
					t.Fatalf("feed content: %s copy %d is missing %q: %q", project, i+1, part, feed.text)
				}
			}
			t.Fatalf("feed content: %s copy %d has no single line with %q: %q", project, i+1, want[i].text, feed.text)
		}
	}
	r.awaitInboundIdle(r.controller)
	if holder := r.controllerSession(); holder != observer.session {
		t.Fatalf("feed delivery: %s controller changed from %s to %s during the proof", project, observer.session, holder)
	}
	checkUnexpected := func(id string) {
		suffix, ok := strings.CutPrefix(id, "dispatch-")
		if !ok {
			return
		}
		n, err := strconv.ParseInt(suffix, 10, 64)
		if err == nil && n > after && n <= through && !expectedIDs[id] {
			t.Errorf("feed audience: %s controller received unexpected Dispatch event %s", project, id)
		}
	}
	transcriptCopies := make(map[string]int, len(feeds))
	transcriptTurns := make(map[string]int, len(feeds))
	for _, input := range observer.snapshot(t) {
		checkUnexpected(input.EventID)
		transcriptCopies[input.EventID]++
		transcriptTurns[input.EventID] += input.Turns
	}
	ordinaryCopies := make(map[string]bool)
	for _, message := range r.nats.storedOn("notifications.dispatch.>") {
		ordinaryCopies[rigEventID(message.data)] = true
	}
	inboxCopies := make(map[string]int, len(feeds))
	for _, message := range r.storedFor(observer.session) {
		id := rigEventID(message.data)
		checkUnexpected(id)
		inboxCopies[id]++
	}
	for _, feed := range feeds {
		id := feed.eventID()
		if ordinaryCopies[id] {
			t.Fatalf("ordinary issue route: %s also carried feed %d", project, feed.id)
		}
		if count := inboxCopies[id]; count != 1 {
			t.Fatalf("feed publication: %s controller inbox contains %d copies of %s, want one: %q", project, count, id, feed.text)
		}
		if count := transcriptCopies[id]; count != 1 {
			t.Fatalf("feed copies: %s controller read feed %d %d times, want once", project, feed.id, count)
		}
		if count := transcriptTurns[id]; !replayed && count != 1 {
			t.Fatalf("feed turns: %s controller started %d turns from %s, want one", project, count, id)
		}
	}
	if replayed {
		architect := r.inboundRoleSession(r.architect)
		for _, message := range r.storedFor(architect) {
			if id := rigEventID(message.data); expectedIDs[id] {
				t.Fatalf("feed audience: %s architect also received retained controller event %s", project, id)
			}
		}
		t.Logf("%s: %d retained feed messages reached the model, once each in the transcript", project, len(feeds))
		return
	}
	t.Logf("%s: %d controller feed messages started one turn each", project, len(feeds))
}
