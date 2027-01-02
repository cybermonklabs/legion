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
	// The events_controller_feed trigger writes a project's feeds only once the project's daemon has
	// published its controller with a revision (project_controllers.publication_revision; Dispatch's
	// api/legion/project_controller.go). A project without one is a rig fault, not a feed result.
	for _, r := range []*controllerInboundRig{a, b} {
		var revision *int64
		var readErr error
		if !testwait.Holds(paneReady, time.Second, func() bool {
			readErr = db.QueryRow(t.Context(), `select publication_revision from project_controllers where project_key = $1`,
				r.cfg.Project).Scan(&revision)
			return readErr == nil && revision != nil
		}) {
			t.Fatalf("feed switch: %s has no published controller revision (read error: %v)", r.cfg.Project, readErr)
		}
	}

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
	finishA := seed(a, "FEEDA", "Finish the report", map[string]any{"advances": []string{retired}})
	finishB := seed(b, "FEEDB", "Finish the measurements", map[string]any{"advances": []string{retired}})
	baseline := controllerFeedHorizon(t, db)
	// horizons holds the event horizon before each fixture step: a feed names the write it reports
	// (payload.write.event_id), and that write lies between its step's horizon and the next one.
	horizons := map[string]int64{"creation": baseline}
	mark := func(step string) int64 {
		t.Helper()
		horizons[step] = controllerFeedHorizon(t, db)
		return horizons[step]
	}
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
	after := mark("close")
	patchControllerFeedIssue(t, a, created, "status", "done")
	drainControllerFeed(t, a, db, after, "FEEDA", "close")
	after = mark("own-level")
	patchControllerFeedIssue(t, a, memberA, "priority", 2)
	drainControllerFeed(t, a, db, after, "FEEDA", "own-level")
	after = mark("inherited-level")
	patchControllerFeedIssue(t, a, parent, "priority", 1)
	drainControllerFeed(t, a, db, after, "FEEDA", "inherited-level")
	after = mark("title")
	a.person.request(t, http.MethodPatch, "/api/v2/priorities/"+shared, map[string]any{"title": "Revised title"}, http.StatusOK, nil)
	drainControllerFeed(t, a, db, after, "FEEDA", "title")
	drainControllerFeed(t, b, db, after, "FEEDB", "title")
	after = mark("rank")
	a.person.request(t, http.MethodPatch, "/api/v2/priorities/"+shared, map[string]any{"rank": map[string]string{"after": moved}}, http.StatusOK, nil)
	drainControllerFeed(t, a, db, after, "FEEDA", "rank")
	drainControllerFeed(t, b, db, after, "FEEDB", "rank")
	mark("owner")
	a.person.request(t, http.MethodPatch, "/api/v2/priorities/"+shared, map[string]any{"owner": "reviewer"}, http.StatusOK, nil)
	after = mark("joining-b")
	patchControllerFeedIssue(t, b, memberB, "advances", []string{shared, moved})
	drainControllerFeed(t, b, db, after, "FEEDB", "joining")
	after = mark("joining")
	patchControllerFeedIssue(t, a, memberA, "advances", []string{shared, moved})
	drainControllerFeed(t, a, db, after, "FEEDA", "joining")
	after = mark("leaving")
	patchControllerFeedIssue(t, a, memberA, "advances", []string{shared})
	drainControllerFeed(t, a, db, after, "FEEDA", "leaving")
	beforeDelete := mark("deletion")
	a.person.request(t, http.MethodDelete, "/api/v2/priorities/"+retired, nil, http.StatusNoContent, nil)
	for _, project := range []string{"FEEDA", "FEEDB"} {
		var count int
		err := db.QueryRow(t.Context(), `
			select count(*) from events f join events w on w.id = (f.payload->'write'->>'event_id')::bigint
			where f.id > $1 and f.project_key = $2 and f.type = 'controller.feed'
			and w.type = 'priority.updated' and w.payload->>'id' = $3 and w.payload->>'change' = 'deleted'`,
			beforeDelete, project, retired).Scan(&count)
		if err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Errorf("feed deletion: %s has %d copies for priority %s, want one", project, count, retired)
		}
	}

	horizons["end"] = controllerFeedHorizon(t, db)
	next := map[string]string{"creation": "close", "close": "own-level", "own-level": "inherited-level", "inherited-level": "title",
		"title": "rank", "rank": "owner", "joining-b": "joining", "joining": "leaving", "leaving": "deletion", "deletion": "end"}
	// Each feed names its issues by key and, at 20270102103936_controller_feed_says_what_changed, the
	// kind of change and no strategic priority: a priority's change names the issues of the project that
	// serve it and says whether it was renamed, moved or deleted (changes[].field); an issue's membership
	// change says whether it now serves another priority or no longer serves one (changes[].after).
	expect := func(step, kind, issue, field, write, priority string, text ...string) controllerFeedExpected {
		return controllerFeedExpected{step: step, kind: kind, issue: issue, field: field, write: write, priority: priority,
			after: horizons[step], through: horizons[next[step]], text: text}
	}
	member := func(step, issue, state string, text ...string) controllerFeedExpected {
		want := expect(step, "membership", issue, "", "issue.updated", "", text...)
		want.state = state
		return want
	}
	aWant := []controllerFeedExpected{
		expect("creation", "created", created, "", "issue.created", "", "Created", created+":", createdTitle),
		expect("close", "closed", created, "", "issue.closed", "", "Closed", created+":", createdTitle),
		expect("own-level", "level", memberA, "priority", "issue.updated", "", "The own priority of", memberA+" ", "is now P2"),
		expect("inherited-level", "level", child, "resolved_priority", "issue.updated", "", "The priority of", child+" ", "is now P1"),
		expect("title", "priority", memberA, "title", "priority.updated", shared, "A strategic priority that", memberA+" serves", "was renamed"),
		expect("rank", "priority", memberA, "rank", "priority.updated", shared, "A strategic priority that", memberA+" serves", "was moved to another rank"),
		member("joining", memberA, "serves", memberA+" now serves another strategic priority"),
		member("leaving", memberA, "does not serve", memberA+" no longer serves a strategic priority"),
		expect("deletion", "priority", finishA, "deleted", "priority.updated", retired, "A strategic priority that", finishA+" serves", "was deleted"),
	}
	bWant := []controllerFeedExpected{
		expect("title", "priority", memberB, "title", "priority.updated", shared, "A strategic priority that", memberB+" serves", "was renamed"),
		expect("rank", "priority", memberB, "rank", "priority.updated", shared, "A strategic priority that", memberB+" serves", "was moved to another rank"),
		member("joining-b", memberB, "serves", memberB+" now serves another strategic priority"),
		expect("deletion", "priority", finishB, "deleted", "priority.updated", retired, "A strategic priority that", finishB+" serves", "was deleted"),
	}
	through := horizons["end"]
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
		assertControllerFeedProof(t, a, observer, db, baseline, through, "FEEDA", []controllerFeedExpected{{
			step: "unclaimed-role", kind: "created", issue: kept, write: "issue.created", after: baseline, through: through,
			text: []string{"Created", kept + ":", keptTitle},
		}}, true)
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
		assertControllerFeedProof(t, a, observer, db, baseline, through, "FEEDA", []controllerFeedExpected{{
			step: "unresponsive-holder", kind: "created", issue: waiting, write: "issue.created", after: baseline, through: through,
			text: []string{"Created", waiting + ":", waitingTitle},
		}}, true)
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
	// A held feed is one the outbox tried and kept unsent for a later try: the role's holder
	// could not take it (outbox role.go eventRoleForward, publisher.go waitForHolders).
	if !testwait.Holds(paneReady, time.Second, func() bool {
		var found bool
		err := db.QueryRow(t.Context(), `
			select published_at is null and attempt_count > 0 and next_attempt_at is not null
			from events where id = $1`, id).Scan(&found)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}) {
		t.Fatalf("feed delivery: %s %s copy dispatch-%d was not held for retry after an attempt", project, step, id)
	}
}

// controllerFeedExpected is one feed a fixture step owes a project: a change of kind naming issue
// (with its field for a level or a priority, and its after state for a membership), reported for a
// write of type write (and, for a priority's write, that priority) whose event ID lies in
// (after, through], with text holding one line with every part.
type controllerFeedExpected struct {
	step, kind, issue, field string
	state                    string
	write, priority          string
	after, through           int64
	text                     []string
}

type controllerFeedChange struct {
	Kind, Issue, Field, After string
}

type controllerFeedProofRow struct {
	id            int64
	text          string
	changes       []controllerFeedChange
	writeID       int64
	writeType     string
	writePriority string
}

func (row controllerFeedProofRow) matches(want controllerFeedExpected) bool {
	if row.writeType != want.write || row.writePriority != want.priority || row.writeID <= want.after || row.writeID > want.through {
		return false
	}
	for _, change := range row.changes {
		if change.Kind == want.kind && change.Issue == want.issue && change.Field == want.field && (want.kind != "membership" || change.After == want.state) {
			return true
		}
	}
	return false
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

// controllerFeedPriorityNames are the fixture's strategic-priority ids and titles. A feed names the
// issues a priority's change touches and the kind of change, never the priority itself.
var controllerFeedPriorityNames = []string{
	"shared-priority", "moved-priority", "retired-priority", "Original title", "Revised title", "Both boards", "Completed work",
}

func assertControllerFeedProof(t *testing.T, r *controllerInboundRig, observer controllerInboundObserver, db *pgxpool.Pool, after, through int64, project string, want []controllerFeedExpected, replayed bool) {
	t.Helper()
	rows, err := db.Query(t.Context(), `
		select f.id, f.payload->>'text', f.payload->'changes', coalesce(w.id, 0), coalesce(w.type, ''),
			coalesce(case when w.type = 'priority.updated' then w.payload->>'id' end, '')
		from events f left join events w on w.id = (f.payload->'write'->>'event_id')::bigint
		where f.id > $1 and f.id <= $2 and f.project_key = $3 and f.type = 'controller.feed' order by f.id`,
		after, through, project)
	if err != nil {
		t.Fatal(err)
	}
	var feeds []controllerFeedProofRow
	for rows.Next() {
		var feed controllerFeedProofRow
		if err := rows.Scan(&feed.id, &feed.text, &feed.changes, &feed.writeID, &feed.writeType, &feed.writePriority); err != nil {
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
		if !feed.matches(want[i]) {
			t.Fatalf("feed audience: %s copy %d (%s) is feed %d with changes %+v for write %s %d %q, want %+v",
				project, i+1, want[i].step, feed.id, feed.changes, feed.writeType, feed.writeID, feed.writePriority, want[i])
		}
		if feed.text == "" {
			t.Fatalf("feed %d has no text", feed.id)
		}
		for _, name := range controllerFeedPriorityNames {
			if strings.Contains(feed.text, name) {
				t.Fatalf("feed form: %s copy %d names priority %q: %q", project, i+1, name, feed.text)
			}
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
