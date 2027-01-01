//go:build testhooks

package github_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The steps of a read. Each name is where the read stands still until the search lets it go on.
const (
	stepStart   = "start"   // the request: its evidence, the stored file, and the evidence before the claim
	stepClaim   = "claim"   // the stored answer's time, the claim, and the stored file again
	stepLook    = "look"    // the evidence after the claim, with the generation
	stepAsk     = "ask"     // GitHub decides its answer
	stepFail    = "ask!"    // GitHub fails
	stepPublish = "publish" // the answer arrives and is stored
	stepCheck   = "check"   // the evidence before the lines are answered
	stepRetry   = "retry"   // a read that lost its claim looks again
	stepTurn    = "turn"    // the repository changes its visibility
	stepEvent   = "event"   // an event ends the evidence
	stepLapse   = "lapse"   // the claims lapse, as those of a process that died
)

const (
	actorTurn = 3 + iota
	actorEvent
	actorLapse
)

type orderAction struct {
	actor int
	step  string
}

func (a orderAction) String() string {
	if a.actor < 3 {
		return string(rune('A'+a.actor)) + "." + a.step
	}
	return a.step
}

type orderKey struct{}

type orderStop struct {
	step     string
	response *httptest.ResponseRecorder
}

type orderRead struct {
	index    int
	stops    chan orderStop
	resume   chan string
	free     atomic.Bool
	mu       sync.Mutex
	next     string
	at       string
	running  bool
	done     bool
	asks     int
	rechecks bool
	failed   bool
	refused  bool
	checks   int    // the checks since the generation moved
	seen     int64  // the generation at the last check
	mine     int64  // the generation after the claim
	before   string // when the stored answer from before the claim was written
	decided  bool   // at the last check the stored answer was current, so the read asks for its proof
	answered string
	judged   int
	waits    string
	fileID   int64 // the repository whose file the read holds
	answer   *orderAnswer
	response *httptest.ResponseRecorder
}

func (r *orderRead) park(step string) string {
	if r.free.Load() {
		return step
	}
	r.stops <- orderStop{step: step}
	return <-r.resume
}

func (r *orderRead) sees(sql string) {
	switch {
	case strings.Contains(sql, "insert into github_repository_generations"):
		r.park(stepClaim)
		r.expect(stepLook)
	case strings.Contains(sql, "left join github_reader_proofs"):
		if orderRouteAsks() {
			r.judged++
			r.expect("")
			if r.judged > 1 {
				r.park(stepCheck)
			}
			return
		}
		r.mu.Lock()
		next := r.next
		r.next = ""
		r.mu.Unlock()
		if next != "" {
			r.park(next)
		}
	}
}

// orderRouteAsks says whether the route itself reads the evidence, before the read or before its answer.
func orderRouteAsks() bool {
	var callers [64]uintptr
	frames := runtime.CallersFrames(callers[:runtime.Callers(2, callers[:])])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, ".snippetAuthority") {
			return true
		}
		if !more {
			return false
		}
	}
}

func (r *orderRead) expect(step string) {
	r.mu.Lock()
	r.next = step
	r.mu.Unlock()
}

type orderTracer struct{}

func (orderTracer) see(ctx context.Context, sql string) {
	if read, ok := ctx.Value(orderKey{}).(*orderRead); ok {
		read.sees(sql)
	}
}
func (o orderTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	o.see(ctx, data.SQL)
	return ctx
}
func (orderTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (o orderTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		o.see(ctx, query.SQL)
	}
	return ctx
}
func (orderTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (orderTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

type orderAnswer struct {
	read       int
	seq        int
	visibility string
	id         int64
	stored     bool
}

type orderState struct {
	id         int64
	visibility string
}

func (s orderState) String() string { return fmt.Sprintf("%s#%d", s.visibility, s.id) }

type orderPlan struct {
	name   string
	states [2]orderState
	warm   bool // the process of the third read holds its file, and the evidence behind it has ended
	people [3]string
	refs   [3]string
	paths  [3]string
	alike  [3]bool // read i is the same as read i-1, so it starts after it
	turns  int
	events int
	lapses int
	fails  int
	total  int // turns and events together
}

type orderRig struct {
	plan     orderPlan
	database *store.Store
	handlers [3]http.Handler
	reading  [3]atomic.Pointer[orderRead]
	mu       sync.Mutex
	truth    int
	seq      int
	answers  []*orderAnswer
	ended    int   // the last answer that GitHub gave before the last event
	endedID  int64 // the repository of that event
	run      int
	random   *rand.Rand
}

func newOrderRig(t *testing.T, plan orderPlan) *orderRig {
	t.Helper()
	rig := &orderRig{plan: plan, database: storetest.Open(t)}
	var first http.Handler
	for i := range rig.handlers {
		base := githubtest.Server(t, githubtest.Spec{Handle: rig.gitHub(t, i)})
		person := &snippetPrincipalIdentity{header: apitest.HeaderIdentity(rig.database)}
		handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
			Store: rig.database, App: &auth.AppConfig{ClientID: "Iv1.authority", PEM: apitest.FixtureAppPEM(t)}, GithubAPIBase: base,
			Identity: person, TestHooks: true, GithubOAuth: githuboauth.New("Iv1.authority", "not-a-secret", base, base),
			Metrics: metrics.New(), Tracer: orderTracer{},
		})
		*core.GitHubSnippetFilesLostForTest(api.ServerGithubSnippetsForTest(served)) = func(key string) {
			read := rig.reading[i].Load()
			read.expect("")
			read.waits = dispatchgithub.SnippetClaimPrefix + dispatchgithub.CacheKey(key)
			read.park(stepRetry)
		}
		rig.handlers[i] = handler
		if first == nil {
			first = handler
		}
	}
	created := apitest.DispatchRequest(t, first, http.MethodPost, "/api/v1/projects", map[string]string{"key": "AUTH", "name": "Authority"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", created.Code, created.Body.String())
	}
	apitest.SeedExec(t, rig.database, "repository filter", `update projects set default_repo = $1 where key = 'AUTH'`, apitest.SnippetRepository)
	links := &snippetAuthorityRig{database: rig.database}
	links.Connect(t, "alice", 10)
	links.Connect(t, "bob", 11)
	return rig
}

func (rig *orderRig) gitHub(t *testing.T, server int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/installation"):
			fmt.Fprintf(w, `{"id":%d,"permissions":{"contents":"read"}}`, 77+server)
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_authority","expires_at":%q}`, time.Now().Add(24*time.Hour).Format(time.RFC3339))
		case r.URL.Path == "/graphql":
			var query struct {
				Variables map[string]string `json:"variables"`
			}
			if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			read := rig.reading[server].Load()
			fail := read.park(stepAsk) == stepFail
			rig.mu.Lock()
			state := rig.plan.states[rig.truth]
			rig.seq++
			refused := strings.HasSuffix(r.Header.Get("Authorization"), "ghu_bob") && state.visibility != "PUBLIC"
			switch {
			case fail:
				read.failed = true
			case refused:
				read.refused = true
			default:
				read.answer = &orderAnswer{read: server, seq: rig.seq, visibility: state.visibility, id: state.id}
				if _, file := query.Variables["e0"]; file {
					read.fileID = state.id
				}
				rig.answers = append(rig.answers, read.answer)
			}
			rig.mu.Unlock()
			read.park(stepPublish)
			if fail {
				fmt.Fprint(w, `{"data":null,"errors":[{"type":"INTERNAL","message":"GitHub fails"}]}`)
				return
			}
			if refused {
				fmt.Fprint(w, `{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","path":["repository"]}]}`)
				return
			}
			found := map[string]any{"databaseId": state.id, "visibility": state.visibility}
			for index := 0; ; index++ {
				ref, ok := query.Variables[fmt.Sprint("e", index)]
				if !ok {
					break
				}
				if ref == "main" {
					ref = apitest.SnippetBranchHead
				}
				found[fmt.Sprint("c", index)] = map[string]any{"oid": ref, "file": map[string]any{"object": map[string]any{
					"byteSize": len(orderLines(state.id)), "text": orderLines(state.id), "isBinary": false, "isTruncated": false,
				}}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": found}})
		default:
			githubtest.Unexpected(t, w, r)
		}
	}
}

func orderLines(id int64) string {
	return strings.ReplaceAll(apitest.SnippetLines(12), "line", fmt.Sprint("repository ", id))
}

// orderGraph holds each state that an order of steps reached, and where each step leads from it.
//
// Two orders that reach one state go on alike, so each step of a state needs one run. The state is what
// the store holds and what each read remembers, as far as the code can still tell: a generation is only
// "the present one" or "ended", and a stored answer only "the one from before my claim" or "another one".
// To check that this loses nothing, a part of the runs that reach a known state take one more step, and
// compare where it leads with the run that took it before.
type orderGraph struct {
	mu       sync.Mutex
	more     *sync.Cond
	stack    []orderWork
	busy     int
	runs     int
	steps    int
	checked  int
	deepest  int
	names    map[string]int
	next     []map[orderAction]int
	faults   map[string]int
	shortest map[string][]orderAction
	wrong    []string
}

type orderWork struct {
	from   int
	prefix []orderAction
}

func (g *orderGraph) see(state string) (id int, known bool) {
	id, known = g.names[state]
	if !known {
		id = len(g.next)
		g.names[state] = id
		g.next = append(g.next, map[orderAction]int{})
	}
	return id, known
}

// orders counts the orders from the first state to an end, and refuses a state that leads back to itself.
func (g *orderGraph) orders() (float64, error) {
	counts := make([]float64, len(g.next))
	open := make([]bool, len(g.next))
	var count func(int) (float64, error)
	count = func(id int) (float64, error) {
		if open[id] {
			return 0, fmt.Errorf("the reads can go round for ever")
		}
		if counts[id] > 0 {
			return counts[id], nil
		}
		open[id] = true
		total := 0.0
		for _, to := range g.next[id] {
			more, err := count(to)
			if err != nil {
				return 0, err
			}
			total += more
		}
		open[id] = false
		counts[id] = max(total, 1)
		return counts[id], nil
	}
	return count(0)
}

// try runs one order: the steps of prefix, whose last one is new, then one new step after the other until it
// reaches a state that another order reached before.
func (rig *orderRig) try(t *testing.T, graph *orderGraph, work orderWork) {
	rig.run++
	ctx := t.Context()
	began := time.Now()
	for _, sql := range []string{`delete from github_repository_visibility`, `delete from github_reader_proofs`, `delete from github_repository_generations`,
		`delete from github_snippet_refs`, `delete from github_snippet_files`, `delete from duty_holds where name like 'github-read:%'`} {
		if _, err := rig.database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("clear the store: %v", err)
		}
	}
	rig.truth, rig.seq, rig.answers, rig.ended, rig.endedID = 0, 0, nil, 0, 0
	path := func(i int) string { return fmt.Sprintf("r%d/%s", rig.run, rig.plan.paths[i]) }
	request := func(read *orderRead) *http.Request {
		request := apitest.NewDispatchRequest(t, http.MethodGet,
			apitest.SnippetTarget(apitest.SnippetRepository, rig.plan.refs[read.index], path(read.index), 10, 12), nil, rig.plan.people[read.index])
		return request.WithContext(context.WithValue(request.Context(), orderKey{}, read))
	}
	endEvidence := func() {
		rig.ended, rig.endedID = rig.seq, rig.plan.states[rig.truth].id
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := dispatchgithub.EndAuthority(ctx, tx, dispatchgithub.AuthorityChange{RepositoryIDs: []int64{rig.endedID}}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if rig.plan.warm {
		read := &orderRead{index: 2}
		read.free.Store(true)
		rig.reading[2].Store(read)
		rig.handlers[2].ServeHTTP(httptest.NewRecorder(), request(read))
		if len(rig.answers) != 1 {
			t.Fatalf("the read before the order asked GitHub %d times, want once", len(rig.answers))
		}
		rig.answers = nil
		endEvidence()
		rig.ended, rig.endedID = 0, 0
	}
	reads := make([]*orderRead, 3)
	for i := range reads {
		reads[i] = &orderRead{index: i, at: stepStart, stops: make(chan orderStop, 1), resume: make(chan string, 1)}
		rig.reading[i].Store(reads[i])
	}
	var trace []orderAction
	var faults []string
	recording := false
	fault := func(kind string) {
		if recording {
			faults = append(faults, kind)
		}
	}
	latest := func() *orderAnswer {
		var last *orderAnswer
		for _, answer := range rig.answers {
			if answer.stored && (last == nil || answer.seq > last.seq) {
				last = answer
			}
		}
		return last
	}
	turns, events, lapses, fails, asked, looked := 0, 0, 0, 0, false, false
	holders := map[string]int{}
	type stored struct {
		generation int64
		state      string
		written    string
		current    bool
		holds      map[int]bool
	}
	look := func(claimer *orderRead) stored {
		var now stored
		var holds []string
		if err := rig.database.Pool.QueryRow(ctx, `select coalesce(g.generation, 0), coalesce(v.generation = g.generation, false), coalesce(v.validated_at::text, ''),
			concat_ws(' ', v.visibility, v.repository_id, g.repository_id,
				(select string_agg(split_part(path, '/', 2) || split_part(content, ' ', 2), ',' order by path) from github_snippet_files), (select count(*) from github_snippet_refs),
				(select string_agg(subject || granted, ',' order by subject) from github_reader_proofs p where p.repository_generation = g.generation)),
			array(select holder || ' ' || (expires_at > clock_timestamp()) from duty_holds where name like 'github-read:%')
			from (select 1) one left join github_repository_generations g on true left join github_repository_visibility v on true`).
			Scan(&now.generation, &now.current, &now.written, &now.state, &holds); err != nil {
			t.Fatal(err)
		}
		now.holds = map[int]bool{}
		for _, hold := range holds {
			holder, live, _ := strings.Cut(hold, " ")
			if _, held := holders[holder]; !held {
				if claimer == nil {
					t.Fatalf("a claim of no read after %v", trace)
				}
				holders[holder] = claimer.index
			}
			now.holds[holders[holder]] = live == "true"
		}
		return now
	}
	claimed := func(name string) (held bool) {
		if err := rig.database.Pool.QueryRow(ctx, `select exists (select from duty_holds where name like $1 and expires_at > clock_timestamp())`, name).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	wait := func(read *orderRead) {
		select {
		case stop := <-read.stops:
			read.at, read.response = stop.step, stop.response
			read.done = stop.response != nil
		case <-time.After(40 * time.Second):
			t.Fatalf("read %d does not stop after %v", read.index, trace)
		}
	}
	finish := func() {
		for _, read := range reads {
			read.free.Store(true)
		}
		for _, read := range reads {
			if read.running && !read.done {
				read.resume <- read.at
			}
		}
		for _, read := range reads {
			for read.running && !read.done {
				wait(read)
			}
		}
	}
	defer finish()

	possible := func() (steps []orderAction) {
		left := 0
		for i, read := range reads {
			if read.done {
				continue
			}
			left++
			if read.at == stepStart && rig.plan.alike[i] && !reads[i-1].running {
				continue
			}
			if read.at == stepRetry && claimed(read.waits) {
				continue
			}
			steps = append(steps, orderAction{i, read.at})
			if read.at == stepAsk && fails < rig.plan.fails {
				steps = append(steps, orderAction{i, stepFail})
			}
		}
		if left == 0 {
			return nil
		}
		if turns < rig.plan.turns && turns+events < rig.plan.total && asked {
			steps = append(steps, orderAction{actorTurn, stepTurn})
		}
		if events < rig.plan.events && turns+events < rig.plan.total && looked {
			steps = append(steps, orderAction{actorEvent, stepEvent})
		}
		if lapses < rig.plan.lapses && claimed("github-read:%") {
			steps = append(steps, orderAction{actorLapse, stepLapse})
		}
		if len(steps) == 0 {
			t.Fatalf("no read can go on after %v", trace)
		}
		return steps
	}
	state := func(now stored) string {
		var text strings.Builder
		fmt.Fprint(&text, now.state, now.current, rig.truth, turns, events, lapses, fails, asked, looked)
		for _, read := range reads {
			fmt.Fprint(&text, " | ")
			if read.done {
				continue
			}
			fmt.Fprint(&text, read.at, read.failed, read.refused, read.rechecks, " ", read.fileID)
			if read.rechecks {
				fmt.Fprint(&text, " ", read.checks, read.seen == now.generation, read.decided)
			}
			if live, held := now.holds[read.index]; held {
				fmt.Fprint(&text, " holds", live)
			}
			switch read.at {
			case stepPublish:
				fmt.Fprint(&text, " ", read.answered)
				fallthrough
			case stepAsk:
				fmt.Fprint(&text, " ", read.mine == now.generation)
				fallthrough
			case stepLook:
				fmt.Fprint(&text, " ", read.before == now.written)
			}
		}
		last := latest()
		for _, answer := range rig.answers {
			if answer == last || !answer.stored {
				fmt.Fprint(&text, " ", answer.read, answer.visibility, answer.id, answer.stored, answer.seq <= rig.ended && answer.id == rig.endedID)
			}
		}
		return text.String()
	}
	at, checking := -1, false
	for depth := 0; ; depth++ {
		if time.Since(began) > 5*time.Second {
			t.Fatalf("the order %v took longer than 5 seconds, so a request may have timed out", trace)
		}
		var chosen orderAction
		if depth < len(work.prefix) {
			chosen = work.prefix[depth]
		} else {
			now := look(nil)
			name, steps := state(now), possible()
			graph.mu.Lock()
			id, known := graph.see(name)
			if depth > 0 {
				from, step := at, trace[len(trace)-1]
				if depth == len(work.prefix) {
					from = work.from
				}
				if before, taken := graph.next[from][step]; !taken {
					graph.next[from][step] = id
					graph.steps++
					for _, kind := range faults {
						graph.faults[kind]++
					}
				} else if before != id {
					graph.wrong = append(graph.wrong, fmt.Sprintf("%v leads to %q, not as before", trace, name))
				}
				for _, kind := range faults {
					if old, held := graph.shortest[kind]; !held || len(trace) < len(old) {
						graph.shortest[kind] = slices.Clone(trace)
						fmt.Printf("ORDERS found in %s: %s\n    %v\n", rig.plan.name, kind, trace)
					}
				}
				faults = nil
			}
			at = id
			graph.deepest = max(graph.deepest, depth)
			stop := len(steps) == 0 || checking
			if !stop && !known {
				chosen = steps[0]
				for _, other := range steps[1:] {
					graph.stack = append(graph.stack, orderWork{from: id, prefix: append(slices.Clone(trace), other)})
				}
				graph.more.Broadcast()
			} else if !stop {
				stop = rig.random.IntN(8) != 0
				chosen = steps[rig.random.IntN(len(steps))]
				if _, taken := graph.next[id][chosen]; !taken {
					stop = true
				}
				if !stop {
					checking = true
					graph.checked++
				}
			}
			graph.mu.Unlock()
			if stop {
				return
			}
		}
		trace = append(trace, chosen)
		recording = depth >= len(work.prefix)-1

		switch chosen.step {
		case stepTurn:
			turns++
			asked = false
			rig.mu.Lock()
			rig.truth = 1 - rig.truth
			rig.mu.Unlock()
			continue
		case stepEvent:
			events++
			looked = false
			endEvidence()
			continue
		case stepLapse:
			lapses++
			if _, err := rig.database.Pool.Exec(ctx, `update duty_holds set expires_at = now() where name like 'github-read:%'`); err != nil {
				t.Fatal(err)
			}
			continue
		}
		read := reads[chosen.actor]
		var before stored
		if chosen.step == stepStart || chosen.step == stepClaim || chosen.step == stepLook || chosen.step == stepCheck {
			before = look(nil)
		}
		switch chosen.step {
		case stepStart:
			read.running = true
			go func() {
				response := httptest.NewRecorder()
				rig.handlers[read.index].ServeHTTP(response, request(read))
				read.stops <- orderStop{response: response}
			}()
		case stepFail:
			fails++
			read.resume <- chosen.step
		case stepAsk:
			asked = true
			read.resume <- chosen.step
		case stepLook:
			looked = true
			read.resume <- chosen.step
		default:
			read.resume <- chosen.step
		}
		answer := read.answer
		wait(read)
		if chosen.step == stepClaim {
			look(read)
		}
		switch chosen.step {
		case stepStart:
			read.seen = before.generation
		case stepClaim:
			read.before = before.written
		case stepLook:
			read.mine = before.generation
		case stepAsk, stepFail:
			read.answered = chosen.step
			if read.refused {
				read.answered += " refused"
			}
			if read.answer != nil {
				read.answered = fmt.Sprint(rig.plan.states[rig.truth])
			}
		case stepPublish:
			if answer != nil {
				answer.stored = true
				read.answer = nil
			}
		case stepCheck:
			if read.rechecks {
				read.checks++
			}
			if read.seen != before.generation {
				read.seen, read.checks = before.generation, 0
			}
			read.rechecks, read.decided = true, before.current
		}
		last := latest()
		if chosen.step == stepPublish && last != nil && last.visibility != "PUBLIC" {
			authority, err := dispatchgithub.Authority(ctx, rig.database.Pool, apitest.SnippetRepository, dispatchgithub.Reader{})
			if err != nil {
				t.Fatal(err)
			}
			if verdict, _ := dispatchgithub.Judge(authority.State); verdict == dispatchgithub.Serve {
				kind := "2: the store serves everyone although the newest answer is private"
				commit := rig.plan.refs[last.read]
				if commit == "main" {
					commit = apitest.SnippetBranchHead
				}
				_, held, err := dispatchgithub.FileForNobody(ctx, rig.database.Pool, apitest.SnippetRepository, commit, path(last.read))
				if err != nil {
					t.Fatal(err)
				}
				if held {
					kind = "1: the store serves everyone the file of a read that learned private"
				}
				fault(kind)
			}
		}
		if chosen.step == stepPublish && last != nil && last.seq <= rig.ended && last.id == rig.endedID {
			authority, err := dispatchgithub.Authority(ctx, rig.database.Pool, apitest.SnippetRepository, dispatchgithub.Reader{})
			if err != nil {
				t.Fatal(err)
			}
			if verdict, _ := dispatchgithub.Judge(authority.State); verdict == dispatchgithub.Serve && authority.RepositoryID == rig.endedID {
				fault("6: an answer from before an event of its repository opens it")
			}
		}
		if read.done {
			var body struct {
				Snippet *struct{ Lines []string }
			}
			if err := json.Unmarshal(read.response.Body.Bytes(), &body); err != nil || read.response.Code != http.StatusOK {
				fault(fmt.Sprintf("the route answers %d %s", read.response.Code, read.response.Body))
				continue
			}
			linked := rig.plan.people[read.index] == "alice"
			if body.Snippet != nil && len(body.Snippet.Lines) > 0 {
				of := int64(0)
				for _, state := range rig.plan.states {
					if strings.HasPrefix(body.Snippet.Lines[0], fmt.Sprintf("repository %d ", state.id)) {
						of = state.id
					}
				}
				for _, state := range rig.plan.states {
					if rig.plan.states[0].id != rig.plan.states[1].id && state.id == of && state.visibility != "PUBLIC" && !linked {
						fault("4: a reader without access gets lines of the repository that is private")
					}
				}
				if last != nil && last.id != of {
					fault("5: a reader gets lines of another repository than the newest answer names")
				}
			}
			switch {
			case body.Snippet != nil && !linked && last != nil && last.visibility != "PUBLIC":
				fault("1: a reader without access gets lines although the newest answer is private")
			case body.Snippet == nil && !read.failed && !read.refused && (read.fileID == 0 || last == nil || read.fileID == last.id) && (linked || last != nil && last.visibility == "PUBLIC"):
				fault("3: a reader who may have the lines gets nothing")
			}
		}
	}
}

func orderPlans() []orderPlan {
	number := func(name string, otherwise int) int {
		if value, err := strconv.Atoi(os.Getenv(name)); err == nil {
			return value
		}
		return otherwise
	}
	turns, events, fails, total := number("ORDER_TURNS", 2), number("ORDER_EVENTS", 1), number("ORDER_FAILS", 1), number("ORDER_TOTAL", 2)
	anyone := [3]string{"carol", "dave", "erin"}
	commit, branch := apitest.SnippetCommit, apitest.SnippetBranchHead
	commits, files := [3]string{commit, commit, commit}, [3]string{"a.go", "b.go", "c.go"}
	same := [3]string{"a.go", "a.go", "c.go"}
	public, private := orderState{3130, "PUBLIC"}, orderState{3130, "PRIVATE"}
	otherPublic, otherPrivate := orderState{4141, "PUBLIC"}, orderState{4141, "PRIVATE"}
	turn := [][2]orderState{{public, private}, {private, public}}
	var plans []orderPlan
	add := func(states [][2]orderState, plan orderPlan) {
		for _, pair := range states {
			plan.states, plan.turns, plan.total = pair, turns, total
			if plan.lapses == 0 {
				plan.events, plan.fails = events, fails
			}
			plans = append(plans, plan)
		}
	}
	add(turn, orderPlan{name: "three files", people: anyone, refs: commits, paths: files, alike: [3]bool{false, true, true}})
	add(turn, orderPlan{name: "one file by branch and by commit", people: anyone, refs: [3]string{"main", branch, commit}, paths: same})
	add(turn, orderPlan{name: "one file twice, claims lapse", people: anyone, refs: commits, paths: same, alike: [3]bool{false, true, false}, lapses: 1})
	add(turn, orderPlan{name: "one reader with access", people: [3]string{"alice", "dave", "erin"}, refs: commits, paths: files, alike: [3]bool{false, false, true}})
	add(turn, orderPlan{name: "a linked reader with access and one without", people: [3]string{"alice", "bob", "erin"}, refs: commits, paths: files})
	add(turn, orderPlan{name: "the file in the memory of a process", people: anyone, refs: commits, paths: files, alike: [3]bool{false, true, false}, warm: true})
	add([][2]orderState{{public, otherPublic}}, orderPlan{name: "another repository", people: anyone, refs: commits, paths: files, alike: [3]bool{false, true, true}})
	add([][2]orderState{{public, otherPrivate}, {private, otherPublic}}, orderPlan{name: "another repository, one reader with access", people: [3]string{"alice", "dave", "erin"}, refs: commits, paths: files, alike: [3]bool{false, false, true}})
	return plans
}

func TestEveryOrderOfThreeOverlappingReads(t *testing.T) {
	workers := runtime.GOMAXPROCS(0)
	if value, err := strconv.Atoi(os.Getenv("ORDER_WORKERS")); err == nil {
		workers = value
	}
	for _, plan := range orderPlans() {
		name := fmt.Sprintf("%s, %v then %v", plan.name, plan.states[0], plan.states[1])
		if only := os.Getenv("ORDER_ONLY"); only != "" && !strings.Contains(name, only) {
			continue
		}
		t.Run(name, func(t *testing.T) {
			graph := &orderGraph{stack: []orderWork{{}}, names: map[string]int{}, faults: map[string]int{}, shortest: map[string][]orderAction{}}
			graph.more = sync.NewCond(&graph.mu)
			began := time.Now()
			report := func(what string) {
				fmt.Printf("ORDERS %s %s: %d states, %d steps, %d runs, %d waiting, longest %d steps, %v, %d steps taken again, %d of them led elsewhere, faults %v\n",
					what, name, len(graph.next), graph.steps, graph.runs, len(graph.stack), graph.deepest, time.Since(began).Round(time.Second), graph.checked, len(graph.wrong), graph.faults)
			}
			ended := make(chan struct{})
			go func() {
				for tick := time.NewTicker(20 * time.Second); ; {
					select {
					case <-ended:
						return
					case <-tick.C:
						graph.mu.Lock()
						report("so far")
						graph.mu.Unlock()
					}
				}
			}()
			t.Run("workers", func(t *testing.T) {
				for w := range workers {
					t.Run(strconv.Itoa(w), func(t *testing.T) {
						t.Parallel()
						rig := newOrderRig(t, plan)
						rig.random = rand.New(rand.NewPCG(uint64(w), 10507))
						for {
							graph.mu.Lock()
							for len(graph.stack) == 0 && graph.busy > 0 {
								graph.more.Wait()
							}
							if len(graph.stack) == 0 || t.Failed() {
								graph.more.Broadcast()
								graph.mu.Unlock()
								return
							}
							work := graph.stack[len(graph.stack)-1]
							graph.stack = graph.stack[:len(graph.stack)-1]
							graph.busy++
							graph.runs++
							graph.mu.Unlock()
							func() {
								defer func() {
									graph.mu.Lock()
									graph.busy--
									if t.Failed() {
										graph.stack = nil
									}
									graph.more.Broadcast()
									graph.mu.Unlock()
								}()
								rig.try(t, graph, work)
							}()
						}
					})
				}
			})
			close(ended)
			report("RESULT")
			if t.Failed() {
				return
			}
			orders, err := graph.orders()
			if err != nil {
				t.Error(err)
			}
			fmt.Printf("ORDERS COUNT %s: %.0f orders\n", name, orders)
			for _, kind := range slices.Sorted(maps.Keys(graph.faults)) {
				fmt.Printf("ORDERS FAULT %s: %d steps lead to it: %s\n    shortest: %v\n", name, graph.faults[kind], kind, graph.shortest[kind])
				t.Errorf("%d steps: %s", graph.faults[kind], kind)
			}
			for _, wrong := range graph.wrong[:min(3, len(graph.wrong))] {
				fmt.Printf("ORDERS WRONG %s: %s\n", name, wrong)
			}
			if len(graph.wrong) > 0 {
				t.Errorf("%d steps of a known state led elsewhere", len(graph.wrong))
			}
		})
	}
}
