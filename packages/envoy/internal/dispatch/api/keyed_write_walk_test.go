package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Dispatch restores no document yet, so no request of this one route writes.
const keyedRestores = "/artifacts/{id}/restores"

// keyedLogs is the logs that a check of a request writes about itself, in a transaction that leaves
// the key's commit out on purpose (store.WithoutBeforeCommit), so a row of each try is no part of
// the write.
var keyedLogs = []string{"writing_check_events", "related_checks"}

// besideKeyedWrites is the tables whose rows are no part of a write: the key layer's own, the
// caller's proof and session, and the logs.
var besideKeyedWrites = append([]string{"request_keys", "request_key_steps", "dpop_proofs", "session_owners"}, keyedLogs...)

func keyedWrite(route apiRoute) bool {
	return keyedMethod(route) && (!route.storesNothing || route.Replay != nil)
}

func keyedComputation(route apiRoute) bool { return keyedMethod(route) && !keyedWrite(route) }

// keyedRoutes takes the routes a deployment serves: a test hook is outside the walk, since no client
// is served one that it could send again.
func keyedRoutes(inClass func(apiRoute) bool) []apiRoute {
	return slices.DeleteFunc(composedTable(false), func(route apiRoute) bool { return !inClass(route) })
}

func keyedWriteTests() []func(*testing.T) {
	return []func(*testing.T){
		TestEveryKeyedWriteLandsOnceThroughARetry1,
		TestEveryKeyedWriteLandsOnceThroughARetry2,
		TestEveryKeyedWriteLandsOnceThroughARetry3,
		TestEveryKeyedWriteLandsOnceThroughARetry4,
		TestEveryKeyedWriteLandsOnceThroughARetry5,
		TestEveryKeyedWriteLandsOnceThroughARetry6,
		TestEveryKeyedWriteLandsOnceThroughARetry7,
		TestEveryKeyedWriteLandsOnceThroughARetry8,
		TestEveryKeyedWriteLandsOnceThroughARetry9,
		TestEveryKeyedWriteLandsOnceThroughARetry10,
		TestEveryKeyedWriteLandsOnceThroughARetry11,
		TestEveryKeyedWriteLandsOnceThroughARetry12,
		TestEveryKeyedWriteLandsOnceThroughARetry13,
		TestEveryKeyedWriteLandsOnceThroughARetry14,
		TestEveryKeyedWriteLandsOnceThroughARetry15,
		TestEveryKeyedWriteLandsOnceThroughARetry16,
	}
}

// TestEveryKeyedWriteLandsOnceThroughARetry1 and the tests numbered after it hold each keyed write
// to a client's retry: the commit of its first try fails, which leaves the rows as they were, and
// the same request under the same key then leaves the rows and events of one write, and asks the
// secrets broker and GitHub for no more than one write does. What one write does is read on servers
// of its own, which get the same requests in the same order and fail no commit.
func TestEveryKeyedWriteLandsOnceThroughARetry1(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry2(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry3(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry4(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry5(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry6(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry7(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry8(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry9(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry10(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry11(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry12(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry13(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry14(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry15(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry16(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEachKeyedWriteIsDealtToOneNumberedTest(t *testing.T) {
	t.Parallel()
	visits := visitsOf(t, false, keyedWrite)
	walkedBy := map[string][]string{}
	for at, part := range dealtKeyedWrites() {
		if want := fmt.Sprintf("TestEveryKeyedWriteLandsOnceThroughARetry%d", at+1); part.test != want {
			t.Errorf("keyedWriteTests lists %s at place %d, want %s", part.test, at+1, want)
		}
		for _, route := range part.routes {
			walkedBy[composedName(route)] = append(walkedBy[composedName(route)], part.test)
			visits.add(route)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(walkedBy)) {
		if tests := walkedBy[name]; len(tests) != 1 {
			t.Errorf("%s is dealt to %s, want one test", name, strings.Join(tests, " and "))
		}
	}
}

// TestEveryKeyedComputationLeavesTheRowsAsTheyWere holds each keyed route the walk over the writes
// leaves out to its declaration that it stores nothing, so no write hides behind one. A related
// search refreshes the statistics of its project's terms, which are no part of its answer.
func TestEveryKeyedComputationLeavesTheRowsAsTheyWere(t *testing.T) {
	t.Parallel()
	routes := keyedRoutes(keyedComputation)
	visits := visitsOf(t, false, keyedComputation)
	servers := &keyedServers{}
	inputs := keyedInputs(t, routes, servers)
	for _, route := range routes {
		t.Run(composedName(route), func(t *testing.T) {
			for _, input := range requireKeyedInputs(t, route, inputs) {
				call := input.make(t, servers)
				before := call.stateBefore(t)
				sent := call.request(t)
				answer := call.tour.serve(sent)
				visits.add(route)
				if !call.succeeded(answer) {
					t.Fatalf("%s answered %d %s, want %s", input.name, answer.Code, cutBody(answer.Body.String()), call.want())
				}
				for _, problem := range call.refusedProblems(t, sent, before, call.state(t), "search_term_totals", "search_term_stats") {
					t.Errorf("%s, sent once under a key, %s", input.name, problem)
				}
			}
		})
	}
}

type keyedPart struct {
	test   string
	routes []apiRoute
}

func dealtKeyedWrites() []keyedPart {
	tests := keyedWriteTests()
	parts := make([]keyedPart, len(tests))
	for at, test := range tests {
		parts[at].test = callerPart{test: test}.name()
	}
	for at, route := range keyedRoutes(keyedWrite) {
		part := &parts[at%len(parts)]
		part.routes = append(part.routes, route)
	}
	return parts
}

func walkDealtKeyedWrites(t *testing.T) {
	t.Helper()
	parts := dealtKeyedWrites()
	at := slices.IndexFunc(parts, func(part keyedPart) bool { return part.test == t.Name() })
	if at < 0 {
		t.Fatalf("keyedWriteTests does not list %s, so nothing says which keyed writes it sends", t.Name())
	}
	routes := parts[at].routes
	share := map[string]bool{}
	for _, route := range routes {
		share[composedName(route)] = true
	}
	visits := visitsOf(t, false, func(route apiRoute) bool { return share[composedName(route)] })
	plain, failing := &keyedServers{}, &keyedServers{}
	inputs := keyedInputs(t, routes, plain, failing)
	for _, route := range routes {
		t.Run(composedName(route), func(t *testing.T) {
			if strings.HasSuffix(route.Pattern, keyedRestores) {
				for _, input := range requireKeyedInputs(t, route, inputs) {
					requireRestoreRefused(t, route, input, plain)
					requireRestoreRefused(t, route, input, failing)
				}
				visits.add(route)
				return
			}
			landed := false
			for _, input := range requireKeyedInputs(t, route, inputs) {
				one, retried := input.make(t, plain), input.make(t, failing)
				once := one.sentOnce(t, input.name)
				visits.add(route)
				retried.requireOneLanding(t, input.name, once)
				landed = landed || !once.empty()
			}
			if !landed {
				t.Fatalf("no request of %s changes a row or asks the secrets broker or GitHub for a change, so its first try has no commit to fail",
					composedName(route))
			}
		})
	}
}

func requireRestoreRefused(t *testing.T, route apiRoute, input keyedInput, servers *keyedServers) {
	t.Helper()
	call := input.make(t, servers)
	answer := call.tour.serve(call.request(t))
	want, status, _ := codePair(route.Version, apicode.RestoreNotAvailable)
	if code, _ := refusalOf(t, answer); answer.Code != status || code != want {
		t.Fatalf("%s answered %d %s, want %d %s: once Dispatch restores a document, give the walk a restore that writes and drop its exception",
			input.name, answer.Code, cutBody(answer.Body.String()), status, want)
	}
}

func (call keyedCall) sentOnce(t *testing.T, name string) keyedChange {
	t.Helper()
	before := call.stateBefore(t)
	answer := call.tour.serve(call.request(t))
	if !call.succeeded(answer) {
		t.Fatalf("%s, with no commit failed, answered %d %s, want %s", name, answer.Code, cutBody(answer.Body.String()), call.want())
	}
	return before.change(call.state(t))
}

func (call keyedCall) requireOneLanding(t *testing.T, name string, once keyedChange) {
	t.Helper()
	before := call.stateBefore(t)
	failed := &failedCommit{}
	sent := call.request(t)
	first := call.tour.serve(sent.WithContext(store.WithBeforeRequestWriteCommit(sent.Context(), failed.step)))
	refused := call.state(t)
	for _, problem := range call.refusedProblems(t, sent, before, refused, keyedLogs...) {
		t.Errorf("the first try of %s, whose write must not commit, %s", name, problem)
	}
	switch {
	case len(failed.tables) == 0 && len(once.tables) > 0:
		t.Fatalf("no transaction of the first try of %s that wrote a row reached the walk's failed commit: it answered %d %s, and one write leaves %v",
			name, first.Code, cutBody(first.Body.String()), once)
	case len(failed.tables) > 0 && first.Code < http.StatusInternalServerError:
		t.Errorf("the first try of %s answered %d %s, and its commit failed", name, first.Code, cutBody(first.Body.String()))
	}
	again := call.tour.serve(call.request(t))
	if !call.succeeded(again) {
		t.Errorf("%s, sent again under its key once the commit of %v failed, answered %d %s (replayed %t), want %s",
			name, failed.tables, again.Code, cutBody(again.Body.String()), replayed(again), call.want())
	}
	if call.succeeded(first) && !replayed(again) {
		t.Errorf("%s answered %d, and its retry under the same key ran again in place of a replay", name, first.Code)
	}
	landed := before.change(call.state(t))
	for _, table := range slices.Sorted(maps.Keys(merged(once.tables, landed.tables))) {
		if once.tables[table] != landed.tables[table] {
			t.Errorf("%s: one write leaves %q in the table %s, the failed first try %q, and that try with its retry %q",
				name, once.tables[table], table, before.change(refused).tables[table], landed.tables[table])
		}
	}
	for _, what := range slices.Sorted(maps.Keys(merged(once.counts, landed.counts))) {
		if once.counts[what] != landed.counts[what] {
			t.Errorf("%s: one write makes %d %s, the failed first try %d, and that try with its retry %d",
				name, once.counts[what], what, before.change(refused).counts[what], landed.counts[what])
		}
	}
	t.Logf("%s: the first try answered %d with the commit of %v failed, and the second %d (replayed %t); both tries left %v",
		name, first.Code, failed.tables, again.Code, replayed(again), landed)
}

func merged[V any](one, other map[string]V) map[string]V {
	all := maps.Clone(one)
	maps.Copy(all, other)
	return all
}

var errKeyedCommitFailed = errors.New("the walk over the keyed writes fails this commit")

type failedCommit struct {
	mu     sync.Mutex
	tables []string
}

func (failed *failedCommit) step(ctx context.Context, tx pgx.Tx) error {
	failed.mu.Lock()
	defer failed.mu.Unlock()
	if len(failed.tables) > 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
		select c.relname::text from pg_locks l join pg_class c on c.oid = l.relation
		where txid_current_if_assigned() is not null and l.pid = pg_backend_pid() and l.locktype = 'relation'
		  and l.mode = 'RowExclusiveLock' and c.relkind in ('r', 'p')
		  and c.relname <> all($1)
		order by 1`, besideKeyedWrites)
	if err != nil {
		return fmt.Errorf("read the tables a transaction wrote: %w", err)
	}
	failed.tables, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the tables a transaction wrote: %w", err)
	}
	if len(failed.tables) == 0 {
		return nil
	}
	return errKeyedCommitFailed
}

type keyedServers struct {
	tour    *routeTour
	callers *callerWorld
}

type keyedInput struct {
	name string
	open func(t *testing.T, servers *keyedServers)
	make func(t *testing.T, servers *keyedServers) keyedCall
}

type keyedCall struct {
	tour    *routeTour
	status  int
	tie     string
	request func(t *testing.T) *http.Request
}

func keyedInputs(t *testing.T, routes []apiRoute, sides ...*keyedServers) map[string][]keyedInput {
	t.Helper()
	steps := map[string][]tourStep{}
	for _, step := range tourSteps() {
		if step.Status >= http.StatusOK && step.Status < http.StatusMultipleChoices || step.Pattern == keyedRestores {
			steps[step.route()] = append(steps[step.route()], step)
		}
	}
	written, shared, answers := callerWrites(), callerTourWrites(), readCallerAnswers(t).byRow(t)
	inputs := map[string][]keyedInput{}
	for _, route := range routes {
		name := composedName(route)
		sent := steps[name]
		if write, ok := written[name]; ok && len(sent) == 0 {
			inputs[name] = append(inputs[name], keyedCallerInput(route, write, answers))
		} else if step, ok := shared[name]; ok && len(sent) == 0 {
			sent = steps[step.route()]
		} else if strings.HasSuffix(route.Pattern, keyedRestores) {
			sent = steps[tourStep{Method: route.Method, Pattern: keyedRestores}.route()]
		}
		for _, step := range sent {
			inputs[name] = append(inputs[name], keyedTourInput(route, step))
		}
		for _, input := range inputs[name] {
			for _, servers := range sides {
				input.open(t, servers)
			}
		}
	}
	return inputs
}

func requireKeyedInputs(t *testing.T, route apiRoute, inputs map[string][]keyedInput) []keyedInput {
	t.Helper()
	sent := inputs[composedName(route)]
	if len(sent) == 0 {
		t.Fatalf("no step of the tour that succeeds and no request of callerWrites sends %s, so nothing holds it to a retry", composedName(route))
	}
	return sent
}

func keyedTourInput(route apiRoute, step tourStep) keyedInput {
	return keyedInput{
		name: "the tour's " + step.name(),
		open: func(t *testing.T, servers *keyedServers) {
			if servers.tour == nil && step.SetupIsolated == nil {
				servers.tour = newRouteTour(t)
			}
		},
		make: func(t *testing.T, servers *keyedServers) keyedCall {
			t.Helper()
			tour, request := step.setup(t, servers.tour)
			key, status := uuid.NewString(), step.Status
			if route.Version == apiV1 {
				status = 0
			}
			return keyedCall{
				tour: tour, status: status, tie: tour.expectedTie(request.As.Token),
				request: func(t *testing.T) *http.Request { return tour.request(t, route, request, key) },
			}
		},
	}
}

func keyedCallerInput(route apiRoute, write callerRequest, answers map[callerRow]callerAnswer) keyedInput {
	mount := callerMount{method: route.Method, pattern: route.Pattern, route: route}
	server := callerServer{public: true}
	caller := capturedCallers[slices.IndexFunc(capturedCallers, func(kind capturedCaller) bool { return kind.id == "cookie" })]
	for _, kind := range capturedCallers {
		row := callerRow{mount.pattern, mount.method, callerSetting(server.hooks), server.issueCreateScopeSetting(), server.projectsSetting(), kind.id}
		if answers[row].reply().succeeded() {
			caller = kind
			break
		}
	}
	return keyedInput{
		name: "the callerWrites request as " + caller.id,
		open: func(t *testing.T, servers *keyedServers) {
			if servers.callers == nil {
				servers.callers = newCallerWrites(t, server, newServiceTokenIssuer(t), newCallerIAP(t))
			}
		},
		make: func(t *testing.T, servers *keyedServers) keyedCall {
			t.Helper()
			world := servers.callers
			built := write(t, world, mount)(t)
			tie := ""
			if caller.id == "session-own" {
				tie = cmp.Or(built.target.session, world.session) + " alice"
			}
			return keyedCall{
				tour: world.tour, tie: tie,
				request: func(t *testing.T) *http.Request { return caller.present(t, world, built.send, built.target) },
			}
		},
	}
}

func (call keyedCall) succeeded(answer *httptest.ResponseRecorder) bool {
	if call.status != 0 {
		return answer.Code == call.status
	}
	return callerReply{status: answer.Code}.succeeded()
}

func (call keyedCall) want() string {
	if call.status != 0 {
		return fmt.Sprint(call.status)
	}
	return "a 2xx"
}

type keyedState struct {
	tables map[string]string
	proofs map[dpopProof]bool
	owners map[string]bool
	counts map[string]int
}

func (call keyedCall) stateBefore(t *testing.T) keyedState {
	t.Helper()
	if _, err := call.tour.database.Pool.Exec(t.Context(), `update agent_tokens set last_used_at = now()`); err != nil {
		t.Fatalf("stamp the personal tokens' last use: %v", err)
	}
	return call.state(t)
}

func (call keyedCall) state(t *testing.T) keyedState {
	t.Helper()
	database := call.tour.database
	awaitRelayAndOutboxIdle(t, database)
	awaitSettledDocuments(t, database)
	awaitRelayAndOutboxIdle(t, database)
	rows, err := database.Pool.Query(t.Context(), `select type, count(*) from events group by type`)
	if err != nil {
		t.Fatalf("count the events: %v", err)
	}
	counts := map[string]int{}
	var kind string
	var count int
	if _, err := pgx.ForEachRow(rows, []any{&kind, &count}, func() error {
		counts["events of type "+kind] = count
		return nil
	}); err != nil {
		t.Fatalf("count the events: %v", err)
	}
	if call.tour.secrets != nil {
		counts["changes asked of the secrets broker"] = call.tour.secrets.writes()
	}
	if call.tour.github != nil {
		counts["changes asked of GitHub"] = call.tour.github.writes()
	}
	return keyedState{
		tables: databaseFingerprint(t, database), proofs: dpopProofRows(t, database),
		owners: sessionOwnerRows(t, database), counts: counts,
	}
}

func (call keyedCall) refusedProblems(t *testing.T, sent *http.Request, before, after keyedState, may ...string) []string {
	t.Helper()
	proof, carried := dpopProofOf(t, sent)
	may = append(may, "request_keys")
	judged := func(state keyedState) map[string]string {
		tables := maps.Clone(state.tables)
		maps.DeleteFunc(tables, func(table, _ string) bool { return slices.Contains(may, table) })
		return tables
	}
	return refusedWriteProblems(judged(before), judged(after), before.proofs, after.proofs, before.owners, after.owners, proof, carried, call.tie)
}

type keyedChange struct {
	tables map[string]string
	counts map[string]int
}

func (change keyedChange) empty() bool { return len(change.tables) == 0 && len(change.counts) == 0 }

func (before keyedState) change(after keyedState) keyedChange {
	change := keyedChange{tables: map[string]string{}, counts: map[string]int{}}
	for table, rows := range after.tables {
		if rows == before.tables[table] || slices.Contains(besideKeyedWrites, table) {
			continue
		}
		had, _ := fingerprintRows(before.tables[table])
		has, _ := fingerprintRows(rows)
		change.tables[table] = fmt.Sprintf("changed, %+d rows", has-had)
	}
	for what, count := range after.counts {
		if count != before.counts[what] {
			change.counts[what] = count - before.counts[what]
		}
	}
	return change
}
