package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const wakeContextVersion = 20261213191956

func seedWakeContextWork(t *testing.T, st *Store) claim.Token {
	t.Helper()
	c := tmuxClaim("legion-legion-legion-209-implementer")
	c.Pending = &supervise.Delivery{ID: "outbox:work", Task: "implement the change", Generation: 4, Entry: 7, QueuedAt: at(1)}
	c.EndedWork = supervise.EndedWork{At: at(2), Cause: "the process ended", Generation: 4, Turn: true, Reported: true}
	if err := st.PutClaim(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if got := onlyClaim(t, st); got.Pending == nil || !got.EndedWork.Tells() {
		t.Fatalf("preservation fixture needs pending work and an untold loss: %+v", got)
	}
	return c.Token
}

func wakeContextWorkSnapshot(t *testing.T, st *Store) []string {
	t.Helper()
	return rowsAsText(t, st, `select 'claim:' || row_to_json(c)::text from claims c
		union all select 'task:' || row_to_json(d)::text from pending_task_deliveries d order by 1`)
}

func contextIDs(rows []WakeContext) []int64 {
	ids := make([]int64, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	return ids
}

func TestWakeContextStorePersistsAndAcknowledgesOnlyItsOwnRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	token := seedWakeContextWork(t, st)
	foreign := claim.Token("legion-legion-legion-210-tester")
	before := wakeContextWorkSnapshot(t, st)
	log := captureLog(t, st.pool)
	put := func(row WakeContext) {
		t.Helper()
		if err := PutWakeContext(ctx, st.pool, row); err != nil {
			t.Fatalf("put context %d: %v", row.ID, err)
		}
	}
	row := WakeContext{ID: 10, Claim: token, Issue: "LEGION-209", Role: claim.RoleImplementer,
		WakeKind: pods.WakeRoleMessage, EventID: "original-event", Content: "unavailable message explanation and review entry", Recovery: json.RawMessage(`{"op":"start"}`), CreatedAt: at(3)}
	put(row)
	put(row)
	changed := row
	changed.Content, changed.Claim = "retry must not replace the committed content", foreign
	put(changed)
	older := row
	older.ID, older.EventID, older.Content = 2, "", "earlier explanation"
	put(older)
	other := row
	other.ID, other.Claim = 3, foreign
	put(other)

	st = reopenStore(t, st)
	read := func(token claim.Token, want []int64) []WakeContext {
		t.Helper()
		got, err := ReadWakeContexts(ctx, st.pool, token)
		if err != nil {
			t.Fatal(err)
		}
		if ids := contextIDs(got); !slices.Equal(ids, want) {
			t.Fatalf("contexts of %s = %v, want %v", token, ids, want)
		}
		return got
	}
	got := read(token, []int64{2, 10})
	if got[1].Content != row.Content || got[1].EventID != "original-event" || !got[1].CreatedAt.Equal(at(3)) {
		t.Fatalf("persisted context = %+v, want original content, event and creation time", got[1])
	}
	if got[0].EventID != "" {
		t.Fatalf("context without an original event gained %q", got[0].EventID)
	}
	read(foreign, []int64{3})
	acked, err := SaveWakeContexts(ctx, st.pool, token, []int64{10, 10, 3, 999})
	if err != nil || !slices.Equal(contextIDs(acked), []int64{10}) {
		t.Fatalf("save own, duplicate, foreign and absent IDs = %v, %v; want only 10", contextIDs(acked), err)
	}
	if again, err := SaveWakeContexts(ctx, st.pool, token, []int64{10, 10}); err != nil || len(again) != 0 {
		t.Fatalf("repeated save = %+v, %v; want no new acknowledgement", again, err)
	}
	put(row)
	st = reopenStore(t, st)
	read(token, []int64{2})
	read(foreign, []int64{3})
	if count := pauseCount(t, st, `select count(*) from wake_contexts where id = 10`); count != 1 {
		t.Fatalf("acknowledged retry has %d durable rows, want one tombstone", count)
	}
	if after := wakeContextWorkSnapshot(t, st); !reflect.DeepEqual(after, before) {
		t.Fatalf("context persistence or acknowledgement changed tasks, claims or losses:\n before %v\n after %v", before, after)
	}
	if lines := strings.Count(log.String(), "store: saved a wake context"); lines != 3 {
		t.Fatalf("context save logs = %d, want one for each of three inserts: %s", lines, log.String())
	}
	if strings.Contains(log.String(), row.Content) || strings.Contains(log.String(), older.Content) {
		t.Fatal("context content reached the save log")
	}
}

func TestWakeContextMigrationPreservesExistingWork(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, wakeContextVersion-1)
	token := seedWakeContextWork(t, st)
	legacy := `{"op":"start","tree":"LEGION-208","role":"implementer","generation":4,"task":"unsaved explanation","wakeKind":"role_message","wakeDetail":"role topic"}`
	var start int64
	if err := st.pool.QueryRow(ctx, `insert into outbox (kind, issue, payload, next_at)
		values ('supervise', 'LEGION-209', $1, now()) returning id`, legacy).Scan(&start); err != nil {
		t.Fatal(err)
	}
	before, starts := wakeContextWorkSnapshot(t, st), rowsAsText(t, st, `select row_to_json(o)::text from outbox o order by id`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	st = reopenStore(t, st)
	if after := wakeContextWorkSnapshot(t, st); !reflect.DeepEqual(after, before) {
		t.Fatalf("migration changed claims, tasks or untold losses: before %v, after %v", before, after)
	}
	if after := rowsAsText(t, st, `select row_to_json(o)::text from outbox o order by id`); !reflect.DeepEqual(after, starts) {
		t.Fatalf("migration changed legacy starts: before %v, after %v", starts, after)
	}
	if _, err := st.pool.Exec(ctx, `update outbox set payload = payload || '{"wakeContext":{"eventId":"original-event"}}'::jsonb where id = $1`, start); err != nil {
		t.Fatal(err)
	}
	pending := WakeContext{ID: start, Claim: token, Issue: "LEGION-209", Role: claim.RoleImplementer,
		WakeKind: pods.WakeRoleMessage, EventID: "original-event", Content: "unsaved explanation", Recovery: json.RawMessage(legacy)}
	if err := PutWakeContext(ctx, st.pool, pending); err != nil {
		t.Fatal(err)
	}
	finished := pending
	finished.Content = "explanation whose start already finished"
	if err := st.pool.QueryRow(ctx, `insert into outbox (kind, issue, payload, next_at)
		values ('supervise', 'LEGION-209', jsonb_set($1::jsonb, '{task}', to_jsonb($2::text)), now()) returning id, payload`,
		legacy, finished.Content).Scan(&finished.ID, &finished.Recovery); err != nil {
		t.Fatal(err)
	}
	if err := PutWakeContext(ctx, st.pool, finished); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `delete from outbox where id = $1`, finished.ID); err != nil {
		t.Fatal(err)
	}
	block := wayBackOf(t, wakeContextVersion, "wake context")
	conn := openWayBackConn(t, st)
	for range 2 {
		if _, err := conn.run(t, block, ""); err != nil {
			t.Fatalf("roll back wake context: %v", err)
		}
	}
	var old struct {
		Op         string `json:"op"`
		Tree       string `json:"tree"`
		Role       string `json:"role"`
		Generation uint64 `json:"generation"`
		Task       string `json:"task"`
		WakeKind   string `json:"wakeKind"`
		WakeDetail string `json:"wakeDetail"`
	}
	var payload []byte
	if err := st.pool.QueryRow(ctx, `select payload from outbox where id = $1`, start).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&old); err != nil || old.Task != "unsaved explanation" {
		t.Fatalf("older strict start reader = %+v, %v; want the unsent explanation without new provenance", old, err)
	}
	if count := pauseCount(t, st, `select count(*) from schema_version where version = $1`, wakeContextVersion); count != 0 {
		t.Fatalf("rollback retained %d migration records, want none so roll-forward runs", count)
	}
	st = reopenStore(t, st)
	checkContexts := func() {
		t.Helper()
		rows, err := ReadWakeContexts(ctx, st.pool, token)
		if err != nil || !slices.Equal(contextIDs(rows), []int64{start, finished.ID}) {
			t.Fatalf("unsaved contexts after rollback/re-upgrade = %+v, %v; want both, including the finished start", rows, err)
		}
		if rows[0].Content != pending.Content || rows[1].Content != finished.Content || !bytes.Equal(rows[1].Recovery, finished.Recovery) {
			t.Fatalf("rollback lost recoverable explanation content: %+v", rows)
		}
	}
	checkContexts()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward over preserved contexts: %v", err)
	}
	st = reopenStore(t, st)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	checkContexts()
	if after := wakeContextWorkSnapshot(t, st); !reflect.DeepEqual(after, before) {
		t.Fatalf("rollback or re-upgrade changed old work: before %v, after %v", before, after)
	}
}

func TestProtectedWakeRetellsRemoveContextProvenance(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic} {
		for _, marked := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/typed=%t", kind, marked), func(t *testing.T) {
				st := migratedStore(t)
				ctx := t.Context()
				payload := fmt.Sprintf(`{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"task":"ordinary explanation","wakeKind":%q,"wakeDetail":"detail"}`, kind)
				queueStartPayload(t, st, claim.RoleImplementer, payload)
				if marked {
					if _, err := st.pool.Exec(ctx, `update outbox set payload = payload || '{"wakeContext":{}}'::jsonb`); err != nil {
						t.Fatal(err)
					}
				}
				for _, protected := range []bool{false, true} {
					if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
						return retellStarts(ctx, tx, rootIssue, func(kind, detail, task string) string { return task + " retold" }, protected,
							`where outbox.issue = $1`, rootIssue)
					}); err != nil {
						t.Fatal(err)
					}
					var marker bool
					if err := st.pool.QueryRow(ctx, `select payload ? 'wakeContext' from outbox`).Scan(&marker); err != nil {
						t.Fatal(err)
					}
					if marker != (marked && !protected) {
						t.Fatalf("protected=%t retell context marker=%t, want %t", protected, marker, marked && !protected)
					}
				}
			})
		}
	}
}
