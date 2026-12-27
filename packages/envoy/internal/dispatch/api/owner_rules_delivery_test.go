package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func hideOwnerDeliveryProject(t *testing.T, database *store.Store, deps Deps, hidden bool) {
	t.Helper()
	if !hidden {
		return
	}
	accessWrite(t, database, "hide the delivery's other project", func(tx pgx.Tx) error {
		actor := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "PRIV", "alice", actor); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "PRIV", model.ProjectPrivate, actor, noWaitRestriction)
		return err
	})
}

func seedOwnerDeliveryProjects(t *testing.T, database *store.Store, deps Deps) {
	t.Helper()
	for _, key := range []string{"PUB", "PRIV"} {
		seedExec(t, database, "seed delivery project", `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, key)
		seedExec(t, database, "seed delivery issue", `insert into issues
			(key, project_key, number, title, status, rank, created_by)
			values ($1 || '-1', $1, 1, $1, 'triage', $1, '{"kind":"user","id":"alice"}')`, key)
	}
	seedMember(t, database, deps, "alice", "full", "")
	seedMember(t, database, deps, "bob", "full", "")
}

func TestOwnerLinkedPullReadsReachHiddenRepositories(t *testing.T) {
	for _, state := range []string{"open", "merged"} {
		for _, hidden := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/hidden=%t", state, hidden), func(t *testing.T) {
				const repo = "acme/hidden-delivery"
				handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{mergeWindowRepos: []string{repo}, settle: time.Hour})
				seedOwnerDeliveryProjects(t, database, deps)
				seedExec(t, database, "map the repository", `insert into repo_projects (repo, project, created_by)
					values ($1, 'PRIV', '{"kind":"user","id":"alice"}')`, repo)
				seedExec(t, database, "seed linked head", `insert into pull_request_heads
					(repo, number, head_sha, head_ref, base_ref, state, issue_key, checked_at)
					values ($1, 7, $2, 'work', 'main', $3, 'PRIV-1', now())`, repo, strings.Repeat("7", 40), state)
				hideOwnerDeliveryProject(t, database, deps, hidden)
				holdToProjects(t, database, map[string]string{
					"pull_request_heads":      `(select project from repo_projects r where r.repo = lower(pull_request_heads.repo))`,
					"pull_request_link_reads": `(select project from repo_projects r where r.repo = lower(pull_request_link_reads.repo))`,
				})
				for _, links := range [][]map[string]string{{{"url": "https://github.com/" + repo + "/pull/7"}}, {}} {
					response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/PUB-1", map[string]any{"external_links": links}, "bob")
					requireTaken(t, "change a pull request link", response, http.StatusOK)
					var unread, owed bool
					if err := database.Pool.QueryRow(t.Context(), `select checked_at is null,
						exists (select from pull_request_link_reads where repo = $1 and number = 7)
						from pull_request_heads where repo = $1 and number = 7`, repo).Scan(&unread, &owed); err != nil {
						t.Fatal(err)
					}
					if !unread || owed != (state == "open") {
						t.Fatalf("linked %s head: unread=%t, owed=%t; want unread and owed=%t", state, unread, owed, state == "open")
					}
					seedExec(t, database, "stamp the head read again", `update pull_request_heads set checked_at = now() where repo = $1 and number = 7`, repo)
				}
			})
		}
	}
}

func TestOwnerWithdrawalRecordsHiddenMessagesWithoutAnsweringThem(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden=%t", hidden), func(t *testing.T) {
			stream := agentstream.NewMemory()
			handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{agentStream: stream, settle: time.Hour})
			seedOwnerDeliveryProjects(t, database, deps)
			if settled, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
				Session: interruptTestSession, Person: "alice", Project: "PUB", Projects: []string{"PUB"}, Broker: true,
			}); err != nil || !settled {
				t.Fatalf("record the session's use: settled=%t error=%v", settled, err)
			}
			visible, private, unrelated := uuid.NewString(), uuid.NewString(), uuid.NewString()
			for _, row := range []struct{ id, issue, session string }{
				{visible, "PUB-1", interruptTestSession}, {private, "PRIV-1", interruptTestSession}, {unrelated, "PRIV-1", otherInterruptTestSession},
			} {
				seedExec(t, database, "seed a withdrawn message", `insert into messages (id, issue_key, author, body, target)
					values ($1, $2, '{"kind":"user","id":"alice"}', 'Withdraw this work', 'session:' || $3)`, row.id, row.issue, row.session)
				seedExec(t, database, "seed the session attempt", `insert into message_deliveries (message_id, attempt, delivery, session_id, state)
					values ($1, 1, 'steer', $2, 'sent')`, row.id, row.session)
			}
			hideOwnerDeliveryProject(t, database, deps, hidden)
			holdToProjects(t, database, map[string]string{
				"issues":             "project_key",
				"messages":           projectOfKey("issue_key"),
				"message_deliveries": `(select ` + projectOfKey("m.issue_key") + ` from messages m where m.id = message_deliveries.message_id)`,
				"events":             `coalesce(project_key, ` + projectOfKey("issue_key") + `)`,
			})
			setStopped(t, stream, interruptTestSession, visible, private, unrelated, "not-a-message-id")
			for range 2 {
				response := dispatchRequest(t, handler, http.MethodPost, "/api/v2"+interruptTestPath, agentInterruptInput{TurnID: "running"}, "bob")
				requireTaken(t, "record the session's stop", response, http.StatusOK)
				answer := decodeBody[agentInterruptResponse](t, response)
				want := []string{visible}
				if !hidden {
					want = append(want, private)
				}
				if answer.Withdrawn == nil || !slices.Equal(*answer.Withdrawn, want) {
					t.Fatalf("withdrawal answer %s; want %v", response.Body, want)
				}
			}
			var marked, receipts, unrelatedMarks int
			if err := database.Pool.QueryRow(t.Context(), `select
				(select count(*) from message_deliveries where message_id = any($1::uuid[]) and withdrawn_at is not null),
				(select count(*) from events where type = 'message.withdrawn' and payload->>'message_id' = any($2::text[])),
				(select count(*) from message_deliveries where message_id = $3 and withdrawn_at is not null)`,
				[]string{visible, private}, []string{visible, private}, unrelated).Scan(&marked, &receipts, &unrelatedMarks); err != nil {
				t.Fatal(err)
			}
			if marked != 2 || receipts != 2 || unrelatedMarks != 0 {
				t.Fatalf("marked=%d receipts=%d unrelated=%d; want 2, 2, 0", marked, receipts, unrelatedMarks)
			}
		})
	}
}

func TestOwnerAnsweredDeliveryRecordsItsStoredHiddenSession(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden=%t", hidden), func(t *testing.T) {
			const reached = "the-stored-reached-session"
			handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
			seedOwnerDeliveryProjects(t, database, deps)
			comment := uuid.NewString()
			seedExec(t, database, "seed a delivered comment", `insert into comments (id, issue_key, author, body)
				values ($1, 'PUB-1', '{"kind":"user","id":"alice"}', 'Please answer')`, comment)
			seedExec(t, database, "seed its mention", `insert into comment_mentions (comment_id, target, delivery)
				values ($1, $2, 'btw')`, comment, "session:"+reached)
			seedExec(t, database, "seed its failed attempt", `insert into comment_deliveries
				(comment_id, target, attempt, delivery, session_id, state)
				values ($1, $2, 1, 'btw', $3, 'failed')`, comment, "session:"+reached, reached)
			hideOwnerDeliveryProject(t, database, deps, hidden)
			holdToProjects(t, database, map[string]string{
				"graph_nodes":  `case when kind = 'session' and id = '` + reached + `' then 'PRIV' else 'PUB' end`,
				"graph_tuples": `case when kind = 'delivered_to' and to_kind = 'session' and to_id = '` + reached + `' then 'PRIV' else 'PUB' end`,
			})
			response := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment+"/reply", map[string]any{
				"actor": model.Actor{Kind: "session", ID: reached}, "attempt": 1, "body": "The work holds",
			})
			requireTaken(t, "answer the failed delivery", response, http.StatusCreated)
			var nodes, facts int
			if err := database.Pool.QueryRow(t.Context(), `select
				(select count(*) from graph_nodes where kind = 'session' and id = $1),
				(select count(*) from graph_tuples where from_kind = 'comment' and from_id = $2 and kind = 'delivered_to'
					and to_kind = 'session' and to_id = $1 and asserted)`, reached, comment).Scan(&nodes, &facts); err != nil {
				t.Fatal(err)
			}
			if nodes != 1 || facts != 1 {
				t.Fatalf("stored session nodes=%d delivered_to=%d; want one each", nodes, facts)
			}
		})
	}
}

func TestOwnerHeadPersistenceDoesNotUseItsReadersAttribution(t *testing.T) {
	for _, existing := range []bool{false, true} {
		for _, hidden := range []bool{false, true} {
			t.Run(fmt.Sprintf("existing=%t/hidden=%t", existing, hidden), func(t *testing.T) {
				const repo = "acme/widgets"
				standIn := newReadThroughStandIn(t, repo)
				handler, database, served := standIn.process(t, nil)
				seedOwnerDeliveryProjects(t, database, served.deps)
				seedExec(t, database, "set the attribution repositories", `update projects set default_repo = $1 where key in ('PUB', 'PRIV')`, repo)
				seedExec(t, database, "set the repository's owner", `insert into repo_projects (repo, project, created_by)
					values ($1, 'PUB', '{"kind":"user","id":"alice"}')`, repo)
				uploadDocument(t, handler, "/api/v1/issues/PUB-1", "verification.md", twoChecks)
				requireTaken(t, "record a result before its pull request is known",
					recordResult(t, handler, "PUB-1", resultBody("k1", "pass", headCommit, nil)), http.StatusCreated)
				if existing {
					seedExec(t, database, "seed the hidden head's earlier attribution", `insert into pull_request_heads
						(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, attribution_complete)
						values ($1, 71, $2, 'legion/x', 'main', 'open', 'PRIV-1', 'title_body', true)`,
						repo, strings.Repeat("7", 40))
				}
				hideOwnerDeliveryProject(t, database, served.deps, hidden)
				headProject := `case when issue_key is null or ` + projectOfKey("issue_key") + ` = any((select dispatch_viewer_projects())::text[])
					then (select project from repo_projects r where r.repo = lower(pull_request_heads.repo)) else '__hidden__' end`
				holdToProjects(t, database, map[string]string{
					"issues":               "project_key",
					"issue_external_links": projectOfKey("issue_key"),
					"pull_request_heads":   headProject,
					"events":               `coalesce(project_key, ` + projectOfKey("issue_key") + `)`,
				})
				forgetCommitPullReads(t, served)
				standIn.fake.answers(openPullAt(71, "PRIV-1"))
				standIn.fake.listsCommits(func(_, _ string) string {
					return `{"message":"not a commit list"}`
				})
				response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/PUB-1/results", nil, "bob")
				requireTaken(t, "discover a pull request of another project", response, http.StatusOK)
				var issue, sha string
				var complete, checked bool
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(issue_key, ''), head_sha, attribution_complete, checked_at is not null
					from pull_request_heads where repo = $1 and number = 71`, repo).Scan(&issue, &sha, &complete, &checked); err != nil {
					t.Fatal(err)
				}
				if issue != "PRIV-1" || sha != headCommit || !complete || !checked {
					t.Fatalf("stored head: issue=%q sha=%q complete=%t checked=%t; want PRIV-1 at the read head, complete and checked",
						issue, sha, complete, checked)
				}
				if standIn.fake.asks(repo) == 0 {
					t.Fatal("the result did not read its commit's pull requests")
				}
				if hidden && (strings.Contains(response.Body.String(), "PRIV-1") || strings.Contains(response.Body.String(), `"pull_request":71`)) {
					t.Fatalf("the result disclosed the hidden target: %s", response.Body)
				}
				var events int
				if err := database.Pool.QueryRow(t.Context(), `select count(*) from events
					where issue_key = 'PRIV-1' and type = $1`, delivery.AttributionEventType).Scan(&events); err != nil {
					t.Fatal(err)
				}
				if !existing && events != 1 {
					t.Fatalf("the newly attributed hidden issue has %d move events, want one", events)
				}
				stale, err := delivery.ListStalePullRequestHeads(t.Context(), database.Pool, delivery.PullRequestHeadBatch)
				if err != nil {
					t.Fatal(err)
				}
				if slices.ContainsFunc(stale, func(head delivery.PullRequestHead) bool {
					return head.Repo == repo && head.Number == 71
				}) {
					t.Fatalf("the reconcile offered %s#71 as stale after its owner-complete checked read", repo)
				}
			})
		}
	}
}
