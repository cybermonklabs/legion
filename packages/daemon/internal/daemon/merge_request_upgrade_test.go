package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/roundtrip"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const legacyMergeReadRemoval = 20261228153512

func TestUnreadNewWorkRequestsReachTheAccountablePeopleAfterUpgrade(t *testing.T) {
	ctx := t.Context()
	st, runner, listener := mergeRequestUpgradeRig(t)
	board := startRoutedCheckDispatch(t)
	assigned := createScratchDispatchIssue(t, board.base, "legion")
	const assignee = "upgrade-assignee"
	readMergeUpgradeJSON(t, board, http.MethodGet, "/api/v1/whoami", nil, nil, assignee)
	fallback := mergeUpgradeIssue(t, board, "No issue assignee")
	unaffected := mergeUpgradeIssue(t, board, "An unaffected issue at the same status")
	for _, issue := range []string{assigned, fallback, unaffected} {
		setDispatchStatus(t, board.base, issue, "todo")
	}
	readMergeUpgradeJSON(t, board, http.MethodPatch, "/api/v1/issues/"+assigned, map[string]any{"assignee": assignee}, nil, "smoke")
	readMergeUpgradeJSON(t, board, http.MethodPatch, "/api/v1/issues/"+fallback, map[string]any{"assignee": nil}, nil, "smoke")
	for _, issue := range []string{assigned, fallback, unaffected} {
		seedOldTodoAfterDone(t, st, issue)
	}
	seedMergeUpgradeRow(t, st, assigned, "unread")
	seedMergeUpgradeRow(t, st, fallback, "stopped")
	if applied, err := st.PG().Migrate(ctx, []migrations.Migration{{Version: 90000000000000, Name: "unrelated migration", SQL: "select 1"}}); err != nil || applied != 1 {
		t.Fatalf("the unrelated migration ran %d times, want one: %v", applied, err)
	}
	var before, unrelatedMarks int
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where kind = 'merge_read'`).Scan(&before); err != nil || before != 2 {
		t.Fatalf("the unrelated migration left %d old waiting rows, want 2: %v", before, err)
	}
	if err := st.Pool().QueryRow(ctx, `select count(*) from processed_events`).Scan(&unrelatedMarks); err != nil || unrelatedMarks != 0 {
		t.Fatalf("the unrelated migration wrote %d processed markers, want zero: %v", unrelatedMarks, err)
	}
	var otherRows int
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where kind <> 'merge_read'`).Scan(&otherRows); err != nil || otherRows != 0 {
		t.Fatalf("the unrelated migration queued %d other outbox rows, want zero: %v", otherRows, err)
	}
	runner.dispatch = dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	runMergeRequestUpgrade(t, st, runner)
	for _, tc := range []struct{ person, issue string }{{assignee, assigned}, {"smoke", fallback}} {
		var inbox struct {
			Items []struct {
				Kind   string `json:"kind"`
				Unread bool   `json:"unread"`
				Thread string `json:"thread_id"`
				Issue  struct {
					Key string `json:"key"`
				} `json:"issue"`
			} `json:"items"`
		}
		readMergeUpgradeJSON(t, board, http.MethodGet, "/api/v2/me/threads?state=unread", nil, &inbox, tc.person)
		var received []string
		for _, row := range inbox.Items {
			if row.Kind != "message" || !row.Unread {
				continue
			}
			if row.Issue.Key != tc.issue {
				t.Errorf("%s received an unexpected upgrade message on %s", tc.person, row.Issue.Key)
				continue
			}
			received = append(received, row.Thread)
		}
		if len(received) != 1 || received[0] == "" {
			t.Errorf("%s has %d unread upgrade messages on %s, want one", tc.person, len(received), tc.issue)
			continue
		}
		var post struct {
			Message struct {
				Body string `json:"body"`
			} `json:"message"`
		}
		readMergeUpgradeJSON(t, board, http.MethodGet, "/api/v1/issues/"+tc.issue+"/messages/"+received[0], nil, &post, tc.person)
		body := strings.ToLower(post.Message.Body)
		if !strings.Contains(body, "original requester could not be identified") || !strings.Contains(body, "upgrade") ||
			strings.Contains(body, "historical-person") || strings.Contains(body, "legacy private request") {
			t.Errorf("the unread question on %s did not explain the missing requester without exposing the old request: %q", tc.issue, body)
		}
	}
	if topics := listener.attemptedTopics(); len(topics) != 0 {
		t.Fatalf("the unread new-work notices reached roles %v, want none", topics)
	}
}

func TestTheProjectDefaultGetsOneQuestionAfterTheOldUpgradeDeletedTheRows(t *testing.T) {
	st, runner, listener := mergeRequestUpgradeRig(t)
	board := startRoutedCheckDispatch(t)
	issue := createScratchDispatchIssue(t, board.base, "legion")
	setDispatchStatus(t, board.base, issue, "todo")
	seedOldTodoAfterDone(t, st, issue)
	seedMergeUpgradeRow(t, st, issue, "unread")
	all := legacyMergeUpgradeMigrations(t)
	cut := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == legacyMergeReadRemoval })
	applyMigrationsByHand(t, st, all[cut:cut+1])
	assertOldMergeReadsGone(t, st)
	var writes int
	transport := roundtrip.Func(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost {
			writes++
		}
		return http.DefaultTransport.RoundTrip(req)
	})
	runner.dispatch = dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", transport))
	runMergeRequestUpgrade(t, st, runner)
	var questions struct {
		Items []struct {
			ID       string          `json:"id"`
			Question string          `json:"question"`
			Issue    json.RawMessage `json:"issue"`
			Document *struct {
				Project string `json:"project"`
			} `json:"document"`
		} `json:"items"`
	}
	testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "the project default to have one open new-work upgrade question", func() bool {
		readMergeUpgradeJSON(t, board, http.MethodGet, "/api/v2/asks?waiting_on=me&project=LEGION", nil, &questions, "smoke")
		return len(questions.Items) == 1
	})
	question := questions.Items[0]
	body := strings.ToLower(question.Question)
	if question.ID == "" || question.Document == nil || question.Document.Project != "LEGION" ||
		len(question.Issue) != 0 && string(question.Issue) != "null" ||
		!strings.Contains(body, "original requester and issue could not be identified") || !strings.Contains(body, "earlier upgrade") ||
		!strings.Contains(body, "still need") || strings.Contains(body, strings.ToLower(issue)) || strings.Contains(body, "historical-person") {
		t.Fatalf("the project default's upgrade question has the wrong owner, reason, or request: %+v", question)
	}
	if writes != 1 {
		t.Errorf("the earlier upgrade triggered %d Dispatch writes over two boots, want one", writes)
	}
	if rows := outboxRows(t, st.Pool()); rows != 0 {
		t.Errorf("the confirmed project upgrade question left %d outbox rows, want zero", rows)
	}
	if topics := listener.attemptedTopics(); len(topics) != 0 {
		t.Fatalf("the project’s upgrade question reached roles %v, want none", topics)
	}
}

func TestTheUpgradeDoesNotReplaceAnExistingProjectDocument(t *testing.T) {
	st, runner, _ := mergeRequestUpgradeRig(t)
	board := startRoutedCheckDispatch(t)
	readMergeUpgradeJSON(t, board, http.MethodPost, "/api/v1/projects", map[string]string{"key": "LEGION", "name": "Scratch Legion"}, nil, "smoke")
	all := legacyMergeUpgradeMigrations(t)
	cut := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == legacyMergeReadRemoval })
	applyMigrationsByHand(t, st, all[cut:cut+1])
	var existing struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	const existingContent = "# A person's existing upgrade notes"
	readMergeUpgradeJSON(t, board, http.MethodPost, "/api/v1/projects/LEGION/artifacts", map[string]string{
		"name": "legion-merge-read-upgrade-20261228153512.md", "content": existingContent,
	}, &existing, "smoke")
	if existing.Artifact.ID == "" {
		t.Fatal("the existing document was not created")
	}
	runner.dispatch = dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	runMergeRequestUpgrade(t, st, runner)
	var text struct {
		Markdown string `json:"markdown"`
	}
	readMergeUpgradeJSON(t, board, http.MethodGet, "/api/v1/artifacts/"+existing.Artifact.ID+"/text", nil, &text, "smoke")
	if strings.TrimSpace(text.Markdown) != existingContent {
		t.Fatalf("the upgrade replaced a person's existing document with %q", text.Markdown)
	}
	var queued, refused int
	if err := st.Pool().QueryRow(t.Context(), `select
		count(*) filter (where source = 'merge-read-upgrade-queued'),
		count(*) filter (where source = 'merge-read-upgrade-undelivered')
		from processed_events where event_id = 'LEGION'`).Scan(&queued, &refused); err != nil || queued != 1 || refused != 1 {
		t.Fatalf("the document collision left %d queued markers and %d undelivered markers (%v), want one each", queued, refused, err)
	}
}

func TestTheUpgradeKeepsItsOutboxWhenTheDocumentHasNoAsk(t *testing.T) {
	st, runner, _ := mergeRequestUpgradeRig(t)
	board := startRoutedCheckDispatch(t)
	readMergeUpgradeJSON(t, board, http.MethodPost, "/api/v1/projects", map[string]string{"key": "LEGION", "name": "Scratch Legion"}, nil, "smoke")
	all := legacyMergeUpgradeMigrations(t)
	cut := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == legacyMergeReadRemoval })
	applyMigrationsByHand(t, st, all[cut:cut+1])
	signed := signedScratchDaemonTransport(t, "LEGION", nil)
	var stored bool
	runner.dispatch = dispatch.New(board.base, api.DaemonAPIVersion(), roundtrip.Func(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost {
			return signed.RoundTrip(req)
		}
		var upload map[string]any
		if err := json.NewDecoder(req.Body).Decode(&upload); err != nil {
			return nil, err
		}
		upload["content"] = "This document has no decision block."
		body, err := json.Marshal(upload)
		if err != nil {
			return nil, err
		}
		req = req.Clone(req.Context())
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		req.Body, _ = req.GetBody()
		req.ContentLength = int64(len(body))
		response, err := signed.RoundTrip(req)
		stored = err == nil && response.StatusCode == http.StatusCreated
		return response, err
	}))
	runMergeRequestUpgrade(t, st, runner)
	if !stored {
		t.Fatal("the document-only control did not reach a successful write")
	}
	var questions struct {
		Items []json.RawMessage `json:"items"`
	}
	readMergeUpgradeJSON(t, board, http.MethodGet, "/api/v2/asks?waiting_on=me&project=LEGION", nil, &questions, "smoke")
	if len(questions.Items) != 0 {
		t.Fatalf("the document-only control created %d questions, want zero", len(questions.Items))
	}
	var reason string
	err := st.Pool().QueryRow(t.Context(), `select last_error from outbox where kind = 'dispatch_message' and issue = 'LEGION'`).Scan(&reason)
	if err != nil || !strings.Contains(reason, "could not confirm the project upgrade question") {
		t.Fatalf("the saved document without an ask left outbox error %q (%v), want a recorded delivery failure", reason, err)
	}
}

func TestTheUpgradeRecordsAnOlderDispatchWritersRefusal(t *testing.T) {
	st, runner, _ := mergeRequestUpgradeRig(t)
	all := legacyMergeUpgradeMigrations(t)
	cut := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == legacyMergeReadRemoval })
	applyMigrationsByHand(t, st, all[cut:cut+1])

	var logs bytes.Buffer
	runner.log = slog.New(slog.NewJSONHandler(&logs, nil))
	var writes int
	runner.dispatch = dispatch.New("http://127.0.0.1", api.DaemonAPIVersion(), roundtrip.Func(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.Path != "/api/v2/projects/LEGION/artifacts" {
			return nil, fmt.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
		}
		writes++
		return &http.Response{
			StatusCode: http.StatusConflict,
			Header:     http.Header{dispatch.IdempotencyKeyHeader: {req.Header.Get(dispatch.IdempotencyKeyHeader)}},
			Body: io.NopCloser(strings.NewReader(
				`{"code":"PRECONDITION_FAILED","error":"the document has no token for an upload to name"}`)),
		}, nil
	}))
	runMergeRequestUpgrade(t, st, runner)

	var refused int
	if err := st.Pool().QueryRow(t.Context(), `select count(*) from processed_events
		where source = 'merge-read-upgrade-undelivered' and event_id = 'LEGION'`).Scan(&refused); err != nil || refused != 1 {
		t.Fatalf("the older writer left %d undelivered records (%v), want one for LEGION", refused, err)
	}
	if writes != 1 || outboxRows(t, st.Pool()) != 0 {
		t.Fatalf("the older writer's refusal left %d writes or a pending row after two boots, want one write and no pending row", writes)
	}
	entries := loggedMessages(t, logs.String(), "outbox new-work upgrade question delivery was not confirmed")
	if len(entries) != 1 || entries[0]["subject"] != "LEGION" ||
		!strings.Contains(fmt.Sprint(entries[0]["error"]), "was not delivered because this Dispatch server does not support the create-if-absent precondition") {
		t.Fatalf("the older writer's refusal lacked the project and delivery reason: %s", logs.String())
	}
}

func TestTheOldMergeReadMigrationCompletesWhenCaptureIsRefused(t *testing.T) {
	ctx := t.Context()
	st, _, _ := mergeRequestUpgradeRig(t)
	seedMergeUpgradeRow(t, st, "LEGION-1", "unread")
	if _, err := st.Pool().Exec(ctx, `create function refuse_merge_read_capture() returns trigger language plpgsql as $$
		begin raise exception 'test refused the upgrade capture'; end $$;
		create trigger refuse_merge_read_capture before insert on processed_events
		for each row execute function refuse_merge_read_capture()`); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	p, err := pg.Open(ctx, st.Pool().Config().ConnString(), pg.WithLog(slog.New(slog.NewJSONHandler(&logged, nil))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	all := legacyMergeUpgradeMigrations(t)
	cut := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == legacyMergeReadRemoval })
	if applied, err := p.Migrate(ctx, all[cut:cut+1]); err != nil || applied != 1 {
		t.Fatalf("upgrade applied %d migrations, want the deletion despite refused capture: %v", applied, err)
	}
	assertOldMergeReadsGone(t, st)
	if got := logged.String(); !strings.Contains(got, "affected issue was not captured") || !strings.Contains(got, "test refused the upgrade capture") {
		t.Fatalf("migration completed without recording the failed capture: %s", got)
	}
	t.Log(logged.String())
}

func legacyMergeUpgradeMigrations(t *testing.T) []migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(all, func(m migrations.Migration) bool { return m.Version == legacyMergeReadRemoval }) {
		t.Fatal("missing the original merge-read deletion migration")
	}
	return all
}

func mergeRequestUpgradeRig(t *testing.T) (*store.Store, *outbox, *controllerRoleListener) {
	t.Helper()
	ctx := t.Context()
	st, err := store.Open(ctx, testdb.Database(t, "legion_merge_request_upgrade"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	st.Pool().UseProject("LEGION")
	all := legacyMergeUpgradeMigrations(t)
	cut := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == legacyMergeReadRemoval })
	applyMigrationsByHand(t, st, all[:cut])
	if _, err := st.Pool().Exec(ctx, `insert into daemon_boot (project, started_at) values ('LEGION', now() - interval '1 day')`); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	runner, listener := routedOutbox(t, &logs, time.Now)
	runner.pool, runner.records = st.Pool(), record.NewStore()
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(logs.String())
		}
	})
	return st, runner, listener
}

func seedMergeUpgradeRow(t *testing.T, st *store.Store, issue, state string) {
	t.Helper()
	const payload = `jsonb_build_object('issue', $1::text, 'generation', 1, 'requester', 'person',
		'request', 'legacy private request', 'person', 'historical-person', 'progress', jsonb_build_object('state', $2::text))`
	if _, err := st.Pool().Exec(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('merge_read', $1, `+payload+`, 0, now(), '')`, issue, state); err != nil {
		t.Fatalf("seed the legacy waiting row on %s: %v", issue, err)
	}
}

func seedOldTodoAfterDone(t *testing.T, st *store.Store, issue string) {
	t.Helper()
	if _, err := st.Pool().Exec(t.Context(), `insert into issues
		(key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq)
		values ($1, $1, 'LEGION', $1, 'done', 1, 'todo', 'todo', 'U', 1)`, issue); err != nil {
		t.Fatalf("seed the previous release's todo issue %s: %v", issue, err)
	}
}

func runMergeRequestUpgrade(t *testing.T, st *store.Store, runner *outbox) {
	t.Helper()
	for range 2 {
		if _, err := st.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := st.RetireObsoleteWorkAtBoot(t.Context(), "LEGION", time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := runner.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	assertOldMergeReadsGone(t, st)
}

func assertOldMergeReadsGone(t *testing.T, st *store.Store) {
	t.Helper()
	var rows int
	if err := st.Pool().QueryRow(t.Context(), `select count(*) from outbox where kind = 'merge_read'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("upstream migration left %d merge-read rows, want zero: %v", rows, err)
	}
}

func mergeUpgradeIssue(t *testing.T, board *scratchDispatch, title string) string {
	t.Helper()
	var created struct {
		Key string `json:"key"`
	}
	readMergeUpgradeJSON(t, board, http.MethodPost, "/api/v1/issues", map[string]string{"project": "LEGION", "title": title}, &created, "smoke")
	if created.Key == "" {
		t.Fatal("could not create another Dispatch issue for the upgrade")
	}
	return created.Key
}

func readMergeUpgradeJSON(t *testing.T, board *scratchDispatch, method, path string, input, answer any, login string) {
	t.Helper()
	status, body := dispatchAnswerWith(t, board.base, method, path, input, func(req *http.Request) {
		req.Header.Set("X-Dispatch-User", login)
	})
	if status < 200 || status >= 300 {
		t.Fatalf("%s %s for %s returned HTTP %d: %s", method, path, login, status, body)
	}
	if answer != nil {
		if err := json.Unmarshal(body, answer); err != nil {
			t.Fatal(fmt.Errorf("decode %s: %w", path, err))
		}
	}
}
