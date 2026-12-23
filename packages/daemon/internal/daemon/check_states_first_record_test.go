package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// firstRecordStates is what the store holds of an issue's check states, read by a poll that must
// not end the test itself: whether the store records the issue, its cursor of check states, the
// serial through which it holds every serial, each check and its state at statesHeadOne, and the
// error the read met.
type firstRecordStates struct {
	Recorded bool
	Cursor   int64
	Through  int64
	States   []string
	Err      string
}

// readFirstRecordStates reads firstRecordStates of key from pool.
func readFirstRecordStates(ctx context.Context, pool *store.Pool, key string) firstRecordStates {
	var held firstRecordStates
	var cursor *int64
	err := pool.QueryRow(ctx, `select check_states_seq, coalesce((select through from check_state_through where issue = $1), 0)
		from issues where key = $1`, key).Scan(&cursor, &held.Through)
	if errors.Is(err, pgx.ErrNoRows) {
		return held
	}
	if err != nil {
		held.Err = err.Error()
		return held
	}
	held.Recorded = true
	if cursor != nil {
		held.Cursor = *cursor
	}
	rows, err := pool.Query(ctx, heldStatesQuery, key, statesHeadOne)
	if err == nil {
		held.States, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		held.Err = err.Error()
	}
	return held
}

// Dispatch appends k1's and k2's state events, serials 1 and 2, to the log of an issue at 10 and
// 11 while the daemon is down, and no consumer delivers them; the daemon does not record the issue
// then. The daemon boots, and its catch-up of check states reads no log of the issue, which it does
// not record. After the boot Dispatch moves the issue to todo, handed to Legion, at 12, and the
// daemon admits it: its first record of the issue. With no restart, the daemon reads the issue's
// log once, from the cursor 0 a new record starts at, and holds both states at the head, every
// serial through 2, which is the fence of a test record naming serial 2, and the cursor at 12, the
// last sequence the read went through. Control: with the first record queuing no read of the log,
// the issue is admitted and holds no state and no serial, and the test fails at its wait.
func TestAnIssueFirstRecordedAfterTheBootReadsTheStateEventsItsLogHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	natsURL := workflowNATS(t)
	js := workflowJetStream(t, natsURL)
	captured, err := os.ReadFile("../intake/testdata/dispatch/issue-updated.json")
	if err != nil {
		t.Fatalf("read the captured Dispatch issue.updated event: %v", err)
	}
	var key, moved, stored string
	var stateLog []json.RawMessage
	var readsMu sync.Mutex
	var logReads []string
	cfg := workflowConfigOn(t, natsURL, func(t *testing.T, project string) string {
		key = project + "-3"
		// The move is this project's, under an id of the test's own, dispatch-9015, of an issue
		// handed to Legion on acme/widgets, at 12, the sequence its log runs to: the state events
		// came before it.
		moved = strings.ReplaceAll(string(captured), "CAPTURE", project)
		for _, replace := range [][2]string{
			{`"dispatch-15"`, `"dispatch-9015"`}, {`"source_event_id": "15"`, `"source_event_id": "9015"`},
			{`{\"id\":15,`, `{\"id\":9015,`}, {`\"seq\":2,`, `\"seq\":12,`}, {`\"last_seq\":2,`, `\"last_seq\":12,`},
			{`\"labels\":[]`, `\"labels\":[\"legion\"]`}, {`\"resolved_repo\":\"sjawhar/legion\"`, `\"resolved_repo\":\"acme/widgets\"`},
		} {
			if !strings.Contains(moved, replace[0]) {
				t.Fatalf("the captured issue.updated event holds no %s to write over", replace[0])
			}
			moved = strings.ReplaceAll(moved, replace[0], replace[1])
		}
		var envelope struct {
			Payload string `json:"payload"`
		}
		if err := json.Unmarshal([]byte(moved), &envelope); err != nil {
			t.Fatalf("decode the move's envelope: %v", err)
		}
		// Dispatch stores the event as the envelope's payload carries it, after the state events in
		// the issue's log.
		stored = envelope.Payload
		stateLog = []json.RawMessage{
			payloadWith(t, passedAt(t, key, 10, statesHeadOne, "k1", "k1", "k2"), map[string]any{"serial": 1}),
			payloadWith(t, passedAt(t, key, 11, statesHeadOne, "k2", "k1", "k2"), map[string]any{"serial": 2}),
			json.RawMessage(stored),
		}
		events := "/api/v1/issues/" + key + "/events"
		return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
			answer := func(body any) {
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(body); err != nil {
					t.Errorf("answer %s %s: %v", r.Method, r.URL, err)
				}
			}
			switch {
			case r.Method == http.MethodGet && r.URL.Path == events && r.URL.Query().Has("after"):
				after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
				if err != nil {
					t.Errorf("the read of %s's log names the cursor %q: %v", key, r.URL.Query().Get("after"), err)
					http.Error(w, "bad cursor", http.StatusBadRequest)
					return
				}
				readsMu.Lock()
				logReads = append(logReads, fmt.Sprintf("%s>%d", key, after))
				readsMu.Unlock()
				page := []json.RawMessage{}
				for _, event := range stateLog {
					var header struct {
						Seq int64 `json:"seq"`
					}
					if err := json.Unmarshal(event, &header); err != nil {
						t.Errorf("read the sequence of %s: %v", event, err)
						return
					}
					if header.Seq > after {
						page = append(page, event)
					}
				}
				answer(page)
			case servedBootCall(t, w, r, project):
			case r.Method == http.MethodGet && r.URL.Path == events && r.URL.Query().Has("ids"):
				if r.URL.Query().Get("ids") != "9015" {
					answer([]any{})
					return
				}
				answer([]json.RawMessage{json.RawMessage(stored)})
			case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/"+key && r.URL.RawQuery == "exclude=artifacts":
				// The admission event of an issue not yet recorded is prepared as Dispatch's row of
				// the issue shows it now: as the move left it.
				answer(map[string]any{"key": key, "project": project, "title": "Captured workflow issue", "status": "todo", "rank": "UUU",
					"labels": []string{"legion"}, "last_seq": 12, "resolved_repo": "acme/widgets"})
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
				answer([]any{})
			case strings.HasPrefix(r.URL.Path, "/api/v1/issues/"+project+"-") || strings.HasPrefix(r.URL.Path, "/api/v2/issues/"+project+"-"):
				// Once the issue is admitted the outbox reads and writes it; those calls are not
				// what this test is about.
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			default:
				t.Errorf("Dispatch request = %s %s", r.Method, r.URL)
				http.Error(w, "unexpected", http.StatusNotFound)
			}
		})
	})
	pool := isolatedOutboxPool(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	reads := func() []string {
		readsMu.Lock()
		defer readsMu.Unlock()
		return slices.Clone(logReads)
	}

	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	startDaemon(t, cfg, o)
	if got := reads(); len(got) != 0 {
		t.Fatalf("the boot read %s's log %v, want no read: the daemon records no such issue", key, got)
	}
	if got := readFirstRecordStates(ctx, pool, key); got.Recorded || got.Err != "" {
		t.Fatalf("before the move the store holds %+v of %s, want no record: the case's own premise", got, key)
	}

	if _, err := js.Publish(ctx, "notifications.dispatch.issue."+key+".issue.updated", []byte(moved)); err != nil {
		t.Fatalf("publish the move: %v", err)
	}
	want := []string{"k1=yes", "k2=yes"}
	held := testwait.Until(t, "the check states of "+key+", which the daemon first recorded after its boot, held through serial 2 with the cursor at 12",
		func() (firstRecordStates, bool) {
			held := readFirstRecordStates(ctx, pool, key)
			return held, held.Recorded && held.Through == 2 && slices.Equal(held.States, want) && held.Cursor == 12
		})
	if held.Err != "" {
		t.Fatalf("the read of %s's check states: %s", key, held.Err)
	}
	if got := reads(); !slices.Equal(got, []string{key + ">0"}) {
		t.Fatalf("the reads of %s's log = %v, want one, from the cursor 0 its first record starts at", key, got)
	}
	var reached bool
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		reached, err = record.NewStore().StatesFenceReached(ctx, tx, key, 2)
		return err
	}); err != nil || !reached {
		t.Fatalf("the fence of a test record of %s naming serial 2 reached = %t, %v; want reached once the read holds serials 1 and 2", key, reached, err)
	}
}
