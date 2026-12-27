// check_states_test.go holds the rig and the readers of the tests that hold the check states
// settler (check_states.go) to its rules: the settler publishes one check.state_changed event for
// each change of the state of a `before_merge` check at an open head, or at a former head of an
// open pull request, compared with the state it published last, and none where nothing changed.
// The tests are in check_states_publish_test.go (what is published), check_states_settle_test.go
// (how a settle starts and runs), check_states_subjects_test.go (which heads are subjects, across
// repositories, links and letter cases), check_states_former_heads_test.go (the former heads of an
// open pull request) and check_states_ci_test.go (CI from Dispatch's CI record).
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
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func checkStatesBlock(id, attributes, words string) string {
	return ":::check{#" + id + " " + attributes + "}\n" + words + "\n:::\n"
}

const checkStatesJob = "acme-unit"

var checkStatesTwoChecks = checkStatesBlock("k1", ciCheckOrdinary, "The server records a result against a check.") + "\n" +
	checkStatesBlock("k2", ciCheckOrdinary, "The server answers a read of the results.")

var checkStatesWithCI = checkStatesTwoChecks + "\n" +
	checkStatesBlock("k3", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI builds the server at the head.")

var checkStatesTestSchedule = checkStatesSchedule{
	minGap: 50 * time.Millisecond, retry: 30 * time.Second, retryMax: 10 * time.Minute,
	batch: 20, rounds: 5,
}

type gitHubTrap struct {
	mu       sync.Mutex
	requests []string
}

func newGitHubTrap(t *testing.T) (*gitHubTrap, string) {
	t.Helper()
	trap := &gitHubTrap{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trap.mu.Lock()
		trap.requests = append(trap.requests, r.Method+" "+r.URL.Path)
		trap.mu.Unlock()
		http.Error(w, `{"message":"the check states settler's GitHub answers no request"}`, http.StatusInternalServerError)
	}))
	testcleanup.Add(t, server.Close)
	testcleanup.Add(t, func() {
		if logged := trap.logged(); len(logged) > 0 {
			t.Errorf("the settler's server called GitHub %d times: %v", len(logged), logged)
		}
	})
	return trap, server.URL
}

func (g *gitHubTrap) logged() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

type settlerServerOptions struct {
	ciRecords         delivery.CIRecords
	currentHeadExpiry bool
}

func newSettlerServer(t *testing.T, database *store.Store) (*server, *gitHubTrap) {
	t.Helper()
	return newSettlerServerWith(t, database, settlerServerOptions{})
}

func newSettlerServerWith(t *testing.T, database *store.Store, options settlerServerOptions) (*server, *gitHubTrap) {
	t.Helper()
	trap, base := newGitHubTrap(t)
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: database, app: &auth.AppConfig{ClientID: "Iv1.check-states", PEM: fixtureAppPEM(t)}, githubAPIBase: base,
		stagedCI: options.ciRecords != nil, ciRecords: options.ciRecords, checkStatesCurrentHeadExpiry: options.currentHeadExpiry,
	})
	return served, trap
}

type failingCIReader struct{ err error }

func (r failingCIReader) Read(context.Context, string, string) (cievents.Head, error) {
	return cievents.Head{}, r.err
}

type checkStatesRig struct {
	handler      http.Handler
	database     *store.Store
	served       *server
	github       *gitHubTrap
	ci           *ciRecordRig
	listener     *listenerCIRig
	issue        string
	verification string
	callers      *store.LeaseCallers
	settler      *checkStatesSettler
}

type checkStatesRigOptions struct {
	deferBlockIndexBlocks int
	currentHeadExpiry     bool
	ciVerify              bool
	noSummaryLoop         bool
}

func newCheckStatesRig(t *testing.T, verification string) *checkStatesRig {
	t.Helper()
	return newCheckStatesRigOf(t, verification, checkStatesRigOptions{}, settlerServerOptions{}, nil)
}

func newCheckStatesRigWith(t *testing.T, verification string, options checkStatesRigOptions) *checkStatesRig {
	t.Helper()
	listener := newListenerCIRigOf(t, options.ciVerify)
	listener.reader = listener.open(listener.conn)
	return newCheckStatesRigOf(t, verification, options, settlerServerOptions{ciRecords: listener.reader, currentHeadExpiry: options.currentHeadExpiry}, listener)
}

func newCheckStatesRigOf(t *testing.T, verification string, options checkStatesRigOptions, settler settlerServerOptions, listener *listenerCIRig) *checkStatesRig {
	t.Helper()
	ci := newCIRecordRig(t)
	handler, database, _ := newTestServer(t, testServerOptions{ciRecord: ci, deferBlockIndexBlocks: options.deferBlockIndexBlocks})
	served, trap := newSettlerServerWith(t, database, settler)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": ciJobProject, "name": "ACME project"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", ciJobProject, response.Code, response.Body.String())
	}
	setDefaultRepository(t, handler, ciJobProject, ciJobRepository)
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	r := &checkStatesRig{handler: handler, database: database, served: served, github: trap, ci: ci, listener: listener, callers: callers}
	r.issue = r.fileIssue(t, "A change in several pull requests")
	if verification != "" {
		r.verification = r.upload(t, r.issue, verification)
	}
	r.settler = r.newSettler(t, "check states")
	return r
}

const ciJobProject = "ACME"

func (r *checkStatesRig) newSettler(t *testing.T, caller string) *checkStatesSettler {
	t.Helper()
	return r.settlerOf(t, r.served.deps, caller, checkStatesHooks{})
}

func (r *checkStatesRig) settlerOf(t *testing.T, deps Deps, caller string, hooks checkStatesHooks) *checkStatesSettler {
	t.Helper()
	leases, err := r.callers.For(caller)
	if err != nil {
		t.Fatalf("reserve a lease connection for %s: %v", caller, err)
	}
	return newCheckStatesSettler(deps, leases, checkStatesTestSchedule, hooks)
}

func (r *checkStatesRig) countedSettler(t *testing.T, caller string) (*checkStatesSettler, *statementCounter) {
	t.Helper()
	counter := &statementCounter{}
	var options settlerServerOptions
	if r.listener != nil {
		options.ciRecords = r.listener.reader
	}
	served, _ := newSettlerServerWith(t, storetest.TracedStore(t, r.database, counter), options)
	return r.settlerOf(t, served.deps, caller, checkStatesHooks{}), counter
}

func (r *checkStatesRig) fileIssue(t *testing.T, title string) string {
	t.Helper()
	filed := dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": ciJobProject, "title": title, "spec": "A spec\n", "force": true}, "alice")
	if filed.Code != http.StatusCreated {
		t.Fatalf("file %q: status=%d body=%s", title, filed.Code, filed.Body.String())
	}
	return decodeBody[model.Issue](t, filed).Key
}

func (r *checkStatesRig) upload(t *testing.T, issue, text string) string {
	t.Helper()
	id := uploadDocument(t, r.handler, "/api/v1/issues/"+issue, "verification.md", text).Artifact.ID
	awaitSettledDocuments(t, r.database)
	return id
}

func (r *checkStatesRig) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (r *checkStatesRig) owe(t *testing.T, issue string) {
	t.Helper()
	r.exec(t, `select check_states_owe($1)`, issue)
}

type checkStatesEvent struct {
	Seq     int64
	Issue   string
	Actor   model.Actor
	Raw     json.RawMessage
	Payload model.CheckStateChangedEventPayload
}

func (e checkStatesEvent) check() string {
	if e.Payload.Check == nil {
		return ""
	}
	return *e.Payload.Check
}

func (e checkStatesEvent) state() string {
	if e.Payload.State == nil {
		return ""
	}
	return *e.Payload.State
}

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

func checkStateEventsAfter(t *testing.T, database *store.Store, id int64) []checkStatesEvent {
	t.Helper()
	return checkStateEventsAfterOn(t, testwait.Context(t), database, id)
}

func checkStateEventsAfterOn(t *testing.T, ctx context.Context, database *store.Store, id int64) []checkStatesEvent {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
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

func dueCheckStateMarks(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from check_states_owed where due_at <= now()`).Scan(&count); err != nil {
		t.Fatalf("count the due marks: %v", err)
	}
	return count
}

func marksOf(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the marks of %s: %v", issue, err)
	}
	return count
}

type checkStateMark struct {
	id       int64
	failures int64
	dueIn    time.Duration
	dueAt    time.Time
}

func marksHeld(t *testing.T, database *store.Store, issue string) []checkStateMark {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, failures, extract(epoch from due_at - now())::float8, due_at from check_states_owed
		where issue_key = $1 order by id`, issue)
	if err != nil {
		t.Fatalf("read the marks of %s: %v", issue, err)
	}
	defer rows.Close()
	var marks []checkStateMark
	for rows.Next() {
		var mark checkStateMark
		var seconds float64
		if err := rows.Scan(&mark.id, &mark.failures, &seconds, &mark.dueAt); err != nil {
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

func wantRetryDuring(t *testing.T, marks []checkStateMark, began, ended time.Time, retry time.Duration) {
	t.Helper()
	if len(marks) != 1 || marks[0].failures != 1 || marks[0].dueAt.Before(began.Add(retry)) || marks[0].dueAt.After(ended.Add(retry)) {
		t.Fatalf("the retry marks are %+v, want one with failures 1 due between %s and %s", marks, began.Add(retry), ended.Add(retry))
	}
}

func markIDs(marks []checkStateMark) []int64 {
	ids := make([]int64, 0, len(marks))
	for _, mark := range marks {
		ids = append(ids, mark.id)
	}
	return ids
}

func settleOwed(t *testing.T, rig *checkStatesRig) []checkStatesEvent {
	t.Helper()
	return settleOwedBy(t, rig.database, rig.settler)
}

func settleOwedBy(t *testing.T, database *store.Store, settler *checkStatesSettler) []checkStatesEvent {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(t.Context())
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

func settleBy(t *testing.T, rig *checkStatesRig, settler *checkStatesSettler) []checkStatesEvent {
	t.Helper()
	after := lastEventID(t, rig.database)
	ran, failed, owed := settler.settle(poolguard.WithTransactionTracking(t.Context()), rig.issue)
	if !ran || failed || owed {
		t.Fatalf("the settle of %s answered ran=%v failed=%v owed=%v, want a settle that ran and left nothing owed", rig.issue, ran, failed, owed)
	}
	return checkStateEventsAfter(t, rig.database, after)
}

func (r *checkStatesRig) underLease(t *testing.T, settler *checkStatesSettler, pass func(ctx context.Context)) {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(t.Context())
	if !duty.Exclusive(ctx, nil, settler.leases, checkStatesLeasePrefix+r.issue, time.Time{}, 0, pass) {
		t.Fatalf("the settler took no lease of %s", r.issue)
	}
}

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

func wantEventSet(t *testing.T, what string, events []checkStatesEvent, want ...stateWant) {
	t.Helper()
	got := make([]stateWant, 0, len(events))
	for _, event := range events {
		got = append(got, wantOf(event))
	}
	wanted := slices.Clone(want)
	compare := func(a, b stateWant) int {
		return cmp.Or(cmp.Compare(a.check, b.check), cmp.Compare(a.head, b.head), cmp.Compare(a.state, b.state), cmp.Compare(a.reason, b.reason))
	}
	slices.SortFunc(got, compare)
	slices.SortFunc(wanted, compare)
	if !slices.Equal(got, wanted) {
		t.Fatalf("%s: the events are %v, want %v in any order (%v)", what, got, wanted, eventLines(events))
	}
}

func eventsOfCheck(events []checkStatesEvent, check, head string) []checkStatesEvent {
	var of []checkStatesEvent
	for _, event := range events {
		if event.check() == check && event.Payload.Head == head {
			of = append(of, event)
		}
	}
	return of
}

func eventsAt(events []checkStatesEvent, repo, head string) []checkStatesEvent {
	var at []checkStatesEvent
	for _, event := range events {
		if event.Payload.Repo == repo && event.Payload.Head == head {
			at = append(at, event)
		}
	}
	return at
}

type publishedState struct {
	state  string
	reason string
	roles  []string
	ciCase string
}

func publishedRow(t *testing.T, database *store.Store, issue, repo, head, check string) (publishedState, bool) {
	t.Helper()
	var row publishedState
	err := database.Pool.QueryRow(context.Background(), `
		select state, reason, roles, ci_case
		from check_states where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = $4`,
		issue, repo, head, check).Scan(&row.state, &row.reason, &row.roles, &row.ciCase)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return publishedState{}, false
		}
		t.Fatalf("read the published state of %s at %s: %v", check, head, err)
	}
	return row, true
}

func holdsPublishedSet(t *testing.T, database *store.Store, issue, repo, head string) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select exists (select 1 from check_state_sets
		where issue_key = $1 and repo = $2 and head_sha = $3)`, issue, repo, head).Scan(&held); err != nil {
		t.Fatalf("read the published set of checks at %s: %v", head, err)
	}
	return held
}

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

func computedState(t *testing.T, settler *checkStatesSettler, issue, repo, head, check string) (checkStateAt, bool) {
	t.Helper()
	computed, err := settler.compute(poolguard.WithTransactionTracking(t.Context()), issue)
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

type holdOnce struct {
	reached chan struct{}
	unblock chan struct{}
	ended   <-chan struct{}
	first   sync.Once
	once    sync.Once
}

func newHoldOnce(t *testing.T) *holdOnce {
	hold := &holdOnce{reached: make(chan struct{}), unblock: make(chan struct{}), ended: t.Context().Done()}
	testcleanup.Add(t, hold.release)
	return hold
}

func (h *holdOnce) hook(string) {
	first := false
	h.first.Do(func() { first = true })
	if !first {
		return
	}
	close(h.reached)
	select {
	case <-h.unblock:
	case <-h.ended:
	}
}

func (h *holdOnce) release() { h.once.Do(func() { close(h.unblock) }) }

func (h *holdOnce) await(t *testing.T, what string) {
	t.Helper()
	testwait.Receive(t, what+" to reach its hook", h.reached)
}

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
		testwait.Receive(t, "the check states loop to stop", done)
	})
	testcleanup.Add(t, stop)
	return stop
}

func (r *listenerCIRig) revision(owner, repo string, number int, sha string) uint64 {
	r.t.Helper()
	entry, err := r.bucket().Get(testnats.Context(r.t), cistore.Key(owner, repo, strconv.Itoa(number), sha))
	if err != nil {
		r.t.Fatalf("read the record of %s/%s#%d at %.7s: %v", owner, repo, number, sha, err)
	}
	return entry.Revision()
}
