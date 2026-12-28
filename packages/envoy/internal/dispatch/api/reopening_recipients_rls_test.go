package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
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
