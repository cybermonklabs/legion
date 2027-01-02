//go:build twobuild

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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
	began, done := time.Now(), make(chan struct{})
	go reportAHang(w, through, step.name, done)
	err := step.do(w, through)
	close(done)
	fmt.Printf("STEPTIME %6d ms | %s | %s | %s\n", time.Since(began).Milliseconds(), step.name, w.servers.builds.buildName(through), w.name)
	if err != nil {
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
			or artifact_id in (select id from artifacts where project_key = $1))
		order by id`, w.project)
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
	runInTurn(t, commentSteps(), "comments")
}

func TestTwoBuildsWriteCommentsAtOnceAsTheOlderAlone(t *testing.T) {
	t.Parallel()
	runAtOnce(t, commentSteps(), "comments")
}

func TestTwoBuildsWriteCommentsAfterTheNewerStopsAsTheOlderAlone(t *testing.T) {
	t.Parallel()
	runWhileTheNewerBuildIsAway(t, commentSteps(), "comments")
}

func TestTwoBuildsAnswerQuestionsInTurnAsTheOlderAlone(t *testing.T) {
	t.Parallel()
	runInTurn(t, questionSteps(), "asks")
}

func TestTwoBuildsAnswerQuestionsAtOnceAsTheOlderAlone(t *testing.T) {
	t.Parallel()
	runAtOnce(t, questionSteps(), "asks")
}

func TestTwoBuildsAnswerQuestionsAfterTheNewerStopsAsTheOlderAlone(t *testing.T) {
	t.Parallel()
	runWhileTheNewerBuildIsAway(t, questionSteps(), "asks")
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
			select 'row ' || sequence || ' ' || name from going_events where request_id = $1::text::uuid
			union all
			select 'fact ' || (to_id::jsonb->>'sequence') || ' ' || (to_id::jsonb->>'name') from graph_tuples
			where from_kind = 'interaction' and from_id = $1::text and kind = 'frame' and to_kind = 'value' and asserted`, answer.id)
		var want []string
		for _, frame := range frames {
			parts := strings.Fields(frame)
			want = append(want, "row "+parts[1]+" "+parts[3], "fact "+parts[1]+" "+parts[3])
		}
		slices.Sort(numbers)
		slices.Sort(want)
		if !slices.Equal(numbers, want) {
			t.Errorf("%s: the database holds the frames %q, and both streams showed %q", name, numbers, want)
		}
	}
	requireCopiesEqualTheGraph(t, s.builds, "going_requests")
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

func reportAHang(w *oneSourceWorld, p *dispatchProcess, step string, done chan struct{}) {
	for _, after := range []time.Duration{3 * time.Second, 3 * time.Second} {
		select {
		case <-done:
			return
		case <-time.After(after):
		}
		say := func(what, text string) {
			for _, line := range strings.Split(text, "\n") {
				fmt.Printf("HANG %s | %s\n", what, line)
			}
		}
		say("step", step+" through the "+w.servers.builds.buildName(p)+", "+w.name)
		rows, err := tryQueryRows(context.Background(), w.servers.builds, "read the sessions", `
			select concat_ws(' ', pid, application_name, state, wait_event_type, wait_event, 'blocked by', pg_blocking_pids(pid)::text,
				'xact', (now() - xact_start)::text, 'query', (now() - query_start)::text, left(regexp_replace(query, '\s+', ' ', 'g'), 400))
			from pg_stat_activity where datname = current_database() and (state <> 'idle' or cardinality(pg_blocking_pids(pid)) > 0) order by xact_start`)
		say("sessions", fmt.Sprint(err)+"\n"+strings.Join(rows, "\n"))
		output := p.Output.String()
		say("server", output[max(0, len(output)-5000):])
		address, ok := pprofListeningAddress(p.serverLines())
		if !ok {
			say("stacks", "no profiler address")
			continue
		}
		response, err := http.Get("http://" + address + "/debug/pprof/goroutine?debug=2")
		if err != nil {
			say("stacks", err.Error())
			continue
		}
		stacks, _ := io.ReadAll(response.Body)
		response.Body.Close()
		say("stacks", string(stacks))
	}
}
