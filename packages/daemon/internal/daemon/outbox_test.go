package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runreport"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/supervise/supervisetest"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestOutboxDropsSupersededStatusWrite(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""), time.Now()))
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "backlog"}}
	runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(client.statuses) != 0 {
		t.Fatalf("status writes = %#v, want superseded row dropped", client.statuses)
	}
}

func TestOutboxWritesAPersonsHandoverOnlyWhileItsLabelAndStatusStand(t *testing.T) {
	t.Parallel()
	const dropped = "outbox: a person's handover is not written; the label is gone"
	for _, tc := range []struct {
		name     string
		shown    dispatch.Issue
		statuses []string
		logged   int
	}{
		{name: "parked since", shown: dispatch.Issue{Key: "LEGION-208", Status: "backlog", Labels: []string{"legion"}, HandedOver: true}},
		{name: "label gone", shown: dispatch.Issue{Key: "LEGION-208", Status: "triage"}, logged: 1},
		{name: "label and status stand", shown: dispatch.Issue{Key: "LEGION-208", Status: "triage", Labels: []string{"legion"}, HandedOver: true}, statuses: []string{"todo"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.PersonHandoverStatusWrite("todo", "triage"), time.Now()))
			client := &outboxDispatch{issue: tc.shown}
			var logs bytes.Buffer
			runner := &outbox{pool: pool, records: records, log: slog.New(slog.NewJSONHandler(&logs, nil)), dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("execute: %v", err)
			}
			if !slices.Equal(client.statuses, tc.statuses) {
				t.Fatalf("status writes = %v, want %v", client.statuses, tc.statuses)
			}
			lines := loggedLines(t, logs.String(), dropped)
			if len(lines) != tc.logged {
				t.Fatalf("logged %q %d times, want %d: %s", dropped, len(lines), tc.logged, logs.String())
			}
			if tc.logged == 1 && lines[0]["issue"] != "LEGION-208" {
				t.Fatalf("the drop line names issue %v, want LEGION-208", lines[0]["issue"])
			}
		})
	}
}

// Admission reads the landing of the outbox's own write of a handover to queue no second handover
// before the write's event applies. Dispatch's answer to a write sent with no key may name no
// sequence; the write still moved the issue past its reading. An answer that shows another status
// lands nothing, and an attempt canceled once Dispatch took the write still lands it.
func TestOutboxLandsItsOwnWriteOfAPersonsHandoverOnceDispatchTakesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		status   string
		answered int64
		canceled bool
		landed   int64
	}{
		{name: "Dispatch answers the issue at its new sequence", status: "todo", answered: 5, landed: 5},
		{name: "Dispatch answers the status with no sequence", status: "todo", landed: 3},
		{name: "Dispatch answers nothing", landed: 3},
		{name: "Dispatch answers another status", status: "triage", answered: 4},
		{name: "the attempt is canceled once Dispatch takes the write", status: "todo", answered: 5, canceled: true, landed: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.PersonHandoverStatusWrite("todo", "triage"), time.Now()))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			client := &outboxDispatch{
				issue: dispatch.Issue{Key: "LEGION-208", Status: "triage", Labels: []string{"legion"}, HandedOver: true, LastSeq: 2},
				statusWritten: func(issue dispatch.Issue, _ string) (dispatch.Issue, error) {
					if tc.canceled {
						cancel()
					}
					return dispatch.Issue{Key: issue.Key, Status: tc.status, LastSeq: tc.answered}, nil
				},
			}
			runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

			if err := runner.execute(ctx, row); err != nil && !tc.canceled {
				t.Fatalf("execute: %v", err)
			}
			if !slices.Equal(client.statuses, []string{"todo"}) {
				t.Fatalf("status writes = %v, want one todo", client.statuses)
			}
			var reading, landed int64
			if err := pool.QueryRow(context.Background(), `select reading_seq, landed_seq from own_write_askers where issue = $1`, "LEGION-208").Scan(&reading, &landed); err != nil {
				t.Fatalf("read the own write of LEGION-208: %v", err)
			}
			if reading != 2 || landed != tc.landed {
				t.Fatalf("the own write of LEGION-208 read at %d landed at %d, want read at 2 and landed at %d", reading, landed, tc.landed)
			}
		})
	}
}

// The reply to the outbox's write of a handover can be lost after Dispatch took the write. A retry
// that reads Dispatch at todo, at once, once its own write conflicts with the lost one, or after a
// person removed the label, writes nothing more and lands each record the row's earlier attempts
// left below that revision, so a listing read before the write queues no second handover.
func TestOutboxLandsAnEarlierAttemptsWriteOfAPersonsHandoverWhoseReplyWasLost(t *testing.T) {
	t.Parallel()
	lost := errors.New("the reply to the status write was lost")
	changed := &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "issue changed"}
	for _, tc := range []struct {
		name     string
		attempts []func(client *outboxDispatch)
		retry    func(client *outboxDispatch)
		statuses []string
		landed   map[int64]int64
	}{
		{
			name:     "the retry finds the todo of the attempt whose reply was lost",
			attempts: []func(*outboxDispatch){func(client *outboxDispatch) { client.statusApplied, client.statusErr = true, lost }},
			statuses: []string{"todo"},
			landed:   map[int64]int64{2: 3},
		},
		{
			name: "an attempt that did not reach Dispatch, an edit, and an attempt whose reply was lost",
			attempts: []func(*outboxDispatch){
				func(client *outboxDispatch) { client.statusErr = lost },
				func(client *outboxDispatch) { client.issue.LastSeq, client.statusApplied = 3, true },
			},
			statuses: []string{"todo", "todo"},
			landed:   map[int64]int64{2: 4, 3: 4},
		},
		{
			name:     "the retry's write conflicts with the attempt whose reply was lost",
			attempts: []func(*outboxDispatch){func(client *outboxDispatch) { client.statusErr = lost }},
			retry: func(client *outboxDispatch) {
				client.statusWritten = func(dispatch.Issue, string) (dispatch.Issue, error) {
					client.issue.Status, client.issue.LastSeq = "todo", 3
					return dispatch.Issue{}, changed
				}
			},
			statuses: []string{"todo", "todo"},
			landed:   map[int64]int64{2: 3},
		},
		{
			name:     "a person removed the label while the issue stays at the todo whose reply was lost",
			attempts: []func(*outboxDispatch){func(client *outboxDispatch) { client.statusApplied, client.statusErr = true, lost }},
			retry: func(client *outboxDispatch) {
				client.issue.Labels, client.issue.HandedOver, client.issue.LastSeq = nil, false, 4
			},
			statuses: []string{"todo"},
			landed:   map[int64]int64{2: 4},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.PersonHandoverStatusWrite("todo", "triage"), time.Now()))
			client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "triage", Labels: []string{"legion"}, HandedOver: true, LastSeq: 2}}
			runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			landings := func() map[int64]int64 {
				t.Helper()
				rows, err := pool.Query(context.Background(), `select reading_seq, landed_seq from own_write_askers where issue = $1`, "LEGION-208")
				if err != nil {
					t.Fatalf("read the own writes of LEGION-208: %v", err)
				}
				landed := map[int64]int64{}
				var reading, at int64
				if _, err := pgx.ForEachRow(rows, []any{&reading, &at}, func() error { landed[reading] = at; return nil }); err != nil {
					t.Fatalf("read the own writes of LEGION-208: %v", err)
				}
				return landed
			}

			for i, attempt := range tc.attempts {
				attempt(client)
				if err := runner.execute(t.Context(), row); !errors.Is(err, lost) {
					t.Fatalf("attempt %d returned %v, want the lost reply", i+1, err)
				}
			}
			for reading, landed := range landings() {
				if landed != 0 {
					t.Fatalf("before the retry the own write of LEGION-208 read at %d landed at %d, want it not landed", reading, landed)
				}
			}
			client.statusErr = nil
			if tc.retry != nil {
				tc.retry(client)
			}
			if err := runner.execute(t.Context(), row); err != nil {
				t.Fatalf("retry: %v", err)
			}
			if !slices.Equal(client.statuses, tc.statuses) {
				t.Fatalf("status writes = %v, want %v", client.statuses, tc.statuses)
			}
			if landed := landings(); !maps.Equal(landed, tc.landed) {
				t.Fatalf("after the retry the own writes of LEGION-208 read and landed at %v, want %v", landed, tc.landed)
			}
		})
	}
}

// The first attempt's todo of a person's handover never reached Dispatch, and a person then edited
// the root, which stays at triage with its label on. Dispatch's events after the first attempt's
// reading never show the root at todo, so the retry writes the todo.
func TestOutboxRetriesAPersonsHandoverThatNeverReachedDispatchPastAPersonsEdit(t *testing.T) {
	t.Parallel()
	unreached := errors.New("the request did not reach Dispatch")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.PersonHandoverStatusWrite("todo", "triage"), time.Now()))
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "triage", Labels: []string{"legion"}, HandedOver: true, LastSeq: 2},
		statusErr: unreached}
	runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(t.Context(), row); !errors.Is(err, unreached) {
		t.Fatalf("the first attempt returned %v, want the request that did not reach Dispatch", err)
	}
	client.statusErr = nil
	client.issue.LastSeq = 3
	client.events = []json.RawMessage{handoverRootEvent(3, "triage", dispatch.Actor{Kind: "user", ID: "a-person"}, "title")}
	if err := runner.execute(t.Context(), row); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if !slices.Equal(client.statuses, []string{"todo", "todo"}) {
		t.Fatalf("status writes = %v, want the todo written again past the person's edit", client.statuses)
	}
	if landed := ownWriteLandings(t, pool, "LEGION-208"); !maps.Equal(landed, map[int64]int64{2: 0, 3: 4}) {
		t.Fatalf("after the retry the own writes of LEGION-208 read and landed at %v, want the first unlanded at 2 and the retry's landed at 4", landed)
	}
}

// Dispatch took the first attempt's todo of a person's handover and the reply was lost, and a person
// then moved the root back to triage with its label on. The retry finds the todo in Dispatch's events
// after the first attempt's reading, so the person's triage stands: the retry writes no second todo.
// Where the first attempt's record is still there, the retry lands it at the todo, so an observation
// read before that write queues no new handover. Intake takes that record when it applies the todo,
// often before the retry; the row keeps its first reading, so the person's triage stands then too.
// A retry that cannot read Dispatch's events keeps the row. The release before keeps no first reading,
// so a row whose first attempt it made has only that attempt's record. The retry keeps the record's
// reading as the row's first, and intake keeps it on the row when it takes the record, so the person's
// triage stands whether intake takes the record before the first retry or after a retry that could
// not read the events. The one limit: where the release before's own intake took the record before
// the upgrade, nothing keeps the first attempt's reading, and the first upgraded retry writes a second
// todo over the person's triage, as the release before did.
func TestOutboxWritesNoSecondHandoverOverAPersonsTriageAfterTheReplyToItsTodoWasLost(t *testing.T) {
	t.Parallel()
	lost := errors.New("the reply to the status write was lost")
	for _, tc := range []struct {
		name          string
		releaseBefore bool
		eventsMissing bool
		intakeTook    bool
		oldIntakeTook bool
		writes        []string
		landed        map[int64]int64
	}{
		{name: "the retry comes before intake applies the todo", landed: map[int64]int64{2: 3}},
		{name: "intake applied the todo and took the first attempt's record before the retry", intakeTook: true, landed: map[int64]int64{}},
		{name: "Dispatch's event history cannot be read at the first retry", eventsMissing: true, landed: map[int64]int64{2: 3}},
		{name: "the release before made the first attempt, and intake took its record before the first retry",
			releaseBefore: true, intakeTook: true, landed: map[int64]int64{}},
		{name: "the release before made the first attempt, and intake took its record after a retry that could not read Dispatch's events",
			releaseBefore: true, eventsMissing: true, intakeTook: true, landed: map[int64]int64{}},
		// The second todo reads the person's triage at 4 and lands at 5, so its own record is the only one.
		{name: "limit: the release before made the first attempt, and its own intake took the record before the upgrade",
			releaseBefore: true, oldIntakeTook: true, writes: []string{"todo", "todo"}, landed: map[int64]int64{4: 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.PersonHandoverStatusWrite("todo", "triage"), time.Now()))
			client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "triage", Labels: []string{"legion"}, HandedOver: true, LastSeq: 2},
				statusApplied: true, statusErr: lost}
			runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

			if err := runner.execute(ctx, row); !errors.Is(err, lost) {
				t.Fatalf("the first attempt returned %v, want the lost reply", err)
			}
			if client.issue.Status != "todo" || client.issue.LastSeq != 3 {
				t.Fatalf("premise: Dispatch holds LEGION-208 at %s at %d after the first attempt, want todo at 3", client.issue.Status, client.issue.LastSeq)
			}
			client.statusApplied, client.statusErr = false, nil
			if tc.releaseBefore {
				if _, err := pool.Exec(ctx, `update outbox set first_reading = null where id = $1`, row.ID); err != nil {
					t.Fatalf("clear the first reading of outbox row %d, as the release before keeps none: %v", row.ID, err)
				}
			}
			if tc.oldIntakeTook {
				if _, err := pool.Exec(ctx, `delete from own_write_askers where issue = $1 and reading_seq < 4`, "LEGION-208"); err != nil {
					t.Fatalf("take the own writes of LEGION-208 below 4 as the release before's intake did, keeping no reading on the row: %v", err)
				}
			}
			client.issue.Status, client.issue.LastSeq = "triage", 4
			client.events = []json.RawMessage{
				handoverRootEvent(3, "todo", dispatch.Actor{Kind: "session", ID: "ses-daemon"}, "status"),
				handoverRootEvent(4, "triage", dispatch.Actor{Kind: "user", ID: "a-person"}, "status"),
			}
			if tc.eventsMissing {
				client.eventsErr = &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no route answers the issue's events", Echoed: true}
				err := runner.execute(ctx, row)
				if err == nil || permanentRefusal(row, err) {
					t.Fatalf("the retry that cannot read Dispatch's events returned %v, want an error that keeps the row", err)
				}
				client.eventsErr = nil
			}
			if tc.intakeTook {
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := records.TakeOwnWriteAsker(ctx, tx, "LEGION-208", 4)
					return err
				}); err != nil {
					t.Fatalf("take the own writes of LEGION-208 below 4, as intake does when it applies the person's triage: %v", err)
				}
			}
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("retry: %v", err)
			}
			want := tc.writes
			if want == nil {
				want = []string{"todo"}
			}
			if !slices.Equal(client.statuses, want) {
				t.Fatalf("status writes = %v, want %v: the person's later triage stands unless the first attempt's reading was lost before the upgrade", client.statuses, want)
			}
			if landed := ownWriteLandings(t, pool, "LEGION-208"); !maps.Equal(landed, tc.landed) {
				t.Fatalf("after the retry the own writes of LEGION-208 read and landed at %v, want %v", landed, tc.landed)
			}
			if len(tc.landed) == 0 || tc.oldIntakeTook {
				return
			}
			var covered bool
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				covered, err = record.OwnWriteLanded(ctx, records, tx, "LEGION-208", "todo", 2)
				return err
			}); err != nil {
				t.Fatalf("read the landed own writes of LEGION-208: %v", err)
			}
			if !covered {
				t.Fatal("an observation of LEGION-208 read at 2 is not older than the daemon's landed todo, want it covered")
			}
		})
	}
}

type eventsOverHTTP struct {
	*outboxDispatch
	events *dispatch.HTTPClient
}

func (d eventsOverHTTP) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	return d.events.EventsAfter(ctx, key, after)
}

func (d eventsOverHTTP) EachEventBetween(ctx context.Context, key string, after, upTo int64, visit func(int64, json.RawMessage) (bool, error)) error {
	return d.events.EachEventBetween(ctx, key, after, upTo, visit)
}

// The retry of a person's handover whose todo reply was lost reads Dispatch's events after its first
// attempt's reading only up to its own reading of the person's triage, and it asks Dispatch for that
// range alone. An event past that reading that does not decode, or a page past it that Dispatch cannot
// answer, fails no retry: the person's triage stands, and the retry lands the first attempt's todo.
// The retry stops reading at the first event that shows the todo, so a page inside the range but after
// that event, which Dispatch cannot answer, fails no retry either.
func TestOutboxReadsDispatchsEventsOnlyUpToItsReadingOfAPersonsTriageAfterTheReplyToItsTodoWasLost(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	lost := errors.New("the reply to the status write was lost")
	commentsFrom := func(first, last int) []json.RawMessage {
		comments := make([]json.RawMessage, 0, last-first+1)
		for seq := first; seq <= last; seq++ {
			comments = append(comments, json.RawMessage(fmt.Sprintf(`{"seq":%d,"type":"comment.created","payload":{}}`, seq)))
		}
		return comments
	}
	for _, tc := range []struct {
		name            string
		between         []json.RawMessage
		past            []json.RawMessage
		unavailableFrom int64
		asked           []string
	}{
		{name: "an event past the reading", past: []json.RawMessage{json.RawMessage(`{"seq":5,"type":"issue.updated","payload":17}`)}, asked: []string{"2..5"}},
		{name: "an event past the reading that does not decode", past: []json.RawMessage{json.RawMessage(`{"seq":5,"type":17,"payload":{}}`)}, asked: []string{"2..5"}},
		{name: "a full page past the reading and a page after it that Dispatch cannot answer", past: commentsFrom(5, 202), unavailableFrom: 202, asked: []string{"2..5"}},
		{name: "a full page inside the reading that starts with the todo and a page after it that Dispatch cannot answer",
			between: commentsFrom(4, 203), unavailableFrom: 202, asked: []string{"2..205"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			triageSeq := int64(4 + len(tc.between))
			log := slices.Concat([]json.RawMessage{handoverRootEvent(3, "todo", dispatch.Actor{Kind: "session", ID: "ses-daemon"}, "status")},
				tc.between,
				[]json.RawMessage{handoverRootEvent(triageSeq, "triage", dispatch.Actor{Kind: "user", ID: "a-person"}, "status")},
				tc.past)
			var mu sync.Mutex
			var asked []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/"+key+"/events" || query.Get("limit") != "200" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				mu.Lock()
				asked = append(asked, query.Get("after")+".."+query.Get("before"))
				mu.Unlock()
				after, _ := strconv.ParseInt(query.Get("after"), 10, 64)
				if tc.unavailableFrom > 0 && after >= tc.unavailableFrom {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				before, err := strconv.ParseInt(cmp.Or(query.Get("before"), "1000"), 10, 64)
				if err != nil {
					t.Errorf("before %q: %v", query.Get("before"), err)
				}
				var page []json.RawMessage
				for i, event := range log {
					if seq := int64(i) + 3; seq > after && seq < before {
						page = append(page, event)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(dispatchtest.Page(query, page)); err != nil {
					t.Errorf("write the event page: %v", err)
				}
			}))
			t.Cleanup(server.Close)
			pool, records := isolatedOutboxPool(t), record.NewStore()
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key, record.PersonHandoverStatusWrite("todo", "triage"), time.Now()))
			board := &outboxDispatch{issue: dispatch.Issue{Key: key, Status: "triage", Labels: []string{"legion"}, HandedOver: true, LastSeq: 2},
				statusApplied: true, statusErr: lost}
			client := eventsOverHTTP{board, dispatch.New(server.URL, api.DaemonAPIVersion(), dispatch.BearerTransport("fixture", server.Client().Transport))}
			runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := runner.execute(ctx, row); !errors.Is(err, lost) || board.issue.Status != "todo" || board.issue.LastSeq != 3 {
				t.Fatalf("premise: the first attempt returned %v and left %s at %s at %d, want the lost reply and todo at 3", err, key, board.issue.Status, board.issue.LastSeq)
			}
			board.issue.Status, board.issue.LastSeq = "triage", triageSeq
			board.statusApplied, board.statusErr = false, nil
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("the retry over the person's triage at %d returned %v, want success", triageSeq, err)
			}
			if !slices.Equal(board.statuses, []string{"todo"}) {
				t.Fatalf("status writes = %v, want only the first attempt's todo: the person's later triage stands", board.statuses)
			}
			if landed := ownWriteLandings(t, pool, key); !maps.Equal(landed, map[int64]int64{2: 3}) {
				t.Fatalf("after the retry the own writes of %s read and landed at %v, want map[2:3]", key, landed)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(asked, tc.asked) {
				t.Fatalf("the retry asked Dispatch for the events after..before %q, want only %q: the range up to its reading at %d, and no page after the todo", asked, tc.asked, triageSeq)
			}
		})
	}
}

func handoverRootEvent(seq int64, status string, by dispatch.Actor, changed string) json.RawMessage {
	return issueEvent("LEGION-208", seq, "issue.updated", by, map[string]any{"key": "LEGION-208", "title": "Workflow", "status": status, "rank": "U",
		"labels": []string{"legion"}, "resolved_repo": "acme/widgets", "changed": []string{changed}})
}

func TestOutboxFinishesARefusedRetryOfAPersonsHandoverAndLeavesItsWriteUnlandedAtItsReading(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.PersonHandoverStatusWrite("todo", "triage"), time.Now()))
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "triage", Labels: []string{"legion"}, HandedOver: true, LastSeq: 2},
		statusErr: errors.New("the request did not reach Dispatch")}
	runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(t.Context(), row); err == nil || permanentRefusal(row, err) {
		t.Fatalf("the first attempt returned %v, want an error that is no refusal", err)
	}
	client.statusErr = &dispatch.Error{Status: http.StatusUnprocessableEntity, Code: "VALIDATION_FAILED", Message: "the status write is refused"}
	err := runner.execute(t.Context(), row)
	if !permanentRefusal(row, err) {
		t.Fatalf("the retry returned %v, want Dispatch's refusal for good", err)
	}
	runner.settle(t.Context(), row, err)

	var pending bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from outbox where id = $1)`, row.ID).Scan(&pending); err != nil {
		t.Fatalf("read the handover row: %v", err)
	}
	if pending {
		t.Fatalf("the refused handover row %d is still in the outbox, want it finished", row.ID)
	}
	var reading, landed int64
	if err := pool.QueryRow(context.Background(), `select reading_seq, landed_seq from own_write_askers where issue = $1`, "LEGION-208").Scan(&reading, &landed); err != nil {
		t.Fatalf("read the own write of LEGION-208: %v", err)
	}
	if reading != 2 || landed != 0 || client.issue.LastSeq != 2 || client.issue.Status != "triage" {
		t.Fatalf("after the refused retry the own write of LEGION-208 reads %d and landed at %d, and Dispatch shows %s at %d; want an unlanded write at 2 over triage at 2",
			reading, landed, client.issue.Status, client.issue.LastSeq)
	}
}

// A handover row the outbox finishes before it records the landing of its write would leave a
// listing read before the write's event free to queue the handover again. So a database error on
// that landing, on Dispatch's answer or on a retry that finds the lost write's todo, keeps the row
// for a retry instead of finishing it, and the retry lands the record without a second write.
func TestOutboxKeepsAPersonsHandoverRowWhoseLandingTheDatabaseRefused(t *testing.T) {
	t.Parallel()
	lost := errors.New("the reply to the status write was lost")
	for _, tc := range []struct {
		name  string
		first func(*outboxDispatch)
	}{
		{name: "the landing of Dispatch's answer", first: func(client *outboxDispatch) {
			client.statusWritten = func(issue dispatch.Issue, status string) (dispatch.Issue, error) {
				return dispatch.Issue{Key: issue.Key, Status: status, LastSeq: 3}, nil
			}
		}},
		{name: "the landing of a retry that finds the todo whose reply was lost", first: func(client *outboxDispatch) { client.statusErr = lost }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := &landingRefusedStore{Store: record.NewStore()}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.PersonHandoverStatusWrite("todo", "triage"), time.Now()))
			client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "triage", Labels: []string{"legion"}, HandedOver: true, LastSeq: 2},
				statusApplied: true}
			tc.first(client)
			runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

			if errors.Is(client.statusErr, lost) {
				if err := runner.execute(t.Context(), row); !errors.Is(err, lost) {
					t.Fatalf("the first attempt returned %v, want the lost reply", err)
				}
				client.statusErr = nil
			}
			records.refusals = 1
			err := runner.execute(t.Context(), row)
			if err == nil || permanentRefusal(row, err) || records.refusals != 0 {
				t.Fatalf("the attempt whose landing the database refused returned %v with %d refusals left, want an error that is no refusal", err, records.refusals)
			}
			runner.settle(t.Context(), row, err)
			if !outboxRowPending(t, pool, row.ID) {
				t.Fatalf("the handover row %d whose landing the database refused is gone, want it kept for a retry", row.ID)
			}
			if landed := ownWriteLandings(t, pool, "LEGION-208"); !maps.Equal(landed, map[int64]int64{2: 0}) {
				t.Fatalf("after the refused landing the own writes of LEGION-208 read and landed at %v, want one unlanded at 2", landed)
			}

			row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
			if err := runner.execute(t.Context(), row); err != nil {
				t.Fatalf("retry: %v", err)
			}
			if !slices.Equal(client.statuses, []string{"todo"}) {
				t.Fatalf("status writes = %v, want one todo", client.statuses)
			}
			if landed := ownWriteLandings(t, pool, "LEGION-208"); !maps.Equal(landed, map[int64]int64{2: 3}) {
				t.Fatalf("after the retry the own writes of LEGION-208 read and landed at %v, want read at 2 and landed at 3", landed)
			}
		})
	}
}

// A person's approval hands a stopped root over with a write under the row's request key, whose
// record names the person; intake reads that record's landing as the sequence of the write's event.
// When the reply is lost, the retry finds the root at todo and asks Dispatch again under the same
// key: the answer Dispatch stored for the key lands the record at the write's own sequence, so the
// approval gate queues no second handover before the event applies. A write that never reached
// Dispatch is refused as changed and lands nothing, and a key whose first request Dispatch has not
// settled keeps the row until Dispatch answers. When a person moved the root back to backlog, or on
// to icebox, after the write whose reply was lost, the retry finds the todo in Dispatch's events,
// writes nothing, and lands the record from the answer the key's replay reads. A person who moved the
// root back to backlog and took its legion label off leaves the handover unwanted, and the retry still
// lands the record from the key's replay before it finishes the row. When Dispatch
// committed the write and lost its answer, the retry lands the record at the daemon's own event of
// the write past the reading, and keeps the row while Dispatch shows no event past that reading.
// Each retry replays the exact key its record names, whatever form the first attempt wrote: a
// record stored under the row's key alone, as the releases before this one store it, or under the
// row's key and its reading, as this release stores a write after an edit, is
// replayed under that key and lands.
func TestOutboxRecoversTheAnswerOfAPersonsApprovedHandoverWhoseReplyWasLost(t *testing.T) {
	t.Parallel()
	const key, spec, person = "LEGION-208", "the-spec", "smoke"
	lost := errors.New("the reply to the status write was lost")
	for _, tc := range []struct {
		name       string
		took       bool
		unsettled  bool
		personTodo bool
		stored     string
		movedTo    string
		unlabelled bool
		committed  bool
		eventLate  bool
		malformed  bool
		statuses   []string
		landed     int64
		sends      int
	}{
		{name: "Dispatch took the write", took: true, statuses: []string{"todo"}, landed: 4, sends: 2},
		{name: "Dispatch has not settled the key", took: true, unsettled: true, statuses: []string{"todo"}, landed: 4, sends: 3},
		{name: "the write never reached Dispatch and a person moved the root to todo", personTodo: true, sends: 2},
		{name: "Dispatch took the write and a person moved the root back to backlog", took: true, movedTo: "backlog", statuses: []string{"todo"}, landed: 4, sends: 2},
		{name: "Dispatch took the write and a person moved the root on to icebox", took: true, movedTo: "icebox", statuses: []string{"todo"}, landed: 4, sends: 2},
		{name: "Dispatch took the write and a person moved the root back to backlog and took its legion label off", took: true, movedTo: "backlog", unlabelled: true,
			statuses: []string{"todo"}, landed: 4, sends: 2},
		{name: "Dispatch committed the write and lost its answer", took: true, committed: true, statuses: []string{"todo"}, landed: 4, sends: 2},
		{name: "Dispatch committed the write and shows no event past the reading yet", took: true, committed: true, eventLate: true, statuses: []string{"todo"}, landed: 4, sends: 3},
		{name: "Dispatch committed the write, and an event Dispatch holds past the write's own cannot be decoded", took: true, committed: true, malformed: true, statuses: []string{"todo"}, landed: 4, sends: 2},
		{name: "Dispatch took the write, whose record is stored under the row's key alone", took: true, stored: "legion:outbox:%d", statuses: []string{"todo"}, landed: 4, sends: 2},
		{name: "Dispatch took the write, whose record is stored under the row's key and its reading", took: true, stored: "legion:outbox:%d:3", statuses: []string{"todo"}, landed: 4, sends: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			client := &keyedReplayDispatch{approvalStatusDispatch: approvalBoard(key, spec, spec, person, false), answers: map[string]dispatch.Issue{}}
			if tc.took {
				client.lose = lost
			} else {
				client.unreached = lost
			}
			write := record.PersonHandoverStatusWrite("todo", "backlog")
			write.ApprovalSeq = 3
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key, write, time.Now()))
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, log: quietLogger(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

			if err := runner.execute(ctx, row); !errors.Is(err, lost) {
				t.Fatalf("the first attempt returned %v, want the lost reply", err)
			}
			var requester, named, operation string
			if err := pool.QueryRow(ctx, `select requester, person, operation from own_write_askers where issue = $1 and reading_seq = 3`, key).
				Scan(&requester, &named, &operation); err != nil {
				t.Fatalf("premise: the approved handover's first attempt recorded no own write at 3: %v", err)
			}
			rowKey := fmt.Sprintf("legion:outbox:%d", row.ID)
			if requester != string(record.RequesterPerson) || named != person || (operation != rowKey && operation != rowKey+":3") {
				t.Fatalf("premise: the approved handover's own write names requester %q, person %q and operation %q, want the person %s and the row's key, %s, alone or with the reading 3",
					requester, named, operation, person, rowKey)
			}
			first := fmt.Sprintf("%s at %d", operation, 3)
			if tc.stored != "" {
				stored := fmt.Sprintf(tc.stored, row.ID)
				if _, err := pool.Exec(ctx, `update own_write_askers set operation = $2 where issue = $1 and reading_seq = 3`, key, stored); err != nil {
					t.Fatalf("store the own write of %s under %s: %v", key, stored, err)
				}
				if stored != operation {
					client.answers[stored] = client.answers[operation]
					delete(client.answers, operation)
				}
				operation = stored
			}
			if tc.personTodo {
				client.issue.Status, client.issue.LastSeq = "todo", 4
			}
			if tc.movedTo != "" {
				moved := map[string]any{"key": key, "status": tc.movedTo, "changed": []string{"status"}}
				client.issue.Status, client.issue.LastSeq = tc.movedTo, 5
				if tc.unlabelled {
					client.issue.HandedOver, client.issue.Labels = false, nil
					moved["labels"], moved["changed"] = []string{}, []string{"status", "labels"}
				}
				client.events = append(client.events,
					issueEvent(key, 4, "issue.updated", dispatch.Actor{Kind: "session", ID: "ses-daemon"}, map[string]any{"key": key, "status": "todo", "changed": []string{"status"}}),
					issueEvent(key, 5, "issue.updated", dispatch.Actor{Kind: "user", ID: person}, moved))
			}
			if tc.committed {
				client.committed = true
				if tc.eventLate {
					err := runner.execute(ctx, row)
					if err == nil || permanentRefusal(row, err) {
						t.Fatalf("the retry before Dispatch shows an event past the committed write's reading returned %v, want an error that keeps the row", err)
					}
					if landed := ownWriteLandings(t, pool, key); !maps.Equal(landed, map[int64]int64{3: 0}) {
						t.Fatalf("before Dispatch shows an event past the reading the own writes of %s read and landed at %v, want one unlanded at 3", key, landed)
					}
				}
				client.events = append(client.events, issueEvent(key, 4, "issue.updated", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)},
					map[string]any{"key": key, "title": key, "status": "todo", "rank": "A", "labels": []string{dispatch.LegionLabel}, "changed": []string{"status"}}))
				if tc.malformed {
					client.events = append(client.events, json.RawMessage(
						`{"id":5,"issue_key":"LEGION-208","seq":5,"type":"issue.updated","actor":{"kind":"user","id":"smoke"},"payload":"not an object"}`))
				}
			}
			if tc.unsettled {
				client.unsettled = true
				err := runner.execute(ctx, row)
				if err == nil || permanentRefusal(row, err) {
					t.Fatalf("the retry while Dispatch has not settled the key returned %v, want an error that keeps the row", err)
				}
				if landed := ownWriteLandings(t, pool, key); !maps.Equal(landed, map[int64]int64{3: 0}) {
					t.Fatalf("while Dispatch has not settled the key the own writes of %s read and landed at %v, want one unlanded at 3", key, landed)
				}
				client.unsettled = false
			}
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("retry: %v", err)
			}
			if !slices.Equal(client.statuses, tc.statuses) {
				t.Fatalf("status writes = %v, want %v", client.statuses, tc.statuses)
			}
			if landed := ownWriteLandings(t, pool, key); !maps.Equal(landed, map[int64]int64{3: tc.landed}) {
				t.Fatalf("after the retry the own writes of %s read and landed at %v, want read at 3 and landed at %d", key, landed, tc.landed)
			}
			replay := fmt.Sprintf("%s at %d", operation, 3)
			if len(client.sends) != tc.sends || client.sends[0] != first || slices.ContainsFunc(client.sends[1:], func(sent string) bool { return sent != replay }) {
				t.Fatalf("the keyed writes sent %v, want %d sends: the first attempt's write, %s, then each retry's replay under the key and reading its record names, %s",
					client.sends, tc.sends, first, replay)
			}
			var gateSees bool
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				gateSees, err = record.OwnWriteLanded(ctx, records, tx, key, "todo", 3)
				return err
			}); err != nil {
				t.Fatalf("read the landed own writes of %s: %v", key, err)
			}
			if gateSees != (tc.landed > 0) {
				t.Fatalf("the approval gate sees a landed handover of %s read at 3: %t, want %t", key, gateSees, tc.landed > 0)
			}
		})
	}
}

// An edit can move the root past the outbox's reading before its keyed write of an approved handover
// reaches Dispatch. Dispatch refuses that write as changed and keeps the refusal under the write's
// key. The retry reads the root still parked with the approval standing, and sends the write at the
// new reading under a key that names that reading, so Dispatch runs it rather than answering that
// the key was used for another request.
func TestOutboxWritesAnApprovedHandoverUnderANewKeyAfterAnEditChangedTheIssue(t *testing.T) {
	t.Parallel()
	const key, spec, person = "LEGION-208", "the-spec", "smoke"
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	client := &keyedReplayDispatch{approvalStatusDispatch: approvalBoard(key, spec, spec, person, false), answers: map[string]dispatch.Issue{}, editFirst: true}
	write := record.PersonHandoverStatusWrite("todo", "backlog")
	write.ApprovalSeq = 3
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key, write, time.Now()))
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !slices.Equal(client.statuses, []string{"todo"}) || client.issue.Status != "todo" {
		t.Fatalf("status writes = %v with Dispatch at %s, want the approved todo written past the edit", client.statuses, client.issue.Status)
	}
	if want := []string{fmt.Sprintf("legion:outbox:%d at 3", row.ID), fmt.Sprintf("legion:outbox:%d:4 at 4", row.ID)}; !slices.Equal(client.sends, want) {
		t.Fatalf("the writes sent %v, want %v: the row's key at its first reading, and a key of its own for the new reading", client.sends, want)
	}
	if landed := ownWriteLandings(t, pool, key); !maps.Equal(landed, map[int64]int64{4: 5}) {
		t.Fatalf("the own writes of %s read and landed at %v, want the refused one dropped and the second read at 4 and landed at 5", key, landed)
	}
}

// The release before this one finds a row's own-write records by the row's key alone and replays the
// key a record names. A row's keyed write at its first reading goes out under that key, so after a
// rollback that follows a lost reply, the release before finds the record and Dispatch answers its
// replay with the write it took. Only a write at a later reading, after an edit, names that reading
// in its key.
func TestOutboxSendsAKeyedWriteAtTheRowsFirstReadingUnderTheKeyTheReleaseBeforeReplays(t *testing.T) {
	t.Parallel()
	const key, spec, person = "LEGION-208", "the-spec", "smoke"
	lost := errors.New("the reply to the status write was lost")
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	client := &keyedReplayDispatch{approvalStatusDispatch: approvalBoard(key, spec, spec, person, false), answers: map[string]dispatch.Issue{}, lose: lost}
	write := record.PersonHandoverStatusWrite("todo", "backlog")
	write.ApprovalSeq = 3
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key, write, time.Now()))
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(ctx, row); !errors.Is(err, lost) {
		t.Fatalf("the first attempt returned %v, want the lost reply", err)
	}
	rowKey := fmt.Sprintf("legion:outbox:%d", row.ID)
	var found []record.OwnWriteAsker
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		earlier, err := records.OwnWriteAskersBelow(ctx, tx, key, client.issue.LastSeq)
		found = slices.DeleteFunc(earlier, func(asker record.OwnWriteAsker) bool { return asker.Operation != rowKey || asker.Status != "todo" })
		return err
	}); err != nil {
		t.Fatalf("read the own writes of %s below sequence %d: %v", key, client.issue.LastSeq, err)
	}
	if len(found) != 1 || found[0].ReadingSeq != 3 || found[0].LandedSeq != 0 {
		t.Fatalf("the release before finds the own writes %+v of %s under the row's key %s, want the one unlanded at 3", found, key, rowKey)
	}
	answer, err := client.SetStatusAtKeyed(ctx, dispatch.Issue{Key: key, LastSeq: found[0].ReadingSeq}, found[0].Status, found[0].Operation)
	if err != nil || answer.LastSeq != 4 {
		t.Fatalf("the release before's replay of %s at 3 answered %+v, %v; want Dispatch's stored answer at sequence 4", found[0].Operation, answer, err)
	}
}

// The release before this one records an unkeyed status write under the row's key alone. After an
// upgrade, a retry at the reading such a record holds is the same write: it goes out once more, and
// no fence comment calls it another write.
func TestOutboxRetakesAnUnkeyedWriteTheReleaseBeforeRecordedAtItsReading(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.PersonHandoverStatusWrite("todo", "triage"), time.Now()))
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := records.RecordOwnWriteAsker(ctx, tx, record.OwnWriteAsker{Issue: "LEGION-208", ReadingSeq: 2, Status: "todo",
			Operation: fmt.Sprintf("legion:outbox:%d", row.ID)})
		return err
	}); err != nil {
		t.Fatalf("record the release before's own write of LEGION-208 at 2: %v", err)
	}
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "triage", Labels: []string{"legion"}, HandedOver: true, LastSeq: 2}}
	runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(client.messages) != 0 {
		t.Fatalf("the retry posted %q, want no fence: the release before's record at its reading is the same write", client.messages)
	}
	if !slices.Equal(client.statuses, []string{"todo"}) {
		t.Fatalf("status writes = %v, want one todo", client.statuses)
	}
}

// When Dispatch committed a person's keyed handover write and lost its answer, the retry settles the
// write at the first issue event past its reading, and it reads no event after that one: an issue
// event after it whose payload or whose envelope does not decode, or a page after it that Dispatch
// cannot answer, fails no recovery of the write's own sequence.
func TestOutboxSettlesACommittedHandoverAtTheFirstIssueEventPastItsReading(t *testing.T) {
	t.Parallel()
	const issueKey = "LEGION-208"
	const operation = "legion:outbox:1:3"
	written := issueEvent(issueKey, 4, "issue.updated", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(issueKey)},
		map[string]any{"key": issueKey, "status": "todo", "changed": []string{"status"}})
	asker := record.OwnWriteAsker{Issue: issueKey, ReadingSeq: 3, Status: "todo", Operation: operation}

	comments := make([]json.RawMessage, 0, 199)
	for seq := int64(5); seq <= 203; seq++ {
		comments = append(comments, issueEvent(issueKey, seq, "comment.created", dispatch.Actor{Kind: "user", ID: "smoke"}, map[string]any{}))
	}
	for _, tc := range []struct {
		name  string
		after []json.RawMessage
	}{
		{name: "an issue event after the write's own whose payload does not decode",
			after: []json.RawMessage{json.RawMessage(`{"id":1005,"issue_key":"LEGION-208","seq":5,"type":"issue.updated","notify":true,"payload":"not an object"}`)}},
		{name: "an event after the write's own whose envelope does not decode",
			after: []json.RawMessage{json.RawMessage(`{"id":1005,"issue_key":"LEGION-208","seq":5,"type":17,"payload":{}}`)}},
		{name: "a page after the write's own that Dispatch cannot answer", after: comments},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var asked []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/issues/"+issueKey:
					var request struct {
						Reading int64  `json:"expected_sequence"`
						Status  string `json:"status"`
					}
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Reading != 3 || request.Status != "todo" ||
						r.Header.Get(dispatch.IdempotencyKeyHeader) != operation {
						t.Errorf("keyed retry = %+v, key %q, error %v", request, r.Header.Get(dispatch.IdempotencyKeyHeader), err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					w.Header().Set(dispatch.IdempotencyKeyHeader, operation)
					w.WriteHeader(http.StatusConflict)
					_, _ = io.WriteString(w, `{"code":"KEY_COMMITTED","error":"the keyed write landed"}`)
				case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/"+issueKey+"/events":
					mu.Lock()
					asked = append(asked, r.URL.RawQuery)
					mu.Unlock()
					switch r.URL.Query().Get("after") {
					case "3":
						items := slices.Concat([]json.RawMessage{written}, tc.after)
						if err := json.NewEncoder(w).Encode(dispatchtest.Page(r.URL.Query(), items)); err != nil {
							t.Errorf("write the event page: %v", err)
						}
					case "203":
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = io.WriteString(w, `{"error":"the later page is unavailable"}`)
					default:
						t.Errorf("unexpected event cursor %s", r.URL.RawQuery)
						w.WriteHeader(http.StatusBadRequest)
					}
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			runner := &outbox{dispatchProject: "LEGION", dispatch: dispatch.New(server.URL, dispatchtest.Contract, nil), log: quietLogger()}
			seq, err := runner.recoverKeyedWrite(t.Context(), record.OutboxRow{ID: 1}, asker)
			if err != nil || seq != 4 {
				t.Fatalf("the committed handover recovered sequence %d, error %v, want sequence 4: the daemon's own todo, the first issue event past the reading 3", seq, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if want := []string{"after=3&limit=200"}; !slices.Equal(asked, want) {
				t.Fatalf("the recovery asked Dispatch for the events %q, want only %q: the page that holds the first issue event past the reading", asked, want)
			}
		})
	}
}

type keyedReplayDispatch struct {
	*approvalStatusDispatch
	answers   map[string]dispatch.Issue
	refused   map[string]int64
	sends     []string
	lose      error
	unreached error
	unsettled bool
	committed bool
	editFirst bool
}

func (d *keyedReplayDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, key string) (dispatch.Issue, error) {
	d.sends = append(d.sends, fmt.Sprintf("%s at %d", key, issue.LastSeq))
	if answer, took := d.answers[key]; took {
		if d.unsettled {
			return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: dispatch.IdempotencyKeyInFlight, Message: "the key's first request runs", Echoed: true}
		}
		if d.committed {
			return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: dispatch.IdempotencyKeyCommitted, Message: "the key's write landed, and its answer is lost", Echoed: true}
		}
		return answer, nil
	}
	if expected, refused := d.refused[key]; refused {
		if expected != issue.LastSeq {
			return dispatch.Issue{}, &dispatch.Error{Status: http.StatusUnprocessableEntity, Code: dispatch.IdempotencyKeyReused, Message: "the key was used for another request", Echoed: true}
		}
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "issue changed", Echoed: true, Replayed: true}
	}
	if err := d.unreached; err != nil {
		d.unreached = nil
		return dispatch.Issue{}, err
	}
	if d.editFirst {
		d.editFirst = false
		d.issue.LastSeq++
		d.events = append(d.events, issueEvent(d.issue.Key, d.issue.LastSeq, "issue.updated", dispatch.Actor{Kind: "user", ID: "an-editor"},
			map[string]any{"key": d.issue.Key, "title": "an edited title", "status": d.issue.Status, "changed": []string{"title"}}))
	}
	if issue.LastSeq != d.issue.LastSeq {
		if d.refused == nil {
			d.refused = map[string]int64{}
		}
		d.refused[key] = issue.LastSeq
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "issue changed", Echoed: true}
	}
	answer, err := d.approvalStatusDispatch.SetStatusAtKeyed(ctx, issue, status, key)
	if err != nil {
		return answer, err
	}
	d.answers[key] = answer
	if err := d.lose; err != nil {
		d.lose = nil
		return dispatch.Issue{}, err
	}
	return answer, nil
}

type landingRefusedStore struct {
	record.Store
	refusals int
}

func (s *landingRefusedStore) LandOwnWriteAsker(ctx context.Context, tx pgx.Tx, asker record.OwnWriteAsker, landedSeq int64) error {
	if s.refusals > 0 {
		s.refusals--
		return errors.New("the database refused the landing")
	}
	return s.Store.LandOwnWriteAsker(ctx, tx, asker, landedSeq)
}

func ownWriteLandings(t *testing.T, pool *store.Pool, issue string) map[int64]int64 {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select reading_seq, landed_seq from own_write_askers where issue = $1`, issue)
	if err != nil {
		t.Fatalf("read the own writes of %s: %v", issue, err)
	}
	landed := map[int64]int64{}
	var reading, at int64
	if _, err := pgx.ForEachRow(rows, []any{&reading, &at}, func() error { landed[reading] = at; return nil }); err != nil {
		t.Fatalf("read the own writes of %s: %v", issue, err)
	}
	return landed
}

func outboxRowPending(t *testing.T, pool *store.Pool, id int64) bool {
	t.Helper()
	var pending bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from outbox where id = $1)`, id).Scan(&pending); err != nil {
		t.Fatalf("read outbox row %d: %v", id, err)
	}
	return pending
}

func TestOutboxFinishesMessageAlreadyPostedBeforeCrash(t *testing.T) {
	t.Parallel()
	row, err := record.NewOutboxRow("LEGION-208", record.MessagePost{Body: "Pull request checks are blocked."}, time.Now())
	if err != nil {
		t.Fatalf("new outbox row: %v", err)
	}
	row.ID = 44
	client := &outboxDispatch{bodies: []string{"Pull request checks are blocked.\n\n<!-- legion-outbox:44 -->"}}
	runner := &outbox{log: quietLogger(), dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(client.messages) != 0 {
		t.Fatalf("posts = %#v, want marker to suppress duplicate", client.messages)
	}
}

type outboxDispatch struct {
	noArtifacts
	issue          dispatch.Issue
	statuses       []string
	handOvers      []string
	handOverHook   func() error
	bodies         []string
	messages       []string
	getErr         error
	statusErr      error
	statusApplied  bool
	messageReadErr error
	postErr        error
	approval       dispatch.Approval
	approvalErr    error
	gatedSteps     [][]string
	gatedStepsOf   []string
	gatedStepsErr  error
	recordErr      error
	t              testing.TB
	events         []json.RawMessage
	eventsErr      error
	issueRead      func()
	// issueRow and statusWritten, where a test sets them, send this fake's issue reads and status
	// writes to that test's own Dispatch (the child-architect rig's board). Nil keeps the fake's own.
	issueRow      func(ctx context.Context, key string) (dispatch.Issue, error)
	statusWritten func(issue dispatch.Issue, status string) (dispatch.Issue, error)
}

func (d *outboxDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *outboxDispatch) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *outboxDispatch) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if d.issueRead != nil {
		d.issueRead()
	}
	if d.issueRow != nil && d.getErr == nil {
		return d.issueRow(ctx, key)
	}
	return d.issue, d.getErr
}

func (d *outboxDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}

func (d *outboxDispatch) SetStatusAt(_ context.Context, issue dispatch.Issue, status string) (dispatch.Issue, error) {
	d.statuses = append(d.statuses, status)
	if d.statusApplied {
		d.issue.Status = status
		d.issue.LastSeq++
	}
	if d.statusWritten != nil && d.statusErr == nil {
		return d.statusWritten(issue, status)
	}
	return dispatch.Issue{}, d.statusErr
}

func (d *outboxDispatch) HandOver(_ context.Context, issue dispatch.Issue, status string) error {
	d.handOvers = append(d.handOvers, fmt.Sprintf("%s %s %v", issue.Key, status, issue.Labels))
	if d.handOverHook != nil {
		return d.handOverHook()
	}
	return d.statusErr
}
func (d *outboxDispatch) ReleaseClaim(context.Context, string) error { return nil }
func (d *outboxDispatch) PostComment(_ context.Context, _ string, body, _ string) error {
	d.messages = append(d.messages, body)
	return d.postErr
}
func (d *outboxDispatch) NoticeBodiesSince(context.Context, string, time.Time) ([]dispatch.NoticeBody, error) {
	posts := make([]dispatch.NoticeBody, 0, len(d.bodies))
	for _, body := range d.bodies {
		posts = append(posts, dispatch.NoticeBody{Event: "comment.created", Body: body, ByWriter: true})
	}
	return posts, d.messageReadErr
}
func (d *outboxDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return d.events, d.eventsErr
}
func (d *outboxDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "outboxDispatch", key, id)
}
func (d *outboxDispatch) ProjectEvent(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "outboxDispatch", project, id)
}
func (d *outboxDispatch) Approval(context.Context, string) (dispatch.Approval, error) {
	return d.approval, d.approvalErr
}
func (d *outboxDispatch) WebhookAppInstalled(context.Context, string) (bool, error) { return true, nil }
func (d *outboxDispatch) ArtifactChanges(context.Context, string, int, int) (dispatch.ArtifactChanges, error) {
	return dispatch.ArtifactChanges{}, nil
}
func (d *outboxDispatch) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}
func (d *outboxDispatch) PutGatedSteps(_ context.Context, project string, steps []string) error {
	d.gatedStepsOf = append(d.gatedStepsOf, project)
	d.gatedSteps = append(d.gatedSteps, append(make([]string, 0, len(steps)), steps...))
	return d.gatedStepsErr
}
func (d *outboxDispatch) PutStep(context.Context, string, string, report.StepWrite) error {
	return d.recordErr
}
func (d *outboxDispatch) PutStepRating(context.Context, string, string, report.StepRatingWrite) error {
	return d.recordErr
}
func (d *outboxDispatch) PutStepExperiment(context.Context, string, string, report.StepExperimentWrite) error {
	return d.recordErr
}
func (d *outboxDispatch) PutPlan(context.Context, string, string, report.PlanWrite) error {
	return d.recordErr
}
func (d *outboxDispatch) PutDesignGates(context.Context, string, []dispatch.DesignGateDocument, *bool) error {
	return nil
}

type noArtifacts struct{}

func (noArtifacts) DeliveryRank(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	return dispatch.DeliveryRankAnswer{Decision: fixtureRank(project, returned, starting, holding, waiting, nil)}, nil
}

var errNoOutageRoute = errors.New("this fake Dispatch serves no outage route")

func (noArtifacts) OutageJoin(context.Context, dispatch.OutageJoin) (string, error) {
	return "", errNoOutageRoute
}
func (noArtifacts) OutageEnd(context.Context, string, int64, int64) error { return errNoOutageRoute }

func (noArtifacts) Artifacts(context.Context, string) ([]dispatch.Artifact, error) {
	return nil, nil
}
func (noArtifacts) Reviews(context.Context, string) ([]dispatch.Review, error) { return nil, nil }
func (noArtifacts) UploadArtifact(_ context.Context, _, name, _ string) (string, error) {
	return name, nil
}
func (noArtifacts) PlanDocument(context.Context, string, int) (dispatch.DocumentVersion, error) {
	return dispatch.DocumentVersion{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "artifact not found"}
}
func (noArtifacts) VersionBlocks(context.Context, string, int) ([]dispatch.DocumentBlock, error) {
	return nil, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "artifact not found"}
}
func (noArtifacts) Ask(context.Context, string) (dispatch.Ask, error) {
	return dispatch.Ask{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "ask not found"}
}
func (noArtifacts) PutRoleHolders(context.Context, string, []dispatch.RoleHolder) error { return nil }
func (noArtifacts) ParkedLabelled(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (noArtifacts) EventsPage(_ context.Context, _ string, after int64) (dispatch.EventPage, error) {
	return dispatch.EventPage{Last: after}, nil
}
func (noArtifacts) PutStep(context.Context, string, string, report.StepWrite) error { return nil }
func (noArtifacts) PutStepRating(context.Context, string, string, report.StepRatingWrite) error {
	return nil
}
func (noArtifacts) PutStepExperiment(context.Context, string, string, report.StepExperimentWrite) error {
	return nil
}
func (noArtifacts) PutPlan(context.Context, string, string, report.PlanWrite) error { return nil }
func (noArtifacts) PutStepCommits(context.Context, string, string, report.StepCommitsWrite) error {
	return nil
}
func (noArtifacts) PutAttestation(context.Context, string, dispatch.AttestationKey, report.AttestationWrite) error {
	return nil
}

func TestOutboxStatusWriteCallsDispatchOnlyForItsObservedStatus(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""), time.Now()))
	client := &outboxDispatch{issue: dispatch.Issue{Key: row.Issue, Status: "todo"}}

	if err := (&outbox{pool: pool, records: records, dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err != nil {
		t.Fatalf("execute status write: %v", err)
	}
	if got := client.statuses; len(got) != 1 || got[0] != "in_progress" {
		t.Fatalf("status writes = %v, want one in_progress write", got)
	}

	client.getErr = errors.New("Dispatch unavailable")
	if err := (&outbox{pool: pool, records: records, dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "Dispatch unavailable") {
		t.Fatalf("status write failure = %v, want Dispatch read failure", err)
	}
}

func TestAHandOverWritesTheStatusAndTheLabelTogether(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-207", "LEGION-208"
	until := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	parent := root
	lingering := record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 3, Status: "done", LingerUntil: &until}
	reopened := lingering
	reopened.Generation, reopened.LingerUntil, reopened.Phase, reopened.Status = 4, nil, phase.Admitted, "in_progress"
	member := record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	orphaned := member
	orphaned.Tree = child
	row := mustOutboxRow(t, child, record.HandOverStatusWrite("todo", "in_progress", root, 3), time.Now())
	for _, tc := range []struct {
		name                string
		root, child         record.Issue
		shown               dispatch.Issue
		statuses, handOvers []string
		cancelled           bool
	}{
		{name: "unlabelled, mid-run", root: lingering, child: member, shown: dispatch.Issue{Key: child, Status: "in_progress", Labels: []string{"repo:x"}},
			handOvers: []string{"LEGION-208 todo [repo:x]"}},
		{name: "unlabelled, already todo", root: lingering, child: member, shown: dispatch.Issue{Key: child, Status: "todo"},
			handOvers: []string{"LEGION-208 todo []"}},
		{name: "labelled, mid-run", root: lingering, child: member, shown: dispatch.Issue{Key: child, Status: "in_progress", Labels: []string{"Legion"}, HandedOver: true},
			handOvers: []string{"LEGION-208 todo [Legion]"}},
		{name: "labelled, already todo", root: lingering, child: member, shown: dispatch.Issue{Key: child, Status: "todo", Labels: []string{"legion"}, HandedOver: true}},
		{name: "moved by a person", root: lingering, child: member, shown: dispatch.Issue{Key: child, Status: "backlog"}},
		{name: "root reopened since", root: reopened, child: member, shown: dispatch.Issue{Key: child, Status: "in_progress"}, cancelled: true},
		{name: "root reopened since, its fence uncancelled (defence)", root: reopened, child: member,
			shown: dispatch.Issue{Key: child, Status: "in_progress"}},
		{name: "child no longer the tree's", root: lingering, child: orphaned, shown: dispatch.Issue{Key: child, Status: "in_progress"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := seedIssueAt(ctx, tx, records, tc.root, tc.root.Phase); err != nil {
					return err
				}
				if _, err := seedIssueAt(ctx, tx, records, tc.child, tc.child.Phase); err != nil {
					return err
				}
				if err := records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 3}); err != nil || !tc.cancelled {
					return err
				}
				return records.CancelTreeHandovers(context.Background(), tx, root, 3)
			}); err != nil {
				t.Fatalf("seed the tree: %v", err)
			}
			client := &outboxDispatch{issue: tc.shown}
			if err := (&outbox{pool: pool, records: records, dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), leasedOutboxRow(t, pool, records, row)); err != nil {
				t.Fatalf("execute the hand-over: %v", err)
			}
			if !slices.Equal(client.statuses, tc.statuses) || !slices.Equal(client.handOvers, tc.handOvers) {
				t.Fatalf("status writes %v and hand-overs %v, want %v and %v", client.statuses, client.handOvers, tc.statuses, tc.handOvers)
			}
		})
	}
}

func TestAReopenBetweenTheHandOverCheckAndItsPatchKeepsTheChild(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-207", "LEGION-208"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	until := time.Now().Add(-time.Hour)
	parent := root
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		seed := func(issue record.Issue) error {
			_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
			return err
		}
		for _, put := range []error{
			seed(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
			seed(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1}),
			records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
		} {
			if put != nil {
				return put
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed hand-over: %v", err)
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	confirmOutboxNeverMerged(t, pool, root)
	reopen := func() error {
		_, err := intake.ApplyFact(context.Background(), pool, "dispatch", "root-reopened", intake.DispatchIssue{
			Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: root, Rank: "A", HandedOver: true,
		}, engine, admission)
		return err
	}
	client := &outboxDispatch{issue: dispatch.Issue{Key: child, Status: "in_progress"}, handOverHook: reopen}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, child, record.HandOverStatusWrite("todo", "in_progress", root, 1), time.Now()))
	if err := (&outbox{pool: pool, records: records, dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err != nil {
		t.Fatalf("write the hand-over: %v", err)
	}
	if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", "late-handover", intake.DispatchIssue{
		Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true,
	}, engine, admission); err != nil {
		t.Fatalf("consume the late hand-over: %v", err)
	}
	var got *record.Issue
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		got, err = records.Issue(context.Background(), tx, child)
		return err
	}); err != nil {
		t.Fatalf("read child: %v", err)
	}
	if got.Tree != root || got.Phase != phase.Planning || got.Generation != 1 || got.Status != "in_progress" {
		t.Fatalf("child after reopen race = %#v, want its live root's planning run", got)
	}
}

// TestAnAlreadyTodoAndLabelledChildsHandoverWaitsForItsLogToProveTheMove: Dispatch already shows the
// handed-over child at todo and labelled, so the hand-over writes nothing and no event of its own
// comes. The record proves no move back to todo, so the hand-over opens no generation; it asks the
// issue reconcile to read the child's Dispatch event log, which proves the move it re-admits on.
func TestAnAlreadyTodoAndLabelledChildsHandoverWaitsForItsLogToProveTheMove(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-207", "LEGION-208"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	until := time.Now().Add(-time.Hour)
	parent := root
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		seed := func(issue record.Issue) error {
			_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
			return err
		}
		for _, put := range []error{
			seed(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
			seed(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "B"}),
			records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
		} {
			if put != nil {
				return put
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed hand-over: %v", err)
	}
	var reread []string
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		RereadIssue: func(key string) { reread = append(reread, key) }}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	client := &outboxDispatch{issue: dispatch.Issue{Key: child, Status: "todo", HandedOver: true, Labels: []string{"legion"}}}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, child, record.HandOverStatusWrite("todo", "in_progress", root, 1), time.Now()))
	if err := (&outbox{pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine, admission}, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err != nil {
		t.Fatalf("consume already-todo hand-over: %v", err)
	}
	drainFixtureRank(t, pool, admission, client, engine, admission)
	var got *record.Issue
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		got, err = records.Issue(context.Background(), tx, child)
		return err
	}); err != nil {
		t.Fatalf("read child: %v", err)
	}
	if got.Tree != root || got.Generation != 1 || got.ReadmittedSeq != 0 || !slices.Equal(reread, []string{child}) {
		t.Fatalf("already-todo hand-over child = tree %s, generation %d, re-admitted at %d, re-reads asked %v; "+
			"want it at generation 1 in its old tree until its log proves the move, and one re-read of %s", got.Tree, got.Generation, got.ReadmittedSeq, reread, child)
	}
}

// TestAHandOverWriteReadmitsOnItsOwnEvent: the hand-over's write moves the child to todo, but the
// outbox read the child before that write, so nothing it read proves the move: the child opens no
// generation until the write's own event, which proves the move at its sequence, re-admits it there.
func TestAHandOverWriteReadmitsOnItsOwnEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		shown               dispatch.Issue
		handOvers, statuses int
	}{
		{name: "unlabelled: the hand-over PATCH", shown: dispatch.Issue{Key: "LEGION-208", Status: "in_progress", LastSeq: 4}, handOvers: 1},
		{name: "already labelled: the hand-over's status write", shown: dispatch.Issue{Key: "LEGION-208", Status: "in_progress", Labels: []string{"legion"}, HandedOver: true, LastSeq: 4}, handOvers: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const root, child = "LEGION-207", "LEGION-208"
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			until := time.Now().Add(-time.Hour)
			parent := root
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				seed := func(issue record.Issue) error {
					_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
					return err
				}
				for _, put := range []error{
					seed(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
					seed(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "B"}),
					records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
				} {
					if put != nil {
						return put
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("seed hand-over: %v", err)
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 1, "LEGION", quietLogger())
			client := &outboxDispatch{issue: tc.shown}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, child, record.HandOverStatusWrite("todo", "in_progress", root, 1), time.Now()))
			if err := (&outbox{pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine, admission}, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err != nil {
				t.Fatalf("write the hand-over: %v", err)
			}
			drainFixtureRank(t, pool, admission, client, engine, admission)
			if len(client.handOvers) != tc.handOvers || len(client.statuses) != tc.statuses {
				t.Fatalf("hand-over PATCHes %v and status writes %v, want %d and %d", client.handOvers, client.statuses, tc.handOvers, tc.statuses)
			}
			read := func() *record.Issue {
				t.Helper()
				var got *record.Issue
				if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					got, err = records.Issue(context.Background(), tx, child)
					return err
				}); err != nil {
					t.Fatalf("read child: %v", err)
				}
				return got
			}
			if got := read(); got.Tree != root || got.Generation != 1 || got.ReadmittedSeq != 0 {
				t.Fatalf("child after its hand-over write = tree %s, generation %d, re-admitted at %d; want generation 1 until its event proves the move",
					got.Tree, got.Generation, got.ReadmittedSeq)
			}
			if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", "handover-event", intake.DispatchIssue{
				Key: child, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true,
				StatusChanged: true, StatusMoveSeq: 5,
			}, engine, admission); err != nil {
				t.Fatalf("apply the hand-over's event: %v", err)
			}
			drainFixtureRank(t, pool, admission, client, engine, admission)
			if got := read(); got.Tree != child || got.Generation != 2 || got.Phase != phase.Planning || got.Status != "in_progress" || got.ReadmittedSeq != 5 {
				t.Fatalf("child after the hand-over's event = %#v, want its own carried planning root re-admitted at the event's move at 5", got)
			}
		})
	}
}

func TestAPersonMoveBetweenTheHandOverReadAndPatchStands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		labels []string
	}{
		{name: "unlabelled: the hand-over PATCH"},
		{name: "already labelled: the hand-over's status write", labels: []string{"legion"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const root, child = "LEGION-207", "LEGION-208"
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			now := time.Now()
			until := now
			parent := root
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				seed := func(issue record.Issue) error {
					_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
					return err
				}
				for _, put := range []error{
					seed(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
					seed(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "B"}),
					records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
				} {
					if put != nil {
						return put
					}
				}
				row, err := record.NewOutboxRow(child, record.HandOverStatusWrite("todo", "testing", root, 1), now)
				if err != nil {
					return err
				}
				return records.Enqueue(context.Background(), tx, row)
			}); err != nil {
				t.Fatalf("seed hand-over: %v", err)
			}
			client := &outboxDispatch{issue: dispatch.Issue{Key: child, Status: "testing", Labels: tc.labels, HandedOver: tc.labels != nil, LastSeq: 7}}
			client.handOverHook = func() error {
				client.issue.Status, client.issue.LastSeq = "backlog", 8
				return &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "issue changed"}
			}
			runner := &outbox{pool: pool, records: records, dispatchProject: "LEGION", dispatch: client, now: func() time.Time { return now }, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("the sequence conflict is retried, not a tick failure: %v", err)
			}
			if rows := outboxRows(t, pool); rows != 1 {
				t.Fatalf("rows after the sequence conflict = %d, want the hand-over retained", rows)
			}
			client.handOverHook = nil
			runner.now = func() time.Time { return now.Add(time.Minute) }
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("observe the person's move: %v", err)
			}
			if rows := outboxRows(t, pool); rows != 0 {
				t.Fatalf("rows after the person's move = %d, want the hand-over finished", rows)
			}
			if len(client.handOvers) != 1 || len(client.statuses) != 0 {
				t.Fatalf("hand-over writes %v and unconditional status writes %v, want the one conditional attempt alone", client.handOvers, client.statuses)
			}
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				handover, err := records.Handover(context.Background(), tx, child)
				if err != nil || handover != nil {
					t.Fatalf("hand-over fence after the person move = %#v, %v, want none", handover, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAStaleHandOverRowLeavesANewerLingersFence(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-207", "LEGION-208"
	for _, tc := range []struct {
		name      string
		shown     dispatch.Issue
		cancelled bool
	}{
		{name: "a person moved the child", shown: dispatch.Issue{Key: child, Status: "backlog"}},
		{name: "the newer fence is cancelled", shown: dispatch.Issue{Key: child, Status: "in_progress"}, cancelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			until := time.Now().Add(-time.Hour)
			parent := root
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				seed := func(issue record.Issue) error {
					_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
					return err
				}
				for _, put := range []error{
					seed(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 2, Status: "done", LingerUntil: &until}),
					seed(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "B"}),
					records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 2}),
					func() error {
						if !tc.cancelled {
							return nil
						}
						if err := seed(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Admitted, Generation: 3, Status: "todo", DispatchStatus: "todo", HandedOver: true}); err != nil {
							return err
						}
						return records.CancelTreeHandovers(context.Background(), tx, root, 2)
					}(),
				} {
					if put != nil {
						return put
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("seed the newer linger's fence: %v", err)
			}
			client := &outboxDispatch{issue: tc.shown}
			stale := leasedOutboxRow(t, pool, records, mustOutboxRow(t, child, record.HandOverStatusWrite("todo", "in_progress", root, 1), time.Now()))
			if err := (&outbox{pool: pool, records: records, dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), stale); err != nil {
				t.Fatalf("execute the stale hand-over row: %v", err)
			}
			if len(client.handOvers) != 0 || len(client.statuses) != 0 {
				t.Fatalf("stale row wrote hand-overs %v and statuses %v, want none", client.handOvers, client.statuses)
			}
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				fence, err := records.Handover(context.Background(), tx, child)
				if err != nil || fence == nil || fence.Generation != 2 || fence.Cancelled != tc.cancelled {
					t.Fatalf("newer linger's fence after the stale row = %#v, %v; want it left at generation 2 (cancelled %t)", fence, err, tc.cancelled)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAPermanentlyRefusedHandOverDropsItsFence(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-207", "LEGION-208"
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	until := time.Now().Add(-time.Hour)
	parent := root
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		seed := func(issue record.Issue) error {
			_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
			return err
		}
		for _, put := range []error{
			seed(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: root, Phase: phase.Done, Generation: 3, Status: "done", LingerUntil: &until}),
			seed(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION", Title: child, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "B"}),
			records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 3}),
		} {
			if put != nil {
				return put
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the hand-over: %v", err)
	}
	if home, err := st.IssueSandboxHome(ctx, "legion", child); err != nil || home != child {
		t.Fatalf("the child's Sandbox home while its hand-over is pending = %q, %v; want %s", home, err, child)
	}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, child, record.HandOverStatusWrite("todo", "in_progress", root, 3), time.Now()))
	client := &outboxDispatch{issue: dispatch.Issue{Key: child, Status: "in_progress"}, handOverHook: func() error {
		return &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "issue not found"}
	}}
	runner := &outbox{pool: pool, records: records, dispatchProject: "LEGION", dispatch: client, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(client.handOvers) != 1 || outboxRows(t, pool) != 0 {
		t.Fatalf("hand-over writes %v, %d rows left; want the one refused write and its row finished", client.handOvers, outboxRows(t, pool))
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		fence, err := records.Handover(ctx, tx, child)
		if err != nil || fence != nil {
			t.Fatalf("the fence after its refused hand-over = %#v, %v; want none", fence, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if home, err := st.IssueSandboxHome(ctx, "legion", child); err != nil || home == child {
		t.Fatalf("the child's Sandbox home after its refused hand-over = %q, %v; want it no longer its own tree", home, err)
	}
}

func TestADoneWriteWithAReasonPostsItFirstAndOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("done", "in_progress", "Closed by its architect before its first phase: no change"), time.Now()))
	client := &outboxDispatch{issue: dispatch.Issue{Key: row.Issue, Status: "in_progress"}, postErr: errors.New("Dispatch refused the message")}
	runner := &outbox{pool: pool, records: records, dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "refused the message") {
		t.Fatalf("first attempt = %v, want the message's failure", err)
	}
	if len(client.statuses) != 0 {
		t.Fatalf("status writes %v after the message failed, want none", client.statuses)
	}

	client.postErr, client.statusErr = nil, errors.New("Dispatch refused the status")
	if err := runner.execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "refused the status") {
		t.Fatalf("second attempt = %v, want the status write's failure", err)
	}
	posted := fmt.Sprintf("Closed by its architect before its first phase: no change\n\n<!-- legion-outbox:%d -->", row.ID)
	if len(client.messages) != 2 || client.messages[1] != posted {
		t.Fatalf("messages %q, want the reason under the row's marker", client.messages)
	}

	client.bodies, client.statusErr = []string{posted}, nil
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("third attempt: %v", err)
	}
	if len(client.messages) != 2 || fmt.Sprint(client.statuses) != "[done done]" {
		t.Fatalf("messages %q, statuses %v; want no second post and the done write retried", client.messages, client.statuses)
	}
}

func TestAWorkflowMoveWithAReasonPostsItBeforeItMovesTheIssue(t *testing.T) {
	t.Parallel()
	reason := "Legion moved this issue from testing back to implementing at the tester's request: the fix does not cover the empty list."
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "testing", reason), time.Now()))
	client := &outboxDispatch{issue: dispatch.Issue{Key: row.Issue, Status: "testing"}, postErr: errors.New("Dispatch refused the message")}
	runner := &outbox{pool: pool, records: records, dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "refused the message") {
		t.Fatalf("first attempt = %v, want the message's failure", err)
	}
	if len(client.statuses) != 0 {
		t.Fatalf("status writes %v after the reason failed to post, want none: the reason goes on the issue first", client.statuses)
	}

	client.postErr = nil
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("second attempt: %v", err)
	}
	if want := fmt.Sprintf("%s\n\n<!-- legion-outbox:%d -->", reason, row.ID); len(client.messages) != 2 || client.messages[1] != want {
		t.Fatalf("messages %q, want the reason posted again under the row's marker", client.messages)
	}
	if fmt.Sprint(client.statuses) != "[in_progress]" {
		t.Fatalf("statuses %v, want the one move to in_progress once its reason is on the issue", client.statuses)
	}
}

func TestOutboxMessagePostsItsMarkerAndReturnsReadFailure(t *testing.T) {
	t.Parallel()
	row := mustOutboxRow(t, "LEGION-208", record.MessagePost{Body: "Dispatch message."}, time.Now())
	row.ID = 55
	client := &outboxDispatch{}

	if err := (&outbox{dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err != nil {
		t.Fatalf("execute message post: %v", err)
	}
	if got := client.messages; len(got) != 1 || got[0] != "Dispatch message.\n\n<!-- legion-outbox:55 -->" {
		t.Fatalf("messages = %#v, want marker-appended post", got)
	}

	client.messageReadErr = errors.New("event history unavailable")
	if err := (&outbox{dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "event history unavailable") {
		t.Fatalf("message read failure = %v, want event history failure", err)
	}
}

type artifactDispatch struct {
	*outboxDispatch
	slugs     []string
	slugsErr  error
	uploads   []record.MessageArtifact
	uploadErr error
	filedAs   string
}

func (d *artifactDispatch) Artifacts(context.Context, string) ([]dispatch.Artifact, error) {
	if d.slugsErr != nil {
		return nil, d.slugsErr
	}
	artifacts := make([]dispatch.Artifact, len(d.slugs))
	for i, slug := range d.slugs {
		artifacts[i] = dispatch.Artifact{Slug: slug}
	}
	return artifacts, nil
}
func (d *artifactDispatch) UploadArtifact(_ context.Context, _, name, content string) (string, error) {
	d.uploads = append(d.uploads, record.MessageArtifact{Name: name, Content: content})
	if d.uploadErr != nil {
		return "", d.uploadErr
	}
	slug := cmp.Or(d.filedAs, name)
	d.slugs = append(d.slugs, slug)
	return slug, nil
}

func rescueListRow(t *testing.T) (record.OutboxRow, record.MessageArtifact) {
	t.Helper()
	document := record.MessageArtifact{Name: "rescue-pod-9d3f0c7a", Content: "```\nbranch: legion/LEGION-208-rescue\n```\n"}
	row := mustOutboxRow(t, "LEGION-208", record.MessagePost{Body: "The full list is in this document: dispatch://LEGION-208/artifact/rescue-pod-9d3f0c7a", Artifact: &document}, time.Now())
	row.ID = 61
	return row, document
}

func TestAMessagePutsItsDocumentOnTheIssueOnceBeforeItPosts(t *testing.T) {
	t.Parallel()
	row, document := rescueListRow(t)
	posted := "The full list is in this document: dispatch://LEGION-208/artifact/rescue-pod-9d3f0c7a\n\n<!-- legion-outbox:61 -->"

	client := &artifactDispatch{outboxDispatch: &outboxDispatch{postErr: &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}}}
	runner := &outbox{dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	if err := runner.execute(context.Background(), row); err == nil || permanentRefusal(row, err) {
		t.Fatalf("a post Dispatch failed = %v, want a failure the row runs again on", err)
	}
	if !reflect.DeepEqual(client.uploads, []record.MessageArtifact{document}) {
		t.Fatalf("uploads = %+v, want the row's document once, before the post", client.uploads)
	}
	client.postErr = nil
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("the row's second run: %v", err)
	}
	if len(client.uploads) != 1 {
		t.Fatalf("uploads = %d after the row ran again, want the one upload: a second would write the document a second version", len(client.uploads))
	}
	if want := []string{posted, posted}; !slices.Equal(client.messages, want) {
		t.Fatalf("posts = %q, want the failed post and the one that went through, each the body and its marker alone", client.messages)
	}

	there := &artifactDispatch{outboxDispatch: &outboxDispatch{}, slugs: []string{"plan-md", document.Name}}
	if err := (&outbox{dispatch: there, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err != nil {
		t.Fatalf("a row whose document is already there: %v", err)
	}
	if len(there.uploads) != 0 || !slices.Equal(there.messages, []string{posted}) {
		t.Fatalf("uploads %+v and posts %q, want no upload and the one post", there.uploads, there.messages)
	}
}

func TestAMessageWhoseDocumentDispatchRefusesStillPostsAndSaysSo(t *testing.T) {
	t.Parallel()
	const line = "outbox Dispatch comment's document refused by Dispatch; the comment is posted and says so"
	row, _ := rescueListRow(t)
	for _, tc := range []struct {
		name     string
		client   *artifactDispatch
		uploaded int
	}{
		{name: "the upload refused", uploaded: 1, client: &artifactDispatch{outboxDispatch: &outboxDispatch{},
			uploadErr: &dispatch.Error{Status: http.StatusRequestEntityTooLarge, Code: "CAP_EXCEEDED", Message: "a markdown document is at most 1 MiB"}}},
		{name: "the read of the issue's documents refused", client: &artifactDispatch{outboxDispatch: &outboxDispatch{},
			slugsErr: &dispatch.Error{Status: http.StatusRequestEntityTooLarge, Code: "CAP_EXCEEDED", Message: "a markdown document is at most 1 MiB"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			runner := &outbox{dispatch: tc.client, log: slog.New(slog.NewJSONHandler(&logs, nil)), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("execute: %v, want the message posted", err)
			}
			want := "The full list is in this document: dispatch://LEGION-208/artifact/rescue-pod-9d3f0c7a\n\n" +
				"Dispatch refused the full list that this comment links, with status 413 and code CAP_EXCEEDED.\n\n<!-- legion-outbox:61 -->"
			if !slices.Equal(tc.client.messages, []string{want}) || len(tc.client.uploads) != tc.uploaded {
				t.Fatalf("posts %q after %d uploads, want one post that says Dispatch refused the list, after %d", tc.client.messages, len(tc.client.uploads), tc.uploaded)
			}
			lines := loggedLines(t, logs.String(), line)
			if len(lines) != 1 || lines[0]["artifact"] != "rescue-pod-9d3f0c7a" || lines[0]["code"] != "CAP_EXCEEDED" {
				t.Fatalf("logged %v, want one line naming the document and Dispatch's code:\n%s", lines, logs.String())
			}
		})
	}
}

func TestAMessageWhoseDocumentIsNotOnTheIssueIsLeftToRunAgain(t *testing.T) {
	t.Parallel()
	row, document := rescueListRow(t)
	for _, tc := range []struct {
		name   string
		client *artifactDispatch
		want   string
	}{
		{name: "Dispatch down", want: "Dispatch is down", client: &artifactDispatch{outboxDispatch: &outboxDispatch{},
			uploadErr: &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}}},
		{name: "no answer", want: "connection refused", client: &artifactDispatch{outboxDispatch: &outboxDispatch{},
			uploadErr: &dispatch.TransientError{Err: errors.New("dial tcp: connection refused")}}},
		{name: "a credential Dispatch did not take", want: "token expired", client: &artifactDispatch{outboxDispatch: &outboxDispatch{},
			slugsErr: &dispatch.Error{Status: http.StatusUnauthorized, Code: "UNAUTHORIZED", Message: "token expired"}}},
		{name: "filed under another slug", want: "filed it under rescue-pod-9d3f0c7a-2", client: &artifactDispatch{outboxDispatch: &outboxDispatch{},
			filedAs: "rescue-pod-9d3f0c7a-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := (&outbox{dispatch: tc.client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), document.Name) {
				t.Fatalf("execute = %v, want a failure naming the document and %q", err, tc.want)
			}
			if permanentRefusal(row, err) {
				t.Fatalf("execute = %v is finished refused, want the row run again", err)
			}
			if len(tc.client.messages) != 0 {
				t.Fatalf("posts = %q, want none before the document is on the issue", tc.client.messages)
			}
		})
	}
}

func TestAMessagePostDispatchRefusesIsFinishedAndItsArchitectTold(t *testing.T) {
	t.Parallel()
	row := mustOutboxRow(t, "LEGION-208", record.MessagePost{Body: "READY #42 at head\n\nthe rest of the packet"}, time.Now())
	refusal := &dispatch.Error{Status: http.StatusBadRequest, Code: "CAP_EXCEEDED",
		Message: "body block 2 (paragraph) is 1 characters over the 32000-character block limit (32001/32000)"}
	if !permanentRefusal(row, fmt.Errorf("post Dispatch comment for LEGION-208: %w", refusal)) {
		t.Fatal("a CAP_EXCEEDED post is retried, want it finished refused")
	}
	outage := &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}
	if permanentRefusal(row, fmt.Errorf("post Dispatch comment for LEGION-208: %w", outage)) {
		t.Fatal("a 503 post is finished refused, want it retried")
	}
	notice := messagePostRefused("LEGION-208", record.MessagePost{Body: "READY #42 at head\n\nthe rest of the packet"}, refusal)
	if notice.Kind != "message-refused" || notice.Role != claim.RoleArchitect ||
		!strings.Contains(notice.Reason, "LEGION-208") || !strings.Contains(notice.Reason, "READY #42 at head") ||
		strings.Contains(notice.Reason, "the rest of the packet") || !strings.Contains(notice.Reason, refusal.Error()) {
		t.Fatalf("the notice = %+v, want message-refused to the architect naming the issue, the first line alone and Dispatch's refusal", notice)
	}
}

func TestAStatusWriteWhoseReasonDispatchRefusesStillSetsTheStatusAndTellsTheArchitect(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	const reason = "Closed by its architect before its first phase: the human decided no change.\nThe rest of the reason."
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208",
		record.OrdinaryStatusWrite("done", "in_progress", reason), now))
	refusal := &dispatch.Error{Status: http.StatusBadRequest, Code: "CAP_EXCEEDED",
		Message: "body block 1 (paragraph) is 1 characters over the 32000-character block limit (32001/32000)"}
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "in_progress"}, postErr: refusal}
	runner := &outbox{
		dispatchProject: "LEGION", log: quietLogger(),
		pool: pool, records: records, dispatch: client,
		now:           func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
	}

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}

	if fmt.Sprint(client.statuses) != "[done]" {
		t.Fatalf("statuses written = %v, want done written though its reason was refused", client.statuses)
	}
	var kind string
	var payload []byte
	if err := pool.QueryRow(context.Background(), "select kind, payload from outbox where "+notStateRows).Scan(&kind, &payload); err != nil {
		t.Fatalf("read the row left behind: %v", err)
	}
	if kind != string(record.OutboxKindNotice) {
		t.Fatalf("the one row left is a %s row, want the status row finished and its architect's notice in its place", kind)
	}
	var notice record.Notice
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatalf("decode the notice: %v", err)
	}
	if notice.Kind != "message-refused" || notice.Role != claim.RoleArchitect ||
		!strings.Contains(notice.Reason, "The status done was set on the issue all the same") ||
		!strings.Contains(notice.Reason, "Closed by its architect before its first phase: the human decided no change.") ||
		strings.Contains(notice.Reason, "The rest of the reason.") ||
		!strings.Contains(notice.Reason, refusal.Error()) {
		t.Fatalf("the notice = %+v, want it naming the status it set, the reason's first line alone and Dispatch's refusal", notice)
	}
}

func TestAStatusWriteDispatchRefusesTellsTheArchitectTheStatusDidNotLand(t *testing.T) {
	t.Parallel()
	refusal := &dispatch.Error{Status: http.StatusBadRequest, Code: "INVALID_STATUS", Message: "no such status"}
	notice := statusWriteRefused("LEGION-208", record.OrdinaryStatusWrite("done", "", ""),
		fmt.Errorf("set Dispatch issue LEGION-208 to done: %w", refusal), statusWrites{})
	if notice.Kind != "message-refused" || notice.Role != claim.RoleArchitect ||
		!strings.Contains(notice.Reason, "The status done is not set, so the issue keeps the status it has") ||
		!strings.Contains(notice.Reason, "the daemon's own record reads done") {
		t.Fatalf("the notice = %+v, want it saying the status did not land and that the record disagrees", notice)
	}
	if strings.Contains(notice.Reason, "begins") {
		t.Fatalf("the notice = %+v, want no reason quoted for a write that carried none", notice)
	}
}

func TestAStatusRefusedAfterItsReasonPostedTellsTheArchitectTheReasonStands(t *testing.T) {
	t.Parallel()
	const reason = "Closed by its architect before its first phase: the human decided no change."
	refusal := &dispatch.Error{Status: http.StatusNotFound, Code: "ISSUE_NOT_FOUND", Message: "no such issue"}
	notice := statusWriteRefused("LEGION-208", record.OrdinaryStatusWrite("done", "", reason),
		fmt.Errorf("set Dispatch issue LEGION-208 to done: %w", refusal), statusWrites{reason: true})
	if notice.Kind != "message-refused" || notice.Role != claim.RoleArchitect ||
		!strings.Contains(notice.Reason, "The status done is not set") ||
		!strings.Contains(notice.Reason, "the daemon's own record reads done") {
		t.Fatalf("the notice = %+v, want it saying the status did not land and that the record and Dispatch disagree", notice)
	}
	if !strings.Contains(notice.Reason, "is on the issue already") || strings.Contains(notice.Reason, "is on no issue") {
		t.Fatalf("the notice = %+v, want it saying the reason posted beside the status is on the issue", notice)
	}
}

func TestAStatusWriteRetriesUntilTheStatusLandsAfterItsReasonIsRefused(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	const reason = "Closed by its architect before its first phase: the human decided no change."
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208",
		record.OrdinaryStatusWrite("done", "in_progress", reason), now))
	refusal := &dispatch.Error{Status: http.StatusBadRequest, Code: "CAP_EXCEEDED",
		Message: "body block 1 (paragraph) is 1 characters over the 32000-character block limit (32001/32000)"}
	outage := &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "in_progress"}, postErr: refusal, statusErr: outage}
	runner := &outbox{
		dispatchProject: "LEGION", log: quietLogger(),
		pool: pool, records: records, dispatch: client,
		now:           func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
	}

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if fmt.Sprint(client.statuses) != "[done]" {
		t.Fatalf("statuses written = %v, want the one attempt the first run made", client.statuses)
	}
	var kind string
	var attempts int
	if err := pool.QueryRow(context.Background(), "select kind, attempts from outbox where "+notStateRows).Scan(&kind, &attempts); err != nil {
		t.Fatalf("read the row after the failed status write: %v", err)
	}
	if kind != string(record.OutboxKindDispatchStatus) || attempts != 1 {
		t.Fatalf("the one row is a %s row on attempt %d, want the status row back in the outbox after one attempt", kind, attempts)
	}

	client.statusErr = nil
	now = now.Add(time.Hour)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox again: %v", err)
	}
	if fmt.Sprint(client.statuses) != "[done done]" {
		t.Fatalf("statuses written = %v, want the retry's write after the first attempt failed", client.statuses)
	}
	var payload []byte
	if err := pool.QueryRow(context.Background(), "select kind, payload from outbox where "+notStateRows).Scan(&kind, &payload); err != nil {
		t.Fatalf("read the row left behind: %v", err)
	}
	if kind != string(record.OutboxKindNotice) {
		t.Fatalf("the one row left is a %s row, want the status row finished and its architect's notice in its place", kind)
	}
	var notice record.Notice
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatalf("decode the notice: %v", err)
	}
	if !strings.Contains(notice.Reason, "The status done was set on the issue all the same") ||
		!strings.Contains(notice.Reason, refusal.Error()) {
		t.Fatalf("the notice = %+v, want it naming the status it set and Dispatch's refusal of the reason", notice)
	}
}

func TestAStatusWriteWhoseAnswerWasLostStillTellsTheArchitectItsRefusedReason(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	const reason = "Closed by its architect before its first phase: the human decided no change."
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208",
		record.OrdinaryStatusWrite("done", "in_progress", reason), now))
	refusal := &dispatch.Error{Status: http.StatusBadRequest, Code: "CAP_EXCEEDED",
		Message: "body block 1 (paragraph) is 1 characters over the 32000-character block limit (32001/32000)"}
	lost := &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is down"}
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "in_progress"},
		postErr: refusal, statusErr: lost, statusApplied: true}
	runner := &outbox{
		dispatchProject: "LEGION", log: quietLogger(),
		pool: pool, records: records, dispatch: client,
		now:           func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
	}

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if fmt.Sprint(client.statuses) != "[done]" || client.issue.Status != "done" {
		t.Fatalf("statuses written = %v and the issue reads %s; want the write Dispatch took before it answered the outage",
			client.statuses, client.issue.Status)
	}

	now = now.Add(time.Hour)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox again: %v", err)
	}
	if fmt.Sprint(client.statuses) != "[done]" {
		t.Fatalf("statuses written = %v, want no second write of the status Dispatch already holds", client.statuses)
	}
	if len(client.messages) != 2 {
		t.Fatalf("messages %q, want the reason attempted again on the run that ends the row", client.messages)
	}
	var kind string
	var payload []byte
	if err := pool.QueryRow(context.Background(), "select kind, payload from outbox where "+notStateRows).Scan(&kind, &payload); err != nil {
		t.Fatalf("read the row left behind: %v", err)
	}
	if kind != string(record.OutboxKindNotice) {
		t.Fatalf("the one row left is a %s row, want the status row finished and its architect's notice in its place", kind)
	}
	var notice record.Notice
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatalf("decode the notice: %v", err)
	}
	if notice.Kind != "message-refused" || notice.Role != claim.RoleArchitect ||
		!strings.Contains(notice.Reason, "The status done was set on the issue all the same") ||
		!strings.Contains(notice.Reason, reason) || !strings.Contains(notice.Reason, refusal.Error()) {
		t.Fatalf("the notice = %+v, want it naming the status that stands, the refused reason and Dispatch's refusal", notice)
	}
}

func TestOutboxControllerNoticeGoesToTheControllersRoleTopicAlone(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now()))
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	publisher := &outboxPublisher{}
	publisher.holds(legionController, "ses_controller")

	if err := (&outbox{project: "legion", dispatchProject: "LEGION", pool: pool, records: records, notices: publisher, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}).execute(context.Background(), row); err != nil {
		t.Fatalf("execute controller notice: %v", err)
	}
	if got := publisher.topics(); fmt.Sprint(got) != "["+controllerRoleTopic+"]" {
		t.Fatalf("controller notice topics = %v, want the controller's role topic alone", got)
	}
	if got, want := publisher.keys(), []string{record.OutboxPublishKey(row.ID, row.CreatedAt)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("controller notice keys = %v, want the row's own key, %v", got, want)
	}
	if got, want := publisher.payloads()[0], (record.Notice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}); !reflect.DeepEqual(got, want) {
		t.Fatalf("controller notice payload = %+v, want the notice %+v", got, want)
	}
}

func TestOutboxNoticeReturnsPublisherFailure(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-2", Title: "Root", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now()))
	publisher := &outboxPublisher{err: errors.New("listener unavailable")}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())

	if err := (&outbox{pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "listener unavailable") {
		t.Fatalf("notice failure = %v, want listener failure", err)
	}
}

func TestGoalCheckNoticeOnlyPublishesForItsRootsOpening(t *testing.T) {
	t.Parallel()
	const root = "LEGION-1"
	for _, tc := range []struct {
		name, issue string
		stale       bool
		ended       bool
	}{
		{name: "older opening", issue: root, stale: true},
		{name: "ended opening", issue: root, ended: true},
		{name: "reparented", issue: "LEGION-2"},
		{name: "same opening", issue: root},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Microsecond)
			opening := fmt.Sprintf("%s:1:%d", tc.issue, now.UnixMicro())
			queued := opening
			if tc.stale {
				queued = fmt.Sprintf("%s:1:%d", tc.issue, now.Add(-time.Hour).UnixMicro())
			}
			if !tc.ended {
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return records.PutGoalCheck(ctx, tx, record.GoalCheck{
						Issue: tc.issue, Opening: opening, Generation: 1, OpenedAt: now, DueAt: now.Add(time.Hour),
					})
				}); err != nil {
					t.Fatal(err)
				}
			}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, tc.issue, record.Notice{
				Kind: record.GoalCheckNotice, Role: claim.RoleArchitect, Reason: "Run the goal check.",
				GoalCheck: &record.NoticeGoalCheck{Opening: queued},
			}, now))
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, root, supervise.StateReady, "ses_architect")
			publisher := &outboxPublisher{}
			var logs bytes.Buffer
			runner := &outbox{project: "legion", dispatchProject: "LEGION", pool: pool, records: records,
				notices: publisher, supervisor: sup, log: slog.New(slog.NewJSONHandler(&logs, nil)),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("execute goal-check notice: %v", err)
			}
			var want []string
			if !tc.stale && !tc.ended && tc.issue == root {
				want = []string{architectTopic(t, root)}
			} else if !strings.Contains(logs.String(), `"opening":"`+queued+`"`) {
				t.Errorf("notice drop did not log opening %q: %s", queued, logs.String())
			}
			if got := publisher.topics(); !slices.Equal(got, want) {
				t.Errorf("goal-check notice published to %v, want %v", got, want)
			}
		})
	}
}

func TestOutboxRoleMessageKeptForAnUnresponsiveHolder(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-2", record.RoleMessage{Role: "implementer", Body: "CI settled at head"}, time.Now()))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"role implementer holder ses_impl lapsed; claim retained","reason":"holder_lapsed",`+
			`"holder":"ses_impl","holder_state":"unresponsive","last_seen":1,"claim_released":false}`)
	}))
	defer server.Close()
	client := &outboxDispatch{}
	runner := &outbox{pool: pool, records: records, notices: notify.New(server.URL, ""), dispatch: client, now: func() time.Time { return time.Date(2026, 9, 25, 3, 4, 5, 0, time.UTC) }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Date(2026, 9, 25, 3, 4, 5, 0, time.UTC) }}

	if err := runner.execute(context.Background(), row); !errors.Is(err, notify.ErrHolderUnresponsive) {
		t.Fatalf("execute = %v, want the message kept for an unresponsive holder", err)
	}
	if len(client.messages) != 0 {
		t.Fatalf("Dispatch messages = %q, want none while the role's holder is only unresponsive", client.messages)
	}
}

type unreadableReportIssue struct {
	record.Store
	err error
}

func (r unreadableReportIssue) Issue(context.Context, pgx.Tx, string) (*record.Issue, error) {
	return nil, r.err
}

func TestOutboxDoesNotSpendGenericAgentMessagesAsReturnedReports(t *testing.T) {
	t.Parallel()
	runner := &outbox{log: quietLogger()}
	row := mustOutboxRow(t, "LEGION-209", record.AgentMessage{
		Role: claim.RoleImplementer, Session: "ses_implementer", Text: "The architect answered your question.",
	}, time.Now())
	if err := runner.execute(t.Context(), row); err == nil || permanentRefusal(row, err) {
		t.Fatalf("the generic agent message finished as a report return; want it left for its own executor, got %v", err)
	}
}

func TestReportReturnRetriesWhileTheClaimMachineIsBusy(t *testing.T) {
	t.Parallel()
	r := newIssueRig(t)
	_, machine := r.ready(claim.RoleImplementer, fake.NewConn())
	held := machine.Claim()
	entered, release := make(chan struct{}), make(chan struct{})
	first, second := make(chan error, 1), make(chan error, 1)
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()

	go func() {
		first <- machine.SendReportReturn(t.Context(), held.Issue, held.Generation, held.Session, func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	testwait.Receive(t, "the first report send to hold its claim's machine", entered)
	go func() {
		second <- machine.SendReportReturn(t.Context(), held.Issue, held.Generation, held.Session, func() error {
			return errors.New("the busy claim ran a second report send")
		})
	}()
	bound := testwait.Bounded(t, 3*time.Second, time.Second)
	err := testwait.ReceiveWithin(t, bound, "the second report send",
		"it should return without waiting for the first send to release the claim", second)
	if !errors.Is(err, supervise.ErrMachineBusy) {
		t.Fatalf("a second send against the busy claim = %v, want a busy retry", err)
	}
	unblock()
	if err := testwait.Receive(t, "the first report send to finish after release", first); err != nil {
		t.Fatal(err)
	}
}

func TestAReportSettlementDoesNotRestartAStoppedClaim(t *testing.T) {
	t.Parallel()
	r := newIssueRig(t)
	var waiting supervise.ReportWait
	r.sup.deps.RetireBoundReports = func(context.Context, supervise.Claim) (supervise.ReportRetirement, error) {
		return supervise.ReportRetirement{Waiting: waiting}, nil
	}
	token, machine := r.ready(claim.RoleImplementer, fake.NewConn())
	original := machine.Claim()
	stop := supervise.RequestStop{Claim: token, By: supervise.AskedByOperator, Asked: true}
	if err := machine.Handle(t.Context(), stop); err != nil {
		t.Fatalf("stop the ready worker: %v", err)
	}
	reportWait := supervise.ReportWait{Run: "first-run", Receipt: "accepted-receipt", Generation: original.Generation}
	waiting = reportWait
	if err := machine.Handle(t.Context(), supervise.RequestAskedRetry{Claim: token, By: supervise.AskedByOperator}); err != nil {
		t.Fatalf("retry into a report wait: %v", err)
	}
	if c := machine.Claim(); c.State != supervise.StateLaunching || c.Locator != nil ||
		c.Generation != original.Generation || len(r.rt.CallsOf("Resume")) != 0 || len(r.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("the accepted report did not hold the retry: claim %+v, runtime %v", c, r.rt.Methods())
	}
	if err := machine.Handle(t.Context(), stop); err != nil {
		t.Fatalf("stop the retry while it waits for the report: %v", err)
	}
	if c := machine.Claim(); c.State != supervise.StateQueued || c.Session != original.Session || c.Locator != nil {
		t.Fatalf("the stopped retry left claim %+v, want queued with the original session and no process", c)
	}
	waiting = supervise.ReportWait{}
	if err := machine.Handle(t.Context(), supervise.ReportSettled{Claim: token, ReportWait: reportWait}); err != nil {
		t.Fatalf("settle the report after the stop: %v", err)
	}
	if c := machine.Claim(); c.State != supervise.StateQueued || c.Session != original.Session || c.SessionFile != original.SessionFile ||
		c.Generation != original.Generation || c.Locator != nil || len(r.rt.CallsOf("Resume")) != 0 || len(r.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("settlement restarted the stopped claim: claim %+v, runtime %v", c, r.rt.Methods())
	}
}

func TestOutboxReturnsReportOnlyToItsClaimLaunch(t *testing.T) {
	t.Parallel()
	r := newIssueRig(t)
	token, machine := r.ready(claim.RoleImplementer, fake.NewConn())
	held := machine.Claim()
	pool, records, run, launch := reportLaunchFixture(t, held)
	ctx := t.Context()
	claimEvent := func(ev supervise.Event) {
		t.Helper()
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	const reason = "Open the pull request and complete again."
	const receipt = "28f8bf62-09bf-4943-9445-64dc5ef99a80"

	sent := make(chan listenerwire.SendRequest, 4)
	answers := make(chan int, 1)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var msg listenerwire.SendRequest
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/send" {
			t.Errorf("unexpected Envoy request: %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := json.NewDecoder(req.Body).Decode(&msg); err != nil {
			t.Errorf("decoding Envoy send: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		sent <- msg
		select {
		case status := <-answers:
			w.WriteHeader(status)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(listener.Close)
	runner := &outbox{pool: pool, records: records, project: r.project, dispatchProject: "LEGION",
		supervisor: r.sup, reportSender: notify.New(listener.URL, "").Send, log: quietLogger()}
	w := &workflowRuntime{pool: pool, records: records}
	moved := launch
	moved.Run = "28f8bf62-09bf-4943-9445-64dc5ef99a81"
	if err := w.tellReturnedReport(t.Context(), moved, "28f8bf62-09bf-4943-9445-64dc5ef99a82", reason); err != nil {
		t.Fatalf("obsolete launch return = %v, want no notice", err)
	}
	unavailable := errors.New("the issue record could not be read")
	broken := &workflowRuntime{pool: pool, records: unreadableReportIssue{Store: records, err: unavailable}}
	if err := broken.tellReturnedReport(t.Context(), launch, "28f8bf62-09bf-4943-9445-64dc5ef99a83", reason); !errors.Is(err, unavailable) {
		t.Fatalf("return after a failed issue read = %v, want %v", err, unavailable)
	}
	for range 2 {
		if err := w.tellReturnedReport(t.Context(), launch, receipt, reason); err != nil {
			t.Fatalf("queue a return notice: %v", err)
		}
	}
	rows, err := store.ReadOnly(t.Context(), pool, "read queued report notices", func(ctx context.Context, tx pgx.Tx) ([]record.OutboxRow, error) {
		return records.DueRows(ctx, tx, "LEGION", held.Issue, []record.OutboxKind{record.OutboxKindReportReturn}, time.Now())
	})
	if err != nil || len(rows) != 1 {
		t.Fatalf("duplicate returns queued %d notices, want one: %v", len(rows), err)
	}
	row := rows[0]
	for _, answer := range []struct {
		status    int
		permanent bool
	}{{http.StatusServiceUnavailable, false}, {http.StatusForbidden, true}} {
		answers <- answer.status
		err := runner.execute(t.Context(), row)
		if err == nil || permanentRefusal(row, err) != answer.permanent {
			t.Fatalf("a listener's %d response should be permanent=%t, got %v", answer.status, answer.permanent, err)
		}
		if got := <-sent; got.IdempotencyKey != "report-return:"+receipt {
			t.Fatalf("attempt after a send refusal used idempotency key %q, want the receipt's key", got.IdempotencyKey)
		}
	}
	if err := runner.run(t.Context(), row); err != nil {
		t.Fatalf("executing the queued return notice: %v", err)
	}
	select {
	case got := <-sent:
		text, identity, marked := strings.Cut(got.Message, "\n\nTask report identity: ")
		var metadata struct {
			Run          string `json:"run"`
			Launch       uint64 `json:"launch"`
			BindingID    string `json:"binding_id"`
			AfterReceipt string `json:"after_receipt"`
		}
		if !marked || json.Unmarshal([]byte(identity), &metadata) != nil ||
			metadata.Run != launch.Run || metadata.Launch != launch.Launch ||
			metadata.BindingID != launch.BindingID || metadata.AfterReceipt != receipt {
			t.Fatalf("notice does not bind the correction to the returned receipt %s on the original launch: %q", receipt, got.Message)
		}
		if got.TargetSession != held.Session || !strings.Contains(text, reason) || got.Handoff == nil || *got.Handoff ||
			got.IdempotencyKey != "report-return:"+receipt || got.Role != "" {
			t.Fatalf("Envoy send = %+v, want the reason and original binding sent only to %s with no handoff", got, held.Session)
		}
	default:
		t.Fatal("the original session received no returned-report notice")
	}
	wantNoReturn := func(control string, row record.OutboxRow) {
		t.Helper()
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("%s: execute return notice: %v", control, err)
		}
		select {
		case got := <-sent:
			t.Fatalf("%s: the return notice reached %s", control, got.TargetSession)
		default:
		}
	}
	stop := supervise.RequestStop{Claim: token, By: supervise.AskedByOperator, Asked: true}
	claimEvent(stop)
	if c := machine.Claim(); c.State != supervise.StateQueued || c.Locator != nil || c.Generation != held.Generation || c.Session != held.Session {
		t.Fatalf("the exact report launch did not stop with its session kept: %+v", c)
	}
	wantNoReturn("stopped exact launch", row)

	claimEvent(supervise.RequestAskedRetry{Claim: token, By: supervise.AskedByOperator})
	resumed := machine.Claim()
	if resumed.State != supervise.StateLaunching || resumed.Locator == nil || resumed.Generation <= held.Generation || resumed.Session != held.Session {
		t.Fatalf("retry did not launch the original session at a new generation: %+v", resumed)
	}
	for _, wrong := range []struct {
		generation uint64
		session    string
		refusal    error
	}{
		{held.Generation, held.Session, claim.StaleGeneration},
		{resumed.Generation, "ses-unrelated", claim.SameAgentRefusal},
	} {
		err := machine.Handle(ctx, supervise.RequestRegister{Claim: token, Generation: wrong.generation,
			Session: wrong.session, SessionFile: held.SessionFile, PluginContract: held.PluginContract})
		if !errors.Is(err, wrong.refusal) {
			t.Fatalf("register %s at launch %d = %v, want %v", wrong.session, wrong.generation, err, wrong.refusal)
		}
		if got := machine.Claim(); got.State != resumed.State || got.Generation != resumed.Generation || got.Session != resumed.Session {
			t.Fatalf("a refused registration changed the retried claim: %+v", got)
		}
	}
	r.sayReady(token, machine)
	wantNoReturn("old generation with the original session live", row)

	claimEvent(stop)
	claimEvent(supervise.RequestAskedRetry{Claim: token, FreshSession: true, By: supervise.AskedByOperator})
	fresh := machine.Claim()
	if fresh.State != supervise.StateLaunching || fresh.Locator == nil || fresh.Generation <= resumed.Generation ||
		fresh.Session != "" || fresh.SessionFile != "" || len(r.rt.CallsOf("Spawn")) != 2 || len(resumesOf(r.rt, token)) != 1 {
		t.Fatalf("fresh retry did not spawn without the old session: claim %+v, runtime %v", fresh, r.rt.Methods())
	}
	const replacement = "ses-replaced"
	claimEvent(supervise.RequestRegister{Claim: token, Generation: fresh.Generation, Session: replacement,
		SessionFile: "/sessions/replacement.jsonl", PluginContract: held.PluginContract})
	claimEvent(supervise.RequestReady{Claim: token, Generation: fresh.Generation, Session: replacement})
	if c := machine.Claim(); c.State != supervise.StateReady || c.Session != replacement || c.Locator == nil {
		t.Fatalf("the fresh claim did not register its replacement session: %+v", c)
	}

	wrongSession := fresh
	wrongSession.Session = held.Session
	wrongBinding := reportLaunch(wrongSession, run)
	wrongBinding.TaskContext = launch.TaskContext
	giveReportLaunch(t, pool, wrongBinding)
	wrongRow := mustOutboxRow(t, held.Issue, record.ReturnedReport{Role: held.Role, Claim: token, Session: held.Session,
		Reason: reason, Run: wrongBinding.Run, Launch: wrongBinding.Launch, Receipt: receipt}, time.Now())
	wantNoReturn("current generation bound to another session", wrongRow)
}

func reportRunFixture(t *testing.T, issue string, role claim.Role) (*store.Pool, record.Store, record.Run) {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: issue, Tree: issue, Project: "LEGION",
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: "report during a relaunch",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "00000"})
	run := seedEntryRun(t, pool, issue, role, record.RunEntry{Entry: 3, Task: "Implement the plan."}, time.Time{})
	return pool, records, run
}

func reportLaunchFixture(t *testing.T, held supervise.Claim) (*store.Pool, record.Store, record.Run, record.ReportLaunch) {
	t.Helper()
	pool, records, run := reportRunFixture(t, held.Issue, held.Role)
	launch := reportLaunch(held, run)
	launch.TaskContext = []byte(`{"phase":"implementing"}`)
	giveReportLaunch(t, pool, launch)
	return pool, records, run, launch
}

func giveReportLaunch(t *testing.T, pool *store.Pool, launch record.ReportLaunch) {
	t.Helper()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		prepared, _, err := record.PrepareReportLaunch(ctx, tx, launch)
		if err != nil {
			return err
		}
		if _, err := record.AcknowledgeReportLaunch(ctx, tx, prepared); err != nil {
			return err
		}
		_, given, err := record.ChooseReportLaunch(ctx, tx, launch)
		if err == nil && !given {
			return errors.New("the fixture gave out no report binding")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyTheMatchingReportSettlementReleasesAWaitingRelaunch(t *testing.T) {
	t.Parallel()
	r := newIssueRig(t)
	reportWait := supervise.ReportWait{Run: "first-run", Receipt: "accepted-receipt", Generation: 1}
	waiting := reportWait
	r.sup.deps.RetireBoundReports = func(context.Context, supervise.Claim) (supervise.ReportRetirement, error) {
		return supervise.ReportRetirement{Waiting: waiting}, nil
	}
	token, machine := r.ready(claim.RoleImplementer, fake.NewConn())
	held := machine.Claim()
	if err := machine.Handle(t.Context(), supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *held.Locator, Kind: runtime.Gone, At: time.Now(),
	}}); err != nil {
		t.Fatalf("end the worker's process: %v", err)
	}
	if got := len(r.rt.CallsOf("Resume")); got != 0 {
		t.Fatalf("the runtime resumed %d times with an accepted report, want none", got)
	}

	waiting = supervise.ReportWait{}
	for _, other := range []supervise.ReportWait{
		{Run: reportWait.Run, Receipt: reportWait.Receipt, Generation: held.Generation + 1},
		{Run: "another-run", Receipt: reportWait.Receipt, Generation: held.Generation},
		{Run: reportWait.Run, Receipt: "another-receipt", Generation: held.Generation},
		{Run: reportWait.Run, Generation: held.Generation},
	} {
		if err := machine.Handle(t.Context(), supervise.ReportSettled{Claim: token, ReportWait: other}); err != nil {
			t.Fatalf("settle a different report %+v: %v", other, err)
		}
		if got := len(r.rt.CallsOf("Resume")); got != 0 {
			t.Fatalf("settling a different report %+v resumed the worker %d times, want none", other, got)
		}
	}
	if err := machine.Handle(t.Context(), supervise.ReportSettled{Claim: token, ReportWait: reportWait}); err != nil {
		t.Fatalf("settle the report the launch was waiting for: %v", err)
	}
	if got := len(r.rt.CallsOf("Resume")); got != 1 {
		t.Fatalf("the matching settlement resumed the worker %d times, want one", got)
	}
}

func TestReviveCallersPreserveLaunchIntentAcrossReportBindings(t *testing.T) {
	t.Parallel()
	const oldTask = "Implement the plan."
	const nextTask = "Implement the next run."
	const operator = "retry-report-test"
	for _, caller := range []struct {
		name    string
		state   supervise.ClaimState
		newWork bool
		httpOp  string
		rule    bool
		deliver bool
		request func(claim.Token, supervise.StartWork) supervise.Event
	}{
		{name: "spawn", state: supervise.StateQueued, newWork: true, request: func(token claim.Token, start supervise.StartWork) supervise.Event {
			return supervise.RequestSpawn{Claim: token, Start: start}
		}},
		{name: "operator retry route", state: supervise.StateQueued, httpOp: "retry"},
		{name: "rule start", state: supervise.StateQueued, newWork: true, rule: true},
		{name: "workflow retry", state: supervise.StateFailed, newWork: true, request: func(token claim.Token, start supervise.StartWork) supervise.Event {
			return supervise.RequestRetry{Claim: token, Start: start}
		}},
		{name: "operator retry event", state: supervise.StateQueued, newWork: true, request: func(token claim.Token, _ supervise.StartWork) supervise.Event {
			return supervise.RequestAskedRetry{Claim: token, By: supervise.AskedByOperator}
		}},
		{name: "workflow delivery", state: supervise.StateQueued, newWork: true, deliver: true, request: func(token claim.Token, start supervise.StartWork) supervise.Event {
			return supervise.RequestDeliver{Claim: token, Task: nextTask, ID: "outbox:8", Phase: start.Phase,
				Generation: start.Generation, PlanTask: start.PlanTask, Entry: 4}
		}},
		{name: "operator delivery", state: supervise.StateQueued, httpOp: "deliver", deliver: true},
	} {
		bindings := []string{"unbound", "retired binding"}
		if caller.httpOp == "retry" {
			bindings = append(bindings, "accepted receipt settles while waiting")
		}
		for _, binding := range bindings {
			t.Run(caller.name+"/"+binding, func(t *testing.T) {
				ctx := t.Context()
				const issue = "LEGION-209"
				waits := binding == "accepted receipt settles while waiting"
				pool, records, first := reportRunFixture(t, issue, claim.RoleImplementer)
				r := newIssueRig(t)
				r.sup.store = openOutboxStore(t, pool)
				client := &applyingReportDispatch{}
				finishWork := func(ctx context.Context) error {
					return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
						_, ended, err := records.EndRun(ctx, tx, first.Ref, "")
						if err == nil && !ended {
							return errors.New("the original implementation run did not end")
						}
						return err
					})
				}
				w := &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION",
					issueLocks: &issuelock.Locks{}, log: quietLogger(),
					completeReport: func(ctx context.Context, _ record.ReportLaunch, _ report.Receipt) (string, string, error) {
						return report.Applied, "", finishWork(ctx)
					}}
				r.sup.deps.RetireBoundReports, r.sup.deps.StepStands = w.retireBoundReports, w.stepStands
				r.sup.deps.ReadReportRetryStart = w.readReportRetryStart
				runner := &outbox{pool: pool, records: records, supervisor: r.sup, readRunReport: w.readRunReport,
					project: r.project, dispatchProject: "LEGION", log: quietLogger(), now: time.Now, coreNow: time.Now,
					corePoint: refuseCorePoint, owedDelivered: tellCoreNothing, stateDir: t.TempDir(), tokens: outboxTokens{},
					acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
						return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + issue}, nil
					}}}
				w.outboxWake.Store(runner)

				token := mustClaimToken(t, issue, claim.RoleImplementer)
				var machine *supervise.Machine
				if caller.httpOp == "retry" {
					conn := fake.NewConn()
					_, machine = r.ready(claim.RoleImplementer, conn)
					if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: token, Task: oldTask, ID: "outbox:7",
						Phase: phase.Implementing, Generation: first.Ref.Generation(), PlanTask: first.Ref.Task().String(), Entry: first.Entry.Entry}); err != nil {
						t.Fatalf("deliver the original task: %v", err)
					}
					testwait.Returns(t, "the original task to reach the pane", machine.Wait)
					if prompts := conn.Prompts(); len(prompts) != 1 || !strings.Contains(prompts[0].Message, oldTask) {
						t.Fatalf("original worker prompts = %+v, want one delivery of %q", prompts, oldTask)
					}
					if err := machine.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.AskedByOperator, Asked: true}); err != nil {
						t.Fatalf("stop the worker with its original session: %v", err)
					}
				} else {
					kept := supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleImplementer,
						State: caller.state, Generation: 1, Session: "ses-implementer", SessionFile: "/sessions/implementer.jsonl",
						PluginContract: api.DaemonAPIVersion()}
					var err error
					machine, _, err = createPinnedForTest(t, r.sup, ctx, kept)
					if err != nil {
						t.Fatalf("restore the fixture claim: %v", err)
					}
				}
				original := machine.Claim()
				if original.State != caller.state || original.Locator != nil || original.Session == "" || original.SessionFile == "" || original.Generation != 1 {
					t.Fatalf("fixture claim has no launch-1 session ready to revive from %s: %+v", caller.state, original)
				}
				launch := reportLaunch(original, first)
				launch.TaskContext = []byte(`{"phase":"implementing"}`)
				if binding != "unbound" {
					giveReportLaunch(t, pool, launch)
				}
				var start supervise.StartWork
				if waits {
					client.receipt = report.Receipt{ID: "28f8bf62-09bf-4943-9445-64dc5ef99a80", Issue: issue,
						Run: launch.Run, Launch: launch.Launch, Session: original.Session, Status: report.Accepted}
				} else {
					if caller.newWork {
						var next record.Run
						if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
							var err error
							next, err = restartRun(ctx, tx, records, first, token, record.RunEntry{Entry: 4, Task: nextTask}, time.Now())
							return err
						}); err != nil {
							t.Fatalf("replace the original work with a new open run: %v", err)
						}
						start = supervise.StartWork{Phase: phase.Implementing, Generation: next.Ref.Generation(), PlanTask: next.Ref.Task().String()}
					} else if err := finishWork(ctx); err != nil {
						t.Fatalf("finish the original task before the launch request: %v", err)
					}
					if binding == "retired binding" {
						client.retired = true
						if err := runreport.MarkRetired(ctx, pool, launch); err != nil {
							t.Fatalf("mark the original binding retired: %v", err)
						}
					}
				}

				spawns := len(r.rt.CallsOf("Spawn"))
				if caller.httpOp != "" {
					handler := api.NewServer("127.0.0.1", 8437, api.Options{Supervisor: r.sup, Project: "legion",
						DispatchProject: "LEGION", OperatorToken: operator, Log: quietLogger()}).Handler
					var body io.Reader
					if caller.httpOp == "deliver" {
						body = strings.NewReader(`{"task":"Implement the next run."}`)
					}
					req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+caller.httpOp, body)
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("Authorization", "Bearer "+operator)
					answer := httptest.NewRecorder()
					handler.ServeHTTP(answer, req)
					if answer.Code != http.StatusOK && answer.Code != http.StatusAccepted {
						t.Fatalf("the operator's %s answered %d: %s", caller.httpOp, answer.Code, answer.Body)
					}
				} else if caller.rule {
					row := mustOutboxRow(t, issue, record.SuperviseRequest{Op: "start", RuleResume: true, Tree: original.Tree,
						Role: original.Role, Generation: start.Generation, Phase: start.Phase, PlanTask: start.PlanTask}, time.Now())
					row.ID = 8
					if err := runner.execute(ctx, row); err != nil {
						t.Fatalf("run the queued rule start: %v", err)
					}
				} else if err := machine.Handle(ctx, caller.request(token, start)); err != nil {
					t.Fatalf("%s: %v", caller.name, err)
				}
				var queued *supervise.Delivery
				if caller.deliver {
					c := machine.Claim()
					queued = c.Pending
					if c.State != supervise.StateQueued || c.Locator != nil || c.Session != original.Session ||
						queued == nil || queued.Task != nextTask || len(resumesOf(r.rt, token)) != 0 || len(r.rt.CallsOf("Spawn")) != spawns {
						t.Fatalf("delivery to a stopped session must queue the task without launching: claim %+v, runtime %v", c, r.rt.Methods())
					}
					if caller.httpOp == "" && (queued.ID != "outbox:8" || queued.Phase != start.Phase ||
						queued.Generation != start.Generation || queued.PlanTask != start.PlanTask || queued.Entry != 4) {
						t.Fatalf("the stopped worker lost the queued task's run context: %+v", queued)
					}
					if err := machine.Handle(ctx, supervise.RequestRetry{Claim: token, Start: start}); err != nil {
						t.Fatalf("retry the stopped worker with queued work: %v", err)
					}
				}
				testwait.Returns(t, "the original launch decision to finish", machine.Wait)
				if waits {
					if held := machine.Claim(); held.State != supervise.StateLaunching || held.Locator != nil || held.Generation != launch.Launch ||
						held.Session != original.Session || len(resumesOf(r.rt, token)) != 0 || len(r.rt.CallsOf("Spawn")) != spawns {
						t.Fatalf("the accepted receipt let a process start before settlement: claim %+v, runtime %v", held, r.rt.Methods())
					}
					rows, err := store.ReadOnly(ctx, pool, "read the report holding the retry", func(ctx context.Context, tx pgx.Tx) ([]record.OutboxRow, error) {
						return records.DueRows(ctx, tx, "LEGION", issue, []record.OutboxKind{record.OutboxKindReportRead}, time.Now())
					})
					if err != nil || len(rows) != 1 {
						t.Fatalf("the blocked retry queued %d report reads, want its one accepted receipt: %v", len(rows), err)
					}
					var read record.RunReportRead
					if err := json.Unmarshal(rows[0].Payload, &read); err != nil || read.Run != launch.Run ||
						read.Launch != launch.Launch || read.Receipt != client.receipt.ID {
						t.Fatalf("the queued report read is %+v, want the exact accepted receipt for %+v: %v", read, launch, err)
					}
					accepted := client.receipt
					for _, mismatch := range []struct {
						launch  uint64
						session string
					}{
						{accepted.Launch + 1, accepted.Session},
						{accepted.Launch, "ses-unrelated"},
					} {
						client.receipt.Launch, client.receipt.Session = mismatch.launch, mismatch.session
						if err := runner.execute(ctx, rows[0]); err != nil {
							t.Fatalf("read a receipt for launch %d, session %s: %v", mismatch.launch, mismatch.session, err)
						}
						if client.applied != 0 || machine.Claim().Locator != nil || len(resumesOf(r.rt, token)) != 0 {
							t.Fatalf("a receipt for launch %d, session %s applied or released the retry", mismatch.launch, mismatch.session)
						}
					}
					client.receipt = accepted
					for range 2 {
						if err := runner.execute(ctx, rows[0]); err != nil {
							t.Fatalf("apply the accepted report through its queued read: %v", err)
						}
					}
					if client.receipt.Status != report.Applied || client.applied != 1 {
						t.Fatalf("the receipt is %s after %d applications, want one application", client.receipt.Status, client.applied)
					}
				}
				testwait.Returns(t, "the resumed launch decision to finish", machine.Wait)
				resumes := resumesOf(r.rt, token)
				if len(resumes) != 1 || resumes[0].Spec.ResumeSessionID != original.Session || resumes[0].Spec.ResumeSessionFile != original.SessionFile ||
					len(r.rt.CallsOf("Spawn")) != spawns {
					t.Fatalf("runtime starts = %v, resumes = %+v, want one resume of %q and no new spawn", r.rt.Methods(), resumes, original.Session)
				}
				if queued != nil {
					pending := machine.Claim().Pending
					if pending == nil || pending.ID != queued.ID || pending.Task != queued.Task || pending.Phase != queued.Phase ||
						pending.Generation != queued.Generation || pending.PlanTask != queued.PlanTask || pending.Entry != queued.Entry {
						t.Fatalf("retry holds %+v, want the original queued task %+v", pending, queued)
					}
				}
				resumedConn := fake.NewConn()
				r.conns.Register(token, resumedConn)
				r.sayReady(token, machine)
				testwait.Returns(t, "the resumed session to finish registration", machine.Wait)
				if got := machine.Claim().Session; got != original.Session {
					t.Fatalf("the revived claim registered %q, want its original session %q", got, original.Session)
				}
				prompts := resumedConn.Prompts()
				if caller.deliver {
					if len(prompts) != 1 || !strings.Contains(prompts[0].Message, nextTask) || strings.Contains(prompts[0].Message, oldTask) {
						t.Fatalf("resumed session prompts = %+v, want only the new delivery %q", prompts, nextTask)
					}
				} else if pending := machine.Claim().Pending; pending != nil || len(prompts) != 0 {
					t.Fatalf("resumed session has pending task %+v and prompts %+v, want no resent work", pending, prompts)
				}
			})
		}
	}
}

type applyingReportDispatch struct {
	relaunchReportDispatch
	applied int
}

func (d *applyingReportDispatch) ApplyRunReport(_ context.Context, issue, run, receipt string) error {
	if d.receipt.Status != report.Accepted || issue != d.receipt.Issue || run != d.receipt.Run || receipt != d.receipt.ID {
		return fmt.Errorf("apply %s/%s receipt %s, want the accepted receipt %+v", issue, run, receipt, d.receipt)
	}
	d.receipt.Status = report.Applied
	d.applied++
	return nil
}

func TestOnlyRetirementOfTheWaitingReportLaunchReleasesItWithoutAReceipt(t *testing.T) {
	t.Parallel()
	r := newIssueRig(t)
	reportWait := supervise.ReportWait{Run: "first-run", Receipt: "accepted-receipt", Generation: 1}
	waiting := reportWait
	r.sup.deps.RetireBoundReports = func(context.Context, supervise.Claim) (supervise.ReportRetirement, error) {
		return supervise.ReportRetirement{Waiting: waiting}, nil
	}
	token, machine := r.ready(claim.RoleImplementer, fake.NewConn())
	held := machine.Claim()
	if err := machine.Handle(t.Context(), supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *held.Locator, Kind: runtime.Gone, At: time.Now(),
	}}); err != nil {
		t.Fatalf("end the worker's process: %v", err)
	}
	if got := len(resumesOf(r.rt, token)); got != 0 {
		t.Fatalf("runtime resumed %d times with an accepted receipt, want none", got)
	}

	waiting = supervise.ReportWait{}
	for _, other := range []supervise.ReportWait{
		{Run: "another-run", Generation: reportWait.Generation},
		{Run: reportWait.Run, Generation: reportWait.Generation + 1},
	} {
		if err := machine.Handle(t.Context(), supervise.ReportSettled{Claim: token, ReportWait: other, Retired: true}); err != nil {
			t.Fatalf("retire another launch %+v: %v", other, err)
		}
		if got := len(resumesOf(r.rt, token)); got != 0 {
			t.Fatalf("retiring another launch %+v resumed the worker %d times, want none", other, got)
		}
	}
	retired := supervise.ReportWait{Run: reportWait.Run, Generation: reportWait.Generation}
	if err := machine.Handle(t.Context(), supervise.ReportSettled{Claim: token, ReportWait: retired, Retired: true}); err != nil {
		t.Fatalf("retire the exact launch without a receipt: %v", err)
	}
	if got := len(resumesOf(r.rt, token)); got != 1 {
		t.Fatalf("retiring the exact launch resumed the worker %d times, want one", got)
	}
}

func TestReportDispositionReconsidersADeadWorkersRelaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		status     string
		next       bool
		retired    bool
		wantResume int
	}{
		{name: "returned: current work needs a worker", status: report.Returned, wantResume: 1},
		{name: "cancelled: no current work", status: ""},
		{name: "cancelled: a subsequent run needs a worker", status: "", next: true, wantResume: 1},
		{name: "applied before relaunch: no current work", status: report.Applied},
		{name: "applied and retired before relaunch: no current work", status: report.Applied, retired: true},
		{name: "applied before relaunch: a subsequent run needs a worker", status: report.Applied, next: true, wantResume: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, records, run, launch := reportLaunchFixture(t, supervise.Claim{
				Issue: "LEGION-209", Role: claim.RoleImplementer, Token: mustClaimToken(t, "LEGION-209", claim.RoleImplementer),
				Session: "ses-implementer", Generation: 1,
			})
			r := newIssueRig(t)
			client := &relaunchReportDispatch{}
			w := &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION",
				issueLocks: &issuelock.Locks{}, log: quietLogger(),
				completeReport: func(context.Context, record.ReportLaunch, report.Receipt) (string, string, error) {
					return tc.status, "Open the pull request and complete again.", nil
				}}
			r.sup.deps.RetireBoundReports = w.retireBoundReports
			r.sup.deps.ReadReportRetryStart = w.readReportRetryStart
			r.sup.deps.StepStands = w.stepStands
			token, machine := r.ready(claim.RoleImplementer, fake.NewConn())
			held := machine.Claim()
			client.receipt = report.Receipt{ID: "28f8bf62-09bf-4943-9445-64dc5ef99a80", Issue: held.Issue, Run: launch.Run,
				Launch: held.Generation, Session: held.Session, Status: report.Accepted}
			runner := &outbox{pool: pool, records: records, supervisor: r.sup, readRunReport: w.readRunReport, log: quietLogger()}
			w.outboxWake.Store(runner)
			endOrAdvance := func() {
				t.Helper()
				if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
					if tc.next {
						_, err := restartRun(ctx, tx, records, run, token, record.RunEntry{Entry: 4, Task: "Implement the next run."}, time.Now())
						return err
					}
					_, _, err := records.EndRun(ctx, tx, run.Ref, "")
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.status == report.Applied {
				endOrAdvance()
				client.receipt.Status = report.Applied
				if tc.retired {
					if err := runreport.MarkRetired(t.Context(), pool, launch); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := machine.Handle(t.Context(), supervise.RuntimeObservation{Observation: runtime.Observation{
				Locator: *held.Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil && !(tc.status == report.Applied && tc.wantResume == 0 && supervise.StartLeftAlone(err)) {
				t.Fatalf("end the worker process: %v", err)
			}
			if tc.status != report.Applied {
				if got := len(r.rt.CallsOf("Resume")); got != 0 {
					t.Fatalf("runtime resumed %d times with an accepted receipt, want none", got)
				}
				if tc.status != report.Returned {
					endOrAdvance()
				}
				read := mustOutboxRow(t, held.Issue, record.RunReportRead{Run: launch.Run, Launch: launch.Launch, Receipt: client.receipt.ID}, time.Now())
				if err := runner.run(t.Context(), read); err != nil {
					t.Fatalf("execute report read: %v", err)
				}
				drained := make(chan struct{})
				r.sup.drained(token, drained)
				testwait.Returns(t, "supervision to receive the settled report", func() { <-drained })
			}
			if got := len(r.rt.CallsOf("Resume")); got != tc.wantResume {
				t.Fatalf("runtime resumed %d times after disposition, want %d (claim state %s)", got, tc.wantResume, machine.Claim().State)
			}
			if tc.wantResume == 0 {
				if c := machine.Claim(); c.State != supervise.StateQueued || c.Locator != nil ||
					c.Generation != held.Generation || c.Session != held.Session || c.SessionFile != held.SessionFile {
					t.Fatalf("a claim with no remaining work must stay queued on its recorded session without a process: %+v", c)
				}
			}
		})
	}
}

func TestAProductionCheckLookRevivesATesterWithARetiredReportBinding(t *testing.T) {
	t.Parallel()
	productionCheckLookAfterRetiredReportBinding(t, supervise.StateQueued)
}

func TestAPendingProductionCheckLookSurvivesTheDeathOfAPreviouslyBoundTester(t *testing.T) {
	t.Parallel()
	productionCheckLookAfterRetiredReportBinding(t, supervise.StateWorking)
}

func productionCheckLookAfterRetiredReportBinding(t *testing.T, state supervise.ClaimState) {
	t.Helper()
	r := newBuilderRig(t)
	root := checkRoot()
	testingIssue := root
	testingIssue.Phase, testingIssue.Status, testingIssue.LingerUntil = phase.Testing, workflow.PhaseStatus(phase.Testing), nil
	r.put(testingIssue)
	r.openTree(root.Key)

	worker := r.live(root.Key, root.Key, claim.RoleTester)
	worker.State = state
	if state == supervise.StateQueued {
		worker.Locator = nil
	}
	run := seedEntryRun(t, r.pool, root.Key, worker.Role, record.RunEntry{Entry: 3, Task: "Test the change."}, time.Time{})
	launch := reportLaunch(worker, run)
	launch.TaskContext = []byte(`{"phase":"testing"}`)
	giveReportLaunch(t, r.pool, launch)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := r.records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return err
		}
		return record.SetReportLaunchRetired(ctx, tx, launch)
	}); err != nil {
		t.Fatalf("finish the earlier testing run and retire its binding: %v", err)
	}
	r.put(root)
	check := openCheck(root, "a1b2c3d4")
	check.Role = worker.Role
	putProductionCheck(t, r.pool, r.records, check)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		current, found, err := r.records.RunOfClaim(ctx, tx, root.Key, root.Generation, worker.Token)
		if err == nil && found && current.Mark == record.RunOpen {
			return fmt.Errorf("fixture unexpectedly gave the tester an open step run %s", current.Kept.ID)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	w := &workflowRuntime{pool: r.pool, records: r.records, dispatch: &relaunchReportDispatch{}, dispatchProject: "LEGION"}
	r.sup.store, r.sup.deps.RetireBoundReports = r.st, w.retireBoundReports
	r.sup.deps.ReadReportRetryStart = w.readReportRetryStart
	r.sup.deps.LookHolds = w.lookHolds
	r.admitClaims(worker)
	machine, release, found, err := r.sup.MachineOf(r.ctx, worker.Token)
	if err != nil || !found {
		t.Fatalf("load the tester: present=%t, error=%v", found, err)
	}
	defer release()
	if got := machine.Claim(); got.State != state || got.Generation != launch.Launch {
		t.Fatalf("the fixture holds %s at launch %d, want %s at launch %d", got.State, got.Generation, state, launch.Launch)
	}

	row := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: worker.Role,
		Generation: root.Generation, CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt,
		LookID: check.CurrentLookID(), Task: "Production check of " + root.Key}, time.Now())
	row.ID = 105
	if err := r.runner.execute(r.ctx, row); err != nil {
		t.Fatalf("execute the new look's start: %v", err)
	}
	if state == supervise.StateWorking {
		c := machine.Claim()
		if c.Pending == nil || c.Pending.LookID != check.CurrentLookID() || c.Locator == nil ||
			len(r.rt.CallsOf("Resume")) != 0 {
			t.Fatalf("the look must be queued on the original process before it dies: %+v", c.Pending)
		}
		if err := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
			Locator: *c.Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
			t.Fatalf("relaunch the tester that still owes the check look: %v", err)
		}
	}
	if got := len(r.rt.CallsOf("Resume")); got != 1 {
		t.Fatalf("the new look resumed its tester %d times (claim state %s), want one", got, machine.Claim().State)
	}
	pending := machine.Claim().Pending
	if pending == nil || pending.CheckLook.Look != check.Looks || pending.LookID != check.CurrentLookID() {
		t.Fatalf("the resumed tester holds %+v, want the production check look and its id", pending)
	}
}

func TestOutboxCancelsOnlyTheStoppedReportLaunch(t *testing.T) {
	t.Parallel()
	claim := supervise.Claim{Issue: "LEGION-209", Role: claim.RoleImplementer,
		Token: mustClaimToken(t, "LEGION-209", claim.RoleImplementer), Session: "ses-original", Generation: 1}
	pool, records, _, old := reportLaunchFixture(t, claim)
	newer := old
	newer.Launch, newer.Session, newer.BindingID = 2, "ses-newer", "176096cd-a418-45a7-a37d-41c7378f8d12"
	giveReportLaunch(t, pool, newer)

	outage := errors.New("Dispatch is unavailable")
	client := &relaunchReportDispatch{cancelErr: outage}
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, issueLocks: &issuelock.Locks{}, log: quietLogger()}
	runner := &outbox{readRunReport: w.readRunReport}
	action := mustOutboxRow(t, old.Issue, record.RunReportRead{Run: old.Run, Launch: old.Launch, Cancel: true}, time.Now())
	if err := runner.execute(t.Context(), action); !errors.Is(err, outage) || permanentRefusal(action, err) {
		t.Fatalf("cancel during a Dispatch outage = %v, want the row to retry", err)
	}
	read := func(number uint64) record.ReportLaunch {
		t.Helper()
		result, err := store.ReadOnly(t.Context(), pool, "read a report launch after a stop", func(ctx context.Context, tx pgx.Tx) (record.ReportLaunch, error) {
			row, found, err := record.ReadReportLaunch(ctx, tx, old.Run, number)
			if !found && err == nil {
				err = fmt.Errorf("no report launch at %d", number)
			}
			return row, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if read(old.Launch).Retired {
		t.Fatal("the failed cancellation retired the binding")
	}
	client.cancelErr = nil
	for range 2 {
		if err := runner.execute(t.Context(), action); err != nil {
			t.Fatalf("execute the cancellation after Dispatch recovers: %v", err)
		}
	}
	if !read(old.Launch).Retired || read(newer.Launch).Retired || !slices.Equal(client.cancelled, []uint64{1, 1}) {
		t.Fatalf("Dispatch cancellation attempts = %v; want only launch 1 retired after one failure and one success", client.cancelled)
	}
}

type relaunchReportDispatch struct {
	dispatch.Client
	dispatch.RunReports
	receipt   report.Receipt
	retired   bool
	cancelErr error
	cancelled []uint64
}

func (d *relaunchReportDispatch) RetireReportLaunch(context.Context, string, string, uint64) (report.Retirement, error) {
	if d.retired || d.receipt.Status == report.Returned {
		d.retired = true
		return report.Retirement{}, nil
	}
	return report.Retirement{Receipt: &d.receipt}, nil
}

func (d *relaunchReportDispatch) RunReportReceipt(context.Context, string, string, string) (report.Receipt, error) {
	return d.receipt, nil
}

func (d *relaunchReportDispatch) ReturnRunReport(_ context.Context, _, _, _, reason string) error {
	d.receipt.Status, d.receipt.Reason = report.Returned, reason
	return nil
}

func (d *relaunchReportDispatch) CancelReportLaunch(_ context.Context, _, _ string, launch uint64) error {
	d.cancelled = append(d.cancelled, launch)
	if d.cancelErr != nil {
		return d.cancelErr
	}
	d.retired = true
	return nil
}

func TestOutboxRoleMessageAnswersOfTheConfirmedPublishRoute(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-2", record.RoleMessage{Role: "implementer", Body: "CI settled at head"}, time.Now()))
	publisher := &outboxPublisher{err: fmt.Errorf(`publish notice to notifications.role.implementer: listener returned 403 Forbidden: {"reason":"capability","holder":"ses_impl"}: %w`,
		notify.ErrRefusedByHolder{Holder: "ses_impl"})}
	client := &outboxDispatch{}
	runner := &outbox{log: quietLogger(), pool: pool, records: records, notices: publisher, dispatch: client, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute a role message its holder refused: %v", err)
	}
	const denial = `envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish to "notifications.agent.ses_impl"`
	publisher.err = fmt.Errorf(`publish notice to notifications.role.implementer: listener returned 403 Forbidden: {"error":%q}: %w`, denial, notify.ErrPublishDenied{Message: denial})
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute a role message the listener was denied: %v", err)
	}
	publisher.err = fmt.Errorf("publish notice to notifications.role.implementer: listener returned 504 Gateway Timeout: %w", notify.ErrNotDelivered{Reason: notify.ReasonDeliveryFailed, Holder: "ses_impl"})
	var notDelivered notify.ErrNotDelivered
	if err := runner.execute(context.Background(), row); !errors.As(err, &notDelivered) || notDelivered.Reason != notify.ReasonDeliveryFailed {
		t.Fatalf("a role message that the listener could not deliver = %v, want the answer as a failure, retried", err)
	}
	if got := client.messages; len(got) != 0 {
		t.Fatalf("Dispatch messages = %q, want none: a role message posts nothing to the issue", got)
	}
}

func TestOutboxRoleMessageTheListenerRefusesForItsSizeEnds(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	queued := mustOutboxRow(t, "LEGION-2", record.RoleMessage{Role: "implementer", Body: "CI settled at head"}, time.Now())
	fate := func(err error) string {
		switch {
		case err == nil:
			return "finished"
		case permanentRefusal(queued, err):
			return "finished refused"
		default:
			return "retried"
		}
	}
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"the listener's 413 for a message past the max payload", http.StatusRequestEntityTooLarge, listenerTooLarge, "finished refused"},
		{"the listener's 400 for a required field", http.StatusBadRequest, listenerFieldRequired, "finished refused"},
		{"control: the 404 of a role nobody holds", http.StatusNotFound, listenerNoHolder, "finished"},
		{"control: the 503 of a bus that did not answer", http.StatusServiceUnavailable, listenerBusDown, "retried"},
	} {
		listener := newListenerStandIn(t, tc.status, tc.body)
		runner := &outbox{log: quietLogger(), pool: pool, records: records, notices: listener.publisher, dispatch: &outboxDispatch{}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
		err := runner.execute(context.Background(), leasedOutboxRow(t, pool, records, queued))
		if got := fate(err); got != tc.want {
			t.Errorf("a role message answered %s: %s (%v), want %s", tc.name, got, err, tc.want)
		}
	}
}

func TestOutboxNoticeTheListenerRefusesForItselfEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		state   supervise.ClaimState
		session string
		status  int
		body    string
		want    string
	}{
		{"an architect that holds its role, answered the listener's 413", supervise.StateWorking, "ses_live",
			http.StatusRequestEntityTooLarge, listenerTooLarge, "refused"},
		{"an architect that holds its role, answered the listener's 400", supervise.StateWorking, "ses_live",
			http.StatusBadRequest, listenerFieldRequired, "refused"},
		{"an architect that will not hold its role again, answered the listener's 413", supervise.StateFailed, "",
			http.StatusRequestEntityTooLarge, listenerTooLarge, "refused"},
		{"an architect that will not hold its role again, answered the listener's 400", supervise.StateFailed, "",
			http.StatusBadRequest, listenerFieldRequired, "refused"},
		{"control: an architect that relaunches, answered the listener's 404", supervise.StateLaunching, "",
			http.StatusNotFound, listenerNoHolder, "waits"},
		{"control: an architect that will not hold its role again, answered the listener's 404", supervise.StateFailed, "",
			http.StatusNotFound, listenerNoHolder, "finished undelivered"},
		{"control: an architect that holds its role, answered the listener's 504 receipt_timeout", supervise.StateWorking, "ses_live",
			http.StatusGatewayTimeout, listenerReceiptTimeout, "tried again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := newListenerStandIn(t, tc.status, tc.body)
			runner, id, topic := queueNotice(t, listener, tc.state, tc.session)
			row, key := claimedRow(t, runner, id), publishKey(t, runner.pool, id)

			err := runner.execute(ctx, row)
			waits, permanent := errors.Is(err, wait.ErrWaiting), permanentRefusal(row, err)
			runner.settle(ctx, row, err)

			if published := listener.publishes(); len(published) != 1 || published[0].Topic != topic {
				t.Fatalf("UNKNOWN: publishes = %+v, want the notice's one publish to %s, so the listener's answer was met", published, topic)
			}
			_, kept := outboxRowOf(t, runner.pool, id)
			queued := queuedNotices(t, runner.pool)
			switch tc.want {
			case "refused":
				var refused notify.ErrMessageRefused
				if !errors.As(err, &refused) || refused.Status != tc.status || waits || !permanent || kept || len(queued) != 0 {
					t.Fatalf("the run = %v (a wait: %t, refused for good: %t), row kept: %t, notices queued %v; want the listener's %d refusal of the message itself, no wait, the row finished at this run and no copy",
						err, waits, permanent, kept, queued, tc.status)
				}
			case "waits":
				if !errors.Is(err, errNoticeWaits) || !errors.Is(err, notify.ErrNoHolder) || permanent || !kept || len(queued) != 1 {
					t.Fatalf("the run = %v (refused for good: %t), row kept: %t, notices queued %v; want the notice held for its architect, the row kept alone",
						err, permanent, kept, queued)
				}
			case "finished undelivered":
				if err != nil || kept || len(queued) != 0 {
					t.Fatalf("the run = %v, row kept: %t, notices queued %v; want the row finished undelivered with no error and no copy", err, kept, queued)
				}
			case "tried again":
				var notDelivered notify.ErrNotDelivered
				if !errors.As(err, &notDelivered) || waits || permanent || !kept || len(queued) != 1 || strings.Contains(queued[0], "resend_of") {
					t.Fatalf("the run = %v (a wait: %t, refused for good: %t), row kept: %t, notices queued %v; want the answer as a failure, the row kept alone and no copy of it",
						err, waits, permanent, kept, queued)
				}
				runRowAt(t, runner, id, 5*time.Minute)
				if keys, again := publishedKeys(listener), queuedNotices(t, runner.pool); !slices.Equal(keys, []string{key, key}) || !slices.Equal(again, queued) {
					t.Fatalf("after the next run the keys sent are %v and the notices queued %v; want both sends under %s and still %v alone", keys, again, key, queued)
				}
			}
		})
	}
}

func TestEveryKindThatPublishesToARoleEndsOnTheListenersRefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rows := []struct {
		name  string
		kind  record.OutboxKind
		queue func(t *testing.T, listener *listenerStandIn) (*outbox, int64, string)
	}{
		{"a hook prompt", record.OutboxKindHookPrompt, queueHookPrompt},
		{"a phase-ended message", record.OutboxKindPhaseEnded, queuePhaseEnded},
		{"a kept prompt to a claim", record.OutboxKindCapPrompt, queueCapPrompt},
		{"an architect's notice", record.OutboxKindNotice, func(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
			return queueNotice(t, listener, supervise.StateWorking, "ses_live")
		}},
		{"a controller's notice", record.OutboxKindControllerNotice, queueControllerNotice},
		{"a role message", record.OutboxKindRoleMessage, queueRoleMessage},
		{"a saved conflict notice", record.OutboxKindRoleMessage, func(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
			return queueConflictNoticeOn(t, listener.publisher)
		}},
		{"an update round's ask", record.OutboxKindUpdateAsk, queueUpdateAsk},
	}
	answers := []struct {
		name    string
		status  int
		body    string
		refusal string
	}{
		{"the listener's 413 for a message past the max payload", http.StatusRequestEntityTooLarge, listenerTooLarge, listenerTooLargeError},
		{"the listener's 400 for a field it requires", http.StatusBadRequest, listenerFieldRequired, listenerFieldRequiredError},
		{"control: the listener's 503 of a bus that did not answer", http.StatusServiceUnavailable, listenerBusDown, ""},
	}
	for _, kind := range rows {
		for _, answer := range answers {
			t.Run(kind.name+", "+answer.name, func(t *testing.T) {
				listener := newListenerStandIn(t, answer.status, answer.body)
				runner, id, topic := kind.queue(t, listener)
				logs := &syncBuffer{}
				runner.log = jsonLogger(logs)
				queued, ok := outboxRowOf(t, runner.pool, id)
				if !ok || queued.Kind != kind.kind {
					t.Fatalf("UNKNOWN: the outbox holds %v, row %d of kind %q among them: %t; want a %s row", queuedRows(t, runner.pool), id, queued.Kind, ok, kind.kind)
				}
				before, key := queuedRows(t, runner.pool), publishKey(t, runner.pool, id)
				if err := runner.runRow(ctx, queued); err != nil {
					t.Fatalf("run row %d: %v", id, err)
				}

				if published := listener.publishes(); len(published) != 1 || published[0].Topic != topic || published[0].DedupeKey != key {
					t.Fatalf("publishes = %+v, want the row's one publish to %s under %s", published, topic, key)
				}
				refusedLines := loggedLines(t, logs.String(), messageRefusedLine)
				if answer.refusal == "" {
					retried, kept := outboxRowOf(t, runner.pool, id)
					if !kept || retried.Attempts != queued.Attempts+1 || len(refusedLines) != 0 {
						t.Fatalf("after the 503 the row is kept: %t with %d attempts, and the refusal lines are %v; want the row retried on its backoff, %d attempts, and no refusal line",
							kept, retried.Attempts, refusedLines, queued.Attempts+1)
					}
					return
				}
				want := slices.DeleteFunc(slices.Clone(before), func(row string) bool { return strings.HasPrefix(row, fmt.Sprintf("%d ", id)) })
				if left := queuedRows(t, runner.pool); !slices.Equal(left, want) {
					t.Fatalf("the outbox holds %v after the run, want %v: the refused row finished at its run, and no other row written:\n%s", left, want, logs.String())
				}
				errorLines := loggedLines(t, logs.String(), `"level":"ERROR"`)
				if len(errorLines) != 1 || errorLines[0]["msg"] != messageRefusedLine {
					t.Fatalf("the lines at Error are %v, want the one line %q:\n%s", errorLines, messageRefusedLine, logs.String())
				}
				line := errorLines[0]
				for field, want := range map[string]any{"row": float64(id), "kind": string(kind.kind), "issue": queued.Issue, "attempts": float64(queued.Attempts)} {
					if line[field] != want {
						t.Errorf("the refusal line's %s = %v, want %v", field, line[field], want)
					}
				}
				said, _ := line["error"].(string)
				if want := fmt.Sprintf("the message itself is refused (%d: %s)", answer.status, answer.refusal); !strings.Contains(said, topic) || !strings.Contains(said, want) {
					t.Errorf("the refusal line's error = %q, want it to name the topic %s and %q", said, topic, want)
				}
				if failed := loggedLines(t, logs.String(), `"msg":"outbox row failed"`); len(failed) != 0 {
					t.Errorf("logged %v, want no failed row: the refusal line is the row's one line", failed)
				}
			})
		}
	}
	held := map[record.OutboxKind]bool{}
	for _, kind := range rows {
		held[kind.kind] = true
	}
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			if kind.WaitsForRole() != held[kind] {
				t.Errorf("%s: WaitsForRole() = %t, and this test holds a row of it: %t; want a row for every kind that publishes to one role and for no other", kind, kind.WaitsForRole(), held[kind])
			}
		}
	}
}

const (
	listenerTooLargeError      = "too large to publish whole: an envelope of 1573391 bytes against the server's max payload of 1048576 bytes"
	listenerFieldRequiredError = "message is required"
	listenerTooLarge           = `{"error":"` + listenerTooLargeError + `"}`
	listenerFieldRequired      = `{"error":"` + listenerFieldRequiredError + `","expected":["message"]}`
	listenerNoHolder           = `{"error":"no holder for the role","reason":"unclaimed","claim_revision":0}`
	listenerReceiptTimeout     = `{"error":"event evt-1 was not confirmed by its holder within 4s (receipt_timeout)","reason":"receipt_timeout","event_id":"evt-1","dedupe_key":"legion-outbox:1","holder":"ses_live","attempts":2}`
	listenerBusDown            = `{"error":"envoy: the message bus did not answer: context deadline exceeded"}`
)

type listenerStandIn struct {
	url       string
	publisher *notify.HTTPPublisher
	mu        sync.Mutex
	status    int
	body      string
	serve     func(http.ResponseWriter, listenerwire.PublishRequest)
	holders   map[string]string
	published []listenerwire.PublishRequest
	asked     []string
}

func newListenerStandIn(t *testing.T, status int, body string) *listenerStandIn {
	t.Helper()
	listener := &listenerStandIn{status: status, body: body, holders: map[string]string{}}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	listener.url, listener.publisher = server.URL, notify.New(server.URL, "")
	return listener
}

func (l *listenerStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if role, ok := strings.CutPrefix(r.URL.Path, "/v1/roles/"); ok && r.Method == http.MethodGet {
		l.asked = append(l.asked, role)
		if holder, held := l.holders[role]; held {
			_ = json.NewEncoder(w).Encode(map[string]any{"role": role, "holder": holder, "holder_state": notify.StateLive, "last_seen": time.Now().UnixMilli(), "capabilities": []string{}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"error":"role %s is unclaimed","reason":"unclaimed"}`, role)
		return
	}
	var request listenerwire.PublishRequest
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" || json.NewDecoder(r.Body).Decode(&request) != nil {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not found"}`)
		return
	}
	l.published = append(l.published, request)
	if l.serve != nil {
		l.serve(w, request)
		return
	}
	w.WriteHeader(l.status)
	_, _ = io.WriteString(w, l.body)
}

func (l *listenerStandIn) holds(role, session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holders[role] = session
}

func (l *listenerStandIn) topics() (published, asked []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, request := range l.published {
		published = append(published, request.Topic)
	}
	return published, slices.Clone(l.asked)
}

func (l *listenerStandIn) publishes() []listenerwire.PublishRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.published)
}

func claimedRow(t *testing.T, runner *outbox, id int64) record.OutboxRow {
	t.Helper()
	var row record.OutboxRow
	var claimed bool
	if err := store.Transact(context.Background(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, claimed, err = runner.records.ClaimRow(ctx, tx, id, runner.now().UTC(), outboxLease)
		return err
	}); err != nil || !claimed {
		t.Fatalf("claim outbox row %d: claimed %t, %v", id, claimed, err)
	}
	return row
}

func outboxRowOf(t *testing.T, pool *store.Pool, id int64) (record.OutboxRow, bool) {
	t.Helper()
	row := record.OutboxRow{ID: id}
	err := pool.QueryRow(context.Background(), `select kind, issue, attempts from outbox where id = $1`, id).Scan(&row.Kind, &row.Issue, &row.Attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return record.OutboxRow{}, false
	}
	if err != nil {
		t.Fatalf("read outbox row %d: %v", id, err)
	}
	return row, true
}

func publishKey(t *testing.T, pool *store.Pool, id int64) string {
	t.Helper()
	var keyed int64
	var kind record.OutboxKind
	var payload []byte
	var createdAt time.Time
	if err := pool.QueryRow(context.Background(), `select kind, payload, coalesce(case when kind = 'notice' then (payload->>'resend_of')::bigint end, id), created_at
		from outbox where id = $1`, id).Scan(&kind, &payload, &keyed, &createdAt); err != nil {
		t.Fatalf("read the key of outbox row %d: %v", id, err)
	}
	if kind == record.OutboxKindUpdateAsk {
		var ask record.UpdateAsk
		if err := json.Unmarshal(payload, &ask); err != nil {
			t.Fatalf("read the update ask of outbox row %d: %v", id, err)
		}
		if ask.Claim == "" {
			t.Fatalf("the update ask of outbox row %d names no claim", id)
		}
		return record.UpdateAskKey(ask.Claim, id, createdAt)
	}
	return record.OutboxPublishKey(keyed, createdAt)
}

func queuedRows(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select id, kind, issue, next_at from outbox where "+notStateRows+" order by id")
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var id int64
		var kind, issue string
		var due time.Time
		err := row.Scan(&id, &kind, &issue, &due)
		return fmt.Sprintf("%d %s on %s due %s", id, kind, issue, due.UTC().Format(time.RFC3339)), err
	})
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	return queued
}

func queueHookPrompt(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	runner, _, pool := hookRunner(t, listener.publisher)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", firedHook, time.Now().Add(-time.Minute)))
	return runner, noticeRowID(t, pool), notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer))
}

func queuePhaseEnded(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	runner, _, pool := waitingRunner(t, listener.publisher)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", endedByTheWait, time.Now().Add(-time.Minute)))
	return runner, noticeRowID(t, pool), notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleTester))
}

func queueCapPrompt(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	runner, _, pool := runnerIn(t, phase.Reviewing, "needs_review", listener.publisher, quietLogger())
	holdSlot(t, pool, "LEGION-208")
	reviewer := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.CapPrompt{Role: claim.RoleReviewer, Claim: reviewer,
		Body: "Review this change at the pull request's new head."},
		time.Now().Add(-time.Minute)))
	return runner, noticeRowID(t, pool), notify.RoleTopicPrefix + string(reviewer)
}

func queueNotice(t *testing.T, listener *listenerStandIn, state supervise.ClaimState, session string) (*outbox, int64, string) {
	t.Helper()
	return queueNoticeOn(t, listener, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, state, session)
}

func queueNoticeOn(t *testing.T, listener *listenerStandIn, issue string, notice record.Notice, state supervise.ClaimState, session string) (*outbox, int64, string) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", state, session)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, notice, time.Now()))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: listener.publisher, supervisor: sup,
		project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	return runner, noticeRowID(t, pool), architectTopic(t, "LEGION-1")
}

func queueControllerNotice(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	listener.holds(legionController, "ses_controller")
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, time.Now()))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: listener.publisher,
		project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	return runner, noticeRowID(t, pool), controllerRoleTopic
}

func queueRoleMessage(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	runner, sup, pool := hookRunner(t, listener.publisher)
	startedClaim(t, sup, claim.RoleImplementer)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role: string(token), Body: "CI settled at head"}, time.Now().Add(-time.Minute)))
	return runner, noticeRowID(t, pool), notify.RoleTopicPrefix + string(token)
}

func queuePauseHeldRoleMessage(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	ctx := context.Background()
	runner, id, topic := queueRoleMessage(t, listener)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	var pause int64
	if err := runner.pool.QueryRow(ctx, `insert into project_pauses (project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
		values ('LEGION', now() - interval '1 hour', 'operator', 'a pause of the test', now() - interval '10 minutes', 'operator', '') returning id`).Scan(&pause); err != nil {
		t.Fatalf("record a pause: %v", err)
	}
	if _, err := runner.pool.Exec(ctx, `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as)
		values ($1, 'LEGION', $2, 'LEGION-208', 'implementer', now() - interval '50 minutes', now() - interval '50 minutes', $3)`,
		pause, string(token), string(store.PauseStopStopped)); err != nil {
		t.Fatalf("record pause %d's stop of %s: %v", pause, token, err)
	}
	if _, err := runner.pool.Exec(ctx, `update outbox set held_by_pause = $2 where id = $1`, id, pause); err != nil {
		t.Fatalf("mark row %d held by pause %d: %v", id, pause, err)
	}
	if owed, err := runner.heldMessageOwed(ctx, record.OutboxRow{ID: id, Issue: "LEGION-208", HeldByPause: pause}, runner.supervisedClaim(token)); err != nil || owed != pause {
		t.Fatalf("UNKNOWN: the held row is owed under pause %d (%v), want pause %d, so it waits on a role nobody holds", owed, err, pause)
	}
	return runner, id, topic
}

func queueUpdateAsk(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	runner, sup, pool := hookRunner(t, listener.publisher)
	tester := mustClaimToken(t, "LEGION-208", claim.RoleTester)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: tester, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleTester, State: supervise.StateQueued, UpdateRound: askedRound}); err != nil {
		t.Fatalf("create the tester's claim: %v", err)
	}
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.UpdateAsk{Role: claim.RoleTester, Claim: tester, Round: askedRound, Pod: askedPod, Text: askedText},
		time.Now().Add(-time.Minute)))
	return runner, noticeRowID(t, pool), notify.RoleTopicPrefix + string(tester)
}

func startedClaim(t *testing.T, sup *supervisor, role claim.Role) *supervise.Machine {
	t.Helper()
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", role), Project: "legion",
		Tree: "LEGION-208", Issue: "LEGION-208", Role: role, State: supervise.StateQueued})
	if err != nil {
		t.Fatalf("create the %s's claim: %v", role, err)
	}
	return machine
}

func TestOutboxRoleMessageToASupervisedClaimIsPublished(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := &outboxPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	startedClaim(t, sup, claim.RoleImplementer)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
		record.RoleMessage{Role: string(token), Body: "CI settled at head"}, time.Now().Add(-time.Minute)))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("drain the role message: %v", err)
	}

	published := publisher.publishes()
	if len(published) != 1 || published[0].topic != notify.RoleTopicPrefix+string(token) || published[0].message != "CI settled at head" {
		t.Fatalf("publishes = %#v, want the one message to %s", published, notify.RoleTopicPrefix+string(token))
	}
	if left := outboxRows(t, pool); left != 0 {
		t.Fatalf("outbox rows left = %d, want the message finished", left)
	}
}

func TestOutboxRoleMessagesToOneRoleArriveOldestFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := &outboxPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleImplementer, State: supervise.StateWorking}); err != nil {
		t.Fatalf("create the working implementer: %v", err)
	}
	queue := func(role claim.Token, body string) record.OutboxRow {
		t.Helper()
		row := mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role: string(role), Body: body}, time.Now().Add(-time.Minute))
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			row.ID, err = runner.records.EnqueueID(ctx, tx, row)
			return err
		}); err != nil {
			t.Fatalf("queue the role message %q: %v", body, err)
		}
		return row
	}
	older := queue(token, "CI settled at head: the older list")
	tester := queue(mustClaimToken(t, "LEGION-208", claim.RoleTester), "CI settled at head: the tester's list")
	newer := queue(token, "CI settled at head: the newer list")

	if err := runner.execute(ctx, newer); !wait.OnlyRoutine(err) {
		t.Fatalf("the newer row's run while the older row is queued = %v, want a routine wait", err)
	}
	if err := runner.execute(ctx, tester); err != nil {
		t.Fatalf("the tester's row's run = %v, want it delivered: no older row of its role is queued", err)
	}
	if err := runner.execute(ctx, older); err != nil {
		t.Fatalf("the older row's run = %v, want it delivered", err)
	}
	if _, err := pool.Exec(ctx, `delete from outbox where id = $1`, older.ID); err != nil {
		t.Fatalf("finish the older row: %v", err)
	}
	if err := runner.execute(ctx, newer); err != nil {
		t.Fatalf("the newer row's run once the older row finished = %v, want it delivered", err)
	}
	var bodies []string
	for _, published := range publisher.publishes() {
		bodies = append(bodies, published.message)
	}
	if want := []string{"CI settled at head: the tester's list", "CI settled at head: the older list", "CI settled at head: the newer list"}; !slices.Equal(bodies, want) {
		t.Fatalf("published %q, want %q: the implementer's newest list last", bodies, want)
	}
}

func TestOutboxGateSeedAppliesApprovedFactAndReturnsApprovalFailure(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	handler := &outboxFactHandler{}
	row := mustOutboxRow(t, "LEGION-208", record.GateSeed{ArtifactID: "artifact-208", Version: 3}, time.Now())
	version := new(int)
	*version = 3
	client := &outboxDispatch{approval: dispatch.Approval{State: "approved", LatestVersion: 3, Version: version, By: dispatch.Actor{Kind: "user", ID: "alice"}}}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, handlers: []intake.Handler{handler}, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute gate seed: %v", err)
	}
	if got := handler.facts(); len(got) != 1 || got[0] != (intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 3, Latest: 3,
		Actor: dispatch.Actor{Kind: "user", ID: "alice"}}) {
		t.Fatalf("gate facts = %#v, want approved artifact naming who approved it", got)
	}

	client.approvalErr = errors.New("Dispatch unavailable")
	if err := runner.execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "Dispatch unavailable") {
		t.Fatalf("gate seed failure = %v, want approval failure", err)
	}
}

func TestOutboxGateSeedRaisesTheGateToTheVersionDispatchHolds(t *testing.T) {
	t.Parallel()
	two, one, reason := 2, 1, "name the rollback path"
	bob := dispatch.Actor{Kind: "user", ID: "bob"}
	for _, tc := range []struct {
		name     string
		approval dispatch.Approval
		want     intake.DispatchArtifact
	}{
		{name: "approved at the later version", approval: dispatch.Approval{State: "approved", LatestVersion: 2, Version: &two, By: bob},
			want: intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 2, Latest: 2, Actor: bob}},
		{name: "approved at the registered version only", approval: dispatch.Approval{State: "stale", LatestVersion: 2, Version: &one, By: bob},
			want: intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactVersion, Version: 2, Latest: 2}},
		{name: "changes requested at the later version", approval: dispatch.Approval{State: "changes_requested", LatestVersion: 2, Version: &two, Reason: &reason, By: bob},
			want: intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactChangesRequested, Version: 2, Latest: 2, Reason: reason, Actor: bob}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			handler := &outboxFactHandler{}
			row := mustOutboxRow(t, "LEGION-208", record.GateSeed{ArtifactID: "artifact-208", Version: 1}, time.Now())
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: record.NewStore(), dispatch: &outboxDispatch{approval: tc.approval}, handlers: []intake.Handler{handler}, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("execute gate seed: %v", err)
			}
			if got := handler.facts(); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("gate facts = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestOutboxGateSeedAppliesAChangesRequestWithItsMark(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	handler := &outboxFactHandler{}
	reason := "name the rollback path"
	reviewed := time.Date(2026, 10, 23, 17, 0, 0, 0, time.UTC)
	client := &outboxDispatch{approval: dispatch.Approval{State: "changes_requested", LatestVersion: 3, Version: new(3), Reason: &reason, At: reviewed, Seq: 9}}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: record.NewStore(), dispatch: client, handlers: []intake.Handler{handler}, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	seed := func() {
		t.Helper()
		if err := runner.execute(context.Background(), mustOutboxRow(t, "LEGION-208", record.GateSeed{ArtifactID: "artifact-208", Version: 3}, time.Now())); err != nil {
			t.Fatalf("execute gate seed: %v", err)
		}
	}
	seed()
	seed()
	first := intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactChangesRequested, Version: 3, Latest: 3, Reason: reason,
		Mark: record.EventMark{Seq: 9, At: reviewed}}
	if got := handler.facts(); len(got) != 1 || got[0] != first {
		t.Fatalf("gate facts after two seeds of one review = %#v, want the changes request once: %#v", got, first)
	}
	client.approval.Seq, client.approval.At = 12, reviewed.Add(time.Minute)
	seed()
	if got := handler.facts(); len(got) != 2 || got[1].(intake.DispatchArtifact).Mark.Seq != 12 {
		t.Fatalf("gate facts after a seed that read a newer review = %#v, want that review as a second fact", got)
	}
}

func TestTheGateSeedResetsAGateAboveTheVersionDispatchHolds(t *testing.T) {
	t.Parallel()
	reason := "name the rollback path"
	for _, tc := range []struct {
		name     string
		approval dispatch.Approval
		open     bool
		told     int
	}{
		{name: "approved at Dispatch's version", approval: dispatch.Approval{State: "approved", LatestVersion: 4, Version: new(4), Seq: 9,
			By: dispatch.Actor{Kind: "user", ID: "alice"}}, open: true},
		{name: "changes requested at Dispatch's version", approval: dispatch.Approval{State: "changes_requested", LatestVersion: 4, Version: new(4), Reason: &reason, Seq: 9}, told: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			ctx := context.Background()
			putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 1,
				Status: "in_progress", Rank: "U", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 7})
			}); err != nil {
				t.Fatalf("seed the gate above Dispatch's version: %v", err)
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, dispatch: &outboxDispatch{approval: tc.approval},
				handlers: []intake.Handler{engine}, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.execute(ctx, mustOutboxRow(t, "LEGION-208", record.GateSeed{ArtifactID: "artifact-208", Version: 7, Generation: 1}, time.Now())); err != nil {
				t.Fatalf("execute gate seed: %v", err)
			}
			var gate *record.DesignGate
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				gates, err := records.GatesOf(ctx, tx, "LEGION-208")
				gate = record.SpecGate(gates)
				return err
			}); err != nil || gate == nil {
				t.Fatalf("read the gate: %#v, %v", gate, err)
			}
			open := gate.ApprovedVersion != nil && *gate.ApprovedVersion == gate.LatestVersion
			if gate.LatestVersion != 4 || open != tc.open {
				t.Fatalf("gate after the seed = %#v, want it at Dispatch's version 4 with open=%t", gate, tc.open)
			}
			var told int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'notice' and issue = 'LEGION-208' and payload->>'kind' = 'design-changes-requested'`).Scan(&told); err != nil || told != tc.told {
				t.Fatalf("design-changes-requested notices = %d, %v; want %d", told, err, tc.told)
			}
		})
	}
}

func TestOutboxLingerAppliesExpirationAndReturnsHandlerFailure(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	handler := &outboxFactHandler{}
	row := mustOutboxRow(t, "LEGION-208", record.LingerClose{Generation: 7}, time.Now())
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", handlers: []intake.Handler{handler}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute linger close: %v", err)
	}
	if got := handler.facts(); len(got) != 1 || got[0] != (intake.LingerExpired{Issue: "LEGION-208", Generation: 7}) {
		t.Fatalf("linger facts = %#v, want expiration", got)
	}

	runner.handlers = []intake.Handler{&outboxFactHandler{err: errors.New("record unavailable")}}
	failingRow := mustOutboxRow(t, "LEGION-208", record.LingerClose{Generation: 8}, time.Now())
	if err := runner.execute(context.Background(), failingRow); err == nil || !strings.Contains(err.Error(), "record unavailable") {
		t.Fatalf("linger failure = %v, want handler failure", err)
	}
}

func TestOutboxWorkspaceRemovalUsesDeterministicLocationAndReturnsFailure(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	until := time.Now().Add(-time.Minute)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 2, Status: "done", LingerUntil: &until}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	row := mustOutboxRow(t, issue.Key, record.WorkspaceRemove{Linger: issue.Generation}, time.Now())
	var removed workspace.Workspace
	var runner *outbox
	runner = &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, project: "legion", log: quietLogger(),
		stateDir: t.TempDir(),
		acts: outboxActs{remove: func(_ context.Context, got workspace.Workspace, store sync.Locker) error {
			removed = got
			shared, release := runner.provisions.stores.take(got.Clone, runner.acts.CloneLockAcross)
			if store != sync.Locker(shared) {
				release()
				t.Errorf("the removal was handed store lock %p, want its repository's %p", store, shared)
			} else if !takenFree(lockBeside(shared, release)) {
				t.Error("the removal was handed its repository's store lock held, want it free for workspace.Remove to take")
			}
			return nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("execute workspace removal: %v", err)
	}
	if want, _ := workspace.Location(runner.stateDir, ghrepo.MustParse(issue.Repo), row.Issue); removed != want {
		t.Fatalf("removed workspace = %#v, want %#v", removed, want)
	}

	runner.acts = outboxActs{remove: func(context.Context, workspace.Workspace, sync.Locker) error { return errors.New("remove failed") }}
	if err := runner.execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "remove failed") {
		t.Fatalf("workspace removal failure = %v, want remove failure", err)
	}
}

func TestOutboxSuperviseStartsEndsRestartsClosesAndDeduplicatesDelivery(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	provisioned := 0
	runner := &outbox{log: quietLogger(),
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			provisioned++
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RolePlanner, Task: "Plan it.", Generation: issue.Generation}, time.Now())
	row.ID = 57

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("start claim: %v", err)
	}
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("repeat start delivery: %v", err)
	}
	token, err := claim.NewToken("legion", issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, found := sup.Machine(token)
	if !found {
		t.Fatal("supervisor has no created planner claim")
	}
	if got := machine.Claim(); got.State != supervise.StateLaunching || got.Pending == nil || got.Pending.ID != "outbox:57" || provisioned != 1 || len(runtime.CallsOf("Spawn")) != 1 {
		t.Fatalf("started claim = %+v, provisions=%d spawns=%d", got, provisioned, len(runtime.CallsOf("Spawn")))
	}
	if err := machine.Handle(context.Background(), supervise.RequestRegister{Claim: token, Generation: 1, Session: "ses-plan", SessionFile: "/tmp/plan.jsonl"}); err != nil {
		t.Fatalf("register planner: %v", err)
	}
	if err := machine.Handle(context.Background(), supervise.RequestReady{Claim: token, Generation: 1, Session: "ses-plan"}); err != nil {
		t.Fatalf("ready planner: %v", err)
	}
	if err := runner.execute(context.Background(), mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "end_session", Tree: issue.Tree, Role: claim.RolePlanner, Generation: issue.Generation}, time.Now())); err != nil {
		t.Fatalf("end the planner's session: %v", err)
	}
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Locator != nil || got.Session != "ses-plan" {
		t.Fatalf("planner after its session ended = %+v, want queued with its session kept", got)
	}
	if err := runner.execute(context.Background(), mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RolePlanner, Generation: issue.Generation}, time.Now())); err != nil {
		t.Fatalf("resume planner: %v", err)
	}
	if len(runtime.CallsOf("Resume")) != 1 {
		t.Fatalf("resume calls = %d, want one", len(runtime.CallsOf("Resume")))
	}
	until := time.Now().Add(-time.Minute)
	issue.Phase, issue.Status, issue.LingerUntil = phase.Done, "done", &until
	putOutboxIssue(t, pool, records, issue)
	if err := runner.execute(context.Background(), mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "tree_close", Tree: issue.Tree, Role: claim.RolePlanner, Generation: issue.Generation, Linger: issue.Generation}, time.Now())); err != nil {
		t.Fatalf("close the planner's tree: %v", err)
	}
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Locator != nil {
		t.Fatalf("claim after its tree's close = %+v, want queued without a process", got)
	}
}

func TestAStepStopEndsTheClaimsSessionAndKeepsIt(t *testing.T) {
	t.Parallel()
	for _, op := range []record.SuperviseOp{"step_stop", "end_session"} {
		t.Run(string(op), func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
			putOutboxIssue(t, pool, records, issue)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			runner := &outbox{log: quietLogger(), dispatchProject: "LEGION",
				pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				}},
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
				now: time.Now,
			}
			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Task: "Test it.", Generation: issue.Generation}, time.Now())
			start.ID = 57
			if err := runner.execute(ctx, start); err != nil {
				t.Fatalf("start the tester: %v", err)
			}
			token, err := claim.NewToken("legion", issue.Key, claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			machine, found := sup.Machine(token)
			if !found {
				t.Fatal("the supervisor has no tester claim")
			}
			if err := machine.Handle(ctx, supervise.RequestRegister{Claim: token, Generation: 1, Session: "ses-test", SessionFile: "/tmp/test.jsonl"}); err != nil {
				t.Fatalf("register the tester: %v", err)
			}
			if err := machine.Handle(ctx, supervise.RequestReady{Claim: token, Generation: 1, Session: "ses-test"}); err != nil {
				t.Fatalf("ready the tester: %v", err)
			}
			live := machine.Claim()
			if live.Locator == nil {
				t.Fatal("the tester has no live process to stop")
			}
			issue.Phase, issue.Hold = phase.Held, &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped}
			putOutboxIssue(t, pool, records, issue)
			stop := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: op, Tree: issue.Tree, Role: claim.RoleTester, Generation: issue.Generation,
				Reason: "task a of LEGION-208 was stopped by its owner"}, time.Now())
			stop.ID = 58
			if err := runner.execute(ctx, stop); err != nil {
				t.Fatalf("run the %s row: %v", op, err)
			}
			stops := rt.CallsOf("Stop")
			if got := machine.Claim(); got.State != supervise.StateQueued || got.Locator != nil ||
				got.Generation != live.Generation || got.Session != live.Session || got.SessionFile != live.SessionFile ||
				len(stops) != 1 || stops[0].Locator.Claim != token || stops[0].Locator.Incarnation != live.Locator.Incarnation {
				t.Fatalf("after the %s row the tester is %+v, stop calls %+v, want its exact process stopped once and its session kept", op, got, stops)
			}
		})
	}
}

func TestAStartOnALingeringTreeResumesNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	until := time.Now().Add(time.Hour)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &until}
	putOutboxIssue(t, pool, records, root)
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"}
	putOutboxIssue(t, pool, records, child)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", child.Key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Key, Issue: child.Key, Role: claim.RoleTester, Generation: 1,
		State: supervise.StateQueued, Session: "ses_tester", SessionFile: "/sessions/tester.jsonl"})
	if err != nil {
		t.Fatal(err)
	}
	provisioned := 0
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), log: quietLogger(), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			provisioned++
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-209"}, nil
		}},
	}
	start := mustOutboxRow(t, child.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, Task: "Carry on testing."}, time.Now())
	start.ID = 57

	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("start on the lingering tree = %v, want finished without acting", err)
	}
	if got := machine.Claim(); got.State != supervise.StateQueued || got.LastStartRow != 0 || len(rt.CallsOf("Resume")) != 0 || provisioned != 0 {
		t.Fatalf("tester after a start on the lingering tree = %s with last start %d, %d resumes and %d provisions, want queued, no start recorded, none and none",
			got.State, got.LastStartRow, len(rt.CallsOf("Resume")), provisioned)
	}
	root.LingerUntil = nil
	putOutboxIssue(t, pool, records, root)
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("start once the tree runs again: %v", err)
	}
	if got := machine.Claim(); got.LastStartRow != 57 || len(rt.CallsOf("Resume")) != 1 || provisioned != 1 {
		t.Fatalf("tester once the tree runs again = %s with last start %d, %d resumes and %d provisions, want resumed by row 57 after one provision",
			got.State, got.LastStartRow, len(rt.CallsOf("Resume")), provisioned)
	}
}

func TestOutboxStartRelaunchesAFailedClaim(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateQueued,
	})
	if err != nil {
		t.Fatalf("create implementer claim: %v", err)
	}
	runtime.ScriptSpawn(fake.SpawnResult{Err: errors.New("pane launch failed")}, fake.SpawnResult{Err: errors.New("pane launch failed")})
	_ = machine.Handle(context.Background(), supervise.RequestSpawn{Claim: token})
	if got := machine.Claim().State; got != supervise.StateExhausted {
		t.Fatalf("claim state = %s, want exhausted", got)
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Task: "Continue. Reason: retry held phase.", Generation: issue.Generation}, time.Now())
	row.ID = 91

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("start the failed claim: %v", err)
	}
	if got := machine.Claim(); got.State != supervise.StateLaunching || got.Budgets != (supervise.Budgets{}) || got.Pending == nil || got.Pending.ID != "outbox:91" {
		t.Fatalf("retried claim = %+v, want launching with fresh budgets and the retry task pending", got)
	}
}

func TestAResumeStartGivesAClaimHoldingThePhasesTaskThatTaskOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		hold func(t *testing.T, machine *supervise.Machine, token claim.Token, rt *fake.Runtime)
	}{
		{name: "failed", hold: failTheClaim},
		{name: "queued by the tree's close", hold: func(t *testing.T, machine *supervise.Machine, token claim.Token, rt *fake.Runtime) {
			failTheClaim(t, machine, token, rt)
			if err := machine.Handle(context.Background(), supervise.RequestTreeClose{Claim: token}); err != nil {
				t.Fatalf("close the failed claim's tree: %v", err)
			}
		}},
		{name: "booting", hold: func(*testing.T, *supervise.Machine, claim.Token, *fake.Runtime) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			ctx := context.Background()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
			putOutboxIssue(t, pool, records, issue)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			token, err := claim.NewToken("legion", issue.Key, claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleTester, State: supervise.StateQueued})
			if err != nil {
				t.Fatal(err)
			}
			if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: token, Task: "Test it.", ID: "outbox:40", Phase: phase.Testing, Generation: 1}); err != nil {
				t.Fatalf("queue the tester's task: %v", err)
			}
			tc.hold(t, machine, token, rt)
			if got := machine.Claim().Pending; got == nil || got.ID != "outbox:40" {
				t.Fatalf("tester's pending task = %+v, want it holding outbox:40", got)
			}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				}},
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
				now: time.Now,
			}
			end := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "end_session", Tree: issue.Tree, Role: claim.RoleTester, Generation: 1}, time.Now())
			end.ID = 60
			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing,
				Task: "Carry on testing.", ResumeTask: true}, time.Now())
			start.ID = 92

			if err := runner.execute(ctx, end); err != nil {
				t.Fatalf("end the tester's session: %v", err)
			}
			if err := runner.execute(ctx, start); err != nil {
				t.Fatalf("resume start = %v, want it finished with the held task left to go", err)
			}
			if err := runner.execute(ctx, end); err != nil {
				t.Fatalf("replay the older end after the start: %v, want it finished as superseded", err)
			}
			if got := machine.Claim(); got.State != supervise.StateLaunching || got.Pending == nil || got.Pending.ID != "outbox:40" || got.Pending.Task != "Test it." {
				t.Fatalf("tester after the resume start = %s holding %+v, want launching holding outbox:40 alone", got.State, got.Pending)
			}
		})
	}
}

func failTheClaim(t *testing.T, machine *supervise.Machine, token claim.Token, rt *fake.Runtime) {
	t.Helper()
	rt.ScriptSpawn(fake.SpawnResult{Err: errors.New("pane launch failed")}, fake.SpawnResult{Err: errors.New("pane launch failed")})
	_ = machine.Handle(context.Background(), supervise.RequestSpawn{Claim: token})
	if got := machine.Claim().State; got != supervise.StateExhausted {
		t.Fatalf("tester after its launches failed = %s, want exhausted", got)
	}
}

func TestAResumeStartDeliversItsTaskUnlessTheClaimHoldsTheOneItResumes(t *testing.T) {
	t.Parallel()
	confirmed := time.Now().Add(-time.Minute)
	for _, tc := range []struct {
		name  string
		claim supervise.Claim
		takes bool
	}{
		{name: "a held task of an earlier phase", claim: supervise.Claim{State: supervise.StateQueued,
			Pending: &supervise.Delivery{ID: "outbox:30", Task: "Implement it.", Generation: 1, Phase: phase.Implementing}}},
		{name: "a held task of an earlier generation", claim: supervise.Claim{State: supervise.StateQueued,
			Pending: &supervise.Delivery{ID: "outbox:30", Task: "Run the retro.", Generation: 0, Phase: phase.Retro}}},
		{name: "a confirmed task of a session that ended", claim: supervise.Claim{State: supervise.StateQueued, Session: "ses_impl", SessionFile: "/sessions/impl.jsonl",
			Pending: &supervise.Delivery{ID: "outbox:30", Task: "Run the retro.", Generation: 1, Phase: phase.Retro, ConfirmedAt: confirmed}}, takes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			ctx := context.Background()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Retro, Generation: 1, Status: "retro"}
			putOutboxIssue(t, pool, records, issue)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			held := tc.claim
			held.Token, held.Project, held.Tree, held.Issue, held.Role = token, "legion", issue.Tree, issue.Key, claim.RoleImplementer
			machine, _, err := createPinnedForTest(t, sup, ctx, held)
			if err != nil {
				t.Fatal(err)
			}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
				acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
				}},
			}
			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Retro,
				Task: "Carry on the retro.", ResumeTask: true}, time.Now())
			start.ID = 92

			err = runner.execute(ctx, start)
			if tc.takes {
				if got := machine.Claim().Pending; err != nil || got == nil || got.ID != "outbox:92" || got.Task != "Carry on the retro." {
					t.Fatalf("resume start = %v, the claim holding %+v; want the claim to take the start's own task outbox:92", err, got)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "deliver to claim") {
				t.Fatalf("resume start = %v, want it to deliver its own task and be retried until the claim takes it", err)
			}
		})
	}
}

func TestAResumeStartMeetingATaskADeathTookBackDeliversNothingMore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state supervise.ClaimState
	}{
		{name: "relaunching after the death", state: supervise.StateLaunching},
		{name: "held after deaths kept coming", state: supervise.StateFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			ctx := context.Background()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 2, Status: "in_progress"}
			putOutboxIssue(t, pool, records, issue)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			interrupted := supervise.Delivery{ID: "interrupted-task", Task: "Implement it.", Phase: phase.Implementing, Generation: issue.Generation,
				QueuedAt: time.Now(), DeliveredAt: time.Now(), Interrupted: true}
			held := supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: tc.state,
				Generation: 3, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl", Pending: &interrupted}
			if tc.state == supervise.StateFailed {
				held.Budgets = supervise.Budgets{Deaths: 3}
			}
			machine, _, err := createPinnedForTest(t, sup, ctx, held)
			if err != nil {
				t.Fatal(err)
			}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: issue.Generation, Phase: phase.Implementing,
				Task: "Carry on implementing.", ResumeTask: true}, time.Now())
			start.ID = 92

			if err := runner.execute(ctx, start); err != nil {
				t.Fatalf("resume start = %v, want it finished with the interrupted task left to go", err)
			}
			if got := machine.Claim(); got.State != supervise.StateLaunching || got.Pending == nil || got.Pending.ID != interrupted.ID || !got.Pending.Interrupted {
				t.Fatalf("implementer after the resume start = %s holding %+v, want launching with the interrupted task alone", got.State, got.Pending)
			}
		})
	}
}

func TestAResumeStartHoldsBackItsTaskForTheTurnTheClaimIsWorking(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Retro, Generation: 1, Status: "retro"}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
		State: supervise.StateWorking, Session: "ses_impl", SessionFile: "/sessions/impl.jsonl",
		Pending: &supervise.Delivery{ID: "outbox:30", Task: "Run the retro.", Generation: 1, Phase: phase.Retro, ConfirmedAt: time.Now().Add(-time.Minute)}})
	if err != nil {
		t.Fatal(err)
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Retro,
		Task: "Carry on the retro.", ResumeTask: true}, time.Now())
	start.ID = 92

	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("resume start = %v, want it finished with the working turn's task left alone", err)
	}
	if got := machine.Claim(); got.State != supervise.StateWorking || got.Pending == nil || got.Pending.ID != "outbox:30" {
		t.Fatalf("implementer after the resume start = %s holding %+v, want working on outbox:30", got.State, got.Pending)
	}
}

func TestALingerExpiryRowAfterReadmissionActsOnNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	removals := 0
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
			remove: func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil },
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing,
		Task: "Carry on testing.", ResumeTask: true}, time.Now())); err != nil {
		t.Fatalf("the new run's start: %v", err)
	}
	token, err := claim.NewToken("legion", issue.Key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	machine, _ := sup.Machine(token)

	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "tree_close", Tree: issue.Tree, Role: claim.RoleTester, Generation: 1, Linger: 1}, time.Now())); err != nil {
		t.Fatalf("the late tree close = %v, want it finished without acting", err)
	}
	if got := machine.Claim(); got.State != supervise.StateLaunching || got.Pending == nil || len(rt.CallsOf("Release")) != 0 {
		t.Fatalf("tester after the late tree close = %s holding %+v with %d releases, want launching with its task, none", got.State, got.Pending, len(rt.CallsOf("Release")))
	}
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.WorkspaceRemove{Linger: 1}, time.Now())); err != nil {
		t.Fatalf("the late workspace removal = %v, want it finished without acting", err)
	}
	if removals != 0 {
		t.Fatalf("workspace removals after re-admission = %d, want none", removals)
	}
}

func TestAnEarlierLingersRowsActOnNothingInALaterLinger(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	until := time.Now().Add(2 * time.Hour)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Done, Generation: 4, Status: "done", Rank: "U", LingerUntil: &until}
	putOutboxIssue(t, pool, records, root)
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"}
	putOutboxIssue(t, pool, records, child)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", child.Key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Key, Issue: child.Key, Role: claim.RoleTester, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	removals := 0
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: outboxTreeStore(t, pool, root.Key), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts:          outboxActs{remove: func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil }},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	closeOf := func(linger uint64) record.OutboxRow {
		return mustOutboxRow(t, child.Key, record.SuperviseRequest{Op: "tree_close", Tree: root.Key, Role: claim.RoleTester, Generation: child.Generation, Linger: linger}, time.Now())
	}
	removalOf := func(linger uint64) record.OutboxRow {
		return mustOutboxRow(t, child.Key, record.WorkspaceRemove{Linger: linger}, time.Now())
	}

	for _, row := range []record.OutboxRow{closeOf(3), removalOf(3)} {
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("the first linger's %s row in the second linger = %v, want it finished without acting", row.Kind, err)
		}
	}
	if got := machine.Claim().State; got != supervise.StateQueued || removals != 0 || len(rt.CallsOf("Release")) != 0 {
		t.Fatalf("after the first linger's rows: tester %s, %d removals, %d releases; want it untouched", got, removals, len(rt.CallsOf("Release")))
	}
	for _, row := range []record.OutboxRow{closeOf(4), removalOf(4)} {
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("the second linger's %s row: %v", row.Kind, err)
		}
	}
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Locator != nil || removals != 1 {
		t.Fatalf("after the second linger's rows: tester %+v, %d removals; want it queued and the workspace removed", got, removals)
	}
}

func TestAWorkspaceRemovalOfATreeTheIssueLeftActsOnNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	until := time.Now().Add(2 * time.Hour)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Done, Generation: 4, Status: "done", Rank: "U", LingerUntil: &until}
	putOutboxIssue(t, pool, records, root)
	parent := root.Key
	adopted := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "adopted", Phase: phase.Planning, Generation: 5, Status: "in_progress", Rank: "V"}
	putOutboxIssue(t, pool, records, adopted)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	removals := 0
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: outboxTreeStore(t, pool, root.Key), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts:          outboxActs{remove: func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil }},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}

	if err := runner.execute(ctx, mustOutboxRow(t, adopted.Key, record.WorkspaceRemove{Linger: root.Generation, Tree: adopted.Key}, time.Now())); err != nil {
		t.Fatalf("the former tree's removal = %v, want it finished without acting", err)
	}
	if removals != 0 {
		t.Fatalf("workspace removals after the former tree's row = %d, want none", removals)
	}
	if err := runner.execute(ctx, mustOutboxRow(t, adopted.Key, record.WorkspaceRemove{Linger: root.Generation, Tree: root.Key}, time.Now())); err != nil {
		t.Fatalf("the new tree's removal: %v", err)
	}
	if removals != 1 {
		t.Fatalf("workspace removals after the new tree's row = %d, want the workspace removed", removals)
	}
}

func TestAWorkspaceRemovalWaitsForTheTreeClose(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	until := time.Now().Add(-time.Minute)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Done, Generation: 3, Status: "done", Rank: "U", LingerUntil: &until}
	putOutboxIssue(t, pool, records, root)
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root.Key, Parent: &parent, Title: "child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"}
	putOutboxIssue(t, pool, records, child)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", child.Key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Key, Issue: child.Key, Role: claim.RoleTester, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("launch the tester: %v", err)
	}
	rt.FailReleaseOf(token, errors.New("the pane did not exit"))
	removals := 0
	trees := outboxTreeStore(t, pool, root.Key)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: trees, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts:          outboxActs{remove: func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil }},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	closeRow := mustOutboxRow(t, child.Key, record.SuperviseRequest{Op: "tree_close", Tree: root.Key, Role: claim.RoleTester, Generation: 1, Linger: 3}, time.Now())
	removal := mustOutboxRow(t, child.Key, record.WorkspaceRemove{Linger: 3}, time.Now())

	if err := runner.execute(ctx, closeRow); err == nil {
		t.Fatal("the close with the release refused = nil, want the refusal so the row retries")
	}
	if err := runner.execute(ctx, removal); err == nil || removals != 0 {
		t.Fatalf("the removal with the tester still %s = %v after %d removals, want it waiting for the close", machine.Claim().State, err, removals)
	}
	root.Generation, root.Phase, root.Status, root.LingerUntil = 4, phase.Admitted, "in_progress", nil
	putOutboxIssue(t, pool, records, root)
	if _, err := trees.OpenTreeLifecycle(ctx, "legion", root.Key, treelifecycle.AuthorityWorkflow); !errors.Is(err, treelifecycle.ErrCleanupReserved) {
		t.Fatalf("re-admission while the close's cleanup is reserved = %v, want the reservation's wait", err)
	}
	if err := runner.execute(ctx, removal); err != nil || removals != 0 {
		t.Fatalf("the ended linger's removal = %v after %d removals, want it finished without acting", err, removals)
	}
	rt.FailReleaseOf(token, nil)
	if err := runner.execute(ctx, closeRow); err != nil {
		t.Fatalf("the reserved close retried after re-admission: %v", err)
	}
	if got := machine.Claim(); got.State != supervise.StateQueued || got.Locator != nil {
		t.Fatalf("tester after the reserved close's retry = %+v, want queued without a process", got)
	}
	if opened, err := trees.OpenTreeLifecycle(ctx, "legion", root.Key, treelifecycle.AuthorityWorkflow); err != nil || opened.Epoch != 2 {
		t.Fatalf("re-admission once the cleanup confirmed = %+v, %v; want the tree's epoch 2", opened, err)
	}
}

func TestOutboxRetryStartForAPhaseTheIssueLeftRelaunchesNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := runningRoot("LEGION-208", phase.Implementing)
	const entry, head = 1, "952c3514"
	putOutboxIssue(t, pool, records, issue)
	openTree(t, pool, issue.Project, issue.Tree)
	holdSlot(t, pool, issue.Key)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedEntry(ctx, tx, records, issue.Key, claim.RoleImplementer, record.RunEntry{Entry: entry, Task: "Implement the change."}, time.Time{}); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 114, Branch: "legion/LEGION-208", HeadSHA: head, Failing: []string{}, State: record.PullRequestOpen})
	}); err != nil {
		t.Fatalf("seed the implementing entry and its pull request: %v", err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{
		Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateFailed,
		Generation: 3, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl",
		Pending: &supervise.Delivery{ID: "outbox:60", Task: "Implement the change.", QueuedAt: time.Now(),
			Generation: issue.Generation, Phase: issue.Phase, Role: claim.RoleImplementer, Entry: entry, PlanTask: "default"},
	})
	if err != nil {
		t.Fatalf("create the failed implementer: %v", err)
	}
	conn := fake.NewConn()
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	clock := time.Now().Add(time.Minute)
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: issue.Key, Status: "in_progress"}}, notices: &outboxPublisher{},
		handlers: []intake.Handler{engine}, now: func() time.Time { return clock }, log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}

	result, err := intake.ApplyFact(ctx, pool, "api", "retry:LEGION-208",
		intake.RestartPhase{Issue: issue.Key, Role: claim.RoleImplementer, Claim: token}, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the retry = %+v, %v; want it accepted", result.Refusal, err)
	}
	starts := entryStartRows(t, pool, issue.Key)
	if len(starts) != 1 || starts[0].request.Role != claim.RoleImplementer ||
		starts[0].request.Entry != entry || !starts[0].request.ResendEntry {
		t.Fatalf("the retry's starts = %+v, want one implementer start resending entry %d", starts, entry)
	}
	retry := claimedRow(t, runner, starts[0].row.ID)
	if err := runner.execute(ctx, retry); err != nil {
		t.Fatalf("execute the retry's start: %v", err)
	}
	if got := machine.Claim().State; got != supervise.StateLaunching {
		t.Fatalf("the retried implementer is %s, want launching", got)
	}

	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-impl"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Eventually(t, "the relaunched implementer's task to be acknowledged", func() bool {
		p := machine.Claim().Pending
		return p != nil && p.ID == "outbox:60" && p.Entry == entry && !p.DeliveredAt.IsZero()
	})
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token, DeliveryID: "outbox:60"}); err != nil {
		t.Fatalf("start the turn: %v", err)
	}
	result, err = complete(t, ctx, pool, "handoff:LEGION-208:implementer:implementing", intake.HandoffComplete{Generation: issue.Generation, Entry: entry, Issue: issue.Key, Role: claim.RoleImplementer, Claim: token, Commit: head, HandoffRecord: "implement-1", HandoffVersion: 1},
		engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("complete implementing = %+v, %v", result.Refusal, err)
	}
	var current phase.Phase
	if err := pool.QueryRow(ctx, `select phase from issues where key = $1`, issue.Key).Scan(&current); err != nil || current != phase.Testing {
		t.Fatalf("the issue after implementing = %s, %v; want testing", current, err)
	}
	if _, kept := outboxRowOf(t, pool, retry.ID); !kept {
		t.Fatalf("the unacknowledged retry row %d disappeared before its replay", retry.ID)
	}
	endTurn(ctx, t, machine, token)
	implementerLaunches := func() int {
		n := 0
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
				n++
			}
		}
		return n
	}
	launches, stops := implementerLaunches(), len(rt.CallsOf("Stop"))
	prompts := len(conn.Prompts())

	clock = time.Now().Add(10 * time.Second)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the transition's effects: %v", err)
	}
	if got := machine.Claim().State; got != supervise.StateIdle {
		t.Fatalf("after the move to testing the implementer is %s, want idle on its process", got)
	}
	clock = time.Now().Add(time.Hour)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the waiting rows: %v", err)
	}

	got := machine.Claim()
	stopped := len(rt.CallsOf("Stop")) - stops
	if relaunched := implementerLaunches() - launches; relaunched != 0 || got.State != supervise.StateIdle || stopped != 0 {
		t.Fatalf("after its phase ended the implementer was launched %d more times, stopped %d times, and is %s, want no launch, no stop, and idle",
			relaunched, stopped, got.State)
	}
	if got.Pending != nil || len(conn.Prompts()) != prompts {
		t.Fatalf("after its phase ended the implementer holds %+v and was prompted %d more times, want no task", got.Pending, len(conn.Prompts())-prompts)
	}
	var remaining int
	if err := pool.QueryRow(ctx, "select count(*) from outbox where kind <> 'core_point' and "+notStateRows).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("outbox rows left = %d, want the start written for the left phase finished, not retried", remaining)
	}
}

func TestOutboxSuperviseReturnsProvisioningFailure(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RolePlanner, Generation: issue.Generation}, time.Now())
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{}, errors.New("provision failed")
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}

	if err := runner.execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "provision failed") {
		t.Fatalf("supervise failure = %v, want provisioning failure", err)
	}
}

func TestTerminalReplayAfterPersistedFailureTellsOnceAndHoldsNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Planner failure", Phase: phase.Planning, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Limits.LaunchFailures = 1
	token, err := claim.NewToken("legion", issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	runtime.ScriptSpawn(fake.SpawnResult{Err: errors.New("pane launch failed")})
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued,
	})
	if err != nil {
		t.Fatalf("create planner claim: %v", err)
	}
	if err := machine.Handle(context.Background(), supervise.RequestSpawn{Claim: token}); err == nil {
		t.Fatal("launch with exhausted budget returned no error")
	}
	persisted := machine.Claim()
	if persisted.State != supervise.StateExhausted {
		t.Fatalf("persisted claim state = %s, want exhausted before the terminal hook", persisted.State)
	}

	engine := workflow.New(records, workflow.Config{Project: issue.Project, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	restarted := &workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger()}
	if err := restarted.replayTerminal(context.Background(), []supervise.Claim{persisted}, bootTimeout); err != nil {
		t.Fatalf("replay persisted failure: %v", err)
	}
	if err := restarted.replayTerminal(context.Background(), []supervise.Claim{persisted}, bootTimeout); err != nil {
		t.Fatalf("repeat replay persisted failure: %v", err)
	}

	var stands string
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Issue(context.Background(), tx, issue.Key)
		if err != nil {
			return err
		}
		if stored == nil {
			return errors.New("workflow issue missing")
		}
		stands = string(stored.Phase)
		return nil
	}); err != nil {
		t.Fatalf("read the workflow issue: %v", err)
	}
	if stands != string(phase.Planning) {
		t.Fatalf("workflow phase after replay = %s, want planning: a failed claim holds nothing", stands)
	}
	rows, err := pool.Query(context.Background(), `select payload->>'kind' || case when kind = $2 then ' (controller)' else '' end
		from outbox where kind in ($1, $2) order by id`, string(record.OutboxKindNotice), string(record.OutboxKindControllerNotice))
	if err != nil {
		t.Fatalf("read failure notices: %v", err)
	}
	defer rows.Close()
	var notices []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatalf("scan failure notice: %v", err)
		}
		notices = append(notices, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate failure notices: %v", err)
	}
	if fmt.Sprint(notices) != "[worker-died]" {
		t.Fatalf("failure notices = %v, want one worker-died to the issue and no copy to the controller (#4065)", notices)
	}
}

func TestAProductionCheckLaunchFailureNotifiesTheArchitect(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := checkRoot()
	putOutboxIssue(t, pool, records, root)
	putProductionCheck(t, pool, records, openCheck(root, "a1b2c3d4"))
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Limits.LaunchFailures = 1
	runtime.ScriptResume(fake.SpawnResult{Err: errors.New("workspace-init could not fetch the clone")})
	engine := workflow.New(records, workflow.Config{Project: root.Project, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	active := &workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger()}
	sup.OnDurableState(active.claimDurableState)
	_, _ = queuedImplementer(t, sup, root)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), log: quietLogger(), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + root.Key}, nil
		}}}

	if err := runner.execute(context.Background(), checkStart(t, root, 1)); err == nil {
		t.Fatal("check start succeeded after the implementer's launch failed")
	}
	var kind, reason string
	if err := pool.QueryRow(context.Background(), `select payload->>'kind', payload->>'reason'
		from outbox where issue = $1 and kind = $2`, root.Key, string(record.OutboxKindNotice)).Scan(&kind, &reason); err != nil {
		t.Fatalf("read the architect notice: %v", err)
	}
	if kind != "worker-died" || !strings.Contains(reason, "workspace-init could not fetch the clone") {
		t.Fatalf("architect notice = kind %q, reason %q; want worker-died naming the launch failure", kind, reason)
	}
}

func TestTerminalReplayAppliesPersistedReadyFactOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	handler := &outboxFactHandler{}
	restarted := &workflowRuntime{pool: pool, handlers: []intake.Handler{handler}, log: quietLogger()}
	persisted := supervise.Claim{
		Token: mustClaimToken(t, "LEGION-208", claim.RolePlanner), Project: "legion", Issue: "LEGION-208", Role: claim.RolePlanner, Generation: 4,
		State: supervise.StateReady,
	}

	if err := restarted.replayTerminal(context.Background(), []supervise.Claim{persisted}, bootTimeout); err != nil {
		t.Fatalf("replay persisted ready claim: %v", err)
	}
	if err := restarted.replayTerminal(context.Background(), []supervise.Claim{persisted}, bootTimeout); err != nil {
		t.Fatalf("repeat replay persisted ready claim: %v", err)
	}
	if got := handler.facts(); len(got) != 1 || got[0] != (intake.ClaimReady{Issue: persisted.Issue, Role: persisted.Role, Launch: persisted.Generation}) {
		t.Fatalf("ready facts = %#v, want exactly one replayed ClaimReady", got)
	}
}

func TestTheControllersTerminalStatesNeverReachTheWorkflow(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	handler := &outboxFactHandler{}
	logged := &testlog.Buffer{}
	w := &workflowRuntime{pool: pool, handlers: []intake.Handler{handler}, log: slog.New(slog.NewJSONHandler(logged, nil))}
	controller := supervise.Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, Generation: 2}
	for _, state := range []supervise.ClaimState{supervise.StateReady, supervise.StateFailed} {
		controller.State = state
		if err := w.replayTerminal(context.Background(), []supervise.Claim{controller}, bootTimeout); err != nil {
			t.Fatalf("replay the controller's %s: %v", state, err)
		}
		w.terminal(controller, state)
	}
	if got := handler.facts(); len(got) != 0 {
		t.Fatalf("workflow facts = %#v, want none for the controller", got)
	}
	if unapplied := jsonLines(t, logged, terminalUnappliedLine); len(unapplied) != 0 {
		t.Fatalf("the controller's terminal states were left unapplied as workflow facts: %+v", unapplied)
	}
}

func TestStepStandsAnswersFromTheClaimsOpenRun(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{
		Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "phase holds",
		Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "00000",
	})
	seedEntryRun(t, pool, "LEGION-208", claim.RoleImplementer, record.RunEntry{Entry: 3, Task: "Implement the plan."}, time.Time{})
	stands := (&workflowRuntime{pool: pool, records: records}).stepStands
	implementer := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)

	for _, tc := range []struct {
		name       string
		issue      string
		queuedFor  phase.Phase
		generation uint64
		entry      int64
		want       bool
	}{
		{name: "the issue's own phase and run", issue: "LEGION-208", queuedFor: phase.Implementing, generation: 2, want: true},
		{name: "a phase the issue has not reached", issue: "LEGION-208", queuedFor: phase.Testing, generation: 2, want: false},
		{name: "another phase of the same role", issue: "LEGION-208", queuedFor: phase.Retro, generation: 2, want: false},
		{name: "the issue's phase of a run that is over", issue: "LEGION-208", queuedFor: phase.Implementing, generation: 1, want: false},
		{name: "a task of no run in the issue's phase", issue: "LEGION-208", queuedFor: phase.Implementing, generation: 0, want: true},
		{name: "an issue the workflow never recorded", issue: "LEGION-999", queuedFor: phase.Implementing, generation: 1, want: true},
		{name: "a task of an entry below the role's", issue: "LEGION-208", queuedFor: phase.Implementing, generation: 2, entry: 1, want: false},
		{name: "a task of the entry the role stands on", issue: "LEGION-208", queuedFor: phase.Implementing, generation: 2, entry: 3, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := stands(context.Background(), supervise.Claim{Token: mustClaimToken(t, tc.issue, claim.RoleImplementer), Project: "legion",
				Issue: tc.issue, Role: claim.RoleImplementer},
				supervise.Delivery{Phase: tc.queuedFor, Generation: tc.generation, Entry: tc.entry})
			if err != nil {
				t.Fatalf("stepStands: %v", err)
			}
			if got != tc.want {
				t.Fatalf("stepStands(%s, %s, %d) = %v, want %v", tc.issue, tc.queuedFor, tc.generation, got, tc.want)
			}
		})
	}

	putOutboxIssue(t, pool, records, record.Issue{
		Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "phase holds",
		Phase: phase.Testing, Generation: 2, Status: "testing", Rank: "00000",
	})
	implementing, err := stands(context.Background(), supervise.Claim{Token: implementer, Issue: "LEGION-208", Role: claim.RoleImplementer},
		supervise.Delivery{Phase: phase.Implementing, Generation: 2})
	if err != nil {
		t.Fatalf("stepStands after the phase moved: %v", err)
	}
	if implementing {
		t.Fatal("the implementing task still holds after the issue reached testing")
	}

	const planned = "LEGION-209"
	putOutboxIssue(t, pool, records, record.Issue{
		Key: planned, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: planned, Project: "LEGION", Title: "two tasks",
		Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "00001",
	})
	roles := record.BuiltinDeployment.Roles
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []string{"a", "b"} {
		tasks = append(tasks, record.PlanTask{Issue: planned, Generation: 2, Task: task, PlanVersion: 1, BlockText: "Build " + task + ".",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
		for i, role := range []string{"implementer", "tester"} {
			steps = append(steps, record.PlanStep{Issue: planned, Generation: 2, Task: task, Position: i + 1, Role: role, Type: roles[role].Type})
		}
	}
	steps = record.NameAgents(nil, nil, nil, steps)
	version := record.PlanVersion{Issue: planned, Generation: 2, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(t, planned, claim.RoleArchitect), GivenAt: time.Now().UTC().Add(-time.Hour)}
	project, err := claim.ProjectToken(claim.ProjectOfKey(planned))
	if err != nil {
		t.Fatalf("the project token of %s: %v", planned, err)
	}
	tokens := map[string]claim.Token{}
	for _, step := range steps {
		if claim.Role(step.Role) != claim.RoleImplementer {
			continue
		}
		token, err := record.StepRunClaim(project, planned, claim.RoleImplementer, step, true)
		if err != nil {
			t.Fatalf("the claim token of task %s's implementer: %v", step.Task, err)
		}
		tokens[step.Task] = token
	}
	if own := mustClaimToken(t, planned, claim.RoleImplementer); tokens["a"] != own || tokens["b"] == own {
		t.Fatalf("the implementers run on %s and %s, want task a's on the implementer's own claim %s and task b's on another: the case's premise",
			tokens["a"], tokens["b"], own)
	}
	entries := map[string]record.RunEntry{"a": {Entry: 2, Task: "Build a."}, "b": {Entry: 3, Task: "Build b."}}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return seedRunningPlan(ctx, tx, records, version, tasks, steps, entries, tokens)
	}); err != nil {
		t.Fatalf("write the plan of %s and start its tasks: %v", planned, err)
	}
	for _, tc := range []struct {
		name  string
		task  string
		entry int64
		want  bool
	}{
		{name: "task a's task of its own run's entry, below task b's", task: "a", entry: 2, want: true},
		{name: "task b's task of its own run's entry", task: "b", entry: 3, want: true},
		{name: "task a's task of an entry its own run superseded", task: "a", entry: 1, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := stands(context.Background(), supervise.Claim{Token: tokens[tc.task], Project: "legion", Issue: planned, Role: claim.RoleImplementer},
				supervise.Delivery{ID: "outbox:41", Phase: phase.Implementing, Generation: 2, Entry: tc.entry, PlanTask: tc.task})
			if err != nil {
				t.Fatalf("stepStands: %v", err)
			}
			if got != tc.want {
				t.Fatalf("stepStands of task %s's task of entry %d on %s = %v, want %v", tc.task, tc.entry, tokens[tc.task], got, tc.want)
			}
		})
	}
}

func TestLookHoldsAnswersFromTheCheckRecord(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	const lookID = "LOOKID00000000000000000002"
	baseIssue := record.Issue{
		Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-208", Project: "LEGION", Title: "look holds",
		Phase: phase.Done, Generation: 2, Status: "done", Rank: "00000",
	}
	baseCheck := record.ProductionCheck{
		Issue: "LEGION-208", Project: "LEGION", Tree: "LEGION-208", Repo: "acme/widgets",
		Number: 42, MergeSHA: "merge-42", Role: claim.RoleTester,
		OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour),
		Looks: 2, LookOpen: true, LookWakeAt: &opened,
		LookID: lookID, LookIDLook: 2, LookIDOpenedAt: opened, OpenedGeneration: 2,
	}
	baseLook := supervise.CheckLook{Look: 2, OpenedAt: opened}

	for _, tc := range []struct {
		name    string
		noIssue bool
		noCheck bool
		role    claim.Role
		mutate  func(*record.Issue, *record.ProductionCheck)
		look    supervise.CheckLook
		lookID  string
		want    bool
	}{
		{
			name:   "all clauses true",
			look:   baseLook,
			lookID: lookID,
			want:   true,
		},
		{
			name:   "the claim cannot report this check",
			role:   claim.RoleReviewer,
			look:   baseLook,
			lookID: lookID,
			want:   false,
		},
		{
			name:    "no recorded issue, and so no production check",
			noIssue: true,
			noCheck: true,
			look:    baseLook,
			lookID:  lookID,
			want:    false,
		},
		{
			name:    "no production check",
			noCheck: true,
			look:    baseLook,
			lookID:  lookID,
			want:    false,
		},
		{
			name: "check is closed",
			mutate: func(_ *record.Issue, c *record.ProductionCheck) {
				closed := opened.Add(time.Hour)
				c.ClosedAt = &closed
				c.Outcome = record.CheckRecorded
			},
			look:   baseLook,
			lookID: lookID,
			want:   false,
		},
		{
			name:   "check opened at another instant",
			look:   supervise.CheckLook{Look: 2, OpenedAt: opened.Add(-time.Hour)},
			lookID: lookID,
			want:   false,
		},
		{
			name:   "look is not the current look",
			look:   supervise.CheckLook{Look: 1, OpenedAt: opened},
			lookID: lookID,
			want:   false,
		},
		{
			name: "look is not open",
			mutate: func(_ *record.Issue, c *record.ProductionCheck) {
				c.LookOpen = false
			},
			look:   baseLook,
			lookID: lookID,
			want:   false,
		},
		{
			name: "issue is in the workflow",
			mutate: func(i *record.Issue, _ *record.ProductionCheck) {
				i.Phase = phase.Testing
				i.Status = "testing"
			},
			look:   baseLook,
			lookID: lookID,
			want:   false,
		},
		{
			name: "neither the delivery nor the check holds a look id",
			mutate: func(_ *record.Issue, c *record.ProductionCheck) {
				c.LookID = ""
			},
			look:   baseLook,
			lookID: "",
			want:   false,
		},
		{
			name:   "delivery an older daemon queued carries no look id, and the check holds one",
			look:   baseLook,
			lookID: "",
			want:   false,
		},
		{
			name: "the task names no look",
			mutate: func(_ *record.Issue, c *record.ProductionCheck) {
				c.Looks, c.LookIDLook = 0, 0
			},
			look:   supervise.CheckLook{Look: 0, OpenedAt: opened},
			lookID: lookID,
			want:   false,
		},
		{
			name:   "delivery carries another look id",
			look:   baseLook,
			lookID: "WRONGID0000000000000000000",
			want:   false,
		},
		{
			name: "stored look id was made for an earlier look",
			mutate: func(_ *record.Issue, c *record.ProductionCheck) {
				c.LookIDLook = 1
			},
			look:   baseLook,
			lookID: lookID,
			want:   false,
		},
		{
			name: "stored look id was made for an earlier check",
			mutate: func(_ *record.Issue, c *record.ProductionCheck) {
				c.LookIDOpenedAt = opened.Add(-time.Hour)
			},
			look:   baseLook,
			lookID: lookID,
			want:   false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := baseIssue
			check := baseCheck
			if tc.mutate != nil {
				tc.mutate(&issue, &check)
			}
			if !tc.noIssue {
				putOutboxIssue(t, pool, records, issue)
			}
			if !tc.noCheck {
				putProductionCheck(t, pool, records, check)
			}
			holds := (&workflowRuntime{pool: pool, records: records}).lookHolds
			role := tc.role
			if role == "" {
				role = baseCheck.Role
			}
			got, err := holds(context.Background(), baseIssue.Key, role, tc.look, tc.lookID)
			if err != nil {
				t.Fatalf("lookHolds: %v", err)
			}
			if got != tc.want {
				t.Fatalf("lookHolds(%s, %+v, %q) = %v, want %v", baseIssue.Key, tc.look, tc.lookID, got, tc.want)
			}
		})
	}
}

func putOutboxIssue(t *testing.T, pool *store.Pool, records record.Store, issue record.Issue) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
		return err
	}); err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, issue.Phase, err)
	}
}

func confirmOutboxNeverMerged(t *testing.T, pool *store.Pool, keys ...string) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, key := range keys {
			if err := record.NewStore().ConfirmNeverMerged(ctx, tx, key); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("confirm that the work of %v never merged: %v", keys, err)
	}
}

func readmitOutboxRoot(t *testing.T, pool *store.Pool, records record.Store, root record.Issue) {
	t.Helper()
	if err := putReadmittedRoot(context.Background(), pool, records, root); err != nil {
		t.Fatalf("re-admit %s at generation %d: %v", root.Key, root.Generation, err)
	}
}

func putReadmittedRoot(ctx context.Context, pool *store.Pool, records record.Store, root record.Issue) error {
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, root, root.Phase); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set tree_generation = generation where key = $1 and tree = key`, root.Key)
		return err
	})
}

func holdSlot(t *testing.T, pool *store.Pool, issues ...string) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		slots, err := records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		for index, issue := range issues {
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: issue, Index: len(slots) + index, AdmittedAt: time.Now().UTC()}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("give %v the admission slots their work holds: %v", issues, err)
	}
}

func openTree(t *testing.T, pool *store.Pool, project, tree string) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		return openTreeTx(ctx, tx, project, tree)
	}); err != nil {
		t.Fatalf("open the tree lifecycle of %s: %v", tree, err)
	}
}

func openTreeTx(ctx context.Context, tx pgx.Tx, project, tree string) error {
	token, err := claim.ProjectToken(project)
	if err != nil {
		return fmt.Errorf("project token of %s: %w", project, err)
	}
	if err := testpg.TakeExclusive(ctx, tx); err != nil {
		return err
	}
	_, err = record.NewStore().OpenTreeLifecycle(ctx, tx, token, tree, treelifecycle.AuthorityWorkflow)
	return err
}

func outboxTreeStore(t *testing.T, pool *store.Pool, roots ...string) *store.Store {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	for _, root := range roots {
		if _, err := st.OpenTreeLifecycle(ctx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("admit the tree of %s: %v", root, err)
		}
	}
	return st
}

type outboxPublisher struct {
	fakeRoleListener
	mu      sync.Mutex
	publish []outboxPublish
	err     error
}

type outboxPublish struct {
	topic, message, key string
	payload             any
	keep                bool
	holder              string
}

func (p *outboxPublisher) Publish(_ context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	return notify.Published{}, p.record(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload)})
}

func (p *outboxPublisher) PublishKept(_ context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	return notify.Published{}, p.record(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload), keep: true})
}

func (p *outboxPublisher) record(published outboxPublish) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.publish = append(p.publish, published)
	return p.err
}

func (p *outboxPublisher) answers(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = err
}

func (p *outboxPublisher) publishes() []outboxPublish {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]outboxPublish(nil), p.publish...)
}

func (p *outboxPublisher) topics() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	topics := make([]string, len(p.publish))
	for i, published := range p.publish {
		topics[i] = published.topic
	}
	return topics
}

func (p *outboxPublisher) keys() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	keys := make([]string, len(p.publish))
	for i, published := range p.publish {
		keys[i] = published.key
	}
	return keys
}

func (p *outboxPublisher) payloads() []any {
	p.mu.Lock()
	defer p.mu.Unlock()
	payloads := make([]any, len(p.publish))
	for i, published := range p.publish {
		payloads[i] = published.payload
	}
	return payloads
}

type outboxFactHandler struct {
	mu       sync.Mutex
	recorded []intake.Fact
	err      error
}

func (h *outboxFactHandler) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recorded = append(h.recorded, fact)
	return intake.Result{}, h.err
}

func (h *outboxFactHandler) facts() []intake.Fact {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]intake.Fact(nil), h.recorded...)
}

type outboxTokens struct{}

func (outboxTokens) Token(context.Context, appauth.AppRole, string) (appauth.Lease, error) {
	return appauth.Lease{Token: "outbox-token", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (outboxTokens) ReadToken(context.Context, appauth.AppRole, string) (appauth.Lease, error) {
	return appauth.Lease{Token: "outbox-token-read", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (outboxTokens) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{"legion"}, nil
}

type outboxActs struct {
	provision     func(context.Context, workspace.Request) (workspace.Workspace, error)
	remove        func(context.Context, workspace.Workspace, sync.Locker) error
	unprovisioned func(context.Context, workspace.Workspace) (string, error)
}

func (a outboxActs) Provision(ctx context.Context, request workspace.Request, token func(context.Context) (string, error), log paneuser.Lines) (workspace.Workspace, error) {
	if a.provision == nil {
		return workspace.Workspace{}, nil
	}
	relay := paneuser.NewRelay(log)
	defer relay.End()
	request.Source, request.Log = workspace.FromGitHub(tokenOf(ctx, token), request.StateDir), relay.Line
	return a.provision(ctx, request)
}

func (outboxActs) ProvisionTask(context.Context, string, workspace.Workspace, runtime.TaskWorktree, sync.Locker, reviewOrigin, paneuser.Lines) (string, error) {
	return "", errors.New("the outbox fixture has no task workspace")
}

func (outboxActs) PrepareReview(context.Context, string, reviewObjects, reviewOrigin, paneuser.Lines) error {
	return nil
}

func (a outboxActs) RemoveIssue(ctx context.Context, working workspace.Workspace, store sync.Locker, _ paneuser.Lines) error {
	copies, err := workspace.TaskCopies(working)
	if err != nil || a.remove == nil {
		return err
	}
	for _, task := range copies {
		if err := a.remove(ctx, task, store); err != nil {
			return err
		}
	}
	return a.remove(ctx, working, store)
}

func (a outboxActs) Unprovisioned(ctx context.Context, working workspace.Workspace) (string, error) {
	if a.unprovisioned == nil {
		return "", nil
	}
	return a.unprovisioned(ctx, working)
}

func (outboxActs) WarmCodegraphIndex(context.Context, string, string) error { return nil }

func (outboxActs) CloneLockAcross(clone string) sync.Locker {
	return ownActs{}.CloneLockAcross(clone)
}

var legionInstalled = appauth.NewInstalled()

func servesLegion(repo ghrepo.Repository) bool {
	return strings.EqualFold(repo.String(), "legion/legion")
}

func legionDirs(repo ghrepo.Repository, roles []appauth.AppRole) []string {
	return appauth.GitHubDirs(servesLegion, ghrepo.Renames{}, legionInstalled, nil, roles, repo)
}

type outboxSpecs struct{}

func (outboxSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{}, nil
}

func TestOutboxClaimWritesLeaveTheStoredStepAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stale := supervise.StepRecord{At: time.Unix(10, 0).UTC(), TurnStartedAt: time.Unix(9, 0).UTC(),
		Tool: "read", CallID: "old-call", ArgsBytes: 12, ArgsHash: "old-hash",
		StartedAt: time.Unix(9, 0).UTC(), EndedAt: time.Unix(10, 0).UTC()}
	fresh := supervise.StepRecord{At: time.Unix(20, 0).UTC(), TurnStartedAt: time.Unix(19, 0).UTC(),
		Tool: "bash", CallID: "new-call", ArgsBytes: 34, ArgsHash: "new-hash",
		StartedAt: time.Unix(19, 0).UTC(), EndedAt: time.Unix(20, 0).UTC()}
	t.Run("an absent row", func(t *testing.T) {
		t.Parallel()
		s := &outboxClaimStore{}
		c := supervise.Claim{Token: "step-owner", Step: stale}
		if _, err := s.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
		inserted, known, err := s.ReadClaim(ctx, c.Token)
		if err != nil || !known {
			t.Fatalf("read the inserted claim = known %t, %v", known, err)
		}
		if inserted.Step != (supervise.StepRecord{}) {
			t.Fatalf("the inserted claim's step = %+v, want zero: only the step writer owns it", inserted.Step)
		}
	})
	for _, tc := range []struct {
		name  string
		write func(*outboxClaimStore, supervise.Claim) (bool, error)
	}{
		{name: "ordinary claim", write: func(s *outboxClaimStore, c supervise.Claim) (bool, error) {
			return s.PutClaim(ctx, c)
		}},
		{name: "claim and delivery", write: func(s *outboxClaimStore, c supervise.Claim) (bool, error) {
			return s.PutClaimAndDelivery(ctx, c, supervise.Delivery{ID: "delivery", Task: "work the phase"})
		}},
		{name: "retirement", write: func(s *outboxClaimStore, c supervise.Claim) (bool, error) {
			return s.RetireDelivery(ctx, c, "delivery")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &outboxClaimStore{}
			c := supervise.Claim{Token: "step-owner", State: supervise.StateReady}
			if over, err := s.PutClaim(ctx, c); err != nil || over {
				t.Fatalf("insert the claim = %t, %v, want false, nil", over, err)
			}
			if known, err := s.PutClaimStep(ctx, c.Token, fresh); err != nil || !known {
				t.Fatalf("write the stored step = known %t, %v", known, err)
			}
			c.Step = stale
			if err := s.PutDelivery(ctx, c.Token, supervise.Delivery{ID: "delivery", Task: "work the phase"}); err != nil {
				t.Fatal(err)
			}
			c.State, c.Over = supervise.StateQueued, true
			if over, err := tc.write(s, c); err != nil || !over {
				t.Fatalf("write the claim = %t, %v, want true, nil", over, err)
			}
			stored, known, err := s.ReadClaim(ctx, c.Token)
			if err != nil || !known {
				t.Fatalf("read the updated claim = known %t, %v", known, err)
			}
			if stored.State != supervise.StateQueued || !stored.Over {
				t.Fatalf("the stored claim = %+v, want its ordinary state and over mark updated", stored)
			}
			if stored.Step != fresh {
				t.Fatalf("the stored step = %+v, want the narrow writer's %+v", stored.Step, fresh)
			}
		})
	}
}

type outboxClaimStore struct {
	mu         sync.Mutex
	claims     map[claim.Token]supervise.Claim
	deliveries map[claim.Token]supervise.Delivery
	supervisetest.Holds
	supervisetest.AnsweredMarks
	refused error
	onPut   func(supervise.Claim)
}

func (s *outboxClaimStore) afterPut(hook func(supervise.Claim)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onPut = hook
}

func (s *outboxClaimStore) refuse(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refused = err
}

func (s *outboxClaimStore) PutClaim(_ context.Context, c supervise.Claim) (bool, error) {
	s.mu.Lock()
	if s.refused != nil {
		defer s.mu.Unlock()
		return false, s.refused
	}
	if s.claims == nil {
		s.claims = map[claim.Token]supervise.Claim{}
	}
	c.Step = s.claims[c.Token].Step
	held := s.claims[c.Token].PodReplacement
	c.PodReplacement = supervise.PodReplacementHold{}
	if held.Matches(c.Locator) {
		c.PodReplacement = held
	}
	s.claims[c.Token] = c
	hook := s.onPut
	s.mu.Unlock()
	if hook != nil {
		hook(c)
	}
	return c.Over, nil
}

func (s *outboxClaimStore) ReleaseHolds(ctx context.Context, c supervise.Claim, holds []supervise.Hold) ([]supervise.Hold, bool, error) {
	return s.Holds.ReleaseWith(ctx, s.PutClaim, c, holds)
}

func (s *outboxClaimStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	_, err := s.PutClaim(ctx, c)
	return c, err
}

func (s *outboxClaimStore) CheckLaunch(context.Context, supervise.Claim) error { return nil }

func (s *outboxClaimStore) HoldPodReplacement(_ context.Context, token claim.Token, round string, opened time.Time, hold supervise.PodReplacementHold) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused != nil {
		return false, s.refused
	}
	c, found := s.claims[token]
	if !found || !hold.Matches(c.Locator) ||
		(!opened.IsZero() && (c.UpdateRound != round || c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(opened))) ||
		(c.PodReplacement != (supervise.PodReplacementHold{}) && c.PodReplacement != hold) {
		return false, nil
	}
	c.PodReplacement = hold
	s.claims[token] = c
	return true, nil
}

func (s *outboxClaimStore) ReleasePodReplacement(_ context.Context, token claim.Token, hold supervise.PodReplacementHold) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused != nil {
		return s.refused
	}
	c := s.claims[token]
	if c.PodReplacement == hold && hold.Matches(c.Locator) {
		c.PodReplacement = supervise.PodReplacementHold{}
		s.claims[token] = c
	}
	return nil
}

func (s *outboxClaimStore) PutDelivery(_ context.Context, token claim.Token, delivery supervise.Delivery) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deliveries == nil {
		s.deliveries = map[claim.Token]supervise.Delivery{}
	}
	s.deliveries[token] = delivery
	return nil
}

func (s *outboxClaimStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	over, err := s.PutClaim(ctx, c)
	if err != nil {
		return false, err
	}
	if err := s.PutDelivery(ctx, c.Token, d); err != nil {
		return false, err
	}
	return over, nil
}

func (s *outboxClaimStore) RetireDelivery(ctx context.Context, c supervise.Claim, _ string) (bool, error) {
	over, err := s.PutClaim(ctx, c)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.deliveries, c.Token)
	return over, nil
}

func (s *outboxClaimStore) MarkDeliveryRan(_ context.Context, token claim.Token, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	held, ok := s.deliveries[token]
	switch {
	case !ok:
		return fmt.Errorf("mark delivery %s ran on %s: %w", id, token, supervise.ErrNoSuchDelivery)
	case held.ID != id:
		return fmt.Errorf("mark delivery %s ran on %s: the row holds delivery %s: %w", id, token, held.ID, supervise.ErrOtherDelivery)
	}
	held.Ran = true
	s.deliveries[token] = held
	return nil
}

func (s *outboxClaimStore) PutClaimStep(_ context.Context, token claim.Token, step supervise.StepRecord) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, known := s.claims[token]
	if !known {
		return false, nil
	}
	c.Step = step
	s.claims[token] = c
	return true, nil
}

func (s *outboxClaimStore) ReadClaim(_ context.Context, token claim.Token) (supervise.Claim, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, known := s.claims[token]
	if !known {
		return supervise.Claim{}, false, nil
	}
	if d, ok := s.deliveries[token]; ok {
		c.Pending = &d
	}
	return c, true, nil
}

func newOutboxSupervisor(t *testing.T, project, stateDir string) (*supervisor, *fake.Runtime) {
	t.Helper()
	rt := fake.NewRuntime()
	sup := newSupervisor(context.Background(), nil, project, strings.ToUpper(project), stateDir, quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: &outboxClaimStore{}, Specs: outboxSpecs{}, Clock: &hourClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 24,
		RefreshGate:    supervise.NewRefreshGate(0),
	}
	t.Cleanup(sup.stop)
	return sup, rt
}

func TestAClosedTreeSetBackToTodoRelaunchesItsArchitect(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 3, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, root)
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	trees := outboxTreeStore(t, pool, root.Key)
	onTheClaimsStore(sup, trees, false)
	provisioned, removed := 0, 0
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "legion", quietLogger())
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: trees, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: root.Key, Status: "todo"}}, handlers: []intake.Handler{engine, admission},
		now: func() time.Time { return time.Now().Add(time.Hour) }, log: quietLogger(),
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				provisioned++
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
			remove: func(context.Context, workspace.Workspace, sync.Locker) error { removed++; return nil },
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Now().Add(time.Hour) },
	}

	if err := runner.execute(ctx, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect, Generation: root.Generation}, time.Now())); err != nil {
		t.Fatalf("start the architect: %v", err)
	}
	token, err := claim.NewToken("legion", root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _ := sup.Machine(token)
	if err := machine.Handle(ctx, supervise.RequestRegister{Claim: token, Generation: machine.Claim().Generation, Session: "ses-architect", SessionFile: "/tmp/architect.jsonl"}); err != nil {
		t.Fatalf("register the architect: %v", err)
	}

	until := time.Now().Add(-time.Minute)
	root.Phase, root.Status, root.LingerUntil = phase.Done, "done", &until
	putOutboxIssue(t, pool, records, root)
	if _, err := intake.ApplyFact(ctx, pool, "outbox", "linger:LEGION-208:3", intake.LingerExpired{Issue: root.Key, Generation: 3}, engine, admission); err != nil {
		t.Fatalf("apply linger expiry: %v", err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the linger effects: %v", err)
	}
	if got := machine.Claim(); !supervise.ClaimOver(&got) || removed != 1 {
		t.Fatalf("after linger expiry the architect is %s with over %t and %d workspace removals, want queued and over, and one", got.State, got.Over, removed)
	}
	machine.Wait()
	testwait.Eventually(t, "the machine of the over architect to leave the supervisor", func() bool {
		_, held := sup.Machine(token)
		return !held
	})

	confirmOutboxNeverMerged(t, pool, root.Key)
	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "todo-again", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "todo", StatusChanged: true, Title: root.Title, Rank: root.Rank, HandedOver: true}, engine, admission); err != nil {
		t.Fatalf("apply the todo: %v", err)
	}
	drainFixtureRank(t, pool, admission, runner.dispatch, engine, admission)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the re-admission effects: %v", err)
	}
	restarted, held := sup.Machine(token)
	if !held || restarted == machine {
		t.Fatalf("re-admission did not rebuild the evicted architect %s", token)
	}
	got := restarted.Claim()
	if got.State != supervise.StateLaunching || provisioned != 2 {
		t.Fatalf("re-admitted architect is %s after %d provisions, want launching on a provisioned workspace", got.State, provisioned)
	}
	resumes := runtime.CallsOf("Resume")
	if len(resumes) != 1 || resumes[0].Spec.ResumeSessionFile != "/tmp/architect.jsonl" {
		t.Fatalf("resume calls = %+v, want the kept session relaunched once", resumes)
	}
}

func TestAnEarlierGenerationsWorkspaceRemovalLeavesTheReadmittedTreesWorkspace(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	until := time.Now().Add(-time.Minute)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 3, Status: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "legion", quietLogger())
	clock := time.Now().Add(time.Hour)
	removals, busy := 0, true
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, root.Key), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		dispatch: &outboxDispatch{issue: dispatch.Issue{Key: root.Key, Status: "todo"}}, handlers: []intake.Handler{engine, admission},
		now: func() time.Time { return clock }, log: quietLogger(),
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
			remove: func(context.Context, workspace.Workspace, sync.Locker) error {
				removals++
				if busy {
					return errors.New("jj workspace forget: the repository is locked")
				}
				return nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	if _, err := intake.ApplyFact(ctx, pool, "outbox", "linger:LEGION-208:3", intake.LingerExpired{Issue: root.Key, Generation: 3}, engine, admission); err != nil {
		t.Fatalf("apply linger expiry: %v", err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the linger effects: %v", err)
	}
	if removals != 1 || workspaceRemovals(t, pool) != 1 {
		t.Fatalf("after a failed removal: %d attempts, %d rows, want one attempt and its row waiting", removals, workspaceRemovals(t, pool))
	}

	confirmOutboxNeverMerged(t, pool, root.Key)
	busy = false
	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "todo-again", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "todo", StatusChanged: true, Title: root.Title, Rank: root.Rank, HandedOver: true}, engine, admission); err != nil {
		t.Fatalf("apply the todo: %v", err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		readmitted, err := records.Issue(ctx, tx, root.Key)
		if err != nil || readmitted == nil {
			return err
		}
		if readmitted.Generation != 4 {
			t.Errorf("re-admitted generation = %d, want 4", readmitted.Generation)
		}
		lingering := time.Now().Add(time.Hour)
		readmitted.Status, readmitted.LingerUntil = "done", &lingering
		_, err = seedIssueAt(ctx, tx, records, *readmitted, phase.Done)
		return err
	}); err != nil {
		t.Fatalf("close the re-admitted generation: %v", err)
	}
	clock = clock.Add(2 * time.Minute)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the re-admission effects: %v", err)
	}
	if removals != 1 || workspaceRemovals(t, pool) != 0 {
		t.Fatalf("after re-admission: %d removal attempts, %d rows, want the first generation's row finished without removing", removals, workspaceRemovals(t, pool))
	}
}

func TestARuntimeThatProvisionsInItsPodsLeavesTheHostWithoutWorkspaces(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	rt.InPod = true
	provisions, removals := 0, 0
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), project: "legion", stateDir: t.TempDir(), log: quietLogger(),
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				provisions++
				return workspace.Workspace{}, nil
			},
			remove: func(context.Context, workspace.Workspace, sync.Locker) error { removals++; return nil },
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}

	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect, Generation: issue.Generation}
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, start, time.Now())); err != nil {
		t.Fatalf("start the architect: %v", err)
	}
	until := time.Now().Add(-time.Minute)
	issue.LingerUntil = &until
	putOutboxIssue(t, pool, records, issue)
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "tree_close", Tree: issue.Tree, Role: claim.RoleArchitect, Generation: issue.Generation, Linger: issue.Generation}, time.Now())); err != nil {
		t.Fatalf("close the tree: %v", err)
	}
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.WorkspaceRemove{Linger: issue.Generation}, time.Now())); err != nil {
		t.Fatalf("remove the workspace: %v", err)
	}
	issue.LingerUntil = nil
	putOutboxIssue(t, pool, records, issue)
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, start, time.Now())); err != nil {
		t.Fatalf("relaunch the retired architect: %v", err)
	}
	if launches := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); launches != 2 {
		t.Errorf("the runtime saw %d launches, want the start and the relaunch", launches)
	}
	if provisions != 0 || removals != 0 {
		t.Errorf("the daemon provisioned %d and removed %d host workspaces, want none", provisions, removals)
	}
	if _, err := os.Stat(filepath.Join(runner.stateDir, "workspaces")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the state directory has a workspaces directory (%v), want none", err)
	}
}

func workspaceRemovals(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'workspace_remove'`).Scan(&count); err != nil {
		t.Fatalf("count workspace removal rows: %v", err)
	}
	return count
}

func TestAStartThatFindsTheRootArchitectRunningTellsItItsTree(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "legion", quietLogger())
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		handlers: []intake.Handler{engine, admission}, now: time.Now, log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	if err := runner.execute(ctx, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect, Generation: 1}, time.Now())); err != nil {
		t.Fatalf("start the architect: %v", err)
	}
	catchUpReasons := func() []string {
		t.Helper()
		rows, err := pool.Query(ctx, "select (payload->>'reason') || ' launch=' || (payload->'catch_up'->>'launch') from outbox where kind = 'notice' and payload->>'kind' = 'catch-up' order by id")
		if err != nil {
			t.Fatalf("read the catch-ups: %v", err)
		}
		told, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("scan the catch-ups: %v", err)
		}
		return told
	}
	if told := catchUpReasons(); len(told) != 0 {
		t.Fatalf("the start that launched the architect queued catch-ups %q; want none before its ready", told)
	}
	token, err := claim.NewToken("legion", root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _ := sup.Machine(token)
	launch := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: launch},
		supervise.RequestRegister{Claim: token, Generation: launch, Session: "ses-architect", SessionFile: "/tmp/architect.jsonl"},
		supervise.RequestReady{Claim: token, Generation: launch, Session: "ses-architect"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}

	root.Generation = 2
	readmitOutboxRoot(t, pool, records, root)
	start := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect, Generation: 2}, time.Now())
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("start the running architect for generation 2: %v", err)
	}
	told := catchUpReasons()
	want := fmt.Sprintf("the tree of LEGION-208 at generation 2 as the daemon records it now; start or resume it as your role says"+
		"\n\nRegister only missing design-gate steps with `register_gate`. If you register both documents, register Verification before the spec. "+
		"For a gated step, register the version sent for approval or already approved. launch=%d", launch)
	if len(told) != 1 || told[0] != want || machine.Claim().State != supervise.StateReady {
		t.Fatalf("after the generation 2 start, catch-ups %q with the architect %s; want one, %q, and the architect left running", told, machine.Claim().State, want)
	}

	if _, err := pool.Exec(ctx, "delete from outbox"); err != nil {
		t.Fatalf("deliver the queued notices: %v", err)
	}
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("retry the generation 2 start: %v", err)
	}
	if told := catchUpReasons(); len(told) != 0 {
		t.Fatalf("the retried start queued catch-ups %q; want none, the row having told the architect already", told)
	}
}

func TestADispatchRowForAnIssueClosedAfterItWasQueuedEndsAfterOneAttempt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	noticeTree(t, pool, records, true)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
	const body = "READY #42 at head\n\nthe rest of the packet"
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.MessagePost{Body: body}, now))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2",
		record.OrdinaryStatusWrite("done", "in_progress", ""), now))
	refusal := &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CLOSED", Message: "issue is closed"}
	client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-2", Status: "in_progress"}, postErr: refusal, statusErr: refusal}
	publisher := &holderPublisher{}
	logs := &syncBuffer{}
	runner := &outbox{
		project: "legion", dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(logs, nil)),
		pool: pool, records: records, dispatch: client, notices: publisher, supervisor: sup,
		now:           func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
	}

	type dispatchRow struct {
		Kind     string
		Attempts int
		NextAt   time.Time
	}
	dispatchRows := func() map[int64]dispatchRow {
		t.Helper()
		rows, err := pool.Query(ctx, `select id, kind, attempts, next_at from outbox
			where kind = any($1::text[]) order by id`,
			[]string{string(record.OutboxKindDispatchMessage), string(record.OutboxKindDispatchStatus)})
		if err != nil {
			t.Fatalf("read the Dispatch rows: %v", err)
		}
		defer rows.Close()
		held := map[int64]dispatchRow{}
		for rows.Next() {
			var id int64
			var row dispatchRow
			if err := rows.Scan(&id, &row.Kind, &row.Attempts, &row.NextAt); err != nil {
				t.Fatalf("read the Dispatch rows: %v", err)
			}
			held[id] = row
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the Dispatch rows: %v", err)
		}
		return held
	}
	var messageRow, statusRow int64
	queued := dispatchRows()
	for id, row := range queued {
		switch row.Kind {
		case string(record.OutboxKindDispatchMessage):
			messageRow = id
		case string(record.OutboxKindDispatchStatus):
			statusRow = id
		}
	}
	if messageRow == 0 || statusRow == 0 {
		t.Fatalf("queued Dispatch rows %+v, want one message and one status write", queued)
	}

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}

	if len(client.messages) != 1 || !strings.Contains(client.messages[0], "READY #42 at head") {
		t.Fatalf("messages posted = %q, want the one attempt the refused message is", client.messages)
	}
	if fmt.Sprint(client.statuses) != "[done]" {
		t.Fatalf("statuses written = %v, want the one attempt the refused status write is", client.statuses)
	}
	if left := dispatchRows(); len(left) != 0 {
		t.Fatalf("Dispatch rows left after one run at %s: %+v; want both finished on their first attempt rather than retried",
			now.Format(time.RFC3339Nano), left)
	}

	type refusalNotice struct {
		id     int64
		notice record.Notice
	}
	refusalNotices := func() []refusalNotice {
		t.Helper()
		rows, err := pool.Query(ctx, "select id, payload from outbox where kind = $1 order by id", string(record.OutboxKindNotice))
		if err != nil {
			t.Fatalf("read the notice rows: %v", err)
		}
		defer rows.Close()
		var written []refusalNotice
		for rows.Next() {
			var row refusalNotice
			var payload []byte
			if err := rows.Scan(&row.id, &payload); err != nil {
				t.Fatalf("read the notice rows: %v", err)
			}
			if err := json.Unmarshal(payload, &row.notice); err != nil {
				t.Fatalf("decode the notice of row %d: %v", row.id, err)
			}
			written = append(written, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the notice rows: %v", err)
		}
		return written
	}
	var messageNotice, statusNotice refusalNotice
	written := refusalNotices()
	for _, row := range written {
		switch {
		case strings.Contains(row.notice.Reason, "READY #42 at head"):
			messageNotice = row
		case strings.Contains(row.notice.Reason, "The status done is not set"):
			statusNotice = row
		}
	}
	if len(written) != 2 || messageNotice.id == 0 || statusNotice.id == 0 {
		t.Fatalf("notice rows after the run = %+v, want one naming the refused message and one the refused status write", written)
	}
	for _, tc := range []struct {
		name string
		row  refusalNotice
	}{
		{"the refused message", messageNotice},
		{"the refused status write", statusNotice},
	} {
		if tc.row.notice.Kind != "message-refused" || tc.row.notice.Role != claim.RoleArchitect ||
			!strings.Contains(tc.row.notice.Reason, refusal.Error()) {
			t.Fatalf("the notice of %s = %+v, want a message-refused notice to the architect carrying %q",
				tc.name, tc.row.notice, refusal.Error())
		}
	}

	rowOf := func(line map[string]any) int64 {
		t.Helper()
		number, ok := line["row"].(float64)
		if !ok {
			t.Fatalf("the log line %v names no row", line)
		}
		return int64(number)
	}
	for _, tc := range []struct {
		name, text string
		row        int64
	}{
		{"the refused message", "outbox Dispatch comment refused and dropped; its architect is told", messageRow},
		{"the refused status write", "outbox status write refused by Dispatch; its architect is told what the issue holds now", statusRow},
	} {
		lines := loggedLines(t, logs.String(), tc.text)
		if len(lines) != 1 {
			t.Fatalf("logged %q %d times for %s, want once: %s", tc.text, len(lines), tc.name, logs.String())
		}
		if rowOf(lines[0]) != tc.row || lines[0]["issue"] != "LEGION-2" ||
			!strings.Contains(fmt.Sprint(lines[0]["error"]), refusal.Error()) {
			t.Fatalf("the line for %s = %v, want it naming row %d, LEGION-2 and Dispatch's %q",
				tc.name, lines[0], tc.row, refusal.Error())
		}
	}

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox notices: %v", err)
	}
	if attempts, delivered := publisher.snapshot(); attempts != 0 || len(delivered) != 0 {
		t.Fatalf("published %d notices (%+v), want none to an architect stopped with its finished tree", attempts, delivered)
	}
	const undelivered = "outbox notice finished undelivered: its architect stopped with its finished tree"
	told := map[int64]bool{}
	lines := loggedLines(t, logs.String(), undelivered)
	for _, line := range lines {
		told[rowOf(line)] = true
	}
	if len(lines) != 2 || !told[messageNotice.id] || !told[statusNotice.id] {
		t.Fatalf("logged %q for rows %v, want it once for the refused message's notice %d and once for the status write's %d: %s",
			undelivered, told, messageNotice.id, statusNotice.id, logs.String())
	}
	if remaining := outboxRows(t, pool); remaining != 0 {
		t.Fatalf("%d rows left in the outbox, want the refusals and their notices all finished", remaining)
	}
}

func TestTheRoutersNotFoundEndsADispatchWriteAndAStepRecordWaitsOnIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		kind         record.OutboxKind
		payload      record.OutboxPayload
		route, code  string
		meets        func(d *outboxDispatch, noRoute error)
		logged, told string
	}{
		{name: "a status write", kind: record.OutboxKindDispatchStatus, payload: record.OrdinaryStatusWrite("done", "in_progress", ""),
			route: "PATCH /api/v1/issues/LEGION-2", code: "NOT_FOUND", meets: func(d *outboxDispatch, noRoute error) { d.statusErr = noRoute },
			logged: "outbox status write refused by Dispatch; its architect is told what the issue holds now", told: "The status done is not set"},
		{name: "a claim release", kind: record.OutboxKindClaimRelease, payload: record.ClaimRelease{},
			route: "GET /api/v2/issues/LEGION-2", code: "NO_ROUTE", meets: func(d *outboxDispatch, noRoute error) { d.getErr = noRoute },
			logged: claimRefusedLine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			now := time.Now().UTC()
			noticeTree(t, pool, records, true)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateQueued)
			started := now.Add(-time.Minute)
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", tc.payload, now))
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.StepRecord{ID: "1f2e3d4c-5b6a-5978-8a9b-0c1d2e3f4a5b",
				Task: "default", Step: 2, Kind: "step", Role: "implementer", Type: "implementation",
				Agent: "legion-legion-legion-2-implementer", Generation: 1, StartedAt: &started}, now))
			noRoute := &dispatch.Error{Status: http.StatusNotFound, Code: tc.code, Message: "no route for " + tc.route}
			noStepRoute := &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE",
				Message: "no route for PUT /api/v2/issues/LEGION-2/steps/1f2e3d4c-5b6a-5978-8a9b-0c1d2e3f4a5b"}
			client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-2", Status: "in_progress"}, recordErr: noStepRoute}
			tc.meets(client, noRoute)
			logs := &syncBuffer{}
			runner := &outbox{
				project: "legion", dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(logs, nil)),
				pool: pool, records: records, dispatch: client, notices: &holderPublisher{}, supervisor: sup,
				now:           func() time.Time { return now },
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}

			attemptsOf := func(kind record.OutboxKind) []int {
				t.Helper()
				rows, err := pool.Query(ctx, `select attempts from outbox where kind = $1 order by id`, string(kind))
				if err != nil {
					t.Fatalf("read the %s rows: %v", kind, err)
				}
				attempts, err := pgx.CollectRows(rows, pgx.RowTo[int])
				if err != nil {
					t.Fatalf("read the %s rows: %v", kind, err)
				}
				return attempts
			}
			if left := attemptsOf(tc.kind); len(left) != 0 {
				t.Errorf("the row of %s stands after the router's 404 with attempts %v, want it ended on its first attempt", tc.name, left)
			}
			if lines := loggedLines(t, logs.String(), tc.logged); len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]["error"]), noRoute.Message) {
				t.Errorf("logged %q %d times, want once naming the router's %q: %s", tc.logged, len(lines), noRoute.Message, logs.String())
			}
			rows, err := pool.Query(ctx, "select payload from outbox where kind = $1 order by id", string(record.OutboxKindNotice))
			if err != nil {
				t.Fatalf("read the notice rows: %v", err)
			}
			payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
			if err != nil {
				t.Fatalf("read the notice rows: %v", err)
			}
			var told []record.Notice
			for _, payload := range payloads {
				var notice record.Notice
				if err := json.Unmarshal(payload, &notice); err != nil {
					t.Fatalf("decode a notice: %v", err)
				}
				told = append(told, notice)
			}
			switch {
			case tc.told == "" && len(told) != 0:
				t.Errorf("notices queued = %+v, want none: the finish of %s tells nobody", told, tc.name)
			case tc.told != "" && (len(told) != 1 || told[0].Kind != "message-refused" || told[0].Role != claim.RoleArchitect ||
				!strings.Contains(told[0].Reason, tc.told) || !strings.Contains(told[0].Reason, noRoute.Message)):
				t.Errorf("notices queued = %+v, want the architect's one message-refused notice saying %q, naming %q", told, tc.told, noRoute.Message)
			}

			if left := attemptsOf(record.OutboxKindStepRecord); !slices.Equal(left, []int{1}) {
				t.Errorf("the step record's rows after the router's 404 have attempts %v, want the one row kept for its retry after 1", left)
			}
			waited := loggedLines(t, logs.String(), `"msg":"outbox row waits"`)
			if len(waited) != 1 || !strings.Contains(fmt.Sprint(waited[0]), "step_record") {
				t.Errorf("logged %d waits, want the step record's one: %s", len(waited), logs.String())
			}
			if failed := loggedLines(t, logs.String(), "outbox row failed"); len(failed) != 0 {
				t.Errorf("logged %d failed attempts, want none: the row of %s ended and the step record waits: %s", len(failed), tc.name, logs.String())
			}
		})
	}
}

func openOutboxStore(t *testing.T, pool *store.Pool) *store.Store {
	t.Helper()
	st, err := testpg.OpenStore(context.Background(), pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open a store on the test database: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}
