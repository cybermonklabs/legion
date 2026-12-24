//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func init() {
	registerEngineContractCase("typed-events", func(t *testing.T) {
		t.Run("readiness-and-standing", func(t *testing.T) {
			dir := filepath.Join(filepath.Dir(os.Getenv(liveDaemonLogEnv)), "typed-evidence")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv(liveDaemonLogEnv, filepath.Join(dir, "daemon.log"))
			testEngineEvidence(t)
		})
		t.Run("queue-entry-recipients", testQueueEntryRecipients)
	})
}

func testQueueEntryRecipients(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch()
	first := createScratchDispatchIssue(t, d.base, "legion")
	code, wire := dispatchAnswerWith(t, d.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LEGION", "title": "Second queued issue", "labels": []string{"legion"},
	}, signedInAsThePerson)
	var issue struct{ Key string }
	if code != http.StatusCreated || json.Unmarshal(wire, &issue) != nil || issue.Key == "" {
		t.Fatalf("create second issue: HTTP %d: %s", code, wire)
	}
	second := issue.Key
	const repo, controller = "example/project", "typed-queue-controller"
	const checkRequest = "00000000-0000-4000-8000-000000000092"
	const firstArchitect, secondArchitect, merger, tester = "typed-architect-a1", "typed-architect-a2", "typed-merger", "typed-tester"
	ctx := t.Context()
	db, err := pgx.Connect(ctx, d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	execSQL := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	execSQL(`update projects set default_repo=$1 where key='LEGION'`, repo)
	execSQL(`insert into project_controllers(project_key,session,status_session,written_at)
		values ('LEGION',$1,$1,clock_timestamp())`, controller)
	for _, row := range []struct {
		issue, mode, architect, head string
		number                       int
	}{
		{first, "a1", firstArchitect, strings.Repeat("a", 40), 91},
		{second, "a2", secondArchitect, strings.Repeat("b", 40), 92},
	} {
		execSQL(`update issues set mode=$2,status='in_progress',claimed_at=clock_timestamp(),
			claimed_by=jsonb_build_object('kind','session','id',$3::text) where key=$1`, row.issue, row.mode, row.architect)
		execSQL(`insert into pull_request_heads(repo,number,head_sha,head_ref,base_ref,state,issue_key,checked_at,event_at)
			values ($1,$2,$3,'work','main','open',$4,clock_timestamp(),clock_timestamp())`, repo, row.number, row.head, row.issue)
	}
	execSQL(`insert into work_pr_bindings(repo,number,issue_key,task_id,carrier_issue) values ($1,92,$2,'build',$2)`, repo, second)
	execSQL(`insert into work_session_requests(request_id,issue_key,task_id,role,state,session_id,run_epoch,mode_epoch)
		select $2::uuid,key,'build','tester','reported',$3,run_epoch,mode_epoch from issues where key=$1
		union all select '00000000-0000-4000-8000-000000000093'::uuid,key,'build','merger','wanted',$4,run_epoch,mode_epoch from issues where key=$1`, second, checkRequest, tester, merger)
	tap := r.startTap(true)
	cmd := exec.CommandContext(ctx, "go", "test", "-p", "1", "-tags", "e2e", "-count=1", "-run", "^TestDriveTypedQueueEvents$", "./internal/dispatch/mergebot/mergebotstore")
	cmd.Dir = filepath.Join(r.root, "packages", "envoy")
	cmd.Env = append(os.Environ(), "DISPATCH_TEST_DATABASE_URL=", "LEGION_E2E_QUEUE_DATABASE="+d.database,
		"LEGION_E2E_QUEUE_ISSUE_A="+first, "LEGION_E2E_QUEUE_ISSUE_B="+second)
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("drive the merge bot store: %v\n%s", err, log)
	}
	const typ = "merge_queue.entry_changed"
	wantStates := []string{"failed", "queued", "building", "failed", "left"}
	for _, key := range []string{first, second} {
		subject := "notifications.dispatch.engine.LEGION." + key + "." + typ
		testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "queue entry states on "+subject, func() bool {
			var states []string
			for _, row := range tap.readRows() {
				if row.Type != typ {
					continue
				}
				if row.Subject == "notifications.dispatch.engine.LEGION.project."+typ {
					t.Fatalf("queue event escaped its issue: %s", row.Subject)
				}
				if row.Subject != subject {
					continue
				}
				var payload struct{ State string }
				if err := json.Unmarshal(row.Payload, &payload); err != nil || !slices.Equal(row.PayloadKeys, []string{"entry_id", "state"}) {
					t.Fatalf("not a content-free queue event: %s (%v)", row.Payload, err)
				}
				states = append(states, payload.State)
			}
			return slices.Equal(states, wantStates)
		})
	}
	for _, recipient := range []struct{ session, issue, refusal string }{
		{firstArchitect, first, "first-only"}, {secondArchitect, second, "foreign-only"},
		{merger, second, "foreign-only"}, {tester, second, "foreign-only"},
	} {
		testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "direct queue refusal to "+recipient.session, func() bool {
			for _, frame := range r.nats.storedOn("notifications.agent." + recipient.session) {
				var env listenerwire.Envelope
				var event struct {
					Type    string
					Payload engineevent.MergeQueueEntryChangedArchitect
				}
				if json.Unmarshal(frame.data, &env) != nil || json.Unmarshal([]byte(env.Payload), &event) != nil || event.Type != typ {
					continue
				}
				if event.Payload.IssueKey != recipient.issue {
					t.Fatalf("%s received the queue event for %s", recipient.session, event.Payload.IssueKey)
				}
				for _, refusal := range event.Payload.Payload.Refusals {
					if refusal.CheckID != recipient.refusal || refusal.IssueKey != recipient.issue ||
						(recipient.issue == second && (refusal.RequestID == nil || *refusal.RequestID != checkRequest)) {
						t.Fatalf("%s received the wrong refusal: %+v", recipient.session, refusal)
					}
					return true
				}
			}
			return false
		})
	}
	if frames := r.nats.storedOn("notifications.agent." + controller); len(frames) != 0 {
		t.Fatalf("controller got %d automatic copies", len(frames))
	}
	code, wire = dispatchAnswerWith(t, d.base, http.MethodPost, "/api/v1/agents/"+controller+"/messages", map[string]string{
		"body": "This direct controller message is not a queue relay.", "delivery": "btw",
	}, signedInAsThePerson)
	if code != http.StatusCreated {
		t.Fatalf("person-to-controller message: HTTP %d: %s", code, wire)
	}
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "person's direct controller message", func() bool {
		for _, frame := range r.nats.storedOn("notifications.agent." + controller) {
			if strings.Contains(string(frame.data), "not a queue relay") {
				return true
			}
		}
		return false
	})
}
