//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const threadFollowWorkers = 6

type threadFollowWorld struct {
	builds   *twoBuilds
	issue    string
	threads  []string
	sessions []string
}

type threadFollowLoad struct {
	world    *threadFollowWorld
	servers  atomic.Pointer[[]*dispatchProcess]
	sessions atomic.Int64
	turns    [threadFollowWorkers]atomic.Int64
	mu       sync.Mutex
	commands int
	longest  time.Duration
	failures []string
	stop     context.CancelFunc
	running  sync.WaitGroup
}

func TestEachFollowAndLeaveOfAThreadHasItsLinkWhileTwoBuildsServe(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	world := newThreadFollowWorld(t, builds, previous)
	load := world.startLoad(t, previous)
	load.runs(t, "the previous build alone")
	builds.migrateLane(t, builds.executable)
	load.report(t, "the previous build through the migrations")
	current := builds.startCurrent(t, nil)
	load.sessions.Store(int64(len(world.sessions)))
	load.servers.Store(&[]*dispatchProcess{previous, current})
	load.runs(t, "both builds")
	load.finish(t)
	world.requireLinks(t, "after the load")
	world.requireSameAnswers(t, previous, current)

	t.Run("a command of each build is in the answer of the other", func(t *testing.T) {
		for at, pair := range [][2]*dispatchProcess{{previous, current}, {current, previous}} {
			writer, reader := pair[0], pair[1]
			session, thread := fmt.Sprintf("session-across-%d", at), world.threads[at]
			world.follow(t, writer, http.MethodPut, thread, session)
			if !world.follows(t, reader, thread, session) {
				t.Errorf("the %s does not list the session that the %s made follow", builds.buildName(reader), builds.buildName(writer))
			}
			world.follow(t, writer, http.MethodDelete, thread, session)
			if world.follows(t, reader, thread, session) {
				t.Errorf("the %s lists the session that the %s made leave", builds.buildName(reader), builds.buildName(writer))
			}
		}
	})
	t.Run("the second leave on the previous build stands", func(t *testing.T) {
		const session = "session-leaves-twice"
		thread := world.threads[0]
		world.follow(t, previous, http.MethodDelete, thread, session)
		previous.sendExpecting(t, agentBearer(), "/api/v1/issues/"+world.issue+"/comments",
			map[string]any{"body": "One more thought.", "reply_to": thread, "actor": threadFollowActor(session)}, http.StatusCreated, nil)
		for _, server := range []*dispatchProcess{previous, current} {
			if !world.follows(t, server, thread, session) {
				t.Errorf("the %s does not list the session that left and then wrote", builds.buildName(server))
			}
		}
		world.follow(t, previous, http.MethodDelete, thread, session)
		for _, server := range []*dispatchProcess{previous, current} {
			if world.follows(t, server, thread, session) {
				t.Errorf("the %s lists the session that left again", builds.buildName(server))
			}
		}
	})
	t.Run("a follow leaves the revision for a move as it is", func(t *testing.T) {
		moved := world.comment(t, previous, "/api/v1/issues/"+world.issue+"/comments")
		root, above := "dispatch://"+world.issue, "dispatch://"+world.issue+"/comment/"+world.threads[0]
		for at, pair := range [][2]*dispatchProcess{{previous, current}, {current, previous}} {
			revision := world.move(t, previous, moved, above, "")
			world.follow(t, pair[0], http.MethodPut, moved, fmt.Sprintf("session-before-a-move-%d", at))
			world.move(t, pair[1], moved, root, revision)
		}
		world.threads = append(world.threads, moved)
	})
	world.requireLinks(t, "at the end")
	answers := world.requireSameAnswers(t, previous, current)
	stop(t, current)
	for thread, answer := range answers {
		if alone := string(getJSON(t, previous, "/api/v1/comments/"+thread+"/followers", nil)); alone != answer {
			t.Errorf("once the %s has stopped, the %s lists the followers of %s as\n%s\nwant\n%s", builds.currentName(), builds.previousName(), thread, alone, answer)
		}
	}
}

func newThreadFollowWorld(t *testing.T, builds *twoBuilds, p *dispatchProcess) *threadFollowWorld {
	t.Helper()
	world := &threadFollowWorld{builds: builds}
	project := uniqueProjectKey(t, "TFL")
	p.createProject(t, project, "Threads and who follows them")
	world.issue, _ = p.createIssueIn(t, project, "Threads and who follows them", "The quick brown fox jumps.\n")
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	p.sendExpecting(t, asUser(dispatchTestLogin), "/api/v1/projects/"+project+"/artifacts",
		map[string]any{"name": "threads.md", "content": "The quick brown fox jumps.\n"}, http.StatusCreated, &uploaded)
	for range 2 {
		world.threads = append(world.threads,
			world.comment(t, p, "/api/v1/issues/"+world.issue+"/comments"),
			world.comment(t, p, "/api/v1/artifacts/"+uploaded.Artifact.ID+"/comments"))
	}
	for at := range 4 {
		world.sessions = append(world.sessions, fmt.Sprintf("session-in-the-load-%d", at))
	}
	return world
}

func threadFollowActor(session string) map[string]string {
	return map[string]string{"kind": "session", "id": session}
}

func (p *dispatchProcess) sendExpecting(t *testing.T, header http.Header, path string, body any, status int, into any) {
	t.Helper()
	answer := p.send(t, http.MethodPost, path, jsonBody(t, body), header)
	if answer.status != status {
		t.Fatalf("POST %s: %s, want %d", path, answer, status)
	}
	if into != nil {
		if err := json.Unmarshal(answer.body, into); err != nil {
			t.Fatalf("read the answer of POST %s: %v: %s", path, err, answer.body)
		}
	}
}

func (w *threadFollowWorld) comment(t *testing.T, p *dispatchProcess, path string) string {
	t.Helper()
	var created struct {
		ID string `json:"id"`
	}
	p.sendExpecting(t, asUser(dispatchTestLogin), path, map[string]string{"body": "A thread to follow."}, http.StatusCreated, &created)
	return created.ID
}

func (w *threadFollowWorld) move(t *testing.T, p *dispatchProcess, comment, under, revision string) string {
	t.Helper()
	op := map[string]string{"op": "move", "node": "dispatch://" + w.issue + "/comment/" + comment, "under": under}
	if revision != "" {
		op["revision"] = revision
	}
	var answer struct {
		Nodes []struct {
			Revision string `json:"revision"`
		} `json:"nodes"`
	}
	p.sendExpecting(t, asUser(dispatchTestLogin), "/api/v2/issues/"+w.issue+"/node-operations", map[string]any{"ops": []any{op}}, http.StatusOK, &answer)
	if len(answer.Nodes) != 1 || answer.Nodes[0].Revision == "" {
		t.Fatalf("the %s answers the move with %+v, want the comment and its revision", w.builds.buildName(p), answer)
	}
	return answer.Nodes[0].Revision
}

func (w *threadFollowWorld) tryFollow(p *dispatchProcess, method, thread, session string, byPerson bool) error {
	header, body := agentBearer(), `{"actor":{"kind":"session","id":"`+session+`"}}`
	if byPerson {
		header, body = asUser(dispatchTestLogin), ""
	}
	path := "/api/v1/comments/" + thread + "/followers/" + session
	answer, err := p.trySend(method, path, body, header)
	if err != nil {
		return fmt.Errorf("the %s: %s %s: %w", w.builds.buildName(p), method, path, err)
	}
	if answer.status != http.StatusNoContent {
		return fmt.Errorf("the %s answers %s %s with %s, want %d", w.builds.buildName(p), method, path, answer, http.StatusNoContent)
	}
	return nil
}

func (w *threadFollowWorld) follow(t *testing.T, p *dispatchProcess, method, thread, session string) {
	t.Helper()
	if err := w.tryFollow(p, method, thread, session, false); err != nil {
		t.Fatal(err)
	}
}

func (w *threadFollowWorld) follows(t *testing.T, p *dispatchProcess, thread, session string) bool {
	t.Helper()
	var listed struct {
		Followers []struct {
			SessionID string `json:"session_id"`
		} `json:"followers"`
	}
	getJSON(t, p, "/api/v1/comments/"+thread+"/followers", &listed)
	for _, follower := range listed.Followers {
		if follower.SessionID == session {
			return true
		}
	}
	return false
}

func (w *threadFollowWorld) startLoad(t *testing.T, previous *dispatchProcess) *threadFollowLoad {
	t.Helper()
	load := &threadFollowLoad{world: w}
	load.servers.Store(&[]*dispatchProcess{previous})
	load.sessions.Store(int64(len(w.sessions)) / 2)
	ctx, stop := context.WithCancel(testwait.Context(t))
	load.stop = stop
	for worker := range threadFollowWorkers {
		load.running.Go(func() { load.command(ctx, worker) })
	}
	t.Cleanup(func() { stop(); load.running.Wait() })
	return load
}

func (l *threadFollowLoad) command(ctx context.Context, worker int) {
	for turn := worker; ctx.Err() == nil; turn++ {
		servers := *l.servers.Load()
		threads, sessions := l.world.threads, l.world.sessions[:l.sessions.Load()]
		thread, session := threads[turn%len(threads)], sessions[turn/len(threads)%len(sessions)]
		method := http.MethodPut
		if (turn/(len(threads)*len(sessions))+worker)%2 == 1 {
			method = http.MethodDelete
		}
		began := testwait.Now()
		err := l.world.tryFollow(servers[(turn+worker)%len(servers)], method, thread, session, turn%3 == 0)
		l.turns[worker].Add(1)
		l.mu.Lock()
		l.commands++
		l.longest = max(l.longest, testwait.Now().Sub(began))
		if err != nil {
			l.failures = append(l.failures, err.Error())
		}
		l.mu.Unlock()
	}
}

func (l *threadFollowLoad) runs(t *testing.T, on string) {
	t.Helper()
	both := 2 * int64(len(l.world.threads)) * l.sessions.Load()
	var turns [threadFollowWorkers]int64
	for worker := range turns {
		turns[worker] = l.turns[worker].Load()
	}
	testwait.Eventually(t, "each worker follows and leaves each thread for each session on "+on, func() bool {
		for worker, before := range turns {
			if l.turns[worker].Load()-before <= both {
				return false
			}
		}
		return true
	})
	l.report(t, on)
}

func (l *threadFollowLoad) report(t *testing.T, on string) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	t.Logf("%s: %d commands, the longest %s", on, l.commands, l.longest)
	l.commands, l.longest = 0, 0
}

func (l *threadFollowLoad) finish(t *testing.T) {
	t.Helper()
	l.stop()
	l.running.Wait()
	if len(l.failures) > 0 {
		t.Fatalf("%d commands of the load failed:\n%s", len(l.failures), strings.Join(l.failures[:min(len(l.failures), 10)], "\n"))
	}
}

func (w *threadFollowWorld) requireSameAnswers(t *testing.T, previous, current *dispatchProcess) map[string]string {
	t.Helper()
	answers := map[string]string{}
	for _, thread := range w.threads {
		path := "/api/v1/comments/" + thread + "/followers"
		before, now := string(getJSON(t, previous, path, nil)), string(getJSON(t, current, path, nil))
		if before != now {
			t.Errorf("the builds list the followers of %s otherwise: the %s\n%s\nthe %s\n%s", thread, w.builds.previousName(), before, w.builds.currentName(), now)
		}
		answers[thread] = before
	}
	return answers
}

const threadFollowFaults = `
	with command as (
		select e.id, e.seq, e.actor, e.type = 'thread.follower_added' as follows,
			e.payload->>'comment_id' as thread, e.payload->>'session_id' as session
		from events e where e.type in ('thread.follower_added', 'thread.follower_removed')
	),
	link as (
		select l.seq, l.source_event, l.who, l.asserted, l.from_id as thread, l.to_id as session
		from graph_tuples l where l.from_kind = 'comment' and l.kind = 'followed_by'
	),
	first as (select l.thread, l.session, min(c.seq) as seq from link l join command c on c.id = l.source_event group by 1, 2)
	select format('the command %s of %s and %s has %s links with its actor and its state, not one', c.id, c.thread, c.session, count(l.seq))
		from command c
		left join first f using (thread, session)
		left join link l on l.source_event = c.id and (l.thread, l.session, l.who, l.asserted) = (c.thread, c.session, c.actor, c.follows)
		where f.seq is null or c.seq >= f.seq
		group by c.id, c.thread, c.session having count(l.seq) <> 1
	union all
	select format('the link %s of %s and %s has no command', l.seq, l.thread, l.session)
		from link l where not exists (select from command c where c.id = l.source_event)
	union all
	select format('the newest link of %s and %s is not of the last command %s', c.thread, c.session, c.id)
		from (select distinct on (thread, session) * from command order by thread, session, seq desc) c
		join (select distinct on (thread, session) * from link order by thread, session, seq desc) l using (thread, session)
		where l.source_event <> c.id`

func (w *threadFollowWorld) requireLinks(t *testing.T, when string) {
	t.Helper()
	faults := queryRows(t, w.builds, "compare the links with the commands", threadFollowFaults)
	if len(faults) > 0 {
		t.Errorf("%s, %d faults:\n%s", when, len(faults), strings.Join(faults[:min(len(faults), 10)], "\n"))
	}
	counts := queryRows(t, w.builds, "count the links of follows", `
		select format('%s links of %s pairs, %s of them not asserted', count(*), count(distinct (from_id, to_id)), count(*) filter (where not asserted))
		from graph_tuples where from_kind = 'comment' and kind = 'followed_by'`)
	t.Logf("%s: %s", when, counts[0])
	var links, pairs int
	if _, err := fmt.Sscanf(counts[0], "%d links of %d pairs", &links, &pairs); err != nil || links < 2*pairs || pairs < len(w.threads)*len(w.sessions) {
		t.Errorf("%s: %s, want each of the %d pairs of the load to change its link", when, counts[0], len(w.threads)*len(w.sessions))
	}
}
