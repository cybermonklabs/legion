package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type legionLiveObservation struct {
	key, field, value string
}

func (s *legionLiveSite) observe(ctx context.Context, project string, at time.Time, rows ...legionLiveObservation) error {
	for _, row := range rows {
		if _, err := s.database.Pool.Exec(ctx, `insert into legion_observations (project, issue_key, field, value, observed_at)
			values ($1, $2, $3, $4::jsonb, $5)`, project, row.key, row.field, row.value, at); err != nil {
			return fmt.Errorf("record %s %s: %w", row.key, row.field, err)
		}
	}
	return nil
}

func (s *legionLiveSite) recordRead(ctx context.Context, project string, read wireLegionRead) error {
	_, err := s.database.Pool.Exec(ctx, `insert into legion_reads (project, read_at, ok, error, bytes)
		values ($1, $2, $3, $4, 1024)`, project, read.At, read.OK, read.Error)
	if err != nil {
		return fmt.Errorf("record %s's daemon read: %w", project, err)
	}
	return nil
}

func (s *legionLiveSite) announce(ctx context.Context, project string) error {
	if _, err := s.database.Pool.Exec(ctx, `select pg_notify($1, $2)`, legion.StateChannel, project); err != nil {
		return fmt.Errorf("announce the daemon state of %s: %w", project, err)
	}
	return nil
}

func (s *legionLiveSite) removeDaemon(ctx context.Context, project string) error {
	_, err := legionMeasurementRequest(ctx, s.handler, http.MethodDelete, "/api/v1/projects/"+project+"/legion/daemon", nil, http.StatusNoContent)
	return err
}

var legionLiveStepStart = time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)

func (s *legionLiveSite) writeRun(ctx context.Context, project, issue string, rating bool) error {
	path := "/api/v1/issues/" + issue + "/steps/" + uuid.NewString()
	body := map[string]any{
		"actor": model.Actor{Kind: "session", ID: legionDaemonSessionPrefix + project},
		"task":  "default", "role": "implementer", "generation": 1,
	}
	if rating {
		path += "/rating"
		body["step"], body["kind"] = 0, "retro"
		body["rating"], body["rating_reason"] = 4, "The plan fit the work."
	} else {
		body["step"], body["kind"], body["type"] = 2, "step", "implementation"
		body["agent"], body["started_at"] = "legion-leg-leg-1-implementer", legionLiveStepStart
	}
	raw, err := legionMeasurementRequestAs(ctx, s.handler, http.MethodPut, path, body, http.StatusOK, true)
	if err != nil {
		return err
	}
	var answer model.StepRecord
	if err := json.Unmarshal(raw, &answer); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}

func seedMeasuredLegionLive(ctx context.Context, a *legionLiveSite, started, firstRead time.Time) error {
	for _, project := range []string{"LIVE", "OTHER", "BARE"} {
		if err := legionMeasurementProject(ctx, a.handler, project); err != nil {
			return err
		}
		if err := legionMeasurementNameDaemon(ctx, a.handler, project, "http://legion-"+strings.ToLower(project)+".internal:13370"); err != nil {
			return err
		}
	}
	for _, issue := range []struct {
		project string
		number  int
		title   string
		rank    string
	}{
		{"LIVE", 1, "The issue the page shows", "b"}, {"LIVE", 2, "Another issue of its project", "c"},
		{"LIVE", 3, "The first root in the line", "d"}, {"LIVE", 4, "The second root in the line", "e"},
		{"LIVE", 5, "The root waiting on an ask", "f"}, {"OTHER", 1, "An issue of another project", "a"},
		{"BARE", 1, "An issue of a project that names no daemon", "a"},
	} {
		key := fmt.Sprintf("%s-%d", issue.project, issue.number)
		if _, err := a.database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, rank, priority, parent_key, created_by)
			values ($1, $2, $3, $4, 'in_progress', $5, null, null, '{"kind":"user","id":"alice"}'::jsonb)`,
			key, issue.project, issue.number, issue.title, issue.rank); err != nil {
			return fmt.Errorf("seed %s: %w", key, err)
		}
	}
	claim := legion.ClaimFieldPrefix
	if err := a.observe(ctx, "LIVE", started,
		legionLiveObservation{"LIVE-1", legion.FieldPhase, `"planning"`},
		legionLiveObservation{"LIVE-1", claim + "architect", `"working"`},
		legionLiveObservation{"LIVE-1", claim + "tester", `"idle"`},
		legionLiveObservation{"LIVE-2", legion.FieldPhase, `"admitted"`},
		legionLiveObservation{"LIVE-3", legion.FieldPhase, `"admitted"`},
		legionLiveObservation{"LIVE-4", legion.FieldPhase, `"admitted"`},
		legionLiveObservation{legion.AdmissionKey, legion.FieldAdmission, `{"cap": 2, "active": [], "waiting": ["LIVE-3", "LIVE-4", "LIVE-1"], "blocked": []}`},
		legionLiveObservation{"LIVE-5", legion.FieldPhase, `"awaiting_person"`},
		legionLiveObservation{"LIVE-5", legion.FieldWaitingOn, `{"kind":"ask","ask":"8e7d6c5b-4a3f-4e2d-9c1b-0a9f8e7d6c5b",` +
			`"since":"2026-11-23T08:40:00Z","answeredAt":"2026-11-23T08:55:00Z","answeredBy":"ask","url":"https://dispatch.example/asks/1"}`},
	); err != nil {
		return err
	}
	if err := a.observe(ctx, "OTHER", started, legionLiveObservation{"OTHER-1", legion.FieldPhase, `"planning"`}); err != nil {
		return err
	}
	if err := a.observe(ctx, "BARE", started,
		legionLiveObservation{"BARE-1", legion.FieldPhase, `"implementing"`},
		legionLiveObservation{"BARE-1", claim + "implementer", `"working"`},
		legionLiveObservation{legion.AdmissionKey, legion.FieldAdmission, `{"cap": 1, "active": ["BARE-1"], "waiting": [], "blocked": []}`},
	); err != nil {
		return err
	}
	for _, project := range []string{"LIVE", "OTHER", "BARE"} {
		if err := a.recordRead(ctx, project, wireLegionRead{At: firstRead, OK: true}); err != nil {
			return err
		}
	}
	return a.removeDaemon(ctx, "BARE")
}

// runLegionLive uses the same data, two process boundaries and rows for the elapsed-time
// measurement and for the ordinary correctness test on a controlled hub clock.
func runLegionLive(ctx context.Context, out io.Writer, a, b *legionLiveSite) error {
	var gate legionLiveDialGate
	a.hub.dial = gate.wrap(a.hub.dial)
	a.hub.backoff = func(int) time.Duration { return 50 * time.Millisecond }
	sites := [2]*legionLiveSite{a, b}
	open := func(key string, body legionIssueBody) ([2]*measuredLegionPage, error) {
		var pages [2]*measuredLegionPage
		for i, site := range sites {
			page, err := openMeasuredLegionPage(ctx, site, key, body)
			if err != nil {
				return pages, err
			}
			pages[i] = page
		}
		return pages, nil
	}
	marks := func() [2]int { return [2]int{a.mark(), b.mark()} }
	delta := func(row string, pages [2]*measuredLegionPage, before [2]int, stored time.Time, channel, payload string, body legionIssueBody, runs bool, fields ...string) error {
		for i, page := range pages {
			if page.site.advance != nil {
				if err := page.site.notified(ctx, before[i], channel, payload); err != nil {
					return fmt.Errorf("%s: %w", row, err)
				}
				if err := page.site.settle(ctx); err != nil {
					return fmt.Errorf("%s: %w", row, err)
				}
			}
			revision := page.answer.RunsRevision
			if err := page.delta(ctx, out, stored, body, fields...); err != nil {
				return fmt.Errorf("%s: %w", row, err)
			}
			if got := page.answer.RunsRevision; runs && got <= revision {
				return fmt.Errorf("%s: %s's runs revision went from %d to %d, want it to rise", row, page.name(), revision, got)
			}
		}
		return nil
	}
	at := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	tick := func() time.Time {
		at = at.Add(time.Minute)
		return at
	}
	started, firstRead := tick(), tick()
	if err := seedMeasuredLegionLive(ctx, a, started, firstRead); err != nil {
		return err
	}

	// L-1: the issue snapshot at each hub and the separately subscribed issue waiting on an ask.
	state := legionIssueWant{phase: "planning", since: started,
		roles: []wireLegionRole{{"architect", "working"}, {"tester", "idle"}},
		line:  &wireLegionWaitingLine{Place: 3, Length: 3}, blockedBy: []string{},
	}
	body := legionIssueBody{configured: true, state: &state, read: &wireLegionRead{At: firstRead, OK: true}}
	pages, err := open("LIVE-1", body)
	if err != nil {
		return fmt.Errorf("L-1: %w", err)
	}
	if _, err := open("LIVE-5", legionIssueBody{configured: true, read: body.read, state: &legionIssueWant{
		phase: "awaiting_person", since: started, roles: []wireLegionRole{}, blockedBy: []string{},
		waitingOn: map[string]any{
			"kind": "ask", "ask": "8e7d6c5b-4a3f-4e2d-9c1b-0a9f8e7d6c5b", "since": "2026-11-23T08:40:00Z",
			"answered_at": "2026-11-23T08:55:00Z", "answered_by": "ask",
		},
	}}); err != nil {
		return fmt.Errorf("L-1 waiting_on: %w", err)
	}
	for _, site := range sites {
		if err := site.connected(ctx, 0); err != nil {
			return err
		}
		if err := site.settle(ctx); err != nil {
			return err
		}
	}

	// L-2 to L-7: phase, claim, slot, place in the line, failed read, then an unchanged good read.
	phase := func(value string) legionLiveObservation {
		return legionLiveObservation{"LIVE-1", legion.FieldPhase, value}
	}
	publish := func(row string, fields ...string) error {
		before := marks()
		if err := a.announce(ctx, "LIVE"); err != nil {
			return err
		}
		return delta(row, pages, before, time.Now(), legion.StateChannel, "LIVE", body, false, fields...)
	}
	state.phase, state.since, state.seen = "implementing", tick(), true
	if err := a.observe(ctx, "LIVE", state.since, phase(`"implementing"`)); err != nil {
		return err
	}
	body.read = &wireLegionRead{At: tick(), OK: true}
	if err := a.recordRead(ctx, "LIVE", *body.read); err != nil {
		return err
	}
	if err := publish("L-2", "read", "state"); err != nil {
		return err
	}
	for _, change := range []struct {
		row    string
		update func()
		stored legionLiveObservation
	}{
		{"L-3", func() { state.roles = []wireLegionRole{{"architect", "working"}, {"tester", "working"}} },
			legionLiveObservation{"LIVE-1", legion.ClaimFieldPrefix + "tester", `"working"`}},
		{"L-4", func() { state.slot = new(1) }, legionLiveObservation{"LIVE-1", legion.FieldSlot, `1`}},
		{"L-5", func() { state.line = &wireLegionWaitingLine{Place: 2, Length: 3} },
			legionLiveObservation{legion.AdmissionKey, legion.FieldAdmission, `{"cap": 2, "active": [], "waiting": ["LIVE-3", "LIVE-1", "LIVE-4"], "blocked": []}`}},
	} {
		change.update()
		if err := a.observe(ctx, "LIVE", tick(), change.stored); err != nil {
			return err
		}
		if err := publish(change.row, "state"); err != nil {
			return err
		}
	}
	for _, row := range []string{"L-6", "L-7"} {
		body.read = &wireLegionRead{At: tick(), OK: row == "L-7"}
		if !body.read.OK {
			body.read.Error = new("the Legion daemon could not be read: context deadline exceeded")
		}
		if err := a.recordRead(ctx, "LIVE", *body.read); err != nil {
			return err
		}
		if err := publish(row, "read"); err != nil {
			return err
		}
	}

	writeRun := func(row, project, key string, pages [2]*measuredLegionPage, body legionIssueBody, rating bool) error {
		before := marks()
		if err := a.writeRun(ctx, project, key, rating); err != nil {
			return fmt.Errorf("%s: %w", row, err)
		}
		return delta(row, pages, before, time.Now(), workflowstore.RunsChannel, key, body, true, "runs_revision")
	}
	if err := writeRun("L-8", "LIVE", "LIVE-1", pages, body, false); err != nil {
		return err
	}
	if err := writeRun("L-9", "LIVE", "LIVE-1", pages, body, true); err != nil {
		return err
	}
	// L-10 and L-11: neither another project nor another issue marks the subscribed view.
	quiet := func(row, channel, key string, write func() error) error {
		for _, site := range sites {
			if err := site.settle(ctx); err != nil {
				return err
			}
		}
		before := marks()
		if err := write(); err != nil {
			return err
		}
		for i, page := range pages {
			if err := page.site.notified(ctx, before[i], channel, key); err != nil {
				return fmt.Errorf("%s: %w", row, err)
			}
			if err := page.unread(before[i]); err != nil {
				return fmt.Errorf("%s: %w", row, err)
			}
		}
		return nil
	}
	if err := quiet("L-10", legion.StateChannel, "OTHER", func() error {
		if err := a.observe(ctx, "OTHER", tick(), legionLiveObservation{"OTHER-1", legion.FieldPhase, `"testing"`}); err != nil {
			return err
		}
		if err := a.recordRead(ctx, "OTHER", wireLegionRead{At: tick(), OK: true}); err != nil {
			return err
		}
		return a.announce(ctx, "OTHER")
	}); err != nil {
		return err
	}
	if err := quiet("L-11", workflowstore.RunsChannel, "LIVE-2", func() error {
		return a.writeRun(ctx, "LIVE", "LIVE-2", false)
	}); err != nil {
		return err
	}

	// L-12: run B commits through the API while run A is open; both commits raise the revision.
	held, err := a.database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("L-12: begin run A: %w", err)
	}
	defer held.Rollback(context.WithoutCancel(ctx))
	if err := store.LockOwnersShared(ctx, held, store.IssueOwner("LIVE-1")); err != nil {
		return fmt.Errorf("L-12: lock LIVE-1 for run A: %w", err)
	}
	if _, _, err := workflowstore.PutStep(ctx, held, workflowstore.StepWrite{
		ID: uuid.NewString(), Issue: "LIVE-1", Project: new("LIVE"), Task: new("default"), Place: new(3),
		Kind: new(workflowstore.StepKindStep), Role: new("tester"), Type: new("testing"),
		Agent: new("legion-live-live-1-tester"), Generation: new(int64(1)), StartedAt: new(legionLiveStepStart),
	}, model.Actor{Kind: "session", ID: legionDaemonSessionPrefix + "LIVE"}, time.Now()); err != nil {
		return fmt.Errorf("L-12: write run A: %w", err)
	}
	if err := writeRun("L-12 run B", "LIVE", "LIVE-1", pages, body, false); err != nil {
		return err
	}
	before := marks()
	if err := held.Commit(ctx); err != nil {
		return fmt.Errorf("L-12: commit run A: %w", err)
	}
	if err := delta("L-12 run A", pages, before, time.Now(), workflowstore.RunsChannel, "LIVE-1", body, true, "runs_revision"); err != nil {
		return err
	}

	// L-15 to L-19: an issue with no daemon; runs, the daemon setting, and its removal.
	bare := legionIssueBody{configured: false}
	barePages, err := open("BARE-1", bare)
	if err != nil {
		return fmt.Errorf("L-15: %w", err)
	}
	for _, page := range barePages {
		if page.answer.RunsRevision != 0 {
			return fmt.Errorf("L-15: %s's runs revision is %d, want 0", page.name(), page.answer.RunsRevision)
		}
	}
	if err := writeRun("L-16", "BARE", "BARE-1", barePages, bare, false); err != nil {
		return err
	}
	before = marks()
	if err := legionMeasurementNameDaemon(ctx, a.handler, "BARE", "http://legion-bare.internal:13370"); err != nil {
		return fmt.Errorf("L-17: %w", err)
	}
	stored := time.Now()
	named := legionIssueBody{configured: true, state: &legionIssueWant{
		phase: "implementing", since: started, roles: []wireLegionRole{{"implementer", "working"}}, blockedBy: []string{},
	}, read: &wireLegionRead{At: firstRead, OK: true}}
	if err := delta("L-17", barePages, before, stored, legion.StateChannel, "BARE", named, false, "configured", "read", "state"); err != nil {
		return err
	}
	revisions := [2]int64{barePages[0].answer.RunsRevision, barePages[1].answer.RunsRevision}
	before = marks()
	if err := a.removeDaemon(ctx, "BARE"); err != nil {
		return fmt.Errorf("L-18: %w", err)
	}
	if err := delta("L-18", barePages, before, time.Now(), legion.StateChannel, "BARE", bare, false, "configured", "read", "state"); err != nil {
		return err
	}
	for i, page := range barePages {
		if after := page.answer.RunsRevision; after != revisions[i] {
			return fmt.Errorf("L-18: %s's runs revision went from %d to %d, want it kept", page.name(), revisions[i], after)
		}
	}
	if err := writeRun("L-19", "BARE", "BARE-1", barePages, bare, false); err != nil {
		return err
	}

	// L-13: hub A misses a change while its listener is down, and sends it after reconnecting.
	if err := a.settle(ctx); err != nil {
		return err
	}
	start := a.mark()
	if err := gate.disconnect(ctx, a.database); err != nil {
		return fmt.Errorf("L-13: %w", err)
	}
	state.phase, state.since = "testing", tick()
	if err := a.observe(ctx, "LIVE", state.since, phase(`"testing"`)); err != nil {
		return err
	}
	// An unseen write must not mark the view. Wait through the latest possible recompute time
	// before reconnecting; reconnect itself is what lets a correct hub learn of the write.
	quietTimer := time.NewTimer(viewMaxWait)
	defer quietTimer.Stop()
	select {
	case sent := <-pages[0].socket:
		return fmt.Errorf("L-13: hub A sent a frame with no listener: %+v", sent.frame)
	case <-ctx.Done():
		return fmt.Errorf("L-13: hold hub A offline: %w", ctx.Err())
	case <-quietTimer.C:
	}
	if err := pages[0].unread(start); err != nil {
		return fmt.Errorf("L-13 while hub A's listener is down: %w", err)
	}
	gate.reconnect()
	if err := a.connected(ctx, start); err != nil {
		return fmt.Errorf("L-13: %w", err)
	}
	heard := time.Now()
	if a.advance != nil {
		if err := a.settle(ctx); err != nil {
			return err
		}
	}
	if err := pages[0].delta(ctx, out, heard, body, "state"); err != nil {
		return fmt.Errorf("L-13: %w", err)
	}
	return nil
}
