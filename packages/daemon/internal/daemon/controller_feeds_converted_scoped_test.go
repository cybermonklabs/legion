package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const scopedBound = 15 * time.Second

const scopedQuiet = 2 * time.Second

var _ = convertedStep{order: 50, name: "the facts that name no issue", run: (*convertedFeeds).scopedFacts}.add()

var _ = convertedStep{order: 99, name: "a release of one project", prepare: scopedReleasePods, run: (*convertedFeeds).releaseOfOneProject}.inOwnProjectTest()

func (s *convertedFeeds) scopedFacts(t *testing.T) {
	unowned := s.a.rig.create(asSession, "Write the upgrade notes", nil)
	t.Run("the committed order of a project reaches its own admission and no other", func(t *testing.T) {
		s.committedOrderOfAProject(t, unowned.Key)
	})
	t.Run("an unreadable event of an issue no Legion tree holds is settled once and leaves no trace", func(t *testing.T) {
		s.unreadableUnownedEvent(t, unowned.Key)
	})
	t.Run("a priority write that names no issue reaches the controller of each project it touches", s.priorityThatNamesNoIssue)
}

type scopedOrder struct {
	event    int64
	Revision int64    `json:"revision"`
	Keys     []string `json:"keys"`
}

func (s *convertedFeeds) committedOrderOfAProject(t *testing.T, key string) {
	a, b := s.a, s.b
	beforeB := scopedCommitted(t, b)
	feedsBefore := map[*convertedSession]int{a.controller: len(a.controller.feeds()), b.controller: len(b.controller.feeds())}

	a.rig.setStatus(key, "todo")
	var order scopedOrder
	testwait.WithinPolling(t, scopedBound, 50*time.Millisecond, "Dispatch to publish an order of "+a.name+" that holds "+key, func() bool {
		order = scopedPublishedOrder(t, s.board, a.name)
		return slices.Contains(order.Keys, key)
	})

	testwait.WithinPolling(t, scopedBound, 50*time.Millisecond, "the admission of "+a.name+" to hold the order Dispatch published", func() bool {
		held := scopedCommitted(t, a)
		return held != nil && held.Revision == order.Revision
	})
	if held := scopedCommitted(t, a); !slices.Equal(held.Keys, order.Keys) {
		t.Errorf("the admission of %s holds the keys %v at revision %d, want the keys %v Dispatch published in event %d",
			a.name, held.Keys, held.Revision, order.Keys, order.event)
	}
	own := "rank:" + a.name + ":" + intake.DispatchEventID(order.event)
	if marks := scopedRankMarks(t, a); !slices.Contains(marks, own) {
		t.Errorf("the daemon of %s recorded the project facts %v, which do not name event %d of the order", a.name, marks, order.event)
	}
	if rows := scopedFailures(t, a, "notifications.dispatch.project."+a.name+".project.updated"); rows != 0 {
		t.Errorf("the intake of %s holds %d failures of the project subject that carries the order, want none", a.name, rows)
	}

	other := "rank:" + b.name + ":" + intake.DispatchEventID(order.event)
	if marks := scopedRankMarks(t, b); slices.Contains(marks, other) {
		t.Errorf("the daemon of %s recorded event %d of the order of %s as a fact of its own: %v", b.name, order.event, a.name, marks)
	}
	if now := scopedCommitted(t, b); fmt.Sprint(now) != fmt.Sprint(beforeB) {
		t.Errorf("the admission of %s moved to %+v on the order of %s, want it left at %+v", b.name, now, a.name, beforeB)
	}
	time.Sleep(scopedQuiet)
	for _, c := range []*convertedSession{a.controller, b.controller} {
		for _, feed := range c.feeds()[feedsBefore[c]:] {
			if feed.Write.EventID == order.event || feed.Write.EventType == "project.updated" {
				t.Errorf("the controller session %s was given a message of the order event %d: %+v", c.session, order.event, feed)
			}
		}
	}
	if added := len(b.controller.feeds()) - feedsBefore[b.controller]; added != 0 {
		t.Errorf("the controller session %s of %s was given %d messages while only %s changed: %s",
			b.controller.session, b.name, added, a.name, b.controller.summaries())
	}
}

func (s *convertedFeeds) unreadableUnownedEvent(t *testing.T, key string) {
	a := s.a
	var recorded int
	if err := a.rig.pool.QueryRow(t.Context(), `select count(*) from issues where key = $1`, key).Scan(&recorded); err != nil {
		t.Fatalf("read whether the daemon of %s records %s: %v", a.name, key, err)
	}
	if recorded != 0 {
		t.Fatalf("the daemon of %s records %s, so an event of it has an owner", a.name, key)
	}
	framesBefore := map[*convertedSession]int{}
	sessions := []*convertedSession{a.controller, a.architect, a.team2Architect, s.b.controller, s.b.architect}
	for _, c := range sessions {
		framesBefore[c] = len(c.frames())
	}

	subject := "notifications.dispatch.issue." + key + ".issue.updated"
	js := workflowJetStream(t, s.natsURL)
	seq := scopedPublishUnreadable(t, js, subject, "dispatch-987654321")
	consumer, err := js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-"+a.name+"-dispatch")
	if err != nil {
		t.Fatalf("read the Dispatch consumer of %s: %v", a.name, err)
	}
	testwait.WithinPolling(t, scopedBound, 50*time.Millisecond, "the intake of "+a.name+" to settle the unreadable event of "+key, func() bool {
		info, err := consumer.Info(t.Context())
		return err == nil && info.AckFloor.Stream >= seq
	})
	time.Sleep(scopedQuiet)

	var handled int
	for _, line := range loggedLines(t, a.rig.logs.String(), "intake: refused an invalid issue notification") {
		if line["subject"] == subject {
			handled++
		}
	}
	if handled != 1 {
		t.Errorf("the intake of %s handled the unreadable event of %s %d times, want once with no retry", a.name, key, handled)
	}
	if rows := scopedFailures(t, a, subject); rows != 0 {
		t.Errorf("the intake of %s keeps %d records of the unreadable event of %s, want none", a.name, rows, key)
	}
	var queued int
	if err := a.rig.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1`, key).Scan(&queued); err != nil {
		t.Fatalf("read the outbox rows of %s: %v", key, err)
	}
	if queued != 0 {
		t.Errorf("the outbox of %s holds %d rows of %s, want no notice of its unreadable event", a.name, queued, key)
	}
	for _, c := range sessions {
		for _, frame := range c.frames()[framesBefore[c]:] {
			if strings.Contains(frame.text(), key) {
				t.Errorf("the session %s was given a message that names %s: %s (%s)", c.session, key, frame.PayloadSummary, frame.EventID)
			}
		}
	}
}

func (s *convertedFeeds) priorityThatNamesNoIssue(t *testing.T) {
	a, b := s.a, s.b
	id := "board-" + strings.ToLower(a.name)
	dispatchCallAs(t, s.board.base, http.MethodPost, "/api/v2/priorities", map[string]any{"id": id, "title": "The release board"}, nil, asPerson)
	var shown struct {
		AdvancesRevision int64 `json:"advances_revision"`
	}
	dispatchCallAs(t, s.board.base, http.MethodGet, "/api/v1/issues/"+a.key, nil, &shown, asPerson)
	a.rig.patch(a.key, asPerson, map[string]any{"advances": []string{id}, "advances_revision": shown.AdvancesRevision})
	beforeA, beforeB := len(a.controller.feeds()), len(b.controller.feeds())

	dispatchCallAs(t, s.board.base, http.MethodPatch, "/api/v1/priorities/"+id, map[string]any{"title": "The shipping board"}, nil, asPerson)
	renamed := func(c *convertedSession, from int) []receivedControllerFeed {
		var named []receivedControllerFeed
		for _, feed := range c.feeds()[min(from, len(c.feeds())):] {
			if feed.Write.EventType == "priority.updated" {
				named = append(named, feed)
			}
		}
		return named
	}
	testwait.WithinPolling(t, scopedBound, 50*time.Millisecond, "the controller of "+a.name+" to be given the priority write", func() bool {
		return len(renamed(a.controller, beforeA)) > 0
	})
	time.Sleep(scopedQuiet)
	given := renamed(a.controller, beforeA)
	if len(given) != 1 {
		t.Errorf("the controller session %s of %s was given %d messages of the priority write, want one: %s",
			a.controller.session, a.name, len(given), a.controller.summaries())
	}
	if len(given) > 0 {
		if given[0].Project != a.name {
			t.Errorf("the message of the priority write names the project %s, want %s", given[0].Project, a.name)
		}
		if given[0].Write.EventID == 0 {
			t.Errorf("the message of the priority write names no write of Dispatch: %+v", given[0])
		}
	}
	if kept := renamed(b.controller, beforeB); len(kept) != 0 {
		t.Errorf("the controller session %s of %s was given %d messages of a priority no issue of %s serves: %s",
			b.controller.session, b.name, len(kept), b.name, b.controller.summaries())
	}
}

func scopedReleasePods(o *convertedOptions) {
	var mu sync.Mutex
	var seen []string
	released := func(project string) bool {
		mu.Lock()
		defer mu.Unlock()
		if !slices.Contains(seen, project) {
			seen = append(seen, project)
		}
		return len(seen) > 1 && seen[1] == project
	}
	o.configuring(func(project string, cfg *config.Config) {
		if released(project) {
			cfg.WorkerStopTimeout = time.Second
		}
	})
	o.tuning(func(project string, ov *overrides) {
		if released(project) {
			ov.releaseTiming.reread, ov.releaseTiming.poll = 100*time.Millisecond, 50*time.Millisecond
		}
	})
	o.wrapping(func(project string, inner runtime.Runtime) runtime.Runtime {
		if !released(project) {
			return inner
		}
		return scopedPods{agentProgramRuntime: agentProgramRuntime{Runtime: inner}}
	})
}

// scopedPods gives the daemon of one project a runtime that lists no Sandbox, so the project release
// route can start and run a release that deletes nothing.
type scopedPods struct {
	agentProgramRuntime
}

func (scopedPods) SuspendIssue(context.Context, string, string, func(context.Context) (bool, error), ...func(context.Context, runtime.ActRead) error) error {
	return runtime.ErrSandboxChanged
}

func (scopedPods) ProjectSandboxes(context.Context) ([]runtime.ProjectSandbox, error) {
	return nil, nil
}

func (scopedPods) ProjectSandboxesFromAPI(context.Context) ([]runtime.ProjectSandbox, error) {
	return nil, nil
}

func (scopedPods) DeleteProjectSandbox(context.Context, string) error { return nil }

func (scopedPods) ReleaseProjectController(context.Context, claim.Token) error { return nil }

func (s *convertedFeeds) releaseOfOneProject(t *testing.T) {
	a, b := s.a, s.b
	if served := scopedStateRelease(t, b); served != nil {
		t.Fatalf("the daemon of %s serves the release %+v before any was started", b.name, served)
	}
	framesA, feedsB := len(a.controller.frames()), len(b.controller.feeds())

	status, body := b.rig.d.request(http.MethodPost, api.ProjectReleaseRoute, api.ProjectReleaseRequest{Bound: "1s"}, true)
	if status != http.StatusAccepted {
		t.Fatalf("POST %s to the daemon of %s = %d, want 202; body %s", api.ProjectReleaseRoute, b.name, status, body)
	}
	var started api.ProjectReleaseResponse
	if err := json.Unmarshal(body, &started); err != nil || started.ID == 0 {
		t.Fatalf("the release of %s answered %s, want its record: %v", b.name, body, err)
	}
	var finished *api.ProjectReleaseResponse
	testwait.WithinPolling(t, scopedBound, 50*time.Millisecond, "the daemon of "+b.name+" to finish its release", func() bool {
		finished = scopedStateRelease(t, b)
		return finished != nil && finished.ID == started.ID && finished.FinishedAt != nil
	})
	if served := scopedStateRelease(t, a); served != nil {
		t.Errorf("the daemon of %s serves the release %d of %s: %+v", a.name, started.ID, b.name, served)
	}
	if len(finished.Result.Claims) == 0 {
		t.Errorf("the release of %s ended no claim, want the claims of %s: %+v", b.name, b.name, finished.Result)
	}
	for _, ended := range finished.Result.Claims {
		if ended.Token != b.controllerToken && claim.ProjectOfKey(ended.Issue) != b.name {
			t.Errorf("the release of %s ended the claim %s of issue %q, want the claims of %s alone", b.name, ended.Token, ended.Issue, b.name)
		}
	}
	time.Sleep(scopedQuiet)
	for _, token := range []claim.Token{a.controllerToken, a.rig.architectToken(a.key), a.rig.architectToken(a.team2)} {
		var stopped bool
		if err := a.rig.pool.QueryRow(t.Context(), `select release_stopped from claims where token = $1`, string(token)).Scan(&stopped); err != nil {
			t.Fatalf("read the claim %s of %s: %v", token, a.name, err)
		}
		if stopped {
			t.Errorf("the release of %s stopped the claim %s of %s", b.name, token, a.name)
		}
	}
	for _, frame := range a.controller.frames()[framesA:] {
		if strings.Contains(frame.text(), b.name) {
			t.Errorf("the controller session %s of %s was given a message of %s during its release: %s (%s)",
				a.controller.session, a.name, b.name, frame.PayloadSummary, frame.EventID)
		}
	}
	if now := len(b.controller.feeds()); now != feedsB {
		t.Errorf("the controller session %s of %s was given %d feeds of its release: %s",
			b.controller.session, b.name, now-feedsB, b.controller.summaries())
	}
}

func scopedPublishedOrder(t *testing.T, board *scratchDispatch, project string) scopedOrder {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), board.database)
	if err != nil {
		t.Fatalf("open the database of Dispatch: %v", err)
	}
	defer conn.Close(context.WithoutCancel(t.Context()))
	var order scopedOrder
	var raw []byte
	err = conn.QueryRow(t.Context(), `select id, payload->'rank_order' from events
		where project_key = $1 and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object'
		order by seq desc limit 1`, project).Scan(&order.event, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return scopedOrder{}
	}
	if err != nil {
		t.Fatalf("read the orders Dispatch published for %s: %v", project, err)
	}
	if err := json.Unmarshal(raw, &order); err != nil {
		t.Fatalf("decode the order %s Dispatch published for %s: %v", raw, project, err)
	}
	return order
}

func scopedCommitted(t *testing.T, p *convertedProject) *scopedOrder {
	t.Helper()
	var raw []byte
	err := p.rig.pool.QueryRow(t.Context(), `select decision from admission_rank where project = $1`, p.name).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the admission rank of %s: %v", p.name, err)
	}
	var decision struct {
		Committed *scopedOrder `json:"committed"`
	}
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &decision); err != nil {
			t.Fatalf("decode the admission rank %s of %s: %v", raw, p.name, err)
		}
	}
	return decision.Committed
}

func scopedRankMarks(t *testing.T, p *convertedProject) []string {
	t.Helper()
	rows, err := p.rig.pool.Query(t.Context(), `select event_id from processed_events where event_id like $1 order by event_id`,
		"rank:"+p.name+":%")
	if err != nil {
		t.Fatalf("read the project facts %s recorded: %v", p.name, err)
	}
	marks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the project facts %s recorded: %v", p.name, err)
	}
	return marks
}

func scopedFailures(t *testing.T, p *convertedProject, subject string) int {
	t.Helper()
	var rows int
	if err := p.rig.pool.QueryRow(t.Context(), `select count(*) from intake_failures where project = $1 and subject = $2::bytea`,
		p.name, []byte(subject)).Scan(&rows); err != nil {
		t.Fatalf("read the intake records of %s: %v", p.name, err)
	}
	return rows
}

func scopedPublishUnreadable(t *testing.T, js jetstream.JetStream, subject, eventID string) uint64 {
	t.Helper()
	envelope, err := json.Marshal(map[string]any{
		"event_id": eventID, "source": "dispatch", "source_event_id": eventID, "topic": subject, "dedupe_key": eventID,
		"issued_at": time.Now().UnixMilli(), "payload_summary": subject, "payload": `{"type":`, "trace_id": eventID,
	})
	if err != nil {
		t.Fatal(err)
	}
	ack, err := js.Publish(t.Context(), subject, envelope)
	if err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
	return ack.Sequence
}

func scopedStateRelease(t *testing.T, p *convertedProject) *api.ProjectReleaseResponse {
	t.Helper()
	var state struct {
		ProjectRelease *api.ProjectReleaseResponse `json:"projectRelease"`
	}
	if err := json.Unmarshal(p.rig.d.stateBody(), &state); err != nil {
		t.Fatalf("read the state of %s: %v", p.name, err)
	}
	return state.ProjectRelease
}
