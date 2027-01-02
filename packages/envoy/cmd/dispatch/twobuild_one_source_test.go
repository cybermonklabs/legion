//go:build twobuild

package main

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

type oneSourceStep struct {
	name    string
	crosses bool
	do      func(w *oneSourceWorld, p *dispatchProcess) error
}

func (w *oneSourceWorld) take(step oneSourceStep, mainly *dispatchProcess) error {
	through := mainly
	if step.crosses {
		through = w.servers.other(mainly)
	}
	w.note("== " + step.name)
	if err := step.do(w, through); err != nil {
		return fmt.Errorf("%s: %s through the %s: %w", w.name, step.name, w.servers.builds.buildName(through), err)
	}
	w.seen = nil
	if err := w.agree(); err != nil {
		return fmt.Errorf("%s: after %s through the %s: %w", w.name, step.name, w.servers.builds.buildName(through), err)
	}
	w.note(w.seen...)
	return nil
}

func (w *oneSourceWorld) run(t *testing.T, steps []oneSourceStep, mainly *dispatchProcess) {
	t.Helper()
	for _, step := range steps {
		if err := w.take(step, mainly); err != nil {
			t.Fatal(err)
		}
	}
}

func (w *oneSourceWorld) noteEvents(t *testing.T) {
	t.Helper()
	events := queryRows(t, w.servers.builds, "read the events of "+w.name, `
		select jsonb_build_object('type', type, 'actor', actor, 'item', coalesce(payload->>'ask_id', payload->>'id'),
			'people', payload->'thread_logins', 'named', payload->'named_targets', 'session', payload->'session_id',
			'answer', payload->'answer', 'before', payload->'previous_answer', 'resolution', payload->'resolution')::text
		from events
		where (type like 'comment.%' or type like 'ask.%')
		  and (issue_key in (select key from issues where project_key = $1)
			or artifact_id in (select id from artifacts where project_key = $1)
			or coalesce(payload->>'ask_id', payload->>'id') = any($2))
		order by id`, w.project, slices.Collect(maps.Values(w.ids)))
	if id := w.ids["session post"]; id != "" && !slices.ContainsFunc(events, func(event string) bool { return strings.Contains(event, id) }) {
		t.Errorf("%s: no event of the post to a session is compared", w.name)
	}
	for i, event := range events {
		events[i] = w.plain(event)
	}
	itemOf := func(event string) string {
		item, _, _ := strings.Cut(event, `"type"`)
		return item
	}
	slices.SortStableFunc(events, func(a, b string) int { return strings.Compare(itemOf(a), itemOf(b)) })
	w.note("== the events of each item")
	w.note(events...)
}

func (w *oneSourceWorld) requireAsAlone(t *testing.T, alone *oneSourceWorld) {
	t.Helper()
	w.noteEvents(t)
	at, differs := firstDifference(w.trace, alone.trace)
	if !differs {
		return
	}
	step := "the start"
	for _, line := range w.trace[:min(at+1, len(w.trace))] {
		if after, opens := strings.CutPrefix(line, "== "); opens {
			step = after
		}
	}
	t.Errorf("%s differs from the older build alone at %q:\n%s\nwhere the older build alone had\n%s",
		w.name, step, lineAt(w.trace, at), lineAt(alone.trace, at))
}

func (s *oneSourceServers) startOlderAlone(t *testing.T, steps []oneSourceStep) *oneSourceWorld {
	t.Helper()
	s.startOlder(t)
	alone := s.newWorld(t, s.older, "the older build alone")
	alone.run(t, steps, s.older)
	alone.noteEvents(t)
	return alone
}

func runInTurn(t *testing.T, steps []oneSourceStep, copied ...string) {
	s := newOneSourceServers(t)
	alone := s.startOlderAlone(t, steps)
	s.startNewer(t)
	for _, mainly := range s.running() {
		w := s.newWorld(t, mainly, "the list through the "+s.builds.buildName(mainly))
		w.run(t, steps, mainly)
		w.requireAsAlone(t, alone)
	}
	requireCopiesEqualTheGraph(t, s.builds, copied...)
}

func runAtOnce(t *testing.T, steps []oneSourceStep, copied ...string) {
	s := newOneSourceServers(t)
	alone := s.startOlderAlone(t, steps)
	s.startNewer(t)
	servers := s.running()
	worlds := make([]*oneSourceWorld, len(servers))
	for i, mainly := range servers {
		worlds[i] = s.newWorld(t, mainly, "the list beside the other build's, mainly through the "+s.builds.buildName(mainly))
	}
	for _, step := range steps {
		failed := make([]error, len(worlds))
		var both sync.WaitGroup
		for i, w := range worlds {
			both.Go(func() { failed[i] = w.take(step, servers[i]) })
		}
		both.Wait()
		if err := errors.Join(failed...); err != nil {
			t.Fatal(err)
		}
	}
	for _, w := range worlds {
		w.requireAsAlone(t, alone)
	}
	requireCopiesEqualTheGraph(t, s.builds, copied...)
}

func runWhileTheNewerBuildIsAway(t *testing.T, steps []oneSourceStep, copied ...string) {
	s := newOneSourceServers(t)
	alone := s.startOlderAlone(t, steps)
	s.startNewer(t)
	left, back := len(steps)/3, 2*len(steps)/3
	handed := s.newWorld(t, s.newer, "the list that the newer build leaves and takes up again")
	handed.run(t, steps[:left], s.newer)
	s.stopNewer(t)
	handed.run(t, steps[left:back], s.older)
	after := s.newWorld(t, s.older, "the list through the older build after the newer one stopped")
	after.run(t, steps, s.older)
	s.startNewer(t)
	for _, w := range []*oneSourceWorld{handed, after} {
		if err := w.agree(); err != nil {
			t.Fatalf("%s, once the newer build is back: %v", w.name, err)
		}
	}
	handed.run(t, steps[back:], s.newer)
	again := s.newWorld(t, s.newer, "the list through the newer build started again")
	again.run(t, steps, s.newer)
	for _, w := range []*oneSourceWorld{handed, after, again} {
		w.requireAsAlone(t, alone)
	}
	requireCopiesEqualTheGraph(t, s.builds, copied...)
}

func TestTwoBuildsWriteCommentsInTurnAsTheOlderAlone(t *testing.T) {
	t.Parallel()
	runInTurn(t, commentSteps(), "comments", "user_threads")
}

func TestTwoBuildsWriteCommentsAtOnceAsTheOlderAlone(t *testing.T) {
	t.Parallel()
	runAtOnce(t, commentSteps(), "comments", "user_threads")
}

func TestTwoBuildsWriteCommentsAfterTheNewerStopsAsTheOlderAlone(t *testing.T) {
	t.Parallel()
	runWhileTheNewerBuildIsAway(t, commentSteps(), "comments", "user_threads")
}

func TestTwoBuildsAnswerQuestionsInTurnAsTheOlderAlone(t *testing.T) {
	t.Parallel()
	runInTurn(t, questionSteps(), "asks", "user_threads")
}

func TestTwoBuildsAnswerQuestionsAtOnceAsTheOlderAlone(t *testing.T) {
	t.Parallel()
	runAtOnce(t, questionSteps(), "asks", "user_threads")
}

func TestTwoBuildsAnswerQuestionsAfterTheNewerStopsAsTheOlderAlone(t *testing.T) {
	t.Parallel()
	runWhileTheNewerBuildIsAway(t, questionSteps(), "asks", "user_threads")
}

func TestTwoBuildsServeTheCommandBarInTurnAsTheOlderAlone(t *testing.T) {
	t.Parallel()
	runInTurn(t, commandBarSteps(), "going_requests", "going_runs")
}

func TestTwoBuildsServeTheCommandBarAtOnceAsTheOlderAlone(t *testing.T) {
	t.Parallel()
	runAtOnce(t, commandBarSteps(), "going_requests", "going_runs")
}

func TestTwoBuildsServeTheCommandBarAfterTheNewerStopsAsTheOlderAlone(t *testing.T) {
	t.Parallel()
	runWhileTheNewerBuildIsAway(t, commandBarSteps(), "going_requests", "going_runs")
}

func TestTwoBuildsKeepOneOfTwoEndingsOfAShortAnswer(t *testing.T) {
	t.Parallel()
	s := newOneSourceServers(t)
	s.startOlder(t)
	s.startNewer(t)
	w := s.newWorld(t, s.older, "two endings at once")
	application := map[*dispatchProcess]string{s.older: oneSourceOlder, s.newer: oneSourceNewer}
	lock := regexp.MustCompile(`from graph_nodes where kind`)
	const itself = ""
	type ending struct {
		through *dispatchProcess
		reason  string
	}
	for i, race := range [][2]ending{
		{{s.older, "stopped"}, {s.newer, "superseded"}},
		{{s.newer, "stopped"}, {s.older, "superseded"}},
		{{s.older, itself}, {s.newer, "stopped"}},
		{{s.newer, "stopped"}, {s.older, itself}},
		{{s.newer, itself}, {s.older, "stopped"}},
		{{s.older, "stopped"}, {s.newer, itself}},
	} {
		runs := race[0].through
		if race[1].reason == itself {
			runs = race[1].through
		}
		name := fmt.Sprintf("race %d, over an answer of the %s", i+1, s.builds.buildName(runs))
		answer, err := w.startShortAnswer(runs, "race "+strconv.Itoa(i+1))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		holder := holdInTransaction(t, s.builds.database, `select 1 from graph_nodes where kind = 'interaction' and id = '`+answer.id+`' for no key update`)
		var cancelled []chan error
		for _, one := range race {
			if one.reason == itself {
				answer.release()
			} else {
				done := make(chan error, 1)
				cancelled = append(cancelled, done)
				go func() {
					ended, err := one.through.trySend(http.MethodPut, "/api/v2/going-requests/"+answer.id+"/cancellation", `{"reason":"`+one.reason+`"}`, w.person("asker"))
					if err == nil && ended.status != http.StatusOK {
						err = fmt.Errorf("the %s answered the cancellation %s, want 200", s.builds.buildName(one.through), ended)
					}
					done <- err
				}()
			}
			queuedBackend(t, s.builds.database, holder, []string{application[one.through]}, lock)
		}
		release(t, holder)
		for _, done := range cancelled {
			if err := testwait.Receive(t, "a cancellation in "+name, done); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		frames, err := w.endOf(answer)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		answer.release()
		t.Logf("%s: %q stands", name, frames[len(frames)-1])
		numbers := queryRows(t, s.builds, "read the stored frames", `
			select 'fact ' || (to_id::jsonb->>'sequence') || ' ' || (to_id::jsonb->>'name') from graph_tuples
			where from_kind = 'interaction' and from_id = $1::text and kind = 'frame' and to_kind = 'value' and asserted
			union all
			select 'row ' || held.sequence || ' ' || held.name || ' without its fact' from going_events held
			where held.request_id = $1::text::uuid and not exists (select from going_request_parts part
				where part.request_id = $1::text and (part.sequence, part.name, part.data) = (held.sequence, held.name, held.data))`, answer.id)
		var want []string
		for _, frame := range frames {
			parts := strings.Fields(frame)
			want = append(want, "fact "+parts[1]+" "+parts[3])
		}
		slices.Sort(numbers)
		slices.Sort(want)
		if !slices.Equal(numbers, want) {
			t.Errorf("%s: the database holds the frames %q, and both streams showed %q", name, numbers, want)
		}
	}
	requireCopiesEqualTheGraph(t, s.builds, "going_requests")
}

// TestTwoBuildsSweepTheShortAnswersOfEachOther leaves two answers of one build in each turn, one past
// its end and one past the hour, for the background pass of the other build.
func TestTwoBuildsSweepTheShortAnswersOfEachOther(t *testing.T) {
	t.Parallel()
	s := newOneSourceServers(t)
	const sweep = "DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"
	s.env[sweep] = "1s"
	s.startOlder(t)
	s.env[sweep] = "1h"
	s.startNewer(t)
	w := s.newWorld(t, s.older, "answers that the other build sweeps")
	kill := func(p *dispatchProcess) {
		t.Helper()
		if err := p.Cmd.Process.Kill(); err != nil {
			t.Fatalf("kill the %s: %v", s.builds.buildName(p), err)
		}
		p.WaitExit(t, "SIGKILL")
	}
	change := func(statement, id string) {
		t.Helper()
		changed, err := s.builds.database.Pool.Exec(s.ctx, statement, id)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("%s changed %d rows, %v; want 1", statement, changed.RowsAffected(), err)
		}
	}
	for _, turn := range []struct {
		name    string
		of      func() *dispatchProcess
		then    func()
		readers func() []*dispatchProcess
	}{
		{"the newer build's answers while both run", func() *dispatchProcess { return s.newer }, func() {}, s.running},
		{"the newer build's answers after it is gone", func() *dispatchProcess { return s.newer }, func() { kill(s.newer); s.newer = nil }, s.running},
		{"the older build's answers after it is gone", func() *dispatchProcess {
			s.env[sweep] = "1s"
			s.startNewer(t)
			return s.older
		}, func() { kill(s.older) }, func() []*dispatchProcess { return []*dispatchProcess{s.newer} }},
	} {
		through := turn.of()
		old, err := w.startShortAnswer(through, turn.name+", past the hour")
		if err != nil {
			t.Fatalf("%s: %v", turn.name, err)
		}
		old.release()
		if _, err := w.endOf(old); err != nil {
			t.Fatalf("%s: %v", turn.name, err)
		}
		open, err := w.startShortAnswer(through, turn.name+", past its end")
		if err != nil {
			t.Fatalf("%s: %v", turn.name, err)
		}
		t.Cleanup(open.release)
		turn.then()
		change(`update graph_nodes set made_at = now() - interval '61 minutes' where kind = 'interaction' and id = $1`, old.id)
		change(`update graph_nodes set attributes = jsonb_set(attributes, '{ends_at}', to_jsonb(now() - interval '1 minute')) where kind = 'interaction' and id = $1`, open.id)
		want := []string{"ended " + open.id + " " + contracts.GoingErrorAnswerDidNotArrive, "gone " + old.id}
		testwait.Until(t, turn.name+": one answer to end and the other to go", func() ([]string, bool) {
			held := queryRows(t, s.builds, "read the two answers", `
				select 'ended ' || r.id || ' ' || (part.data->>'code') from going_requests r join going_request_parts part on part.request_id = r.id::text
				where r.id = $1::text::uuid and part.name = 'error'
				union all
				select 'gone ' || id from graph_nodes node where kind = 'interaction' and id = $2 and state = 'gone'
					and not exists (select from going_requests where id::text = node.id)
				order by 1`, open.id, old.id)
			return held, slices.Equal(held, want)
		})
		for _, p := range turn.readers() {
			frames, err := s.follow(p, w.person("asker"), open.id).whole(s.ctx)
			if err == nil {
				err = oneTerminalFrame(frames)
			}
			if err != nil {
				t.Errorf("%s: the %s: %v", turn.name, s.builds.buildName(p), err)
			}
		}
	}
}

func TestTwoBuildsFollowAQuestionWhoseFollowerRowsChangedByHand(t *testing.T) {
	t.Parallel()
	s := newOneSourceServers(t)
	s.startOlder(t)
	s.startNewer(t)
	w := s.newWorld(t, s.older, "follower rows changed by hand")
	if err := w.ask(s.older, "quoting question", w.agent(), "issues/"+w.issue, map[string]any{"actor": w.session("asking")}); err != nil {
		t.Fatal(err)
	}
	question := w.ids["quoting question"]
	lost, ended := w.session("lost")["id"], w.session("ended")["id"]
	change := func(p *dispatchProcess, method, role string) {
		t.Helper()
		if err := w.followAs(p, method, "quoting question", role); err != nil {
			t.Fatal(err)
		}
	}
	requireFollowers := func(when string, want ...string) {
		t.Helper()
		for _, p := range s.running() {
			shown, err := w.question(p, question)
			if err != nil {
				t.Fatal(err)
			}
			var sessions []string
			for _, follower := range shown.Followers {
				if follower.SessionID == lost || follower.SessionID == ended {
					sessions = append(sessions, follower.SessionID)
				}
			}
			slices.Sort(sessions)
			if !slices.Equal(sessions, want) {
				t.Errorf("%s, the %s shows the followers %q, want %q", when, s.builds.buildName(p), sessions, want)
			}
		}
	}
	change(s.older, http.MethodPut, "lost")
	change(s.newer, http.MethodPut, "ended")
	change(s.older, http.MethodDelete, "ended")
	requireFollowers("before the rows change", lost)
	for _, byHand := range []struct{ statement, session string }{
		{`delete from ask_followers where ask_id = $1::text::uuid and session_id = $2`, lost},
		{`insert into ask_followers (ask_id, session_id, node_kind, node_address) values ($1::text::uuid, $2, 'ask', $1::text)`, ended},
	} {
		changed, err := s.builds.database.Pool.Exec(s.ctx, byHand.statement, question, byHand.session)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("%s changed %d rows, %v; want 1", byHand.statement, changed.RowsAffected(), err)
		}
	}
	change(s.newer, http.MethodPut, "ended")
	change(s.older, http.MethodPut, "lost")
	requireFollowers("after both sessions follow", ended, lost)
	change(s.older, http.MethodDelete, "ended")
	change(s.newer, http.MethodDelete, "lost")
	requireFollowers("after both sessions unfollow")
	change(s.older, http.MethodPut, "ended")
	change(s.newer, http.MethodPut, "lost")
	requireFollowers("after both sessions follow again", ended, lost)
	change(s.newer, http.MethodDelete, "ended")
	change(s.older, http.MethodDelete, "lost")
	requireFollowers("at the end")
	requireCopiesEqualTheGraph(t, s.builds, "asks")
}
