package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	feedsVacant    = "FEEDV"
	feedsServes    = "FEEDS"
	feedsUnrelated = "FEEDU"
	feedsQuiet     = "FEEDQ"
	feedsPrivate   = "FEEDP"
	feedsOutsider  = "ses-feeds-outsider"
	feedsAdmin     = "feeds-admin@dispatch.invalid"
	feedsReader    = "feeds-reader@dispatch.invalid"
	feedsNext      = "ses-feeds-next"
	feedsDelivery  = 20 * time.Second
)

var _ = convertedStep{
	order: 90, name: "writes_reach_each_project_controller_once",
	prepare: func(o *convertedOptions) {
		o.dispatching("DISPATCH_PRIVATE_SWITCH="+feedsPrivate, "DISPATCH_ADMINS="+feedsAdmin)
	},
	run: func(s *convertedFeeds, t *testing.T) {
		newFeedsWorld(t, s.board, s.natsURL, s.listener, s.a.name, feedsInboxOf(s.a), feedsInboxOf(s.b)).run()
	},
}.add()

func feedsInboxOf(p *convertedProject) *feedsInbox {
	return &feedsInbox{project: p.name, session: p.controller.session, frames: p.controller.frames}
}

type feedsInbox struct {
	project string
	session string
	frames  func() []idleRigEnvelope
	ended   bool
}

type feedsWorld struct {
	t        *testing.T
	board    *scratchDispatch
	listener *idleRigListener
	db       *pgx.Conn
	sessions *idleWakeRig
	held     string
	holders  map[string]string
	inboxes  []*feedsInbox
	issues   map[string]bool
	first    string
	since    int64
	vacantAt int64
	began    time.Time
}

type feedsChange struct {
	Kind  string `json:"kind"`
	Issue string `json:"issue"`
}

type feedsStored struct {
	id      int64
	project string
	payload struct {
		Project string `json:"project"`
		Write   struct {
			EventType string `json:"event_type"`
			EventID   int64  `json:"event_id"`
		} `json:"write"`
		Changes []feedsChange `json:"changes"`
	}
}

func feedsController(project string) string {
	return string(claim.ControllerToken(strings.ToLower(project)))
}

func newFeedsWorld(t *testing.T, board *scratchDispatch, natsURL string, listener *idleRigListener, held string, live ...*feedsInbox) *feedsWorld {
	t.Helper()
	db, err := pgx.Connect(t.Context(), board.database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	sessions := &idleWakeRig{t: t, natsURL: natsURL, listener: listener}
	w := &feedsWorld{t: t, board: board, listener: listener, db: db, sessions: sessions, held: held,
		holders: map[string]string{}, inboxes: live, issues: map[string]bool{}}
	for _, inbox := range live {
		w.holders[inbox.project] = inbox.session
	}
	return w
}

func (w *feedsWorld) holder(session, project string) *idleRigController {
	w.t.Helper()
	c := w.session(session, project)
	role := feedsController(project)
	if err := c.post("/v1/roles/set", map[string]any{"role": role, "session_id": session}); err != nil {
		w.t.Fatalf("%s claims %s: %v", session, role, err)
	}
	w.awaitHolder(role, session)
	w.holders[project] = session
	return c
}

func (w *feedsWorld) session(session, project string) *idleRigController {
	w.t.Helper()
	c := w.sessions.startController(session, true)
	c.beat(nil)
	w.inboxes = append(w.inboxes, &feedsInbox{project: project, session: session, frames: func() []idleRigEnvelope {
		c.mu.Lock()
		defer c.mu.Unlock()
		return slices.Clone(c.frames)
	}})
	return c
}

func signedInAs(person string) func(*http.Request) {
	return func(request *http.Request) { request.Header.Set("X-Dispatch-User", person) }
}

func (w *feedsWorld) as(credential func(*http.Request), method, path string, body any) (int, string) {
	w.t.Helper()
	status, answer := dispatchAnswerWith(w.t, w.board.base, method, path, body, credential)
	return status, string(answer)
}

func (w *feedsWorld) limitedReader(session, named, unseen, seen string) string {
	t := w.t
	t.Helper()
	for _, person := range []string{feedsAdmin, feedsReader} {
		if status, body := w.as(signedInAs(person), http.MethodGet, "/api/v2/me", nil); status != http.StatusOK {
			t.Fatalf("%s signs in = %d %s", person, status, body)
		}
	}
	status, body := w.as(signedInAs(feedsAdmin), http.MethodPut, "/api/v2/members/"+feedsReader, map[string]any{"member_kind": "restricted"})
	if status != http.StatusConflict || !strings.Contains(body, "RESTRICTED_MEMBER_UNAVAILABLE") {
		t.Fatalf("an administrator makes %s a restricted member = %d %s, want 409 RESTRICTED_MEMBER_UNAVAILABLE", feedsReader, status, body)
	}
	if status, body := w.as(bearing(w.mint(feedsAdmin, named, "ses-feeds-full")), http.MethodGet, "/api/v1/issues/"+unseen, nil); status != http.StatusOK {
		t.Fatalf("a full member's token that lists only %s reads %s of a public project: %d %s, want 200", named, unseen, status, body)
	}
	seeded, err := w.db.Exec(t.Context(), `update people set member_kind = 'restricted' where email = $1`, feedsReader)
	if err != nil || seeded.RowsAffected() != 1 {
		t.Fatalf("seed %s's restricted membership: %d rows, %v", feedsReader, seeded.RowsAffected(), err)
	}
	dispatchCall(t, w.board.base, http.MethodPut, "/api/v2/projects/"+named+"/access/persons/"+feedsReader, nil, nil)
	token := w.mint(feedsReader, named, session)
	if status, body := w.as(bearing(token), http.MethodGet, "/api/v1/issues/"+unseen, nil); status != http.StatusNotFound && status != http.StatusForbidden {
		t.Fatalf("the token of %s reads %s of a public project it is not named on: %d %s, want a refusal", feedsReader, unseen, status, body)
	} else {
		t.Logf("the token of %s reads %s: %d", feedsReader, unseen, status)
	}
	if status, body := w.as(bearing(token), http.MethodGet, "/api/v1/issues/"+seen, nil); status != http.StatusOK {
		t.Fatalf("the token of %s reads %s of %s, which names it: %d %s, want 200", feedsReader, seen, named, status, body)
	}
	return token
}

func (w *feedsWorld) mint(person, project, session string) string {
	w.t.Helper()
	var minted struct {
		Token string `json:"token"`
	}
	status, body := w.as(signedInAs(person), http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": session, "projects": []string{project}})
	if status != http.StatusCreated || json.Unmarshal([]byte(body), &minted) != nil || minted.Token == "" {
		w.t.Fatalf("%s mints an agent token that lists %s = %d", person, project, status)
	}
	return minted.Token
}

func (w *feedsWorld) makePrivate(key string) {
	w.t.Helper()
	began := time.Now()
	dispatchCall(w.t, w.board.base, http.MethodPut, "/api/v2/projects/"+key+"/access", map[string]any{"visibility": "private"}, nil)
	w.t.Logf("Dispatch made %s private in %s", key, time.Since(began).Round(time.Millisecond))
}

func (w *feedsWorld) refusedClaim(session, project string) {
	w.t.Helper()
	role := feedsController(project)
	err := w.session(session, project).post("/v1/roles/set", map[string]any{"role": role, "session_id": session})
	if err == nil || !strings.Contains(err.Error(), "= 403 ") || !strings.Contains(err.Error(), `"reason":"role_not_in_project"`) {
		w.t.Fatalf("%s, whose registration names no project, claims %s of the private %s: %v, want 403 role_not_in_project", session, role, project, err)
	}
}

func (w *feedsWorld) awaitHolder(role, session string) {
	w.t.Helper()
	lookup := notify.New(w.listener.url, "")
	idleRigEventually(w.t, fmt.Sprintf("the listener to name %q as the holder of %s", session, role), func() bool {
		holder, err := lookup.RoleHolder(context.Background(), role)
		return err == nil && holder.Session == session
	})
}

func (w *feedsWorld) project(key string) {
	w.t.Helper()
	dispatchCall(w.t, w.board.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": key, "name": "Feeds " + key}, nil)
}

func (w *feedsWorld) publish(keys ...string) {
	w.t.Helper()
	for _, key := range keys {
		if _, err := w.db.Exec(w.t.Context(), `
			insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
			values ($1, null, now(), 1, null)`, key); err != nil {
			w.t.Fatalf("record %s's controller in Dispatch: %v", key, err)
		}
	}
}

func (w *feedsWorld) newest() int64 {
	w.t.Helper()
	var id int64
	if err := w.db.QueryRow(w.t.Context(), `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
		w.t.Fatalf("read Dispatch's newest event: %v", err)
	}
	return id
}

func (w *feedsWorld) feedsAfter(since int64) []feedsStored {
	w.t.Helper()
	rows, err := w.db.Query(w.t.Context(), `select id, project_key, payload from events where type = 'controller.feed' and id > $1 order by id`, since)
	if err != nil {
		w.t.Fatalf("read the controller feeds: %v", err)
	}
	defer rows.Close()
	var feeds []feedsStored
	for rows.Next() {
		var feed feedsStored
		var raw []byte
		if err := rows.Scan(&feed.id, &feed.project, &raw); err != nil {
			w.t.Fatalf("read a controller feed: %v", err)
		}
		if err := json.Unmarshal(raw, &feed.payload); err != nil {
			w.t.Fatalf("decode controller feed %d: %v", feed.id, err)
		}
		feeds = append(feeds, feed)
	}
	if err := rows.Err(); err != nil {
		w.t.Fatalf("read the controller feeds: %v", err)
	}
	return feeds
}

func (w *feedsWorld) ours(feed feedsStored) bool {
	w.t.Helper()
	var kind, issue string
	if err := w.db.QueryRow(w.t.Context(), `select type, coalesce(issue_key, '') from events where id = $1`, feed.payload.Write.EventID).Scan(&kind, &issue); err != nil {
		w.t.Fatalf("read the write %d behind feed %d: %v", feed.payload.Write.EventID, feed.id, err)
	}
	return strings.HasPrefix(kind, "priority.") || w.issues[issue]
}

func (w *feedsWorld) lastWrite(query string, args ...any) int64 {
	w.t.Helper()
	var id int64
	if err := w.db.QueryRow(w.t.Context(), query, args...).Scan(&id); err != nil {
		w.t.Fatalf("read the write's event: %v", err)
	}
	return id
}

func (w *feedsWorld) issueWrite(key, kind string) int64 {
	w.t.Helper()
	return w.lastWrite(`select id from events where issue_key = $1 and type = $2 order by id desc limit 1`, key, kind)
}

func (w *feedsWorld) priorityWrite(id string) int64 {
	w.t.Helper()
	return w.lastWrite(`select id from events where type = 'priority.updated' and payload->>'id' = $1 order by id desc limit 1`, id)
}

func (w *feedsWorld) step(what string, want map[string]string, write func() (string, int64)) {
	w.t.Helper()
	since := w.newest()
	eventType, eventID := write()
	got := map[string][]feedsStored{}
	for _, feed := range w.feedsAfter(since) {
		if w.ours(feed) {
			got[feed.project] = append(got[feed.project], feed)
		}
	}
	if projects, wanted := slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)); !slices.Equal(projects, wanted) {
		w.t.Fatalf("%s: Dispatch committed feeds for %v, want one each for %v", what, projects, wanted)
	}
	for project, kind := range want {
		feed := got[project]
		if len(feed) != 1 {
			w.t.Fatalf("%s: Dispatch committed %d feeds for %s, want one", what, len(feed), project)
		}
		if feed[0].payload.Project != project || feed[0].payload.Write.EventType != eventType || feed[0].payload.Write.EventID != eventID ||
			!slices.ContainsFunc(feed[0].payload.Changes, func(change feedsChange) bool { return change.Kind == kind }) {
			w.t.Fatalf("%s: %s's feed %d is %+v, want the %s write %d with a %s change", what, project, feed[0].id, feed[0].payload, eventType, eventID, kind)
		}
	}
}

func (w *feedsWorld) create(fields map[string]any) string {
	w.t.Helper()
	var created struct {
		Key string `json:"key"`
	}
	dispatchCall(w.t, w.board.base, http.MethodPost, "/api/v1/issues", fields, &created)
	if created.Key == "" {
		w.t.Fatalf("Dispatch created %v without a key", fields)
	}
	w.issues[created.Key] = true
	return created.Key
}

func (w *feedsWorld) createStep(what, project string, fields map[string]any) string {
	w.t.Helper()
	var key string
	fields["project"] = project
	w.step(what, map[string]string{project: "created"}, func() (string, int64) {
		key = w.create(fields)
		return "issue.created", w.issueWrite(key, "issue.created")
	})
	return key
}

func (w *feedsWorld) patch(key string, fields map[string]any) {
	w.t.Helper()
	dispatchCall(w.t, w.board.base, http.MethodPatch, "/api/v1/issues/"+key, fields, nil)
}

func (w *feedsWorld) patchStep(what, key string, fields map[string]any, want map[string]string) {
	w.t.Helper()
	w.step(what, want, func() (string, int64) {
		w.patch(key, fields)
		return "issue.updated", w.issueWrite(key, "issue.updated")
	})
}

func (w *feedsWorld) serve(key string, priorities ...string) {
	w.t.Helper()
	var read struct {
		AdvancesRevision int64 `json:"advances_revision"`
	}
	dispatchCall(w.t, w.board.base, http.MethodGet, "/api/v1/issues/"+key, nil, &read)
	w.patch(key, map[string]any{"advances": priorities, "advances_revision": read.AdvancesRevision})
}

func (w *feedsWorld) serveStep(what, key string, want map[string]string, priorities ...string) {
	w.t.Helper()
	w.step(what, want, func() (string, int64) {
		w.serve(key, priorities...)
		return "issue.updated", w.issueWrite(key, "issue.updated")
	})
}

func (w *feedsWorld) priority(method, path string, fields map[string]any) {
	w.t.Helper()
	status, answer := dispatchAnswerWith(w.t, w.board.base, method, path, fields, signedInAsThePerson)
	if status/100 != 2 {
		w.t.Fatalf("%s %s = %d %s", method, path, status, answer)
	}
}

func (w *feedsWorld) priorityStep(what, method string, fields map[string]any, want map[string]string) {
	w.t.Helper()
	w.step(what, want, func() (string, int64) {
		path := "/api/v1/priorities/board"
		if method == http.MethodDelete {
			path = "/api/v2/priorities/board"
		}
		w.priority(method, path, fields)
		return "priority.updated", w.priorityWrite("board")
	})
}

func (w *feedsWorld) none(what string, write func()) {
	w.t.Helper()
	w.step(what, map[string]string{}, func() (string, int64) {
		write()
		return "", 0
	})
}

func (w *feedsWorld) mark(phase string) {
	w.t.Logf("%s after %s", phase, time.Since(w.began).Round(time.Millisecond))
}

func (w *feedsWorld) run() {
	t := w.t
	t.Helper()
	w.began = time.Now()
	for _, key := range []string{feedsVacant, feedsServes, feedsUnrelated, feedsQuiet, feedsPrivate} {
		w.project(key)
	}
	w.publish(feedsVacant, feedsServes, feedsUnrelated, feedsPrivate)
	w.makePrivate(feedsPrivate)
	w.refusedClaim(feedsOutsider, feedsPrivate)
	first := w.holder("ses-feeds-first", feedsVacant)
	w.first = first.session
	w.holder("ses-feeds-serves", feedsServes)
	w.holder("ses-feeds-unrelated", feedsUnrelated)
	w.holder("ses-feeds-quiet", feedsQuiet)
	w.since = w.newest()
	w.mark("the projects and their controllers were ready")

	held := w.held
	level := map[string]string{feedsVacant: "level", held: "level"}
	root := w.createStep("a root issue", feedsVacant, map[string]any{"title": "A root of the board", "priority": 2})
	sameChild := w.createStep("a child in the root's project", feedsVacant, map[string]any{"title": "A child that takes the root's priority", "parent": root})
	w.createStep("a child in the live controller's project", held, map[string]any{"title": "A child in another project", "parent": root})
	w.createStep("a child with its own priority", held, map[string]any{"title": "A child with its own priority", "parent": root, "priority": 3})
	servingChild := w.createStep("a child in a third project", feedsServes, map[string]any{"title": "A child that serves the board itself", "parent": root, "priority": 3})
	loose := w.createStep("an issue under no parent", held, map[string]any{"title": "An issue under no parent"})
	w.createStep("an issue of the private project", feedsPrivate, map[string]any{"title": "An issue of a project the outsider may not see"})
	w.none("a title edit", func() { w.patch(root, map[string]any{"title": "The root of the board"}) })
	w.patchStep("the root's own priority", root, map[string]any{"priority": 1}, level)

	w.awaitGiven()
	w.mark("the first holder had its feeds")
	if status, body := w.listener.freeClaims(first.session); status/100 != 2 {
		t.Fatalf("the first holder leaves = %d %s", status, body)
	}
	first.end()
	w.inboxes[slices.IndexFunc(w.inboxes, func(inbox *feedsInbox) bool { return inbox.session == w.first })].ended = true
	w.awaitHolder(feedsController(feedsVacant), "")
	w.vacantAt = w.newest()
	w.mark("no session held the role")

	w.patchStep("the root's own priority while no session holds the role", root, map[string]any{"priority": 3}, level)
	w.patchStep("a move under the root", loose, map[string]any{"parent": root}, map[string]string{held: "level"})
	w.none("a new priority", func() {
		w.priority(http.MethodPost, "/api/v2/priorities", map[string]any{"id": "board", "title": "The board"})
	})
	w.serveStep("a child that serves the board", servingChild, map[string]string{feedsServes: "membership"}, "board")
	w.serveStep("the root serves the board", root, map[string]string{feedsVacant: "membership", held: "membership"}, "board")
	wanderer := w.createStep("an issue created while no session holds the role", feedsVacant, map[string]any{"title": "An issue that moves under the board"})
	wandererChild := w.createStep("a child in an unrelated project", feedsUnrelated, map[string]any{"title": "A child that moves with it", "parent": wanderer, "priority": 3})
	w.patchStep("a move under a parent that serves the board", wanderer, map[string]any{"parent": root},
		map[string]string{feedsVacant: "membership", feedsUnrelated: "membership"})
	w.none("a description edit", func() {
		w.priority(http.MethodPatch, "/api/v1/priorities/board", map[string]any{"description": "Ship the board."})
	})
	definition := map[string]string{feedsVacant: "priority", held: "priority", feedsServes: "priority", feedsUnrelated: "priority"}
	w.priorityStep("a rename of the board", http.MethodPatch, map[string]any{"title": "The release board"}, definition)
	w.none("a rename to the same title", func() {
		w.priority(http.MethodPatch, "/api/v1/priorities/board", map[string]any{"title": "The release board"})
	})
	w.none("a second priority", func() {
		w.priority(http.MethodPost, "/api/v2/priorities", map[string]any{"id": "later", "title": "Later"})
	})
	w.priorityStep("a move of the board", http.MethodPatch, map[string]any{"rank": map[string]any{"after": "later"}}, definition)
	w.priorityStep("a deletion of the board", http.MethodDelete, nil, definition)
	w.serve(root, "later")
	w.serve(wandererChild, "later")
	w.patchStep("a move out from under the root", wanderer, map[string]any{"parent": nil}, map[string]string{feedsVacant: "membership"})
	w.step("a close", map[string]string{feedsVacant: "closed"}, func() (string, int64) {
		w.patch(sameChild, map[string]any{"status": "done"})
		return "issue.closed", w.issueWrite(sameChild, "issue.closed")
	})
	w.none("an issue of a project with no recorded controller", func() {
		w.create(map[string]any{"project": feedsQuiet, "title": "An issue of a project nobody controls"})
	})
	w.awaitTriedWhileVacant()
	w.mark("Dispatch had tried each feed of the vacant role")

	w.limitedReader(feedsNext, feedsUnrelated, root, wandererChild)
	w.mark("the next holder's Dispatch credential was refused a read of the project")
	w.holder(feedsNext, feedsVacant)
	w.awaitGiven()
	w.mark("the next holder had its feeds")
	w.fence()
	w.mark("each controller had the fence")
	w.requireEachOnce()
}

func (w *feedsWorld) recipient(feed feedsStored) string {
	switch {
	case feed.project == feedsVacant && feed.id > w.vacantAt:
		return feedsNext
	case feed.project == feedsVacant:
		return w.first
	}
	return w.holders[feed.project]
}

func (w *feedsWorld) given() map[string]map[int64]int {
	given := map[string]map[int64]int{}
	for _, inbox := range w.inboxes {
		counts := map[int64]int{}
		for _, frame := range inbox.frames() {
			var event struct {
				ID   int64  `json:"id"`
				Type string `json:"type"`
			}
			if json.Unmarshal([]byte(frame.Payload), &event) == nil && event.Type == "controller.feed" && event.ID > w.since {
				counts[event.ID]++
			}
		}
		given[inbox.session] = counts
	}
	return given
}

func (w *feedsWorld) holding(session string) bool {
	return slices.ContainsFunc(w.inboxes, func(inbox *feedsInbox) bool { return inbox.session == session })
}

func (w *feedsWorld) awaitGiven() {
	w.t.Helper()
	testwait.Holds(feedsDelivery, idleRigPoll, func() bool {
		given := w.given()
		for _, feed := range w.feedsAfter(w.since) {
			if to := w.recipient(feed); w.holding(to) && given[to][feed.id] == 0 {
				return false
			}
		}
		return true
	})
}

func (w *feedsWorld) awaitTriedWhileVacant() {
	w.t.Helper()
	var vacant []int64
	for _, feed := range w.feedsAfter(w.vacantAt) {
		if feed.project == feedsVacant {
			vacant = append(vacant, feed.id)
		}
	}
	idleRigEventually(w.t, fmt.Sprintf("Dispatch to try each of the feeds %v while no session holds the role", vacant), func() bool {
		var untried int
		if err := w.db.QueryRow(w.t.Context(), `select count(*) from event_delivery_state where id = any($1) and published_at is null and next_attempt_at is null`, vacant).Scan(&untried); err != nil {
			w.t.Fatalf("read the feeds' delivery: %v", err)
		}
		return untried == 0
	})
}

func (w *feedsWorld) fence() {
	w.t.Helper()
	const fence = "sent after every feed of the writes"
	for _, inbox := range w.inboxes {
		if inbox.ended {
			continue
		}
		status, body := w.listener.send(map[string]any{
			"target_session": inbox.session, "message": fence,
			"source": "agent", "source_session": idleRigSender, "idempotency_key": "feeds-fence-" + inbox.session,
		})
		if status/100 != 2 {
			w.t.Fatalf("send %s the fence = %d %s", inbox.session, status, body)
		}
	}
	for _, inbox := range w.inboxes {
		if inbox.ended {
			continue
		}
		idleRigEventually(w.t, inbox.session+" to be given the fence after its feeds", func() bool {
			return slices.ContainsFunc(inbox.frames(), func(frame idleRigEnvelope) bool { return frame.PayloadSummary == fence })
		})
	}
}

func (w *feedsWorld) requireEachOnce() {
	t := w.t
	t.Helper()
	feeds := w.feedsAfter(w.since)
	given := w.given()
	want := map[string]map[int64]bool{}
	var ids, private []int64
	for _, feed := range feeds {
		if feed.project == feedsPrivate {
			private = append(private, feed.id)
			continue
		}
		ids = append(ids, feed.id)
		to := w.recipient(feed)
		if to == "" {
			t.Errorf("feed %d of %s names a project that no session of the scenario controls", feed.id, feed.project)
			continue
		}
		if want[to] == nil {
			want[to] = map[int64]bool{}
		}
		want[to][feed.id] = true
		if n := given[to][feed.id]; n != 1 {
			t.Errorf("feed %d of %s for the %s write %d reached its controller %s %d times, want once", feed.id, feed.project,
				feed.payload.Write.EventType, feed.payload.Write.EventID, to, n)
		}
	}
	for session, counts := range given {
		for id, n := range counts {
			if !want[session][id] {
				t.Errorf("%s was given feed %d %d times, though the feed is for another project or another holder", session, id, n)
			}
		}
	}
	var unsent int
	if err := w.db.QueryRow(t.Context(), `select count(*) from event_delivery_state where id = any($1) and published_at is null`, ids).Scan(&unsent); err != nil {
		t.Fatalf("read the feeds' delivery: %v", err)
	}
	if unsent != 0 {
		t.Errorf("%d of the %d feeds are still unsent in Dispatch", unsent, len(ids))
	}
	var held int
	if err := w.db.QueryRow(t.Context(), `select count(*) from event_delivery_state where id = any($1) and published_at is null`, private).Scan(&held); err != nil {
		t.Fatalf("read the private project's feeds' delivery: %v", err)
	}
	if len(private) == 0 || held != len(private) {
		t.Errorf("Dispatch holds %d of the private project's feeds %v unsent, want each, since no session may hold its role", held, private)
	}
	for _, inbox := range w.inboxes {
		for _, frame := range inbox.frames() {
			if frameOfProject(frame, feedsPrivate) {
				t.Errorf("%s was given %s's frame %s (%s)", inbox.session, feedsPrivate, frame.EventID, frame.PayloadSummary)
			}
		}
	}
	t.Logf("%d feeds, each given once to its controller: %v", len(feeds), given)
}

func frameOfProject(frame idleRigEnvelope, project string) bool {
	var event struct {
		Project  string `json:"project"`
		IssueKey string `json:"issue_key"`
		Payload  struct {
			Project string `json:"project"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(frame.Payload), &event) != nil {
		return strings.Contains(frame.Payload, project)
	}
	return event.Project == project || event.Payload.Project == project || strings.HasPrefix(event.IssueKey, project+"-")
}
