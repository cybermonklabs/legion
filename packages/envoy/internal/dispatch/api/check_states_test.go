// check_states_test.go holds the rig and the readers of the tests that hold the check states
// settler (check_states.go) to its rules: the settler publishes one check.state_changed event for
// each change of the state of a `before_merge` check at an open head, or at a former head of an
// open pull request, compared with the state it published last, and none where nothing changed.
// The tests are in check_states_publish_test.go (what is published), check_states_settle_test.go
// (how a settle starts and runs), check_states_subjects_test.go (which heads are subjects, across
// repositories, links and renames), check_states_former_heads_test.go (the former heads of an
// open pull request) and check_states_ci_test.go (CI from the listener's record).
//
// Each test drives the settler itself: settleOwed runs its pass until no mark is due, so a test
// reads the events one write caused before it makes the next. The tests of the loop run it as
// the server does, through Background.RunCheckStates.
//
// The settler of every rig is built of the deps of a server of its own on the rig's database
// (newSettlerServer), whose GitHub client is a stand-in that serves every path, the token's and
// GraphQL's included, answers each request 500 and logs it (gitHubTrap); the rig's cleanup fails
// the test on any request it logged. The writes a test makes go through a server of the rig's
// that holds no GitHub client, so every request the stand-in logs is one the settler's server
// made.
package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

// checkStatesBlock is check block id carrying attributes, with words as its text.
func checkStatesBlock(id, attributes, words string) string {
	return ":::check{#" + id + " " + attributes + "}\n" + words + "\n:::\n"
}

// checkStatesJob is the CI job k3 names: its runs are what the listener's record holds of it.
const checkStatesJob = "acme-unit"

// checkStatesTwoChecks is the Verification document of most of these tests: k1 and k2, two
// ordinary `before_merge` checks, in that order.
var checkStatesTwoChecks = checkStatesBlock("k1", ciCheckOrdinary, "The server records a result against a check.") + "\n" +
	checkStatesBlock("k2", ciCheckOrdinary, "The server answers a read of the results.")

// checkStatesWithCI adds k3, a check CI proves: its ci_check names checkStatesJob, whose runs the
// listener's record holds at each head.
var checkStatesWithCI = checkStatesTwoChecks + "\n" +
	checkStatesBlock("k3", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI builds the server at the head.")

// checkStatesTestSchedule is the production schedule with a short gap and a short poll, so a loop
// a test runs is quick to answer; the retry and its ceiling are production's, which the test of a
// failed read reads back.
var checkStatesTestSchedule = checkStatesSchedule{
	minGap: 50 * time.Millisecond, sweep: time.Minute, retry: 30 * time.Second, retryMax: 10 * time.Minute,
	fenceWait: 30 * time.Second, fencePoll: 20 * time.Millisecond, batch: 20, rounds: 5,
}

// gitHubTrap is a stand-in for GitHub's API that serves every path, answers each request 500 and
// logs its method and path. newGitHubTrap's cleanup fails the test on any request it logged.
type gitHubTrap struct {
	mu       sync.Mutex
	requests []string
}

// newGitHubTrap starts a gitHubTrap for t and answers it and its address.
func newGitHubTrap(t *testing.T) (*gitHubTrap, string) {
	t.Helper()
	trap := &gitHubTrap{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trap.mu.Lock()
		trap.requests = append(trap.requests, r.Method+" "+r.URL.Path)
		trap.mu.Unlock()
		http.Error(w, `{"message":"the check states settler's GitHub answers no request"}`, http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		if logged := trap.logged(); len(logged) > 0 {
			t.Errorf("the settler's server called GitHub %d times: %v", len(logged), logged)
		}
	})
	return trap, server.URL
}

// logged is every request the trap took, in order.
func (g *gitHubTrap) logged() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

// settlerServerOptions is what a settler's server is built of beside its database: the
// listener's CI record it reads, the rename pairs, and whether it runs no CI reconcile pass.
type settlerServerOptions struct {
	ciRecords         delivery.CIRecords
	renames           refs.Renames
	currentHeadExpiry bool
}

// newSettlerServer is a server on database, as a second process on the rig's database is, whose
// GitHub client is a gitHubTrap of its own, App key and all, and whose deps the settler is built
// of (newCheckStatesSettler, Background.RunCheckStates).
func newSettlerServer(t *testing.T, database *store.Store, options settlerServerOptions) (*server, *gitHubTrap) {
	t.Helper()
	trap, base := newGitHubTrap(t)
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: database, app: &auth.AppConfig{ClientID: "Iv1.check-states", PEM: fixtureAppPEM(t)}, githubAPIBase: base,
		ciRecords: options.ciRecords, renames: options.renames, checkStatesCurrentHeadExpiry: options.currentHeadExpiry,
	})
	return served, trap
}

// checkStatesRig is a Dispatch on a database of its own, whose server, handler, records every
// write a test makes and holds no GitHub client, with project ACME, whose default repository is
// ciJobRepository, and its issue ACME-1, issue, whose Verification document, verification, a test
// gives; the listener's CI record on a NATS server of the rig's own (ciRecordRig); and a settler
// built of the deps of a second server on the same database (newSettlerServer), on a lease
// connection of the rig's own lease pool.
type checkStatesRig struct {
	handler      http.Handler
	database     *store.Store
	served       *server
	github       *gitHubTrap
	ci           *ciRecordRig
	issue        string
	verification string
	callers      *store.LeaseCallers
	settler      *checkStatesSettler
}

// checkStatesRigOptions are what a rig is built with beyond its Verification document: rename
// pairs, which both servers are given and repo_projects holds, as a boot reads them from there,
// so the store's own functions (check_states_repo_spellings) read the pairs the servers do; and
// whether the settler's process runs no CI reconcile pass; and the CI bucket's MaxAge, an hour
// where it is zero; and whether the listener's store asks Dispatch to verify a settlement
// (cistore.WithVerify). noSummaryLoop is the settlement rig's (newCISettlementRigWith): the
// listener runs no summary loop, so a test makes the listener's claims and settlements itself.
type checkStatesRigOptions struct {
	pairs             []store.RepoRename
	currentHeadExpiry bool
	ciTTL             time.Duration
	ciVerify          bool
	noSummaryLoop     bool
}

func newCheckStatesRig(t *testing.T, verification string) *checkStatesRig {
	t.Helper()
	return newCheckStatesRigWith(t, verification, checkStatesRigOptions{})
}

// newCheckStatesRigWith is newCheckStatesRig with options.
func newCheckStatesRigWith(t *testing.T, verification string, options checkStatesRigOptions) *checkStatesRig {
	t.Helper()
	ci := newCIRecordRigOf(t, cmp.Or(options.ciTTL, time.Hour), options.ciVerify)
	renames := refs.NewRenames(options.pairs)
	handler, database, _ := newTestServer(t, testServerOptions{renames: renames})
	// The settler's reader of the record reads each head under its repository's other names too,
	// as the process's own does (cmd/dispatch, cistore.WithSettlerLookup(renames.RepoAliases)).
	ci.reader = ci.settlerReader(renames.RepoAliases)
	served, trap := newSettlerServer(t, database, settlerServerOptions{ciRecords: ci.reader, renames: renames, currentHeadExpiry: options.currentHeadExpiry})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": ciJobProject, "name": "ACME project"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", ciJobProject, response.Code, response.Body.String())
	}
	setDefaultRepository(t, handler, ciJobProject, ciJobRepository)
	for _, pair := range options.pairs {
		if _, err := database.Pool.Exec(context.Background(), `insert into repo_projects (repo, project, created_by, renamed_to)
			values ($1, $2, '{"kind":"user","id":"alice"}', $3)`, pair.From, ciJobProject, pair.To); err != nil {
			t.Fatalf("store the rename of %s to %s: %v", pair.From, pair.To, err)
		}
	}
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	r := &checkStatesRig{handler: handler, database: database, served: served, github: trap, ci: ci, callers: callers}
	r.issue = r.fileIssue(t, "A change in several pull requests")
	if verification != "" {
		r.verification = r.upload(t, r.issue, verification)
	}
	r.settler = r.newSettler(t, "check states")
	return r
}

// ciJobProject is the project of the rig's issues.
const ciJobProject = "ACME"

// newSettler is a settler of the rig's settler server on a reservation of its own, as another
// process's settler holds a lease connection of its own.
func (r *checkStatesRig) newSettler(t *testing.T, caller string) *checkStatesSettler {
	t.Helper()
	leases, err := r.callers.For(caller)
	if err != nil {
		t.Fatalf("reserve a lease connection for %s: %v", caller, err)
	}
	return newCheckStatesSettler(r.served.deps, leases, checkStatesTestSchedule, checkStatesHooks{})
}

// fileIssue files one more issue of project ACME, with no Verification document, and answers it.
func (r *checkStatesRig) fileIssue(t *testing.T, title string) string {
	t.Helper()
	filed := dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": ciJobProject, "title": title, "spec": "A spec\n", "force": true}, "alice")
	if filed.Code != http.StatusCreated {
		t.Fatalf("file %q: status=%d body=%s", title, filed.Code, filed.Body.String())
	}
	return decodeBody[model.Issue](t, filed).Key
}

// upload uploads text as issue's Verification document, as its first version or its next one,
// and waits for the block index to settle it.
func (r *checkStatesRig) upload(t *testing.T, issue, text string) string {
	t.Helper()
	id := uploadDocument(t, r.handler, "/api/v1/issues/"+issue, "verification.md", text).Artifact.ID
	awaitSettledDocuments(t, r.database)
	return id
}

// exec runs one statement on the rig's database.
func (r *checkStatesRig) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// owe marks issue owed, as a write with no row of its own does.
func (r *checkStatesRig) owe(t *testing.T, issue string) {
	t.Helper()
	r.exec(t, `select check_states_owe($1)`, issue)
}

// checkStatesEvent is one stored check.state_changed event: its owner's sequence, its issue, its
// actor and its payload, as stored and as decoded.
type checkStatesEvent struct {
	Seq     int64
	Issue   string
	Actor   model.Actor
	Raw     json.RawMessage
	Payload model.CheckStateChangedEventPayload
}

// check is the payload's check, "" in the set form.
func (e checkStatesEvent) check() string {
	if e.Payload.Check == nil {
		return ""
	}
	return *e.Payload.Check
}

// state is the payload's state, "" in the set form.
func (e checkStatesEvent) state() string {
	if e.Payload.State == nil {
		return ""
	}
	return *e.Payload.State
}

// line is the event as one line a failure prints: issue, check, repository, head, state, reason
// and CI case.
func (e checkStatesEvent) line() string {
	check := e.check()
	if check == "" {
		check = "(set " + strings.Join(e.Payload.Checks, ",") + ")"
	}
	return fmt.Sprintf("%s %s@%s:%.6s %s/%s/%s %v", e.Issue, check, e.Payload.Repo, e.Payload.Head, e.state(), e.Payload.Reason, e.Payload.CICase, e.Payload.PullRequests)
}

func eventLines(events []checkStatesEvent) []string {
	lines := make([]string, 0, len(events))
	for _, event := range events {
		lines = append(lines, event.line())
	}
	return lines
}

// checkStateEventsAfter is every check.state_changed event above id, in id order.
func checkStateEventsAfter(t *testing.T, database *store.Store, id int64) []checkStatesEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select seq, issue_key, actor::text, payload::text from events
		where type = 'check.state_changed' and id > $1 order by id`, id)
	if err != nil {
		t.Fatalf("read the check.state_changed events: %v", err)
	}
	defer rows.Close()
	var events []checkStatesEvent
	for rows.Next() {
		var event checkStatesEvent
		var actor, payload string
		if err := rows.Scan(&event.Seq, &event.Issue, &actor, &payload); err != nil {
			t.Fatalf("read a check.state_changed event: %v", err)
		}
		if err := json.Unmarshal([]byte(actor), &event.Actor); err != nil {
			t.Fatalf("decode the actor %s: %v", actor, err)
		}
		event.Raw = json.RawMessage(payload)
		if err := json.Unmarshal(event.Raw, &event.Payload); err != nil {
			t.Fatalf("decode the payload %s: %v", payload, err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the check.state_changed events: %v", err)
	}
	return events
}

// dueCheckStateMarks is how many marks of any issue are due.
func dueCheckStateMarks(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from check_states_owed where due_at <= now()`).Scan(&count); err != nil {
		t.Fatalf("count the due marks: %v", err)
	}
	return count
}

// marksOf is how many marks issue holds, due or not.
func marksOf(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the marks of %s: %v", issue, err)
	}
	return count
}

// checkStateMark is one row of check_states_owed.
type checkStateMark struct {
	id       int64
	failures int
	dueIn    time.Duration
}

// marksHeld is every mark issue holds, in id order, each with when it falls due from now.
func marksHeld(t *testing.T, database *store.Store, issue string) []checkStateMark {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, failures, extract(epoch from due_at - now())::float8 from check_states_owed
		where issue_key = $1 order by id`, issue)
	if err != nil {
		t.Fatalf("read the marks of %s: %v", issue, err)
	}
	defer rows.Close()
	var marks []checkStateMark
	for rows.Next() {
		var mark checkStateMark
		var seconds float64
		if err := rows.Scan(&mark.id, &mark.failures, &seconds); err != nil {
			t.Fatalf("read a mark of %s: %v", issue, err)
		}
		mark.dueIn = time.Duration(seconds * float64(time.Second))
		marks = append(marks, mark)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the marks of %s: %v", issue, err)
	}
	return marks
}

// markIDs is the ids of marks, in their order.
func markIDs(marks []checkStateMark) []int64 {
	ids := make([]int64, 0, len(marks))
	for _, mark := range marks {
		ids = append(ids, mark.id)
	}
	return ids
}

// settleOwed runs the rig's settler's pass until no mark is due, at most 20 passes, and answers
// the check.state_changed events those passes appended, oldest first. Marks still due after the
// 20th pass fail the test without ending it, so the test's own assertion on the events says what
// the settles did not publish.
func settleOwed(t *testing.T, rig *checkStatesRig) []checkStatesEvent {
	t.Helper()
	return settleOwedBy(t, rig.database, rig.settler)
}

// settleOwedBy is settleOwed with settler's passes, on database.
func settleOwedBy(t *testing.T, database *store.Store, settler *checkStatesSettler) []checkStatesEvent {
	t.Helper()
	ctx := store.WithTransactionTracking(t.Context())
	after := lastEventID(t, database)
	for pass := 0; dueCheckStateMarks(t, database) > 0; pass++ {
		if pass == 20 {
			t.Errorf("20 passes of the settler left %d marks due", dueCheckStateMarks(t, database))
			break
		}
		settler.pass(ctx)
	}
	return checkStateEventsAfter(t, database, after)
}

// settleBy runs one settle of the rig's issue by settler, failing the test unless it ran and
// left no due mark, and answers the events it appended.
func settleBy(t *testing.T, rig *checkStatesRig, settler *checkStatesSettler) []checkStatesEvent {
	t.Helper()
	after := lastEventID(t, rig.database)
	ran, failed, owed := settler.settle(store.WithTransactionTracking(t.Context()), rig.issue)
	if !ran || failed || owed {
		t.Fatalf("the settle of %s answered ran=%v failed=%v owed=%v, want a settle that ran and left nothing owed", rig.issue, ran, failed, owed)
	}
	return checkStateEventsAfter(t, rig.database, after)
}

// stateWant is one event a test expects: the check ("" for the set form), the head, the state
// and the reason.
type stateWant struct {
	check, head, state, reason string
}

func (w stateWant) String() string {
	check := w.check
	if check == "" {
		check = "(set)"
	}
	return fmt.Sprintf("%s@%.6s %s/%s", check, w.head, w.state, w.reason)
}

func wantOf(event checkStatesEvent) stateWant {
	return stateWant{check: event.check(), head: event.Payload.Head, state: event.state(), reason: event.Payload.Reason}
}

// wantEvents fails the test unless events are exactly want, in order.
func wantEvents(t *testing.T, what string, events []checkStatesEvent, want ...stateWant) {
	t.Helper()
	got := make([]stateWant, 0, len(events))
	for _, event := range events {
		got = append(got, wantOf(event))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s: the events are %v, want %v (%v)", what, got, want, eventLines(events))
	}
}

// wantEventSet fails the test unless events are want in any order.
func wantEventSet(t *testing.T, what string, events []checkStatesEvent, want ...stateWant) {
	t.Helper()
	got := make([]string, 0, len(events))
	for _, event := range events {
		got = append(got, wantOf(event).String())
	}
	wanted := make([]string, 0, len(want))
	for _, one := range want {
		wanted = append(wanted, one.String())
	}
	slices.Sort(got)
	slices.Sort(wanted)
	if !slices.Equal(got, wanted) {
		t.Fatalf("%s: the events are %v, want %v in any order (%v)", what, got, wanted, eventLines(events))
	}
}

// eventsOfCheck is the events of check at head among events.
func eventsOfCheck(events []checkStatesEvent, check, head string) []checkStatesEvent {
	var of []checkStatesEvent
	for _, event := range events {
		if event.check() == check && event.Payload.Head == head {
			of = append(of, event)
		}
	}
	return of
}

// eventsAt is the events at head of repo among events.
func eventsAt(events []checkStatesEvent, repo, head string) []checkStatesEvent {
	var at []checkStatesEvent
	for _, event := range events {
		if event.Payload.Repo == repo && event.Payload.Head == head {
			at = append(at, event)
		}
	}
	return at
}

// publishedState is one row of check_states: the state the settler published for one check at one
// head.
type publishedState struct {
	state           string
	reason          string
	roles           []string
	ciCase          string
	checkArtifactID *string
	checkVersion    *int
	eventSeq        int64
}

// publishedRow is the row of check_states the settler holds for check at head of repo on issue,
// and false where it holds none.
func publishedRow(t *testing.T, database *store.Store, issue, repo, head, check string) (publishedState, bool) {
	t.Helper()
	var row publishedState
	err := database.Pool.QueryRow(context.Background(), `
		select state, reason, roles, ci_case, check_artifact_id::text, check_version, event_seq
		from check_states where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = $4`,
		issue, repo, head, check).Scan(&row.state, &row.reason, &row.roles,
		&row.ciCase, &row.checkArtifactID, &row.checkVersion, &row.eventSeq)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return publishedState{}, false
		}
		t.Fatalf("read the published state of %s at %s: %v", check, head, err)
	}
	return row, true
}

// publishedChecks is one row of check_state_sets: the set of checks the settler published at one
// head, with the Verification document it read them from and the pull requests it named.
type publishedChecks struct {
	checks          []string
	pullRequests    []int
	checkArtifactID *string
	eventSeq        int64
}

// publishedSet is the row of check_state_sets the settler holds at head of repo on issue, and
// false where it holds none.
func publishedSet(t *testing.T, database *store.Store, issue, repo, head string) (publishedChecks, bool) {
	t.Helper()
	var set publishedChecks
	err := database.Pool.QueryRow(context.Background(), `
		select checks, pull_requests, check_artifact_id::text, event_seq
		from check_state_sets where issue_key = $1 and repo = $2 and head_sha = $3`,
		issue, repo, head).Scan(&set.checks, &set.pullRequests, &set.checkArtifactID, &set.eventSeq)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return publishedChecks{}, false
		}
		t.Fatalf("read the published set of checks at %s: %v", head, err)
	}
	return set, true
}

// publishedHeads is each head the settler holds a set of checks at for issue, as repo@head, in
// order.
func publishedHeads(t *testing.T, database *store.Store, issue string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select repo || '@' || head_sha from check_state_sets where issue_key = $1 order by 1`, issue)
	if err != nil {
		t.Fatalf("read the published heads of %s: %v", issue, err)
	}
	heads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the published heads of %s: %v", issue, err)
	}
	return heads
}

// computedState is the state a fresh compute of settler gives check at head of repo on issue,
// and false where the compute holds none there.
func computedState(t *testing.T, settler *checkStatesSettler, issue, repo, head, check string) (checkStateAt, bool) {
	t.Helper()
	computed, err := settler.compute(store.WithTransactionTracking(t.Context()), issue)
	if err != nil {
		t.Fatalf("compute the states of %s: %v", issue, err)
	}
	for _, at := range computed.heads {
		if at.repo != repo || at.head != head {
			continue
		}
		for _, state := range at.states {
			if state.check == check {
				return state, true
			}
		}
	}
	return checkStateAt{}, false
}

// wantPublishedIsComputed fails the test unless the published state of check at head is the
// state a fresh compute gives it, and no mark of the rig's issue is left.
func wantPublishedIsComputed(t *testing.T, what string, rig *checkStatesRig, check, head string) {
	t.Helper()
	computed, found := computedState(t, rig.settler, rig.issue, ciJobRepository, head, check)
	if !found {
		t.Fatalf("%s: Dispatch computes no state of %s at %s", what, check, head)
	}
	row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, head, check)
	if !held {
		t.Fatalf("%s: no state of %s at %s is published, and Dispatch computes %s/%s", what, check, head, computed.state, computed.reason)
	}
	if row.state != computed.state || row.reason != computed.reason || row.ciCase != computed.ciCase || !sameStringSet(row.roles, computed.roles) {
		t.Fatalf("%s: the published state of %s at %s is %s/%s roles %v, and Dispatch computes %s/%s roles %v",
			what, check, head, row.state, row.reason, row.roles, computed.state, computed.reason, computed.roles)
	}
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("%s: %d marks of %s are left", what, left, rig.issue)
	}
}

// writerFail inserts a tester's fail of check at commit on the rig's issue with plain SQL, through
// exec, as a writer that runs no code of this build writes a result: the check's version and
// digest read from the block index.
func writerFail(t *testing.T, rig *checkStatesRig, exec func(context.Context, string, ...any) error, check, commit string) {
	t.Helper()
	if err := exec(context.Background(), `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, failed, actor)
		select $1, $1, artifact_id, block_id, changed_version, text_sha256, 'tester', $2, 'fail', 1,
			'{"kind":"user","id":"alice"}'::jsonb
		from document_blocks where artifact_id = $3::uuid and block_id = $4`,
		rig.issue, commit, rig.verification, check); err != nil {
		t.Fatalf("insert a fail of %s at %s: %v", check, commit, err)
	}
}

// storedResult inserts role's verdict of check at commit on the rig's issue with plain SQL, its
// row naming repo as the repository of its commit ("" for none, the issue's own), and answers its
// id.
func storedResult(t *testing.T, rig *checkStatesRig, check, role, verdict, commit, repo string) string {
	t.Helper()
	var id string
	failed := 0
	if verdict == "fail" {
		failed = 1
	}
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, failed, actor, commit_repo)
		select $1, $1, artifact_id, block_id, changed_version, text_sha256, $5, $2, $6, $7,
			'{"kind":"user","id":"alice"}'::jsonb, nullif($8, '')
		from document_blocks where artifact_id = $3::uuid and block_id = $4
		returning id::text`,
		rig.issue, commit, rig.verification, check, role, verdict, failed, repo).Scan(&id); err != nil {
		t.Fatalf("store %s's %s of %s at %s: %v", role, verdict, check, commit, err)
	}
	return id
}

// pushHead writes repo's pull request number open at sha, credited to issue, through the writer
// every intake and reconcile write goes through, at the event time at: a `synchronize` that left
// before where before is not empty, an `opened` otherwise.
func pushHead(t *testing.T, database *store.Store, repo string, number int, before, sha, issue string, at time.Time) {
	t.Helper()
	attributed := issue
	head := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: sha, HeadRef: "legion/work", BaseRef: "main", State: "open",
		IssueKey: &attributed, AttributionSource: "title", AttributionComplete: true, Title: "A change",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &at, FromEvent: true, Before: before,
	}
	if issue == "" {
		head.IssueKey, head.AttributionSource = nil, "none"
	}
	if err := delivery.UpsertPullRequestHead(context.Background(), database.Pool, nil, head); err != nil {
		t.Fatalf("write %s#%d at %.7s: %v", repo, number, sha, err)
	}
}

// holdOnce is a settler hook that holds the first settle that reaches it until release is
// called, and closes reached when it does and returned once the hook has returned. It also
// returns once its test's context ends, which comes before every cleanup of the test: a cleanup
// that stops a loop waits for the loop's settle, and a settle still held there would never end,
// whatever order the test registered its cleanups in.
type holdOnce struct {
	reached  chan struct{}
	unblock  chan struct{}
	returned chan struct{}
	ended    <-chan struct{}
	first    sync.Once
	once     sync.Once
}

func newHoldOnce(t *testing.T) *holdOnce {
	hold := &holdOnce{reached: make(chan struct{}), unblock: make(chan struct{}), returned: make(chan struct{}), ended: t.Context().Done()}
	t.Cleanup(hold.release)
	return hold
}

func (h *holdOnce) hook(string) {
	first := false
	h.first.Do(func() { first = true })
	if !first {
		return
	}
	defer close(h.returned)
	close(h.reached)
	select {
	case <-h.unblock:
	case <-h.ended:
	}
}

func (h *holdOnce) release() { h.once.Do(func() { close(h.unblock) }) }

func (h *holdOnce) await(t *testing.T, what string) {
	t.Helper()
	select {
	case <-h.reached:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not reach its hook within 10s", what)
	}
}

// runCheckStatesLoop runs run, a settler's loop, on wake until the test ends or stop is called.
func runCheckStatesLoop(t *testing.T, run func(ctx context.Context, wake <-chan struct{}), wake <-chan struct{}) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx, wake)
	}()
	stop = sync.OnceFunc(func() {
		cancel()
		<-done
	})
	t.Cleanup(stop)
	return stop
}

// awaitEvents polls for up to within until the check.state_changed events above after hold one
// that matches, and answers them.
func awaitEvents(t *testing.T, database *store.Store, after int64, within time.Duration, matches func([]checkStatesEvent) bool) []checkStatesEvent {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		events := checkStateEventsAfter(t, database, after)
		if matches(events) || time.Now().After(deadline) {
			return events
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// revision is the revision of the key of pull request number of owner/repo at sha in the CI
// bucket: a write of the record moves it.
func (r *ciRecordRig) revision(owner, repo string, number int, sha string) uint64 {
	r.t.Helper()
	entry, err := r.bucket().Get(testnats.Context(r.t), cistore.Key(owner, repo, strconv.Itoa(number), sha))
	if err != nil {
		r.t.Fatalf("read the record of %s/%s#%d at %.7s: %v", owner, repo, number, sha, err)
	}
	return entry.Revision()
}

// reconcileOnce runs one pass of the CI reconcile (cireconcile.Reconciler.Pass) over the rig's
// database and CI bucket, writing through the listener's own writer, with a GitHub stand-in of its
// own that answers every request 500, and answers each request that stand-in took.
func reconcileOnce(t *testing.T, rig *checkStatesRig) []string {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	stand := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Method+" "+r.URL.String())
		mu.Unlock()
		http.Error(w, `{"message":"the reconcile's stand-in answers no request"}`, http.StatusInternalServerError)
	}))
	t.Cleanup(stand.Close)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.cireconcile", PEM: fixtureAppPEM(t)}, stand.URL)
	if err != nil {
		t.Fatalf("the reconcile's GitHub client: %v", err)
	}
	js, err := rig.ci.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	logger := logging.New("reconcile")
	requests := cistore.NewVerifyWatch(logger)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		requests.End(ctx)
	})
	reconciler := &cireconcile.Reconciler{
		Pool: rig.database.Pool, GitHub: client,
		Open: func() (cireconcile.Writer, error) {
			writer, err := cistore.OpenWriter(rig.ci.conn, js, logger, requests)
			if err != nil {
				return nil, err
			}
			return writer, nil
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	reconciler.Pass(t.Context())
	mu.Lock()
	defer mu.Unlock()
	return slices.Clone(asked)
}

// settlerReader is a reader of the rig's bucket opened as the settler's is, with aliases, the
// other names of a repository a read reads a head under (refs.Renames.RepoAliases).
func (r *ciRecordRig) settlerReader(aliases func(owner, repo string) []string) *cistore.Reader {
	r.t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(r.t))
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	reader, err := cistore.OpenReader(r.conn, js, cistore.WithSettlerLookup(aliases))
	if err != nil {
		r.t.Fatalf("open the settler's CI reader: %v", err)
	}
	return reader
}
