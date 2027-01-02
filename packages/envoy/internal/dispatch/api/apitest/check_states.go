//go:build testhooks

package apitest

import (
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

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func CheckStatesBlock(id, attributes, words string) string {
	return ":::check{#" + id + " " + attributes + "}\n" + words + "\n:::\n"
}

const CheckStatesJob = "acme-unit"

var CheckStatesTwoChecks = CheckStatesBlock("k1", CiCheckOrdinary, "The server records a result against a check.") + "\n" +
	CheckStatesBlock("k2", CiCheckOrdinary, "The server answers a read of the results.")

var CheckStatesWithCI = CheckStatesTwoChecks + "\n" +
	CheckStatesBlock("k3", CiCheckOrdinary+` ci_check="`+CheckStatesJob+`"`, "CI builds the server at the head.")

type GitHubTrap struct {
	mu       sync.Mutex
	requests []string
}

func NewGitHubTrap(t *testing.T) (*GitHubTrap, string) {
	t.Helper()
	trap := &GitHubTrap{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trap.mu.Lock()
		trap.requests = append(trap.requests, r.Method+" "+r.URL.Path)
		trap.mu.Unlock()
		http.Error(w, `{"message":"the check states settler's GitHub answers no request"}`, http.StatusInternalServerError)
	}))
	testcleanup.Add(t, server.Close)
	testcleanup.Add(t, func() {
		if logged := trap.Logged(); len(logged) > 0 {
			t.Errorf("the settler's server called GitHub %d times: %v", len(logged), logged)
		}
	})
	return trap, server.URL
}

func (g *GitHubTrap) Logged() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

type SettlerServerOptions struct {
	CiRecords delivery.CIRecords
}

type CheckStatesRigOptions struct {
	DeferBlockIndexBlocks int
	CiVerify              bool
	NoSummaryLoop         bool
	SeededCIProject       bool
}

const CiJobProject = "ACME"

type CheckStatesEvent struct {
	Seq     int64
	Issue   string
	Actor   model.Actor
	Raw     json.RawMessage
	Payload model.CheckStateChangedEventPayload
}

func (e CheckStatesEvent) Check() string {
	if e.Payload.Check == nil {
		return ""
	}
	return *e.Payload.Check
}

func (e CheckStatesEvent) State() string {
	if e.Payload.State == nil {
		return ""
	}
	return *e.Payload.State
}

func (e CheckStatesEvent) Line() string {
	check := e.Check()
	if check == "" {
		check = "(set " + strings.Join(e.Payload.Checks, ",") + ")"
	}
	return fmt.Sprintf("%s %s@%s:%.6s %s/%s/%s %v", e.Issue, check, e.Payload.Repo, e.Payload.Head, e.State(), e.Payload.Reason, e.Payload.CICase, e.Payload.PullRequests)
}

func EventLines(events []CheckStatesEvent) []string {
	lines := make([]string, 0, len(events))
	for _, event := range events {
		lines = append(lines, event.Line())
	}
	return lines
}

func CheckStateEventsAfter(t *testing.T, database *store.Store, id int64) []CheckStatesEvent {
	t.Helper()
	return checkStateEventsAfterOn(t, testwait.Context(t), database, id)
}

func checkStateEventsAfterOn(t *testing.T, ctx context.Context, database *store.Store, id int64) []CheckStatesEvent {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select seq, issue_key, actor::text, payload::text from events
		where type = 'check.state_changed' and id > $1 order by id`, id)
	if err != nil {
		t.Fatalf("read the check.state_changed events: %v", err)
	}
	defer rows.Close()
	var events []CheckStatesEvent
	for rows.Next() {
		var event CheckStatesEvent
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

func DueCheckStateMarks(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from check_states_owed where due_at <= now()`).Scan(&count); err != nil {
		t.Fatalf("count the due marks: %v", err)
	}
	return count
}

func MarksOf(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the marks of %s: %v", issue, err)
	}
	return count
}

type CheckStateMark struct {
	Id       int64
	Failures int64
	DueIn    time.Duration
	DueAt    time.Time
}

func MarksHeld(t *testing.T, database *store.Store, issue string) []CheckStateMark {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, failures, extract(epoch from due_at - now())::float8, due_at from check_states_owed
		where issue_key = $1 order by id`, issue)
	if err != nil {
		t.Fatalf("read the marks of %s: %v", issue, err)
	}
	defer rows.Close()
	var marks []CheckStateMark
	for rows.Next() {
		var mark CheckStateMark
		var seconds float64
		if err := rows.Scan(&mark.Id, &mark.Failures, &seconds, &mark.DueAt); err != nil {
			t.Fatalf("read a mark of %s: %v", issue, err)
		}
		mark.DueIn = time.Duration(seconds * float64(time.Second))
		marks = append(marks, mark)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the marks of %s: %v", issue, err)
	}
	return marks
}

func WantRetryDuring(t *testing.T, marks []CheckStateMark, began, ended time.Time, retry time.Duration) {
	t.Helper()
	if len(marks) != 1 || marks[0].Failures != 1 || marks[0].DueAt.Before(began.Add(retry)) || marks[0].DueAt.After(ended.Add(retry)) {
		t.Fatalf("the retry marks are %+v, want one with failures 1 due between %s and %s", marks, began.Add(retry), ended.Add(retry))
	}
}

func WantExpiryMark(t *testing.T, what string, marks []CheckStateMark, expires time.Time) {
	t.Helper()
	due := expires.Add(time.Second)
	if len(marks) != 1 || marks[0].Failures != 0 || marks[0].DueAt.Sub(due).Abs() > time.Microsecond {
		t.Fatalf("%s: the marks are %+v, want one, due at %s, a second after the CI record expires", what, marks, due)
	}
}

type StateWant struct {
	Check, Head, State, Reason string
}

func (w StateWant) String() string {
	check := w.Check
	if check == "" {
		check = "(set)"
	}
	return fmt.Sprintf("%s@%.6s %s/%s", check, w.Head, w.State, w.Reason)
}

func WantOf(event CheckStatesEvent) StateWant {
	return StateWant{Check: event.Check(), Head: event.Payload.Head, State: event.State(), Reason: event.Payload.Reason}
}

func WantEvents(t *testing.T, what string, events []CheckStatesEvent, want ...StateWant) {
	t.Helper()
	got := make([]StateWant, 0, len(events))
	for _, event := range events {
		got = append(got, WantOf(event))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s: the events are %v, want %v (%v)", what, got, want, EventLines(events))
	}
}

func EventsOfCheck(events []CheckStatesEvent, check, head string) []CheckStatesEvent {
	var of []CheckStatesEvent
	for _, event := range events {
		if event.Check() == check && event.Payload.Head == head {
			of = append(of, event)
		}
	}
	return of
}

type PublishedState struct {
	State  string
	Reason string
	Roles  []string
	CiCase string
}

func PublishedRow(t *testing.T, database *store.Store, issue, repo, head, check string) (PublishedState, bool) {
	t.Helper()
	var row PublishedState
	err := database.Pool.QueryRow(context.Background(), `
		select state, reason, roles, ci_case
		from check_states where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = $4`,
		issue, repo, head, check).Scan(&row.State, &row.Reason, &row.Roles, &row.CiCase)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PublishedState{}, false
		}
		t.Fatalf("read the published state of %s at %s: %v", check, head, err)
	}
	return row, true
}

func PublishedHeads(t *testing.T, database *store.Store, issue string) []string {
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

func RunCheckStatesLoop(t *testing.T, run func(ctx context.Context, wake <-chan struct{}), wake <-chan struct{}) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx, wake)
	}()
	var stopOnce sync.Once
	stop = func() {
		stopOnce.Do(func() {
			cancel()
			testwait.Receive(t, "the check states loop to stop", done)
		})
	}
	testcleanup.Add(t, stop)
	return stop
}

func (r *ListenerCIRig) Revision(owner, repo string, number int, sha string) uint64 {
	r.T.Helper()
	entry, err := r.Bucket().Get(testnats.Context(r.T), cirecord.Key(owner, repo, strconv.Itoa(number), sha))
	if err != nil {
		r.T.Fatalf("read the record of %s/%s#%d at %.7s: %v", owner, repo, number, sha, err)
	}
	return entry.Revision()
}
