package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAReopeningNamesTheEventsOfEachIssueItsWriterSees(t *testing.T) {
	t.Parallel()
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden=%t", hidden), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssueWriteProjects(t, database)
			settles := clocktest.New(time.Now())
			mounted := newRLSServer(t, database, true, testServerOptions{browserPeers: true, documentClock: settles, parentStatusRuleProjects: []string{"PRIV"}})
			create := func(fields map[string]any) model.Issue {
				t.Helper()
				fields["force"] = true
				filed := issueWriteRequest(t, mounted, "alice", http.MethodPost, "/api/v1/issues", fields)
				requireTaken(t, "file an issue", filed, http.StatusCreated)
				return decodeBody[model.Issue](t, filed)
			}
			parent := create(map[string]any{"project": "PRIV", "title": "A parent whose spec waits for approval", "spec": "Context\n"})
			child := create(map[string]any{"project": "PUB", "title": "Its child", "parent": parent.Key})
			documents := mounted.served.deps.Docs.(contentWriteRecorder).Service
			settleNow(t, documents, database, parent.PrimaryArtifactID, settles)
			requestApproval(t, mounted.handler, parent.PrimaryArtifactID)
			edited := closedEditFixture{handler: mounted.handler, database: database, documents: documents, spec: parent.PrimaryArtifactID,
				peer: connectBrowserPeer(t, documents, parent.PrimaryArtifactID), clocks: []*clocktest.Fake{settles}}
			for _, key := range []string{child.Key, parent.Key} {
				requireTaken(t, "close "+key, issueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}), http.StatusOK)
			}
			seedExec(t, database, "keep the parent's document open to the edit", `update issues set closed_at = now() + interval '1 hour' where key = $1`, parent.Key)
			settleNow(t, documents, database, parent.PrimaryArtifactID, settles)
			settleClosedEdit(t, edited, replaceFirstParagraph("Context", "Context, edited after the close"))
			awaitBackgroundWrites(t, mounted.served)
			if hidden {
				takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
			}

			var last int64
			if err := database.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&last); err != nil {
				t.Fatal(err)
			}
			reopened := issueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/v2/issues/"+child.Key, map[string]any{"status": "todo"})
			requireTaken(t, "reopen the child", reopened, http.StatusOK)
			rows, err := database.Pool.Query(t.Context(), `select id, issue_key, type from events where id > $1 and issue_key in ($2, $3) order by id`, last, parent.Key, child.Key)
			if err != nil {
				t.Fatal(err)
			}
			type written struct {
				ID          int64
				Issue, Type string
			}
			events, err := pgx.CollectRows(rows, pgx.RowToStructByPos[written])
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(events, func(event written) bool { return event.Issue == parent.Key && event.Type == "ask.edited" }) {
				t.Fatalf("the reopening wrote %+v, and no event of the document service on the parent", events)
			}
			named := decodeBody[struct {
				Recipients model.WriteRecipients `json:"write_recipients"`
			}](t, reopened).Recipients.EventIDs
			for _, event := range events {
				if want := event.Issue == child.Key || !hidden; slices.Contains(named, event.ID) != want {
					t.Errorf("write_recipients names the %s of %s: %t, want %t", event.Type, event.Issue, !want, want)
				}
			}
			if hidden && len(named) >= len(events) {
				t.Errorf("write_recipients names %v, more than the writer's own of %+v", named, events)
			}
		})
	}
}

// TestAWriteNamesNoRecipientOfAHiddenParent: a write that tells its issue's parent names neither the parent's event nor
// who watches the parent to a writer who may not see it, whether the parent was hidden before the write or became hidden
// before its repeat.
func TestAWriteNamesNoRecipientOfAHiddenParent(t *testing.T) {
	t.Parallel()
	todo := map[string]any{"status": "todo"}
	for name, write := range map[string]struct {
		method, path string
		body         map[string]any
	}{
		"a v1 patch":         {http.MethodPatch, "/api/v1/issues/PUB-1", todo},
		"a v2 patch":         {http.MethodPatch, "/api/v2/issues/PUB-1", todo},
		"a v1 status change": {http.MethodPost, "/api/v1/issues/PUB-1/status-change", todo},
		"a v2 status write": {http.MethodPost, "/api/v2/issues/PUB-1/status-writes",
			map[string]any{"status": "todo", "expected_sequence": 0, "write_id": "414bdba8-1111-4111-8111-111111111111"}},
	} {
		mount := func(t *testing.T) (*rlsServer, func() (model.WriteRecipients, string)) {
			t.Helper()
			database := storetest.Open(t)
			seedIssueWriteProjects(t, database)
			seedIssueWriteRow(t, database, "PRIV-1", "", "in_progress", "A", nil)
			seedIssueWriteRow(t, database, "PUB-1", "PRIV-1", "triage", "B", nil)
			mounted := newRLSServer(t, database, true, testServerOptions{})
			mounted.served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
				rows, err := database.Pool.Query(ctx, `select id, issue_key from events where id = any($1) order by id`, ids)
				if err != nil {
					return nil, err
				}
				return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.WriteEventDestinations, error) {
					var event model.Event
					err := row.Scan(&event.ID, &event.IssueKey)
					return model.WriteEventDestinations{Event: event, Items: []model.WriteRecipient{{Kind: "session", ID: "watcher-of-" + *event.IssueKey, State: "routed"}}}, err
				})
			}
			send := func() (model.WriteRecipients, string) {
				t.Helper()
				request := withPerson(brokerRequest(t, write.method, write.path, write.body, "", ""), "bob")
				request.Header.Set(contracts.IdempotencyKeyHeader, "one-write")
				response := mounted.serve(t, request)
				requireTaken(t, name, response, http.StatusOK)
				return decodeBody[struct {
					Recipients model.WriteRecipients `json:"write_recipients"`
				}](t, response).Recipients, response.Body.String()
			}
			return mounted, send
		}
		requireOwnWatcherAlone := func(t *testing.T, mounted *rlsServer, named model.WriteRecipients, body string) {
			t.Helper()
			var own, parents []int64
			if err := mounted.database.Pool.QueryRow(t.Context(), `
				select array_agg(id) filter (where issue_key = 'PUB-1'), array_agg(id) filter (where issue_key = 'PRIV-1' and type = 'child.status') from events
			`).Scan(&own, &parents); err != nil || len(own) != 1 || len(parents) != 1 {
				t.Fatalf("the write logged %v on the issue and %v on its parent, %v; want one event on each", own, parents, err)
			}
			if strings.Contains(body, "PRIV-1") || !strings.Contains(body, "watcher-of-PUB-1") || !slices.Equal(named.EventIDs, own) {
				t.Errorf("the answer names %+v, want the issue's own event %v and watcher alone", named, own)
			}
		}
		t.Run(name+" to a parent never seen", func(t *testing.T) {
			t.Parallel()
			mounted, send := mount(t)
			takeProjectFromTheReader(t, mounted.database, mounted.served.deps.Events, "PRIV")
			named, body := send()
			requireOwnWatcherAlone(t, mounted, named, body)
		})
		t.Run(name+" repeated once the parent is hidden", func(t *testing.T) {
			t.Parallel()
			mounted, send := mount(t)
			first, body := send()
			if !strings.Contains(body, "watcher-of-PRIV-1") || !strings.Contains(body, "watcher-of-PUB-1") {
				t.Fatalf("the write names %+v, want the watchers of the issue and of its public parent", first)
			}
			takeProjectFromTheReader(t, mounted.database, mounted.served.deps.Events, "PRIV")
			again, body := send()
			requireOwnWatcherAlone(t, mounted, again, body)
			if again.Known {
				t.Errorf("the repeat names fewer events than the first answer %v and calls itself complete", first.EventIDs)
			}
		})
	}
}

func TestAWriteWhoseEventsCannotBeCheckedNamesNone(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	served.deps.ResolveWriteDestinations = func(context.Context, []int64) ([]model.WriteEventDestinations, error) {
		return []model.WriteEventDestinations{{Event: model.Event{ID: 1}, Items: []model.WriteRecipient{{Kind: "session", ID: "a watcher", State: "routed"}}}}, nil
	}
	ctx, cancel := context.WithCancel(withHeldViewer(served.requestContext(t.Context()), model.Viewer{Person: "bob", AnyPrivate: true}))
	cancel()
	answer := served.writeRecipients(ctx, []int64{1, 2})
	if answer.Known || answer.EventIDs == nil || len(answer.EventIDs) != 0 || len(answer.Items) != 0 {
		t.Errorf("a write whose events could not be checked answers %+v, want no event, no recipient and known false", answer)
	}
}
