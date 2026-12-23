//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func init() { registerEngineContractCase("stop-epoch", testEngineStopEpoch) }

func testEngineStopEpoch(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch()
	tap := r.startTap(true)
	root := createScratchDispatchIssue(t, d.base, "legion")
	create := func(title, parent string) string {
		t.Helper()
		var issue struct {
			Key string `json:"key"`
		}
		fields := map[string]any{"project": "LEGION", "title": title}
		if parent != "" {
			fields["parent"] = parent
		}
		dispatchCall(t, d.base, http.MethodPost, "/api/v1/issues", fields, &issue)
		if issue.Key == "" {
			t.Fatalf("created no issue for %s", title)
		}
		return issue.Key
	}
	child := create("Child", root)
	grandchild := create("Grandchild", child)
	moved := create("Moving child", root)
	other := create("New parent", "")
	db, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	if _, err := db.Exec(t.Context(), `update issues set status='in_progress' where key=any($1)`, []string{root, child, grandchild, moved, other}); err != nil {
		t.Fatal(err)
	}
	// Outbox writes can update events after commit. Capture the inserting transaction,
	// not xmin of the most recently updated event tuple.
	if _, err := db.Exec(t.Context(), `
		create table observed_stop_commit(event_id bigint primary key, transaction_id xid8 not null);
		create function observe_stop_commit() returns trigger language plpgsql as $$
		begin
		    insert into observed_stop_commit values (new.id,pg_current_xact_id());
		    return new;
		end $$;
		create trigger observe_stop_commit after insert on events
		for each row when (new.type='issue.status_changed') execute function observe_stop_commit();
	`); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	person := &http.Request{Header: make(http.Header)}
	r.token("person", "LEGION")(person)
	token, ok := strings.CutPrefix(person.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		t.Fatal("missing fixture person token")
	}
	file := filepath.Join(home, "dispatch-token")
	writeProofFile(t, file, token+"\n")
	cli := func(args ...string) []byte {
		t.Helper()
		command := exec.CommandContext(testwait.Context(t), "bun", append([]string{"run", "packages/envoy-client/bin/dispatch.ts"}, args...)...)
		command.Dir = r.root
		command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home, "DISPATCH_URL=" + d.base,
			"DISPATCH_TOKEN_FILE=" + file, "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=engine-mode-operator", "DISPATCH_STATE_DIR=" + home}
		out, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("dispatch %v: %v\n%s", args, err, out)
		}
		return out
	}
	cli("issue-update", "--issue", moved, "--parent", other)
	cli("issue-update", "--issue", root, "--status", "icebox")
	var commitMarker string
	for _, key := range []string{root, child, grandchild} {
		observed := tap.await("notifications.dispatch.engine.LEGION."+key+".issue.status_changed", "")
		var status engineevent.IssueStatusChangedEngine
		if err := json.Unmarshal(observed.Payload, &status.Payload); err != nil || status.Payload.PreviousRunEpoch != 1 ||
			(key != root && status.Payload.Reason != "stop_by_parent") {
			t.Fatalf("bad stop for %s: %s (%v)", key, observed.Payload, err)
		}
		var xid string
		if err := db.QueryRow(t.Context(), `select proof.transaction_id::text
			from observed_stop_commit proof join events e on e.id=proof.event_id
			where e.engine_payload->>'event_id'=$1`, observed.EventID).Scan(&xid); err != nil {
			t.Fatal(err)
		}
		if commitMarker != "" && xid != commitMarker {
			t.Fatalf("stop of %s committed in %s, want %s", key, xid, commitMarker)
		}
		commitMarker = xid
	}
	cli("issue-update", "--issue", root, "--status", "todo")
	for _, row := range []struct {
		key, status string
		epoch       int64
	}{{root, "todo", 2}, {child, "backlog", 2}, {grandchild, "backlog", 2}, {moved, "in_progress", 1}} {
		var issue struct {
			Status   string `json:"status"`
			RunEpoch int64  `json:"run_epoch"`
		}
		out := cli("read", "--issue", row.key, "--json")
		if err := json.Unmarshal(out, &issue); err != nil || issue.Status != row.status || issue.RunEpoch != row.epoch {
			t.Fatalf("%s: want %s at epoch %d: %s (%v)", row.key, row.status, row.epoch, out, err)
		}
	}
}
