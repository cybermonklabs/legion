//go:build twobuild

package main

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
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

const (
	releaseAnswerWindow = 20 * time.Minute
	workedPastTheLease  = 2 * time.Minute
)

func answerEndings(t *testing.T, pool *store.Pool, id string) []string {
	t.Helper()
	var endings []string
	if err := pool.QueryRow(t.Context(), `
		select coalesce(array_agg(name || ' ' || coalesce(data ->> 'code', '') order by sequence), '{}')
		from going_events where request_id = $1::uuid and name in ('end', 'error')`, id).Scan(&endings); err != nil {
		t.Fatalf("read the endings of answer %s: %v", id, err)
	}
	return endings
}

func awaitLeaseRenewed(t *testing.T, pool *store.Pool, id string) {
	t.Helper()
	var first *time.Time
	if err := pool.QueryRow(t.Context(), `select lease_ends_at from going_requests where id = $1::uuid`, id).Scan(&first); err != nil {
		t.Fatalf("read the lease of answer %s: %v", id, err)
	}
	testwait.Eventually(t, "the newer build to renew the lease of answer "+id, func() bool {
		var renewed bool
		if err := pool.QueryRow(t.Context(), `select coalesce(lease_ends_at is distinct from $2::timestamptz, false) and lease_ends_at is not null
			from going_requests where id = $1::uuid`, id, first).Scan(&renewed); err != nil {
			t.Fatalf("read the lease of answer %s: %v", id, err)
		}
		return renewed
	})
}

func dateAnswerBack(t *testing.T, pool *store.Pool, id string, by time.Duration) {
	t.Helper()
	facts.Exec(t, pool, `update going_requests set created_at = created_at - make_interval(secs => $2), ends_at = ends_at - make_interval(secs => $2)
		where id = $1::uuid`, id, by.Seconds())
}

// TestAnAnswerOfTheNewerBuildOutlivesItsFirstLeaseBesideTheOlder: the release before reads a short
// answer's ends_at as its end, in its sweep and in its stream, and the newer build renews a lease of
// its own. The database's clock is the release's only clock, so the test moves the answer's
// created_at and ends_at back, in its row and its node, and leaves lease_ends_at, which the newer
// build renews in real time. An answer of the newer build held at its model, once its lease was
// renewed, is dated back two minutes: three passes of the release's sweep, each seen, and the
// release's stream leave it working, and it ends with its own end on both streams. Then the newer
// build is killed with an answer at its model: the release's sweep leaves that answer 19 minutes
// on and ends it after its 20 minutes with ANSWER_DID_NOT_ARRIVE, as the release alone does.
func TestAnAnswerOfTheNewerBuildOutlivesItsFirstLeaseBesideTheOlder(t *testing.T) {
	t.Parallel()
	s := newOneSourceServers(t)
	s.env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = releaseSweepPeriod.String()
	s.startOlder(t)
	s.env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = headSweepPeriod.String()
	s.startNewer(t)
	pool := s.builds.database.Pool
	w := s.newWorld(t, s.older, "an answer past its first lease")
	answer, err := w.startShortAnswer(s.newer, "long answer")
	if err != nil {
		t.Fatal(err)
	}
	awaitLeaseRenewed(t, pool, answer.id)
	dateAnswerBack(t, pool, answer.id, workedPastTheLease)
	for pass := 1; pass <= 3; pass++ {
		releaseSwept(t, pool)
		if endings := answerEndings(t, pool, answer.id); len(endings) != 0 {
			t.Fatalf("pass %d of the release's sweep, %v after the answer started by the database's clock, leaves the newer build's answer with the endings %q; want it working",
				pass, workedPastTheLease, endings)
		}
	}
	for i, stream := range answer.streams {
		select {
		case <-stream.ended:
			t.Fatalf("the stream through the %s of the working answer ended: %q, %v", s.builds.buildName(s.running()[i]), stream.frames, stream.err)
		default:
		}
	}
	answer.release()
	frames, err := w.endOf(answer)
	if err != nil {
		t.Fatal(err)
	}
	if last := frames[len(frames)-1]; !strings.Contains(last, " event: end ") {
		t.Fatalf("the answer that worked past its first lease ends with %q; want its own end", last)
	}

	words := "Where is the handover of " + strings.ToLower(w.project) + " left at its model?"
	t.Cleanup(s.model.hold(words))
	if err := w.create(s.newer, "short answer", "left answer", w.person("asker"), "/api/v2/going-requests",
		map[string]any{"words": words, "project": w.project}); err != nil {
		t.Fatal(err)
	}
	left := w.ids["left answer"]
	testwait.Eventually(t, "the newer build's model to start answer "+left, func() bool {
		var texts int
		if err := pool.QueryRow(t.Context(), `select count(*) from going_events where request_id = $1::uuid and name = 'text'`, left).Scan(&texts); err != nil {
			t.Fatalf("read the text of answer %s: %v", left, err)
		}
		return texts > 0
	})
	if err := s.newer.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the newer build: %v", err)
	}
	s.newer.WaitExit(t, "SIGKILL")
	s.newer = nil
	dateAnswerBack(t, pool, left, releaseAnswerWindow-time.Minute)
	releaseSwept(t, pool)
	if endings := answerEndings(t, pool, left); len(endings) != 0 {
		t.Fatalf("with the newer build killed, the release's sweep ends its answer %v after it started with %q; want it left until its %v",
			releaseAnswerWindow-time.Minute, endings, releaseAnswerWindow)
	}
	dateAnswerBack(t, pool, left, time.Minute+2*time.Second)
	releaseSwept(t, pool)
	if endings, want := answerEndings(t, pool, left), []string{"error " + contracts.GoingErrorAnswerDidNotArrive}; !slices.Equal(endings, want) {
		t.Fatalf("with the newer build killed, the release's sweep leaves its answer %v after it started with the endings %q; want %q",
			releaseAnswerWindow+2*time.Second, endings, want)
	}
}

// TestAShortAnswerOfTheOlderBuildEndsOnceAfterItStops: the release before begins a short answer,
// held at its model once its first words are stored, and stops by SIGTERM or is killed, while the
// newer build serves and streams the answer. Once the answer's deadline has passed by the
// database's clock, the newer build's stream ends it: with one ending, and with every frame the
// database holds, so the words the older build stored stay.
func TestAShortAnswerOfTheOlderBuildEndsOnceAfterItStops(t *testing.T) {
	t.Parallel()
	for _, way := range []struct {
		name   string
		signal syscall.Signal
	}{{"SIGTERM", syscall.SIGTERM}, {"SIGKILL", syscall.SIGKILL}} {
		t.Run(way.name, func(t *testing.T) {
			s := newOneSourceServers(t)
			s.startOlder(t)
			s.startNewer(t)
			pool := s.builds.database.Pool
			w := s.newWorld(t, s.older, "an answer of the older build that stops by "+way.name)
			answer, err := w.startShortAnswer(s.older, "left by "+way.name)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(answer.release)
			stored := storedTexts(t, pool, answer.id)
			if stored == 0 {
				t.Fatalf("the older build's answer %s streamed text but stored none", answer.id)
			}
			if err := s.older.Cmd.Process.Signal(way.signal); err != nil {
				t.Fatalf("stop the older build by %s: %v", way.name, err)
			}
			s.older.WaitExit(t, way.name)
			dateAnswerBack(t, pool, answer.id, releaseAnswerWindow+2*time.Second)
			frames, err := answer.streams[len(answer.streams)-1].whole(s.ctx)
			if err != nil {
				t.Fatalf("the newer build's stream of the answer the older build left by %s: %v", way.name, err)
			}
			if err := oneTerminalFrame(frames); err != nil {
				t.Fatalf("the newer build's stream of the answer the older build left by %s: %v", way.name, err)
			}
			var held int
			if err := pool.QueryRow(t.Context(), `select count(*) from going_events where request_id = $1::uuid`, answer.id).Scan(&held); err != nil {
				t.Fatal(err)
			}
			shown := 0
			for _, frame := range frames {
				if strings.Contains(frame, " event: text ") {
					shown++
				}
			}
			if endings := answerEndings(t, pool, answer.id); len(endings) != 1 || held != len(frames) || shown < stored {
				t.Fatalf("the answer the older build left by %s ends %q, and the newer build streamed %d of its %d frames, %d of its %d stored texts: %q; want one ending and every frame",
					way.name, endings, len(frames), held, shown, stored, frames)
			}
			t.Logf("the answer the older build left by %s ends with %q", way.name, frames[len(frames)-1])
		})
	}
}

func storedTexts(t *testing.T, pool *store.Pool, id string) int {
	t.Helper()
	var texts int
	if err := pool.QueryRow(t.Context(), `select count(*) from going_events where request_id = $1::uuid and name = 'text'`, id).Scan(&texts); err != nil {
		t.Fatalf("read the text of answer %s: %v", id, err)
	}
	return texts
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
