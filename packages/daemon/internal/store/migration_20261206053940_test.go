package store

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The migration marks no claim it finds. Its way back, which an operator runs before a release
// from before it starts, takes the key afterSignOff off every supervise row and leaves every other
// key, so that release, which decodes a payload strictly, decodes the merger's start the workflow
// marked; and it clears every claim's mark, which that release would leave standing for the roll
// forward to read as a sign-off still waiting. A supervise row with no such key stays as it is.
func TestSignOffWakeUpgradeAndWayBack(t *testing.T) {
	t.Parallel()
	const version = 20261206053940
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	exec := func(sql string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('legion-legion-legion-208-merger', 'legion', 'LEGION-208', 'LEGION-208', 'merger', 1,
		'session', '/session.jsonl', 'queued', 0, 0, 0, 0)`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	read := func(query string) bool {
		t.Helper()
		var got bool
		if err := st.Pool().QueryRow(ctx, query).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if !read(`select sign_off_mark_at is null from claims`) {
		t.Fatal("the migration marked a claim it found")
	}
	exec(`update claims set sign_off_mark_at = now()`)
	const (
		marked = `{"op":"start","tree":"LEGION-208","role":"merger","generation":1,"phase":"merging","task":"Merge LEGION-208.","entry":3,"afterSignOff":true}`
		plain  = `{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"phase":"testing","task":"Test LEGION-208.","entry":2}`
	)
	exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('supervise', 'LEGION-208', '` + marked + `', 0, now(), ''),
		('supervise', 'LEGION-208', '` + plain + `', 0, now(), '')`)
	if err := decodeWithout([]byte(marked), record.SuperviseRequest{}, []string{"AfterSignOff"}); err == nil {
		t.Fatal("the release before decoded a start that carries afterSignOff; the way back has nothing to undo")
	}
	wayBack, err := migrations.WayBack(version)
	if err != nil {
		t.Fatal(err)
	}
	exec(wayBack)
	rows, err := st.Pool().Query(ctx, `select payload from outbox where kind = 'supervise' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	var payloads [][]byte
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatal(err)
		}
		payloads = append(payloads, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(payloads) != 2 {
		t.Fatalf("the way back left %d supervise rows, want the 2 it found", len(payloads))
	}
	keptAllBut(t, "the merger's start", marked, payloads[0], "afterSignOff")
	if err := decodeWithout(payloads[0], record.SuperviseRequest{}, []string{"AfterSignOff"}); err != nil {
		t.Fatalf("the release before refuses the merger's start the way back left: %v", err)
	}
	keptAllBut(t, "the tester's start", plain, payloads[1], "afterSignOff")
	if !read(`select sign_off_mark_at is null from claims`) {
		t.Fatal("the way back left a claim's sign-off mark standing")
	}
}
