package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestDispatchRLSReadsWritesAndSearch holds the API's reads, writes and search under row
// security: one world (newRLSWorld) whose server runs every request on the request store, as
// dispatch_app under the caller's viewer, and the work before the viewer on the system store.
// In it HUSH and VEIL are private and owned by alice; HUSH lists the group crew, whose limited
// member is lena; VEIL and the public LIST list the limited member liam; una is a limited member
// no list names; bob is a full member no list names. Each row drives the real HTTP surface with
// real credentials: the sign-in (the test header identity), broker tokens, personal tokens and a
// results token. A row that writes is placed after the rows that read what it could change.
func TestDispatchRLSReadsWritesAndSearch(t *testing.T) {
	t.Parallel()
	t.Run("condition16_inbox_and_counts", testCondition16InboxAndCounts)
	w := newRLSWorld(t)
	open, hush := w.content[rlsOpen], w.content[rlsHush]
	bob := w.browser(rlsMember)
	hidden := w.hiddenMarks(rlsHush, rlsVeil)

	// The single visibility rule (access.Credential.Sees, access.VisibleProjectsSQL).
	t.Run("limited_member_through_group_reads_project", func(t *testing.T) {
		w.requireSight(t, "lena, a limited member of crew, which HUSH lists,", w.browser(rlsGrouped), rlsHush)
		if projects := listedProjects(t, w.browser(rlsGrouped)); !slices.Equal(projects, []string{rlsHush}) {
			t.Errorf("lena's projects are %v, want HUSH alone, which lists her group", projects)
		}
	})
	t.Run("limited_member_listed_directly_reads_project", func(t *testing.T) {
		w.requireSight(t, "liam, a limited member VEIL and LIST list,", w.browser(rlsListed), rlsVeil, rlsList)
		if projects := listedProjects(t, w.browser(rlsListed)); !slices.Equal(projects, []string{rlsList, rlsVeil}) {
			t.Errorf("liam's projects are %v, want LIST and VEIL, which list him", projects)
		}
	})
	t.Run("limited_member_not_listed_reads_no_public_project", func(t *testing.T) {
		if sees(t, w.browser(rlsListed), open.issue) {
			t.Errorf("liam, a limited member, reads %s of the public project OPEN, which lists him nowhere", open.issue)
		}
		if !sees(t, bob, open.issue) {
			t.Errorf("bob, a full member, does not read %s of the public project OPEN", open.issue)
		}
	})
	// An open viewer passes a public project by the
	// project's own visibility, and that arm never passes a limited member's credential.
	t.Run("a_limited_member_does_not_see_a_public_project_its_list_does_not_name", func(t *testing.T) {
		w.requireSight(t, "una, a limited member no list names,", w.browser(rlsUnlisted))
		if projects := listedProjects(t, w.browser(rlsUnlisted)); len(projects) != 0 {
			t.Errorf("una's projects are %v, want none: a limited member sees a public project only where a list names it", projects)
		}
		w.requireSight(t, "una's broker token listing nothing", w.brokered(w.personToken(rlsUnlisted)))
	})
	t.Run("token_listing_none_sees_public_only", func(t *testing.T) {
		w.requireSight(t, "alice's broker token listing nothing", w.brokered(w.personToken(rlsOwner)), rlsOpen, rlsList)
	})
	// The owner lookups by a key (form F2): each
	// hands its statement keys alone, which the statement reads again under the caller's row
	// security, so bob, who does not see HUSH, reads none of HUSH's rows through it. Each row is
	// written as the owner in a transaction that is rolled back, and read as the owner and then as
	// the request role under bob's viewer.
	t.Run("the_session_asks_lookup_answers_no_ask_of_a_hidden_projects_session", func(t *testing.T) {
		hush := w.content[rlsHush]
		requireLookupHidesHush(t, w, "the agents list's open ask counts of HUSH's session",
			[]string{fmt.Sprintf(`insert into asks (issue_key, author, question) values ('%s', jsonb_build_object('kind', 'session', 'id', '%s'), 'Which way?')`, hush.issue, hush.session)},
			func(ctx context.Context, tx pgx.Tx) int {
				return lookupRowCount(t, ctx, tx, agentOpenAskCountsQuery, []string{hush.session})
			})
	})
	t.Run("the_anchored_asks_lookup_answers_no_ask_of_a_hidden_project", func(t *testing.T) {
		hush, open := w.content[rlsHush], w.content[rlsOpen]
		requireLookupHidesHush(t, w, "the graph_edges arm of the asks anchored to OPEN's spec",
			[]string{fmt.Sprintf(`insert into asks (issue_key, author, question, anchor) values ('%s', '{"kind":"user","id":"alice"}', 'Anchored?', jsonb_build_object('artifact_id', '%s'))`, hush.issue, open.spec)},
			func(ctx context.Context, tx pgx.Tx) int {
				return lookupRowCount(t, ctx, tx, `select g.from_id from graph_edges g join asks k on k.id::text = g.from_id
					where g.to_kind = 'artifact' and g.to_id = (select ref_key from artifacts where id = $1::uuid)
					  and g.kind = 'anchored_to' and g.from_kind = 'ask' and k.issue_key = $2`, open.spec, hush.issue)
			})
	})
	t.Run("the_anchored_comments_lookup_answers_no_comment_of_a_hidden_project", func(t *testing.T) {
		hush, open := w.content[rlsHush], w.content[rlsOpen]
		requireLookupHidesHush(t, w, "the graph_edges arm of the comments anchored to OPEN's spec",
			[]string{fmt.Sprintf(`insert into comments (issue_key, author, body, anchor) values ('%s', '{"kind":"user","id":"alice"}', 'Anchored', jsonb_build_object('artifact_id', '%s'))`, hush.issue, open.spec)},
			func(ctx context.Context, tx pgx.Tx) int {
				return lookupRowCount(t, ctx, tx, `select g.from_id from graph_edges g join comments c on c.id::text = g.from_id
					where g.to_kind = 'artifact' and g.to_id = (select ref_key from artifacts where id = $1::uuid)
					  and g.kind = 'anchored_to' and g.from_kind = 'comment' and c.issue_key = $2`, open.spec, hush.issue)
			})
	})
	// Every read of an ask resolves each ask's opening event (events.OpenedEventIDs): the read
	// takes the asks it is given under the caller's row security, and hands the lookup of their
	// events (dispatch_ask_opened_event_ids) only the ids of those it read, so bob, who does not
	// see HUSH, is answered no opening event of HUSH's ask, as for an ask nobody holds.
	t.Run("the_opened_event_ids_lookup_answers_no_ask_of_a_hidden_project", func(t *testing.T) {
		hush := w.content[rlsHush]
		requireLookupHidesHush(t, w, "the opening event of HUSH's ask", nil,
			func(ctx context.Context, tx pgx.Tx) int {
				opened, err := events.OpenedEventIDs(ctx, tx, []string{hush.ask})
				if err != nil {
					t.Fatalf("read the opening event of HUSH's ask: %v", err)
				}
				return len(opened)
			})
	})
	// An ask moved from a hidden project to a visible one answers the id of its first event, which
	// the hidden project holds, as the owner at the present and the read at a cut answer it: the
	// read takes the ask's row under the caller's row security, and the lowest id of the ask's own
	// events through the lookup, whichever project each event names.
	t.Run("an_ask_moved_from_a_hidden_project_answers_its_first_events_id", func(t *testing.T) {
		hush, open := w.content[rlsHush], w.content[rlsOpen]
		ctx := context.Background()
		tx, err := w.deps.Store.Pool.Begin(store.WithViewer(ctx, model.Viewer{Person: rlsMember, Open: true, AnyPrivate: true}))
		if err != nil {
			t.Fatalf("begin the moved ask's transaction under bob's viewer: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		setLocalRole(t, tx, "none")
		var ask string
		var now time.Time
		if err := tx.QueryRow(ctx, `insert into asks (issue_key, author, question) values ($1, '{"kind":"user","id":"alice"}', 'Moved here?')
			returning id::text, now()`, open.issue).Scan(&ask, &now); err != nil {
			t.Fatalf("write the moved ask in OPEN: %v", err)
		}
		const event = `insert into events (issue_key, seq, type, actor, payload, notify)
			select i.key, i.last_seq + 1, $2, '{"kind":"user","id":"alice"}', jsonb_build_object('id', $3::text), false
			from issues i where i.key = $1 returning id`
		var first, edited int64
		if err := tx.QueryRow(ctx, event, hush.issue, "ask.opened", ask).Scan(&first); err != nil {
			t.Fatalf("write the moved ask's opening in HUSH: %v", err)
		}
		if err := tx.QueryRow(ctx, event, open.issue, "ask.edited", ask).Scan(&edited); err != nil {
			t.Fatalf("write the moved ask's edit in OPEN: %v", err)
		}
		read := func(who string, ctx context.Context) {
			t.Helper()
			opened, err := events.OpenedEventIDs(ctx, tx, []string{ask})
			if err != nil {
				t.Fatalf("%s: read the moved ask's opening event: %v", who, err)
			}
			if got, ok := opened[ask]; !ok || got != first {
				t.Errorf("%s answers the moved ask's opening event %d (found: %t), want %d, its first event, which HUSH holds; its edit in OPEN is %d",
					who, got, ok, first, edited)
			}
		}
		read("the owner at the present", ctx)
		setLocalRole(t, tx, store.RequestRole)
		read("bob at the present", ctx)
		read("bob at a cut after both events", asof.WithCut(ctx, asof.CutAt(now)))
	})
	t.Run("the_owner_windows_lookup_answers_no_window_of_a_hidden_document", func(t *testing.T) {
		hush := w.content[rlsHush]
		requireLookupHidesHush(t, w, "the block states of HUSH's spec",
			[]string{fmt.Sprintf(`insert into embeddings (kind, id, text_snapshot, content_hash, covers, project_key) values ('%s', '%s#w1', 'Text', 'h', array['b1'], '%s')`, refs.DocumentWindowKind, hush.spec, rlsHush)},
			func(ctx context.Context, tx pgx.Tx) int {
				states, err := refs.BlockEmbeddingStates(ctx, tx, refs.DocumentWindowKind, hush.spec)
				if err != nil {
					t.Fatalf("read the block states of HUSH's spec: %v", err)
				}
				return len(states)
			})
	})
	// The results path's lookups: a stored head attributed to HUSH's issue, read by its repository
	// and commit, by its repository and number, and by its repository and branch, and HUSH's
	// issue's external link read by its URL.
	hushHeads := func() []string {
		hush := w.content[rlsHush]
		return []string{fmt.Sprintf(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
			values ('Hush/Repo', 7, 'hushed-head', 'hushed-branch', 'main', 'merged', '%s')`, hush.issue)}
	}
	t.Run("the_heads_at_commit_lookup_answers_no_head_of_a_hidden_project", func(t *testing.T) {
		requireLookupHidesHush(t, w, "HeadStoredAt of HUSH's pull request's head", hushHeads(), func(ctx context.Context, tx pgx.Tx) int {
			stored, unattributed, err := delivery.HeadStoredAt(ctx, tx, "hush/repo", "hushed-head", w.content[rlsOpen].issue, delivery.HeadAnswers{})
			if err != nil {
				t.Fatalf("read HeadStoredAt of HUSH's pull request's head: %v", err)
			}
			if stored || unattributed {
				return 1
			}
			return 0
		})
	})
	t.Run("the_head_of_lookup_answers_no_head_of_a_hidden_project", func(t *testing.T) {
		requireLookupHidesHush(t, w, "MergedPullRequestOf HUSH's pull request", hushHeads(), func(ctx context.Context, tx pgx.Tx) int {
			_, found, err := delivery.MergedPullRequestOf(ctx, tx, "hush/repo", 7, delivery.HeadAnswers{})
			if err != nil {
				t.Fatalf("read MergedPullRequestOf HUSH's pull request: %v", err)
			}
			if found {
				return 1
			}
			return 0
		})
	})
	t.Run("the_heads_merged_from_lookup_answers_no_head_of_a_hidden_project", func(t *testing.T) {
		requireLookupHidesHush(t, w, "LandingOf HUSH's pull request's branch", hushHeads(), func(ctx context.Context, tx pgx.Tx) int {
			merged, err := delivery.LandingOf(ctx, tx, "hush/repo", "hushed-branch", delivery.HeadAnswers{})
			if err != nil {
				t.Fatalf("read LandingOf HUSH's pull request's branch: %v", err)
			}
			return len(merged)
		})
	})
	t.Run("the_links_at_url_lookup_answers_no_link_of_a_hidden_project", func(t *testing.T) {
		hush := w.content[rlsHush]
		const url = "https://github.com/hush/repo/pull/7"
		requireLookupHidesHush(t, w, "the external links of HUSH's issue at a pull request's URL",
			[]string{fmt.Sprintf(`insert into issue_external_links (issue_key, url, kind) values ('%s', '%s', 'github_pull')`, hush.issue, url)},
			func(ctx context.Context, tx pgx.Tx) int {
				return lookupRowCount(t, ctx, tx, `select l.issue_key from issue_external_links l
					where l.url in (select found.url from dispatch_issue_links_at_url($1::text[]) found)`, []string{url})
			})
	})
	t.Run("token_listing_one_private_sees_it", func(t *testing.T) {
		w.requireSight(t, "alice's broker token listing HUSH", w.brokered(w.personToken(rlsOwner, rlsHush)), rlsOpen, rlsHush, rlsList)
	})
	t.Run("token_listing_two_private_sees_both", func(t *testing.T) {
		w.requireSight(t, "alice's broker token listing HUSH and VEIL", w.brokered(w.personToken(rlsOwner, rlsHush, rlsVeil)), rlsOpen, rlsHush, rlsVeil, rlsList)
	})
	t.Run("limited_members_token_list_keeps_public_projects_its_person_sees", func(t *testing.T) {
		w.requireSight(t, "liam's broker token listing nothing", w.brokered(w.personToken(rlsListed)), rlsList)
		w.requireSight(t, "liam's broker token listing VEIL", w.brokered(w.personToken(rlsListed, rlsVeil)), rlsVeil, rlsList)
	})
	t.Run("personal_token_listing_private_p_sees_p", func(t *testing.T) {
		w.requireSight(t, "alice's personal token listing HUSH", w.personal(w.personalToken(t, rlsOwner, rlsHush)), rlsOpen, rlsHush, rlsList)
	})
	t.Run("the_same_personal_token_with_an_empty_list_does_not_see_p", func(t *testing.T) {
		token := w.personalToken(t, rlsOwner, rlsHush)
		if !sees(t, w.personal(token), hush.issue) {
			t.Fatalf("alice's personal token listing HUSH does not read %s", hush.issue)
		}
		w.setTokenList(t, token)
		w.requireSight(t, "the same personal token with its list emptied", w.personal(token), rlsOpen, rlsList)
	})
	t.Run("results_token_writes_only_its_project", func(t *testing.T) {
		answer := resultsOnlyToken(w.caller.jkt, rlsOpen)
		token := w.brokerToken(answer)
		result := func(project string) *httptest.ResponseRecorder {
			return w.presenting(t, token, http.MethodPost, "/api/v1/projects/"+project+"/results", passOf("k1"))
		}
		if other := result(rlsList); other.Code != http.StatusForbidden || !strings.Contains(other.Body.String(), apicode.ProjectScope.V1Name()) {
			t.Errorf("the results token of OPEN writing LIST's results: status=%d body=%s, want 403 %s", other.Code, other.Body.String(), apicode.ProjectScope.V1Name())
		}
		answeredAsMissing(t, "the results token of OPEN writing a hidden project's results", result(rlsHush), result(rlsMissingProject), rlsHush, rlsMissingProject)
		if own := result(rlsOpen); strings.Contains(own.Body.String(), apicode.ProjectScope.V1Name()) {
			t.Errorf("the results token of OPEN writing OPEN's results is refused %s: %s", apicode.ProjectScope.V1Name(), own.Body.String())
		}
	})

	// Reads: an object of a hidden project reads as if it does not exist.
	t.Run("hidden_issue_artifact_comment_ask_message_project_read_answers_as_missing", func(t *testing.T) {
		for _, read := range []struct{ kind, hidden, missing, hiddenName, missingName string }{
			{"issue", "/api/v1/issues/" + hush.issue, "/api/v1/issues/" + rlsMissingIssue, hush.issue, rlsMissingIssue},
			{"artifact", "/api/v1/artifacts/" + hush.spec, "", hush.spec, ""},
			{"comment", "/api/v1/comments/" + hush.comment, "", hush.comment, ""},
			{"ask", "/api/v1/asks/" + hush.ask, "", hush.ask, ""},
			{"message", "/api/v1/messages/" + hush.message, "", hush.message, ""},
			{"project", "/api/v1/projects/" + rlsHush + "/artifacts", "/api/v1/projects/" + rlsMissingProject + "/artifacts", rlsHush, rlsMissingProject},
		} {
			missing, missingName := read.missing, read.missingName
			if missing == "" {
				missingName = missingUUID()
				missing = strings.Replace(read.hidden, read.hiddenName, missingName, 1)
			}
			answeredAsMissing(t, "bob's read of a hidden "+read.kind, bob(t, http.MethodGet, read.hidden, nil), bob(t, http.MethodGet, missing, nil), read.hiddenName, missingName)
		}
	})
	t.Run("a_hidden_projects_spec_check_results_and_run_reads_read_as_a_missing_projects", func(t *testing.T) {
		// HUSH and OPEN each hold, at one commit, a read of a CI-results run that recorded one
		// result and a read that refused a run, written on the system store as the reader of
		// CI-results runs writes them (specresults.RecordRead, specresults.RefuseRead). GET
		// /api/v1/projects/{key}/results reads the results and the run reads in one transaction of
		// the request store (readSpecCheckResults): alice, who sees HUSH, reads HUSH's result and
		// both its reads, and bob reads OPEN's; bob's read of HUSH answers as his read of a project
		// nobody holds, since the policies of spec_check_results and spec_check_run_reads hide
		// HUSH's rows from him.
		const workflow = ".github/workflows/ci-results.yaml"
		ctx := t.Context()
		commit := strings.Repeat("c4", 20)
		for number, project := range []string{rlsHush, rlsOpen} {
			repository := fmt.Sprintf("acme/ci-results-%d", number)
			run := int64(9601 + 2*number)
			read := specresults.RunRead{
				RunKey:  specresults.RunKey{Repository: repository, RunID: run, Attempt: 1},
				Project: project, WorkflowPath: ".github/workflows/ci-results-push.yaml", Event: "push", HeadSHA: commit,
			}
			refused := read
			refused.RunID = run + 1
			tx, err := w.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the reads of %s's runs: %v", project, err)
			}
			_, alreadyRead, err := specresults.RecordRead(ctx, tx, read, []specresults.Row{{
				Project: project, Check: "k1", ProcedureDigest: "sha256:" + strings.Repeat("0", 64), Job: "go-checks",
				Run: oauthwire.Run{
					Repository: repository, WorkflowRef: repository + "/" + workflow + "@refs/heads/main", Ref: "refs/heads/main",
					SHA: commit, JobWorkflowSHA: commit, EventName: "push", RunnerEnvironment: "github-hosted", Workflow: workflow,
					ID: run, Attempt: 1, CheckRun: run,
				},
				Verdict: "pass", Test: model.SpecCheckTest{Runner: "go", Selector: "example.com/m/p TestP", Job: "go-checks"},
			}})
			if err == nil && !alreadyRead {
				alreadyRead, err = specresults.RefuseRead(ctx, tx, refused, "CALLER_SHAPE_REFUSED", "the caller's job holds a second key")
			}
			if err == nil && !alreadyRead {
				err = tx.Commit(ctx)
			}
			_ = tx.Rollback(ctx)
			if err != nil || alreadyRead {
				t.Fatalf("record the reads of %s's runs: already read %v, %v", project, alreadyRead, err)
			}
		}
		results := func(send rlsSend, project string) *httptest.ResponseRecorder {
			return send(t, http.MethodGet, "/api/v1/projects/"+project+"/results?commit="+commit, nil)
		}
		for _, sight := range []struct {
			who, project string
			send         rlsSend
		}{{"alice", rlsHush, w.browser(rlsOwner)}, {"bob", rlsOpen, bob}} {
			response := results(sight.send, sight.project)
			if response.Code != http.StatusOK {
				t.Fatalf("%s's read of %s's results: status=%d body=%s, want 200", sight.who, sight.project, response.Code, cutBody(response.Body.String()))
			}
			answer := decodeBody[specCheckResults](t, response)
			outcomes := make([]string, 0, len(answer.RunReads))
			for _, read := range answer.RunReads {
				outcomes = append(outcomes, read.Outcome)
			}
			slices.Sort(outcomes)
			if len(answer.Results) != 1 || !slices.Equal(outcomes, []string{specresults.ReadRecorded, specresults.ReadRefused}) {
				t.Errorf("%s's read of %s's results answers %d results and run reads of the outcomes %v, want its one result and its recorded and refused reads",
					sight.who, sight.project, len(answer.Results), outcomes)
			}
		}
		answeredAsMissing(t, "bob's read of a hidden project's results and run reads", results(bob, rlsHush), results(bob, rlsMissingProject), rlsHush, rlsMissingProject)
	})
	t.Run("lists_hold_no_hidden_row", func(t *testing.T) {
		for _, list := range []struct{ what, target, visible string }{
			{"the issues", "/api/v1/issues", `"key":"` + open.issue + `"`},
			{"the projects", "/api/v1/projects", `"key":"` + rlsOpen + `"`},
			{"the inbox", "/api/v1/inbox", open.ask},
			{"open asks", "/api/v1/asks/open?project=" + rlsOpen, open.ask},
			{"the priorities", "/api/v1/priorities", open.priority},
			// The sessions Dispatch holds a record of, of the two asked: the one that wrote only in
			// HUSH has no row, as an id with no record has none.
			{"known sessions", "/api/v1/agents/known?id=" + open.session + "&id=" + hush.session, open.session},
			{"the event log", "/api/v1/events/log?after=0", `"issue_key":"` + open.issue + `"`},
			{"alice's person page", "/api/v1/people/" + rlsOwner + "/nodes", open.comment},
			{"replies", "/api/v1/me/replies", open.reply},
		} {
			response := bob(t, http.MethodGet, list.target, nil)
			if response.Code != http.StatusOK {
				t.Errorf("bob's GET %s: status=%d body=%s", list.target, response.Code, cutBody(response.Body.String()))
				continue
			}
			requireNothingHidden(t, "bob's "+list.what, response.Body.String(), hidden)
			requireHolds(t, "bob's "+list.what, response.Body.String(), list.visible)
		}
		hiddenAsks := bob(t, http.MethodGet, "/api/v1/asks/open?project="+rlsHush, nil)
		missingAsks := bob(t, http.MethodGet, "/api/v1/asks/open?project="+rlsMissingProject, nil)
		hiddenAsks.Body = bytes.NewBufferString(strings.ReplaceAll(hiddenAsks.Body.String(), rlsHush, rlsMissingProject))
		if difference := allPublicDifference(hiddenAsks, missingAsks, []volatileMember{{"as_of", readTime}}); difference != "" {
			t.Errorf("bob's open asks of a hidden project answer otherwise than a missing project's: %s", difference)
		}
		// A priority belongs to no project, so bob reads HUSH's priority, but not the work
		// under it: the open issue of HUSH that advances it is counted for alice and not for bob.
		workUnder := func(login, priority string) int {
			t.Helper()
			read := decodeBody[displaymodel.Priorities](t, w.asOK(t, login, http.MethodGet, "/api/v1/priorities", nil, http.StatusOK))
			for _, row := range read.Priorities {
				if row.ID == priority {
					open := 0
					for _, count := range row.Work.ByStatus {
						open += count
					}
					return open
				}
			}
			t.Fatalf("%s's priorities do not list %s", login, priority)
			return 0
		}
		if bobs, alices := workUnder(rlsMember, hush.priority), workUnder(rlsOwner, hush.priority); bobs != 0 || alices == 0 {
			t.Errorf("the open issues under HUSH's priority %s count %d for bob and %d for alice, want none for bob and HUSH's issue for alice",
				hush.priority, bobs, alices)
		}
	})
	// An issue's message route reads the message by its id under its issue's key, so a hidden
	// message answers as a missing one under a hidden issue and under one bob sees. state=inbox
	// runs a statement of its own, beside the unread list above.
	t.Run("an_issue_message_and_the_inbox_answer_no_hidden_message_or_reply", func(t *testing.T) {
		missing := missingUUID()
		for _, issue := range []string{hush.issue, open.issue} {
			answeredAsMissing(t, "bob's read of a hidden message under "+issue,
				bob(t, http.MethodGet, "/api/v1/issues/"+issue+"/messages/"+hush.message, nil),
				bob(t, http.MethodGet, "/api/v1/issues/"+issue+"/messages/"+missing, nil), hush.message, missing)
		}
		inbox := bob(t, http.MethodGet, "/api/v1/me/replies?state=inbox", nil)
		if inbox.Code != http.StatusOK {
			t.Fatalf("bob's GET /api/v1/me/replies?state=inbox: status=%d body=%s", inbox.Code, cutBody(inbox.Body.String()))
		}
		requireNothingHidden(t, "bob's inbox replies", inbox.Body.String(), hidden)
		requireHolds(t, "bob's inbox replies", inbox.Body.String(), open.reply)
	})
	t.Run("counts_hold_no_hidden_row", func(t *testing.T) {
		var visible int
		if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from issues where project_key = any($1)`,
			[]string{rlsOpen, rlsList}).Scan(&visible); err != nil {
			t.Fatalf("count the issues of the projects bob sees: %v", err)
		}
		page := bob(t, http.MethodGet, "/api/v1/issues?limit=200&offset=0", nil)
		if page.Code != http.StatusOK {
			t.Fatalf("bob's issue page: status=%d body=%s", page.Code, page.Body.String())
		}
		if total := decodeBody[model.IssueSummaryPage](t, page).Total; total != visible {
			t.Errorf("bob's issue list totals %d issues, want the %d of OPEN and LIST", total, visible)
		}
		type issueCounts struct {
			CommentCount      int `json:"comment_count"`
			ReferencedByCount int `json:"referenced_by_count"`
		}
		read := func(login string) issueCounts {
			response := w.asOK(t, login, http.MethodGet, "/api/v1/issues/"+open.issue, nil, http.StatusOK)
			return decodeBody[issueCounts](t, response)
		}
		bobs, alices := read(rlsMember), read(rlsOwner)
		if bobs.ReferencedByCount != alices.ReferencedByCount-1 {
			t.Errorf("%s counts %d backlinks for bob and %d for alice, want one fewer for bob: HUSH's remark cites it", open.issue, bobs.ReferencedByCount, alices.ReferencedByCount)
		}
		var comments int
		if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from comments where issue_key = $1`, open.issue).Scan(&comments); err != nil {
			t.Fatalf("count %s's comments: %v", open.issue, err)
		}
		if bobs.CommentCount != comments {
			t.Errorf("%s counts %d comments for bob, want its %d", open.issue, bobs.CommentCount, comments)
		}
	})
	coverageFor := func(t *testing.T, login string) model.SearchCoverage {
		t.Helper()
		identity := ""
		if w.deps.Embedder != nil {
			identity = w.deps.Embedder.Identity()
		}
		ctx := store.WithViewer(context.Background(), personViewer(t, w.database, login))
		report, err := embedqueue.Coverage(ctx, w.deps.Store, identity)
		if err != nil {
			t.Fatalf("%s's request-store search coverage: %v", login, err)
		}
		return report
	}
	// The search coverage counters (class PC, store.RowSecurityProjectCounters): the counts are kept by
	// project, and the request store sums the rows its caller's row security passes. Each reader's
	// totals, its issues' items and its document versions are held to those of the projects it sees,
	// counted from their rows as the owner: alice, who sees every project, reads HUSH's and VEIL's;
	// bob, who sees OPEN and LIST, reads none of them; lena, a limited member HUSH's list names
	// through her group, reads HUSH's alone. The two open viewers also read the items of no project
	// (''). Both HTTP routes admit alice and refuse bob and lena before reading these counts.
	t.Run("search_coverage_totals_count_only_the_projects_the_viewer_sees", func(t *testing.T) {
		ctx := context.Background()
		fillCoverageCounts(t, w.database)
		windowKinds := []string{"document_block", "comment_block", "message_block", "ask_part"}
		totals := map[string]int64{}
		for _, reader := range []struct {
			login    string
			projects []string
		}{
			{rlsOwner, []string{rlsOpen, rlsHush, rlsVeil, rlsList, ""}},
			{rlsMember, []string{rlsOpen, rlsList, ""}},
			{rlsGrouped, []string{rlsHush}},
		} {
			var issues, windows, versions int64
			if err := w.database.Pool.QueryRow(ctx, `
				select (select count(*) from issues where project_key = any($1)),
				       (select count(*) from embeddings where kind = any($2) and coalesce(project_key, '') = any($1) and text_snapshot ~ '[^[:space:]]'),
				       (select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where coalesce(a.project_key, '') = any($1))`,
				reader.projects, windowKinds).Scan(&issues, &windows, &versions); err != nil {
				t.Fatalf("count the items of %v: %v", reader.projects, err)
			}
			report := coverageFor(t, reader.login)
			for _, target := range []string{"/api/v1/search/coverage", "/api/v2/search-coverage"} {
				if reader.login != rlsOwner {
					refused := w.asOK(t, reader.login, http.MethodGet, target, nil, http.StatusNotFound)
					if code, _ := refusalOf(t, refused); code != "NOT_FOUND" {
						t.Errorf("%s's %s answered %s, want 404 NOT_FOUND", reader.login, target, refused.Body.String())
					}
					continue
				}
				httpReport := decodeBody[model.SearchCoverage](t, w.asOK(t, reader.login, http.MethodGet, target, nil, http.StatusOK))
				if httpReport.Total.Items != issues+windows || httpReport.Kinds.Issue.Items != issues {
					t.Errorf("%s's %s totals %d items, %d of them issues, want the %d of %q, %d of them issues",
						reader.login, target, httpReport.Total.Items, httpReport.Kinds.Issue.Items, issues+windows, reader.projects, issues)
				}
				for _, kind := range httpReport.NotIndexed {
					if kind.Kind == "document_version" && kind.Items != versions {
						t.Errorf("%s's %s counts %d document versions, want the %d of %q", reader.login, target, kind.Items, versions, reader.projects)
					}
				}
			}
			if report.Total.Items != issues+windows || report.Kinds.Issue.Items != issues {
				t.Errorf("%s's search coverage totals %d items, %d of them issues, want the %d of %q, %d of them issues",
					reader.login, report.Total.Items, report.Kinds.Issue.Items, issues+windows, reader.projects, issues)
			}
			for _, kind := range report.NotIndexed {
				if kind.Kind == "document_version" && kind.Items != versions {
					t.Errorf("%s's search coverage counts %d document versions, want the %d of %q", reader.login, kind.Items, versions, reader.projects)
				}
			}
			totals[reader.login] = report.Total.Items
		}
		if totals[rlsOwner] <= totals[rlsMember] || totals[rlsGrouped] == 0 {
			t.Errorf("the totals are alice %d, bob %d, lena %d: want alice's above bob's by HUSH's and VEIL's items and lena's HUSH's, or the row proves nothing",
				totals[rlsOwner], totals[rlsMember], totals[rlsGrouped])
		}
	})
	// An item of no project counts under project_key '', whose rows pass an open viewer and not a
	// limited member's credential: while HUSH
	// and VEIL are private, the window of a message on no issue, written as its writer writes one
	// (embeddings_enqueue_window), moves bob's message blocks by one and lena's by none.
	t.Run("search_coverage_totals_count_an_item_of_no_project_for_an_open_viewer_only", func(t *testing.T) {
		ctx := context.Background()
		fillCoverageCounts(t, w.database)
		messageBlocks := func(login string) int64 {
			t.Helper()
			return coverageFor(t, login).Kinds.MessageBlock.Items
		}
		bobsBefore, lenasBefore := messageBlocks(rlsMember), messageBlocks(rlsGrouped)
		var message string
		if err := w.database.Pool.QueryRow(ctx, `
			insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'A message on no issue', 'session:ses_lone0001')
			returning id::text`).Scan(&message); err != nil {
			t.Fatalf("write a message on no issue: %v", err)
		}
		window := "message/" + message + "#b1"
		if _, err := w.database.Pool.Exec(ctx, `select embeddings_enqueue_window('message_block', $1, 'A message on no issue', '{b1}')`, window); err != nil {
			t.Fatalf("write the window of the message on no issue: %v", err)
		}
		testcleanup.Add(t, func() {
			if _, err := w.database.Pool.Exec(context.Background(), `delete from embeddings where kind = 'message_block' and id = $1`, window); err != nil {
				t.Errorf("delete the window of the message on no issue: %v", err)
			}
		})
		var project *string
		if err := w.database.Pool.QueryRow(ctx, `select project_key from embeddings where kind = 'message_block' and id = $1`, window).Scan(&project); err != nil || project != nil {
			t.Fatalf("the window of the message on no issue holds project %v (%v), want none, or the row proves nothing", deref(project), err)
		}
		if bobs, lenas := messageBlocks(rlsMember), messageBlocks(rlsGrouped); bobs != bobsBefore+1 || lenas != lenasBefore {
			t.Errorf("the window of a message on no issue moved bob's message blocks from %d to %d and lena's from %d to %d, want bob's by one and lena's by none",
				bobsBefore, bobs, lenasBefore, lenas)
		}
	})
	// The listener lists OPEN's and HUSH's sessions, but coverage counts only the sessions its
	// request-store viewer may read. Bob counts OPEN's alone, while alice counts both, so a
	// whole-roster count cannot pass for bob.
	t.Run("search_coverage_counts_only_the_listed_sessions_the_viewer_may_read", func(t *testing.T) {
		ctx := context.Background()
		if open.session == hush.session {
			t.Fatalf("OPEN's session %q equals HUSH's session %q, want distinct sessions, or the row proves nothing", open.session, hush.session)
		}
		var answered bool
		var previous []byte
		var sentAt, expiresAt time.Time
		err := w.database.Pool.QueryRow(ctx, `select answered, sessions, sent_at, expires_at from route_roster`).
			Scan(&answered, &previous, &sentAt, &expiresAt)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the previous listener roster: %v", err)
		}
		hadRoster := err == nil
		testcleanup.Add(t, func() {
			if !hadRoster {
				if _, err := w.database.Pool.Exec(context.Background(), `delete from route_roster`); err != nil {
					t.Errorf("delete the session-count row's listener roster: %v", err)
				}
				return
			}
			if _, err := w.database.Pool.Exec(context.Background(), `
				update route_roster set answered = $1, sessions = $2::jsonb, sent_at = $3, expires_at = $4`,
				answered, previous, sentAt, expiresAt); err != nil {
				t.Errorf("restore the previous listener roster: %v", err)
			}
		})
		sessions, err := json.Marshal([]map[string]any{
			{"session_id": open.session, "projects": []string{rlsOpen}},
			{"session_id": hush.session, "projects": []string{rlsHush}},
		})
		if err != nil {
			t.Fatalf("encode OPEN's and HUSH's listener sessions: %v", err)
		}
		if _, err := w.database.Pool.Exec(ctx, `
			insert into route_roster (answered, sessions, sent_at, expires_at)
			values (true, $1::jsonb, now(), now() + interval '1 hour')
			on conflict (id) do update
			set answered = excluded.answered, sessions = excluded.sessions,
				sent_at = excluded.sent_at, expires_at = excluded.expires_at`, sessions); err != nil {
			t.Fatalf("record OPEN's and HUSH's listener sessions: %v", err)
		}
		var listed int
		if err := w.database.Pool.QueryRow(ctx, `select jsonb_array_length(sessions) from route_roster`).Scan(&listed); err != nil {
			t.Fatalf("count the listed sessions as the owner: %v", err)
		}
		if listed != 2 {
			t.Fatalf("the owner counts %d listed sessions, want 2, or the row proves nothing", listed)
		}
		fillCoverageCounts(t, w.database)
		for _, reader := range []struct {
			login string
			want  int64
		}{{rlsMember, 1}, {rlsOwner, 2}} {
			report := coverageFor(t, reader.login)
			session := slices.IndexFunc(report.NotIndexed, func(kind model.SearchCoverageNotIndexed) bool {
				return kind.Kind == "session"
			})
			if session < 0 {
				t.Fatalf("%s's search coverage has no session entry, want %d sessions",
					reader.login, reader.want)
			}
			if items := report.NotIndexed[session].Items; items != reader.want {
				t.Errorf("%s's search coverage counts %d sessions, want %d",
					reader.login, items, reader.want)
			}
		}
	})
	t.Run("keyword_search_holds_no_hidden_match", func(t *testing.T) {
		// The cut is taken first and the keyword index of past text filled after it, so the fill
		// has reached the cut (textversions.FillToHorizon).
		at := databaseNow(t, w.database.Pool).UTC()
		fillTextVersionsPast(t, w.database, asof.CutAt(at))
		cut := at.Format(time.RFC3339Nano)
		for _, search := range []struct{ what, target string }{
			{"the keyword search", "/api/v1/search?q=" + rlsCommonWord + "&limit=50"},
			{"the keyword search at a past time", "/api/v1/search/results?q=" + rlsCommonWord + "&limit=50&as_of=" + url.QueryEscape(cut)},
		} {
			response := bob(t, http.MethodGet, search.target, nil)
			if response.Code != http.StatusOK {
				t.Errorf("bob's %s: status=%d body=%s", search.what, response.Code, cutBody(response.Body.String()))
				continue
			}
			requireNothingHidden(t, "bob's "+search.what, response.Body.String(), hidden)
			kinds := map[string]bool{}
			for _, result := range decodeBody[displaymodel.SearchResponse](t, response).Results {
				kinds[result.Kind] = true
			}
			for _, kind := range []string{"issue", "comment", "ask", "message", "document"} {
				if !kinds[kind] {
					t.Errorf("bob's %s answers no %s of OPEN, so its %s arm proves nothing: %s", search.what, kind, kind, cutBody(response.Body.String()))
				}
			}
		}
	})
	t.Run("bm25_visibility_precedes_each_lists_depth_and_count", func(t *testing.T) {
		ctx := context.Background()
		var operatorFunction string
		var leakproof bool
		if err := w.database.Pool.QueryRow(ctx, `
			select p.oid::regprocedure::text, p.proleakproof
			  from pg_catalog.pg_operator o
			  join pg_catalog.pg_proc p on p.oid = o.oprcode
			 where o.oid = to_regoperator('<@>(text,bm25query)')`).Scan(&operatorFunction, &leakproof); err != nil {
			t.Fatalf("look up the BM25 operator's function and proleakproof: %v", err)
		}
		t.Logf("BM25 operator function %s: pg_proc.proleakproof=%t", operatorFunction, leakproof)
		// Install the typed BM25 plan readers outside beginSearchRead's read-only transactions so
		// each explained read stays strictly pgx.ReadOnly under dispatch_app.
		if _, err := w.database.Pool.Exec(ctx, `
			create or replace function public.rls_bm25_plan(
				p_words text, p_projects text[], p_must text, p_status text, p_author text,
				p_since timestamptz, p_until timestamptz, p_seen jsonb, p_name_query text, p_kinds text[],
				p_depth integer, p_total_cap integer, p_missing text[])
			returns jsonb language plpgsql security definer set search_path = pg_catalog, public as $plan$
			declare result jsonb;
			begin
				if current_setting('role') is distinct from 'dispatch_app' then
					raise exception 'BM25 plan must retain the request role setting';
				end if;
				execute 'explain (analyze, format json) ' ||
					public.dispatch_bm25_sql(p_words, p_projects, p_must, p_status, p_author,
						p_since, p_until, p_seen, p_name_query, p_kinds, p_depth, p_total_cap, p_missing, false) into result;
				return result;
			end $plan$;
			revoke all on function public.rls_bm25_plan(text, text[], text, text, text, timestamptz, timestamptz, jsonb, text, text[], integer, integer, text[]) from public;
			grant execute on function public.rls_bm25_plan(text, text[], text, text, text, timestamptz, timestamptz, jsonb, text, text[], integer, integer, text[]) to dispatch_app;
			create or replace function public.rls_bm25_witness_plan(
				p_words text, p_projects text[], p_must text, p_status text, p_author text,
				p_since timestamptz, p_until timestamptz, p_seen jsonb, p_name_query text, p_kinds text[],
				p_depth integer, p_total_cap integer, p_missing text[], p_count_only boolean)
			returns jsonb language plpgsql security definer set search_path = pg_catalog, public as $plan$
			declare result jsonb;
			begin
				if current_setting('role') is distinct from 'dispatch_app' then
					raise exception 'BM25 plan must retain the request role setting';
				end if;
				execute 'explain (analyze, format json) ' ||
					public.dispatch_bm25_sql(p_words, p_projects, p_must, p_status, p_author,
						p_since, p_until, p_seen, p_name_query, p_kinds, p_depth, p_total_cap, p_missing, p_count_only) into result;
				return result;
			end $plan$;
			revoke all on function public.rls_bm25_witness_plan(text, text[], text, text, text, timestamptz, timestamptz, jsonb, text, text[], integer, integer, text[], boolean) from public;
			grant execute on function public.rls_bm25_witness_plan(text, text[], text, text, text, timestamptz, timestamptz, jsonb, text, text[], integer, integer, text[], boolean) to dispatch_app`); err != nil {
			t.Fatalf("create the typed BM25 plan readers: %v", err)
		}
		testcleanup.Add(t, func() {
			if _, err := w.database.Pool.Exec(context.Background(), `
				drop function if exists public.rls_bm25_plan(text, text[], text, text, text, timestamptz, timestamptz, jsonb, text, text[], integer, integer, text[]);
				drop function if exists public.rls_bm25_witness_plan(text, text[], text, text, text, timestamptz, timestamptz, jsonb, text, text[], integer, integer, text[], boolean)`); err != nil {
				t.Errorf("drop the typed BM25 plan readers: %v", err)
			}
		})

		// All distractors are issues: spreading them over kinds would not fill any one
		// kind's limit. pg_textsearch buckets document length, so each title has the same
		// token count and fewer query words as keys increase. Every hidden issue has more
		// query words than every visible issue and ranks ahead in both lists.
		// Two visible names require the few-title path despite the hidden names; one past
		// the depth requires the ranked path and leaves the visible total above reachability.
		const word = "qzx"
		for _, visible := range []int{2, contracts.SearchKindDepth + 1} {
			t.Run(fmt.Sprintf("%d_visible_names", visible), func(t *testing.T) {
				var keys []string
				testcleanup.Add(t, func() {
					if len(keys) == 0 {
						return
					}
					if _, err := w.database.Pool.Exec(context.Background(), `delete from issues where key = any($1::text[])`, keys); err != nil {
						t.Errorf("remove the synthetic BM25 issues: %v", err)
						return
					}
					drainSearchItems(t, context.Background(), w.database)
				})
				for _, corpus := range []struct {
					project string
					terms   int
					count   int
				}{
					{rlsHush, 2*contracts.SearchKindDepth + 30, contracts.SearchKindDepth + 1},
					{rlsOpen, contracts.SearchKindDepth + 29, visible},
				} {
					rows, err := w.database.Pool.Query(ctx, `
						insert into issues (key, project_key, number, title, created_by, rank)
						select $1 || '-' || (90000 + n), $1, 90000 + n,
						       repeat($2::text || ' ', $4::int - n + 1) || repeat('x ', $5::int - $4::int + n - 1),
						       '{"kind":"user","id":"alice"}', 'U' || n
						  from generate_series(1, $3::int) n
						returning key`, corpus.project, word, corpus.count, corpus.terms, 2*contracts.SearchKindDepth+30)
					if err != nil {
						t.Fatalf("write %s's synthetic BM25 issues: %v", corpus.project, err)
					}
					made, err := pgx.CollectRows(rows, pgx.RowTo[string])
					if err != nil {
						t.Fatalf("read %s's synthetic issue keys: %v", corpus.project, err)
					}
					keys = append(keys, made...)
				}
				drainSearchItems(t, ctx, w.database)

				// Require strict score order in the global and per-kind indexes, including
				// the depth boundary, rather than assuming padding breaks every tie.
				var hiddenCount, visibleCount int
				var bodyAhead, nameAhead, strictOrder bool
				if err := w.database.Pool.QueryRow(ctx, `
					with scored as (
						select id, project_key,
						       bm25_text_bm25query_score(text, to_bm25query($2, $5)) as body_score,
						       bm25_text_bm25query_score(name, to_bm25query($2, $6)) as name_score,
						       bm25_text_bm25query_score(text, to_bm25query($2, $7)) as body_scan_score,
						       bm25_text_bm25query_score(name, to_bm25query($2, $8)) as name_scan_score
						  from search_items where kind = 'issue' and id = any($1::text[])
					), ordered as (
						select *,
						       lag(body_score) over by_issue as previous_body,
						       lag(name_score) over by_issue as previous_name,
						       lag(body_scan_score) over by_issue as previous_body_scan,
						       lag(name_scan_score) over by_issue as previous_name_scan
						  from scored
						window by_issue as (partition by project_key order by id)
					)
					select count(*) filter (where project_key = $3),
					       count(*) filter (where project_key = $4),
					       max(body_score) filter (where project_key = $3) < min(body_score) filter (where project_key = $4),
					       max(name_score) filter (where project_key = $3) < min(name_score) filter (where project_key = $4),
					       bool_and(coalesce(previous_body < body_score and previous_name < name_score
					                         and previous_body_scan < body_scan_score and previous_name_scan < name_scan_score, true))
					  from ordered`, keys, word, rlsHush, rlsOpen, searchBM25Index, searchBM25NameIndex,
					searchBM25KindIndex("issue"), searchBM25KindNameIndex("issue")).
					Scan(&hiddenCount, &visibleCount, &bodyAhead, &nameAhead, &strictOrder); err != nil {
					t.Fatalf("read the synthetic corpus's BM25 score boundaries: %v", err)
				}
				if hiddenCount != contracts.SearchKindDepth+1 || visibleCount != visible || !bodyAhead || !nameAhead || !strictOrder {
					t.Fatalf("the corpus has %d hidden and %d visible issues, hidden ahead in body=%t name=%t, strict consistent order=%t; want %d and %d, strictly ahead in both lists and untied in each project",
						hiddenCount, visibleCount, bodyAhead, nameAhead, strictOrder, contracts.SearchKindDepth+1, visible)
				}

				for _, reader := range []struct {
					login, project string
					total          int
				}{
					{rlsMember, rlsOpen, visible},
					{rlsOwner, rlsHush, hiddenCount + visible},
				} {
					viewer := personViewer(t, w.database, reader.login)
					request := store.WithViewer(ctx, viewer)
					arguments := []any{word, []string{}, "", "", "", nil, nil,
						refs.VisibilityArg(model.Actor{Kind: "user", ID: reader.login}), store.SearchNameWords(word), []string{"issue"},
						contracts.SearchKindDepth, searchTotalCap, []string{}}
					depth := min(reader.total, contracts.SearchKindDepth)
					var expected []string
					for _, key := range keys {
						if strings.HasPrefix(key, reader.project+"-") {
							expected = append(expected, key)
						}
					}
					slices.Sort(expected)
					expected = expected[:depth]
					tx, err := w.served.beginSearchRead(request, searchKeywordScan, SearchStatementBound, true)
					if err != nil {
						t.Fatalf("begin %s's BM25 candidate read: %v", reader.login, err)
					}
					func() {
						defer func() { _ = tx.Rollback(ctx) }()
						// Explain the exact owner-rendered query, not its outer Function Scan, while
						// keeping tx read-only under dispatch_app so viewer settings remain active.
						if _, err := tx.Exec(request, searchBM25ReadPlanSettings); err != nil {
							t.Fatalf("set %s's BM25 read settings: %v", reader.login, err)
						}
						rows, err := tx.Query(request, `
							select list, kind, id
							  from public.dispatch_bm25_candidates($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
							 order by list, rank desc, kind, id`, arguments...)
						if err != nil {
							t.Fatalf("read %s's BM25 candidates as dispatch_app: %v", reader.login, err)
						}
						lists := map[string][]string{}
						for rows.Next() {
							var list, kind, id string
							if err := rows.Scan(&list, &kind, &id); err != nil {
								rows.Close()
								t.Fatalf("scan %s's BM25 candidate: %v", reader.login, err)
							}
							if kind != "issue" || (list != searchListKeyword && list != searchListTitle) ||
								!slices.Contains(keys, id) || !strings.HasPrefix(id, reader.project+"-") {
								t.Errorf("%s's %s list holds %s/%s; want only synthetic issues of %s before its depth",
									reader.login, list, kind, id, reader.project)
							}
							if slices.Contains(lists[list], id) {
								t.Errorf("%s's %s list repeats %s", reader.login, list, id)
							}
							lists[list] = append(lists[list], id)
						}
						rows.Close()
						if err := rows.Err(); err != nil {
							t.Fatalf("read %s's BM25 candidate lists: %v", reader.login, err)
						}
						for _, list := range []string{searchListKeyword, searchListTitle} {
							if got := len(lists[list]); got != depth {
								t.Errorf("%s's %s list holds %d issues, want %d visible issues up to the depth",
									reader.login, list, got, depth)
							}
							if !slices.Equal(lists[list], expected) {
								t.Errorf("%s's %s list holds %v, want the same strictly ordered top-depth set %v in both lists",
									reader.login, list, lists[list], expected)
							}
						}
						var rawPlan []byte
						if err := tx.QueryRow(request, `
							select public.rls_bm25_plan($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
							arguments...).Scan(&rawPlan); err != nil {
							t.Fatalf("explain %s's executed BM25 title branches: %v", reader.login, err)
						}
						plan := explaintest.OnePlan(t, rawPlan)
						var booleanScans int
						var ctidLoops, ctidRows, rankedLoops, rankedRows float64
						for _, node := range explaintest.Nodes(t, plan) {
							switch {
							case node.Index == searchBM25NameIndex && node.Loops > 0:
								booleanScans++
								if want := float64(min(reader.total, contracts.SearchKindDepth+1)); node.Rows != want {
									t.Errorf("%s's every-word name scan supplies %.0f rows to its depth+1 limit, want %.0f visible names:\n%s",
										reader.login, node.Rows, want, explaintest.Outline(t, plan))
								}
							// A candidate's score read from its text (alias candidate_text) is the score's
							// fallback, not the title branch: TestBM25RestrictedSearchScoresEveryCandidateFromText
							// judges it.
							case node.Relation == "search_items" && node.Type == "Tid Scan" && node.Alias != "candidate_text":
								ctidLoops += node.Loops
								ctidRows += node.Loops * node.Rows
							case node.Index == searchBM25KindNameIndex("issue"):
								rankedLoops += node.Loops
								rankedRows += node.Loops * node.Rows
							}
						}
						few := reader.total <= contracts.SearchKindDepth
						if booleanScans == 0 || (few && (ctidLoops == 0 || ctidRows != float64(reader.total) || rankedLoops != 0)) ||
							(!few && (ctidLoops != 0 || rankedLoops == 0 || rankedRows != float64(depth))) {
							t.Errorf("%s's title decision with %d visible names: Boolean scans=%d CTID loops=%.0f rows=%.0f ranked loops=%.0f rows=%.0f; want few=%t and only its branch, with visibility before both name limits:\n%s",
								reader.login, reader.total, booleanScans, ctidLoops, ctidRows, rankedLoops, rankedRows, few, explaintest.Outline(t, plan))
						}
						if _, err := tx.Exec(request, searchBM25ReadPlanReset); err != nil {
							t.Fatalf("reset %s's BM25 read settings: %v", reader.login, err)
						}
						var matched int
						if err := tx.QueryRow(request, `
							select count(*) from public.dispatch_bm25_matches($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
							arguments...).Scan(&matched); err != nil {
							t.Fatalf("count %s's BM25 matches as dispatch_app: %v", reader.login, err)
						}
						if matched != reader.total {
							t.Errorf("%s's candidate boundary counts %d matches, want %d visible matches", reader.login, matched, reader.total)
						}
					}()

					query := url.Values{"q": {word}, "kind": {"issue"}, "keywords_only": {"true"}, "limit": {fmt.Sprint(searchMaxLimit)}}
					var hits []string
					for offset := 0; offset <= depth; offset += searchMaxLimit {
						query.Set("offset", fmt.Sprint(offset))
						response := w.asOK(t, reader.login, http.MethodGet, "/api/v1/search?"+query.Encode(), nil, http.StatusOK)
						found := decodeBody[displaymodel.SearchResponse](t, response)
						if found.Total != reader.total || found.Reachable != depth || found.TotalCapped || found.Degraded != "" {
							t.Errorf("%s's BM25 page at %d: total=%d reachable=%d capped=%t degraded=%q, want %d, %d, false, empty",
								reader.login, offset, found.Total, found.Reachable, found.TotalCapped, found.Degraded, reader.total, depth)
						}
						if got, want := len(found.Results), min(searchMaxLimit, depth-offset); got != want {
							t.Errorf("%s's BM25 page at %d holds %d hits, want %d", reader.login, offset, got, want)
						}
						for _, hit := range found.Results {
							if hit.Kind != "issue" || !slices.Contains(keys, hit.ID) || !strings.HasPrefix(hit.ID, reader.project+"-") {
								t.Errorf("%s's BM25 page holds %s/%s, want only synthetic issues of %s",
									reader.login, hit.Kind, hit.ID, reader.project)
							}
							if slices.Contains(hits, hit.ID) {
								t.Errorf("%s's BM25 pages repeat %s", reader.login, hit.ID)
							}
							hits = append(hits, hit.ID)
						}
					}
					if len(hits) != depth {
						t.Errorf("%s's BM25 pages reach %d issues, want %d", reader.login, len(hits), depth)
					}
					if !slices.Equal(hits, expected) {
						t.Errorf("%s's BM25 pages hold %v, want the two lists' shared strictly ordered top-depth set %v",
							reader.login, hits, expected)
					}
				}
			})
		}

		// The rows below each give one limit of dispatch_bm25_sql an answer of its own, which the
		// rows above cannot show: there every visible name is also the name of a body candidate,
		// whose title row the read writes whichever scan found the candidate, and every count stays
		// below the cap.
		//
		// synthetic writes count issues of project, numbered number+n for n from 1, each titled
		// title and n padding words and written n seconds after created, and removes them and their
		// search items after t. The keys it answers sort in n's order.
		synthetic := func(t *testing.T, project, title string, number, count int, created time.Time) []string {
			t.Helper()
			rows, err := w.database.Pool.Query(ctx, `
				insert into issues (key, project_key, number, title, created_by, rank, created_at)
				select $1 || '-' || ($3::int + n), $1, $3::int + n, $2 || repeat(' x', n),
				       '{"kind":"user","id":"alice"}', 'U' || n, $5::timestamptz + n * interval '1 second'
				  from generate_series(1, $4::int) n
				returning key`, project, title, number, count, created)
			if err != nil {
				t.Fatalf("write %s's synthetic issues: %v", project, err)
			}
			keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read %s's synthetic issue keys: %v", project, err)
			}
			testcleanup.Add(t, func() {
				if _, err := w.database.Pool.Exec(context.Background(), `delete from issues where key = any($1::text[])`, keys); err != nil {
					t.Errorf("remove %s's synthetic issues: %v", project, err)
					return
				}
				drainSearchItems(t, context.Background(), w.database)
			})
			slices.Sort(keys)
			return keys
		}
		// bm25Read reads login's candidate lists and capped count for arguments as the rows above
		// read them, as dispatch_app under login's viewer, and the analyzed plan of the statement the
		// owner renders for them: the read's, under the read's plan settings as the read runs, or,
		// where countOnly is set, the count's, after their reset as the statement that counts runs.
		bm25Read := func(t *testing.T, login string, arguments []any, countOnly bool) (map[string][]string, int, json.RawMessage) {
			t.Helper()
			request := store.WithViewer(ctx, personViewer(t, w.database, login))
			tx, err := w.served.beginSearchRead(request, searchKeywordScan, SearchStatementBound, true)
			if err != nil {
				t.Fatalf("begin %s's BM25 read: %v", login, err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(request, searchBM25ReadPlanSettings); err != nil {
				t.Fatalf("set %s's BM25 read settings: %v", login, err)
			}
			rows, err := tx.Query(request, `
				select list, id
				  from public.dispatch_bm25_candidates($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
				 order by list, rank desc, kind, id`, arguments...)
			if err != nil {
				t.Fatalf("read %s's BM25 candidates as dispatch_app: %v", login, err)
			}
			lists := map[string][]string{}
			for rows.Next() {
				var list, id string
				if err := rows.Scan(&list, &id); err != nil {
					rows.Close()
					t.Fatalf("scan %s's BM25 candidate: %v", login, err)
				}
				lists[list] = append(lists[list], id)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatalf("read %s's BM25 candidate lists: %v", login, err)
			}
			explain := func() json.RawMessage {
				var rawPlan []byte
				if err := tx.QueryRow(request, `
					select public.rls_bm25_witness_plan($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
					append(slices.Clip(arguments), countOnly)...).Scan(&rawPlan); err != nil {
					t.Fatalf("explain %s's rendered BM25 statement: %v", login, err)
				}
				return explaintest.OnePlan(t, rawPlan)
			}
			var plan json.RawMessage
			if !countOnly {
				plan = explain()
			}
			if _, err := tx.Exec(request, searchBM25ReadPlanReset); err != nil {
				t.Fatalf("reset %s's BM25 read settings: %v", login, err)
			}
			if countOnly {
				plan = explain()
			}
			var matched int
			if err := tx.QueryRow(request, `
				select count(*) from public.dispatch_bm25_matches($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
				arguments...).Scan(&matched); err != nil {
				t.Fatalf("count %s's BM25 matches as dispatch_app: %v", login, err)
			}
			return lists, matched, plan
		}
		// The ranked name scan. The winner is a visible issue whose name outranks every other
		// visible name, and whose spec pads its text, which its name does not hold, so that its text
		// ranks below the visible fillers', which fill the body list's depth: no body candidate
		// writes the winner's title row. Every hidden name outranks the winner's, and there are more
		// hidden names than the depth, so a ranked name scan that tested visibility after its limit
		// would fill that limit with hidden names, and the winner would leave the title list. The
		// visible names number one past the depth, so the read takes its ranked title branch.
		t.Run("a_visible_name_outside_the_body_depth_leads_the_title_list", func(t *testing.T) {
			const word = "zqx"
			now := databaseNow(t, w.database.Pool)
			hiddenKeys := synthetic(t, rlsHush, word, 91000, contracts.SearchKindDepth+1, now)
			fillers := synthetic(t, rlsOpen, word, 91000, contracts.SearchKindDepth, now)
			winner := synthetic(t, rlsOpen, word, 91900, 1, now)[0]
			keys := append(append(slices.Clone(hiddenKeys), fillers...), winner)
			// Equal-length titles rank by query-word counts, not bucketed document lengths:
			// hidden names have more query words than the winner, which has more than any
			// filler. Five-digit issue numbers keep the keys' token shape fixed.
			if _, err := w.database.Pool.Exec(ctx, `
				with ranked as (
					select key, case when project_key = $3 then $5::int + 1 - (number - 91000)
					                 when key = $4 then $6::int
					                 else $6::int - (number - 91000) end as terms
					  from issues where key = any($1::text[])
				)
				update issues i
				   set title = repeat($2::text || ' ', ranked.terms) || repeat('x ', $5::int - ranked.terms)
				  from ranked where i.key = ranked.key`,
				keys, word, rlsHush, winner, 2*contracts.SearchKindDepth+30, contracts.SearchKindDepth+29); err != nil {
				t.Fatalf("set the title witness's query-word counts: %v", err)
			}
			var spec string
			if err := w.database.Pool.QueryRow(ctx, `
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				select key, project_key, 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}' from issues where key = $1
				returning id::text`, winner).Scan(&spec); err != nil {
				t.Fatalf("write %s's spec: %v", winner, err)
			}
			testcleanup.Add(t, func() {
				for _, statement := range []string{
					`delete from artifact_versions where artifact_id = $1::uuid`,
					`delete from document_search where artifact_id = $1::uuid`,
					`delete from artifacts where id = $1::uuid`,
				} {
					if _, err := w.database.Pool.Exec(context.Background(), statement, spec); err != nil {
						t.Errorf("remove %s's spec: %v", winner, err)
						return
					}
				}
			})
			// The spec lengthens only the winner's body enough to rank below every filler.
			// Distinct padding lexemes keep each below tsvector's 256-position cap.
			if _, err := w.database.Pool.Exec(ctx, `
				insert into artifact_versions (artifact_id, number, markdown, authors)
				values ($1::uuid, 1, $2, '[{"kind":"user","id":"alice"}]')`,
				spec, strings.Repeat("amber bronze cobalt denim ember flax garnet hazel ", 250)); err != nil {
				t.Fatalf("write %s's spec version: %v", winner, err)
			}
			drainSearchItems(t, ctx, w.database)

			// Require each order the lists rest on, strictly, in the global and the issue indexes:
			// in both body indexes every hidden text above every filler's, and every filler's above
			// the winner's; in both name indexes every hidden name above the winner's, and the
			// winner's above every filler's; and within the hidden issues and the fillers, untied
			// key order in all four.
			var hiddenCount, fillerCount, winnerCount int
			var bodyOrder, nameOrder, strictOrder bool
			if err := w.database.Pool.QueryRow(ctx, `
				with scored as (
					select id, case when id = $2 then 'winner' when project_key = $3 then 'hidden' else 'filler' end as corpus,
					       bm25_text_bm25query_score(text, to_bm25query($4, $5)) as body,
					       bm25_text_bm25query_score(text, to_bm25query($4, $6)) as body_scan,
					       bm25_text_bm25query_score(name, to_bm25query($4, $7)) as name,
					       bm25_text_bm25query_score(name, to_bm25query($4, $8)) as name_scan
					  from search_items where kind = 'issue' and id = any($1::text[])
				), bounds as (
					select corpus, count(*) as items,
					       min(body) as least_body, max(body) as most_body,
					       min(body_scan) as least_body_scan, max(body_scan) as most_body_scan,
					       min(name) as least_name, max(name) as most_name,
					       min(name_scan) as least_name_scan, max(name_scan) as most_name_scan
					  from scored group by corpus
				), ordered as (
					select lag(body) over by_key < body and lag(body_scan) over by_key < body_scan
					       and lag(name) over by_key < name and lag(name_scan) over by_key < name_scan as strict
					  from scored
					window by_key as (partition by corpus order by id)
				)
				select h.items, f.items, v.items,
				       h.most_body < f.least_body and f.most_body < v.least_body
				         and h.most_body_scan < f.least_body_scan and f.most_body_scan < v.least_body_scan,
				       h.most_name < v.least_name and v.most_name < f.least_name
				         and h.most_name_scan < v.least_name_scan and v.most_name_scan < f.least_name_scan,
				       (select bool_and(coalesce(strict, true)) from ordered)
				  from bounds h, bounds f, bounds v
				 where h.corpus = 'hidden' and f.corpus = 'filler' and v.corpus = 'winner'`,
				keys, winner, rlsHush, word, searchBM25Index, searchBM25KindIndex("issue"),
				searchBM25NameIndex, searchBM25KindNameIndex("issue")).
				Scan(&hiddenCount, &fillerCount, &winnerCount, &bodyOrder, &nameOrder, &strictOrder); err != nil {
				t.Fatalf("read the title witness's BM25 score boundaries: %v", err)
			}
			if hiddenCount != len(hiddenKeys) || fillerCount != len(fillers) || winnerCount != 1 || !bodyOrder || !nameOrder || !strictOrder {
				t.Fatalf("the corpus has %d hidden issues, %d fillers and %d winners, body order hidden>fillers>winner=%t, name order hidden>winner>fillers=%t, untied key order=%t; want %d, %d, 1 and every order strict",
					hiddenCount, fillerCount, winnerCount, bodyOrder, nameOrder, strictOrder, len(hiddenKeys), len(fillers))
			}

			for _, reader := range []struct {
				login          string
				keyword, title []string
				total          int
			}{
				{rlsMember, fillers, append([]string{winner}, fillers...), len(fillers) + 1},
				{rlsOwner, hiddenKeys[:contracts.SearchKindDepth], hiddenKeys[:contracts.SearchKindDepth], len(keys)},
			} {
				arguments := []any{word, []string{}, "", "", "", nil, nil,
					refs.VisibilityArg(model.Actor{Kind: "user", ID: reader.login}), store.SearchNameWords(word), []string{"issue"},
					contracts.SearchKindDepth, searchTotalCap, []string{}}
				lists, _, plan := bm25Read(t, reader.login, arguments, false)
				if !slices.Equal(lists[searchListTitle], reader.title) {
					t.Errorf("%s's title list holds %v, want %v: the best visible names in order, the winner %s first for bob, and no hidden name he cannot see",
						reader.login, lists[searchListTitle], reader.title, winner)
				}
				if !slices.Equal(lists[searchListKeyword], reader.keyword) {
					t.Errorf("%s's body list holds %v, want %v, the best visible texts up to the depth, which leave out bob's winner",
						reader.login, lists[searchListKeyword], reader.keyword)
				}
				// The ranked title branch ran and the few-name branch did not, read as the rows above
				// read the title decision.
				var booleanScans int
				var ctidLoops, rankedLoops, rankedRows float64
				for _, node := range explaintest.Nodes(t, plan) {
					switch {
					case node.Index == searchBM25NameIndex && node.Loops > 0:
						booleanScans++
						if want := float64(min(reader.total, contracts.SearchKindDepth+1)); node.Rows != want {
							t.Errorf("%s's every-word name scan supplies %.0f rows to its depth+1 limit, want %.0f visible names:\n%s",
								reader.login, node.Rows, want, explaintest.Outline(t, plan))
						}
					case node.Relation == "search_items" && node.Type == "Tid Scan" && node.Alias != "candidate_text":
						ctidLoops += node.Loops
					case node.Index == searchBM25KindNameIndex("issue"):
						rankedLoops += node.Loops
						rankedRows += node.Loops * node.Rows
					}
				}
				if booleanScans == 0 || ctidLoops != 0 || rankedLoops == 0 || rankedRows != float64(contracts.SearchKindDepth) {
					t.Errorf("%s's title decision with %d visible names: Boolean scans=%d CTID loops=%.0f ranked loops=%.0f rows=%.0f; want the ranked branch alone:\n%s",
						reader.login, reader.total, booleanScans, ctidLoops, rankedLoops, rankedRows, explaintest.Outline(t, plan))
				}
			}
		})
		// The newest scan. A query of conditions alone (`the -ferry` is !'ferri') takes as its body
		// list each asked kind's newest items that meet the conditions. Every hidden issue here is
		// newer than every visible one, and there are more hidden issues than the depth, so a newest
		// scan that tested visibility after its limit would fill that limit with hidden issues and
		// answer bob none. The visible issues outnumber the depth too and are newer than every other
		// issue he sees, each at a written time of its own, so his list is their newest.
		t.Run("a_conditions_only_list_holds_the_newest_visible_issues", func(t *testing.T) {
			const query = "the -ferry"
			engine, err := readSearchEngine(ctx, w.database.Pool, query)
			if err != nil {
				t.Fatalf("read q=%q as Postgres reads it: %v", query, err)
			}
			var nodes int
			if err := w.database.Pool.QueryRow(ctx, `select numnode(plainto_tsquery('english', $1))`, engine.ranked).Scan(&nodes); err != nil {
				t.Fatalf("read q=%q's ranked lexemes: %v", query, err)
			}
			if nodes != 0 || engine.conditions == "" {
				t.Fatalf("q=%q ranks %q with %d English query nodes and conditions %q; want no ranked node and some conditions, the newest scan's query",
					query, engine.ranked, nodes, engine.conditions)
			}
			visibleAt := databaseNow(t, w.database.Pool).Add(24 * time.Hour)
			visibleKeys := synthetic(t, rlsOpen, "A synthetic newest issue", 92000, contracts.SearchKindDepth+1, visibleAt)
			hiddenKeys := synthetic(t, rlsHush, "A synthetic newest issue", 92000, contracts.SearchKindDepth+1, visibleAt.Add(24*time.Hour))
			drainSearchItems(t, ctx, w.database)
			newest := func(keys []string) []string {
				newestFirst := slices.Clone(keys)
				slices.Reverse(newestFirst)
				return newestFirst[:contracts.SearchKindDepth]
			}
			for _, reader := range []struct {
				login string
				want  []string
			}{{rlsMember, newest(visibleKeys)}, {rlsOwner, newest(hiddenKeys)}} {
				arguments := []any{engine.ranked, []string{}, engine.conditions, "", "", nil, nil,
					refs.VisibilityArg(model.Actor{Kind: "user", ID: reader.login}), store.SearchNameWords(engine.ranked), []string{"issue"},
					contracts.SearchKindDepth, searchTotalCap, []string{}}
				lists, _, _ := bm25Read(t, reader.login, arguments, false)
				if !slices.Equal(lists[searchListKeyword], reader.want) || len(lists[searchListTitle]) != 0 {
					t.Errorf("%s's conditions-only lists hold body %v and title %v, want body %v, the newest issues it sees up to the depth, and no title",
						reader.login, lists[searchListKeyword], lists[searchListTitle], reader.want)
				}
			}
		})
		// The capped count. The matches are comments, written one hidden then one visible, keyed
		// by random ids, so hidden and visible rows lie together in search_items' physical order and
		// in its key order; the visible matches alone pass the cap, and so do the hidden. Each
		// reader's count therefore stops at the cap. A count that tested visibility after its limit
		// counts only the visible rows among the cap plus one it took; where those hold hidden rows,
		// bob's count falls short of the cap. No fixture forces that in every scan order, since a
		// scan that read the visible rows first would count the cap all the same, so a failure here
		// shows the count's plan, which names the order the scan read in.
		t.Run("a_capped_count_counts_only_the_visible_matches", func(t *testing.T) {
			const word = "tallieddrumhead"
			now := databaseNow(t, w.database.Pool)
			threads := []string{
				synthetic(t, rlsHush, "A synthetic hidden thread", 93000, 1, now)[0],
				synthetic(t, rlsOpen, "A synthetic visible thread", 93000, 1, now)[0],
			}
			rows, err := w.database.Pool.Query(ctx, `
				insert into comments (issue_key, author, body)
				select case when n % 2 = 1 then $1 else $2 end, '{"kind":"user","id":"alice"}', $3 || ' remark ' || n
				  from generate_series(1, 2 * $4::int) n
				returning id::text`, threads[0], threads[1], word, searchTotalCap+1)
			if err != nil {
				t.Fatalf("write the interleaved comments: %v", err)
			}
			comments, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the interleaved comments' ids: %v", err)
			}
			testcleanup.Add(t, func() {
				for _, statement := range []string{
					`delete from user_threads where thread_id = any($1::uuid[])`,
					`delete from comments where id = any($1::uuid[])`,
				} {
					if _, err := w.database.Pool.Exec(context.Background(), statement, comments); err != nil {
						t.Errorf("remove the interleaved comments: %v", err)
						return
					}
				}
				drainSearchItems(t, context.Background(), w.database)
			})
			drainSearchItems(t, ctx, w.database)
			for _, login := range []string{rlsMember, rlsOwner} {
				arguments := []any{word, []string{}, "", "", "", nil, nil,
					refs.VisibilityArg(model.Actor{Kind: "user", ID: login}), store.SearchNameWords(word), []string{"comment"},
					contracts.SearchKindDepth, searchTotalCap, []string{}}
				_, matched, plan := bm25Read(t, login, arguments, true)
				if matched != searchTotalCap+1 {
					t.Errorf("%s's capped count holds %d matches, want %d, the cap plus one, which its visible matches alone reach:\n%s",
						login, matched, searchTotalCap+1, explaintest.Outline(t, plan))
				}
				query := url.Values{"q": {word}, "kind": {"comment"}, "keywords_only": {"true"}}
				found := decodeBody[displaymodel.SearchResponse](t, w.asOK(t, login, http.MethodGet, "/api/v1/search?"+query.Encode(), nil, http.StatusOK))
				if found.Total != searchTotalCap || !found.TotalCapped || found.Degraded != "" {
					t.Errorf("%s's search counts total=%d capped=%t degraded=%q, want %d, true, empty: its visible matches alone pass the cap:\n%s",
						login, found.Total, found.TotalCapped, found.Degraded, searchTotalCap, explaintest.Outline(t, plan))
				}
			}
		})
	})
	t.Run("meaning_search_holds_no_hidden_match", func(t *testing.T) {
		target := "/api/v1/search?q=" + url.QueryEscape(rlsMeaningQuery) + "&limit=50"
		for _, reader := range []struct {
			login  string
			marks  []string
			holds  string
			hidden bool
		}{{rlsMember, hidden, open.issue, false}, {rlsOwner, nil, hush.issue, true}} {
			response := w.asOK(t, reader.login, http.MethodGet, target, nil, http.StatusOK)
			found := decodeBody[displaymodel.SearchResponse](t, response)
			if found.Degraded != "" {
				t.Fatalf("%s's meaning search answered degraded %q: the meaning leg did not run", reader.login, found.Degraded)
			}
			requireNothingHidden(t, reader.login+"'s meaning search", response.Body.String(), reader.marks)
			requireHolds(t, reader.login+"'s meaning search", response.Body.String(), reader.holds)
		}
	})
	t.Run("hedged_search_holds_no_hidden_match_from_either_read", func(t *testing.T) {
		// A server on the world's database that hedges (Deps.SearchHedgeAfter,
		// DISPATCH_SEARCH_HEDGE_AFTER) runs a search's meaning read and its keyword read on
		// connections of their own (runHedgedMeaningSearch), each under the viewer of the request
		// that made the search. Each read answers bob no hit of HUSH or VEIL and OPEN's issue, and
		// alice HUSH's issue. The meaning read answers first, in full and unmarked. Then the meaning
		// statement is held on embeddings, which only it reads (holdMeaningStatements), and
		// cancelled once it waits there: pg_cancel_backend raises what its bound raises (SQLSTATE
		// 57014), so the search answers the hits of the keyword read the hedge started, marked
		// meaning_timeout, and no shortened bound is written under the parallel tests
		// (endSearchStatementsAt).
		hedged := newRLSServer(t, w.database, rlsServerConfig{embedder: w.embedder, searchHedgeAfter: time.Millisecond})
		target := "/api/v1/search?q=" + rlsCommonWord + "&limit=50"
		readers := []struct {
			login string
			marks []string
			holds string
		}{{rlsMember, hidden, open.issue}, {rlsOwner, nil, hush.issue}}
		requireRead := func(t *testing.T, read, login string, response *httptest.ResponseRecorder, degraded string, marks []string, holds string) {
			t.Helper()
			if response.Code != http.StatusOK {
				t.Fatalf("%s's hedged search answered %d %s, want 200 from its %s", login, response.Code, cutBody(response.Body.String()), read)
			}
			if got := decodeBody[displaymodel.SearchResponse](t, response).Degraded; got != degraded {
				t.Fatalf("%s's hedged search answered degraded %q, want %q, its %s's answer", login, got, degraded, read)
			}
			requireNothingHidden(t, login+"'s hedged "+read, response.Body.String(), marks)
			requireHolds(t, login+"'s hedged "+read, response.Body.String(), holds)
		}
		for _, reader := range readers {
			requireRead(t, "meaning read", reader.login, hedged.as(t, reader.login, http.MethodGet, target, nil), "", reader.marks, reader.holds)
		}
		for _, reader := range readers {
			release := holdMeaningStatements(t, w.database)
			request := withPerson(brokerRequest(t, http.MethodGet, target, nil, "", ""), reader.login)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				hedged.handler.ServeHTTP(response, request)
				answered <- response
			}()
			ctx := testwait.Context(t)
			meaning := testwait.Until(t, reader.login+"'s hedged meaning statement to wait for embeddings", func() (int, bool) {
				pid := embeddingsWaiter(t, ctx, w.database)
				return pid, pid != 0
			})
			var cancelled bool
			if err := w.database.Pool.QueryRow(ctx, `select pg_cancel_backend($1)`, meaning).Scan(&cancelled); err != nil || !cancelled {
				release()
				t.Fatalf("cancel %s's hedged meaning statement on backend %d: cancelled %t, %v", reader.login, meaning, cancelled, err)
			}
			// The lock is let go only once the search has answered, so the cancelled statement
			// cannot take it and answer instead.
			response := testwait.Receive(t, reader.login+"'s hedged search to answer", answered)
			release()
			requireRead(t, "keyword read", reader.login, response, contracts.SearchDegradedMeaningTimeout, reader.marks, reader.holds)
		}
	})
	t.Run("graph_edges_holds_no_hidden_edge", func(t *testing.T) {
		target := "/api/v1/references?to=" + url.QueryEscape("dispatch://"+open.issue) + "&since=0"
		requireNothingHidden(t, "bob's backlinks of "+open.issue, w.asOK(t, rlsMember, http.MethodGet, target, nil, http.StatusOK).Body.String(), hidden)
		requireHolds(t, "alice's backlinks of "+open.issue, w.asOK(t, rlsOwner, http.MethodGet, target, nil, http.StatusOK).Body.String(), hush.cite)
	})
	t.Run("backlink_counts_held_mentions_hold_no_hidden_edge", func(t *testing.T) {
		// BacklinkCounts' heldMentionsArm reads refs and block_refs directly under row security
		// (countHeldByABlock) and filters surviving refs rows by VisibleEnd: a viewer who cannot
		// see a held mention's target counts no backlink from it (bob on HUSH-1, cited by OPEN's
		// spec and its block), a viewer who cannot see a held mention's source counts none (bob
		// on OPEN-1 from HUSH's spec, and lena on HUSH-1 from OPEN's spec), a viewer who sees
		// both ends counts the block link once rather than twice (alice on both), and an
		// author-only source in a visible project (authorDoc in OPEN) is counted only by its
		// author (alice, not bob). Both single-address and array-address shapes are checked.
		ctx := context.Background()
		var openSpecRef, hushSpecRef string
		if err := w.database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`, open.spec).Scan(&openSpecRef); err != nil {
			t.Fatalf("read OPEN's spec ref_key: %v", err)
		}
		if err := w.database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`, hush.spec).Scan(&hushSpecRef); err != nil {
			t.Fatalf("read HUSH's spec ref_key: %v", err)
		}
		const (
			authorDocID = "00000000-0000-4000-a200-000000000001"
			heldHushBlk = "b-held-hush"
			heldOpenBlk = "b-held-open"
		)
		openBlockNode := openSpecRef + "#" + heldHushBlk
		hushBlockNode := hushSpecRef + "#" + heldOpenBlk
		authorDocRef := rlsOpen + "/author-only-held-test"
		writes := []string{
			// Held mention with a visible source (OPEN's spec) and hidden target (HUSH-1).
			fmt.Sprintf(`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
				values ('%s', '%s', '%s', 'paragraph', 'sha', 'excerpt', 1, now())`, open.spec, heldHushBlk, openBlockNode),
			fmt.Sprintf(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
				values ('block', '%s', 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0, '%s')`, openBlockNode, rlsOpen),
			fmt.Sprintf(`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
				values ('%s', '%s', '%s', 'issue', '%s', 'mentions', 1, 'block', '%s')`, open.spec, heldHushBlk, openBlockNode, hush.issue, openBlockNode),
			fmt.Sprintf(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ('block', '%s', 'mentions', 'issue', '%s', now(), '{"kind":"user","id":"alice"}', 0, true)`, openBlockNode, hush.issue),
			fmt.Sprintf(`insert into refs (from_kind, from_id, to_kind, to_id, kind)
				values ('artifact', '%s', 'issue', '%s', 'mentions')`, open.spec, hush.issue),
			// Held mention with a hidden source (HUSH's spec) and visible target (OPEN-1).
			fmt.Sprintf(`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
				values ('%s', '%s', '%s', 'paragraph', 'sha', 'excerpt', 1, now())`, hush.spec, heldOpenBlk, hushBlockNode),
			fmt.Sprintf(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
				values ('block', '%s', 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0, '%s')`, hushBlockNode, rlsHush),
			fmt.Sprintf(`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
				values ('%s', '%s', '%s', 'issue', '%s', 'mentions', 1, 'block', '%s')`, hush.spec, heldOpenBlk, hushBlockNode, open.issue, hushBlockNode),
			fmt.Sprintf(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ('block', '%s', 'mentions', 'issue', '%s', now(), '{"kind":"user","id":"alice"}', 0, true)`, hushBlockNode, open.issue),
			fmt.Sprintf(`insert into refs (from_kind, from_id, to_kind, to_id, kind)
				values ('artifact', '%s', 'issue', '%s', 'mentions')`, hush.spec, open.issue),
			// Author-only unheld project document in OPEN citing OPEN-1 (guards VisibleEnd).
			fmt.Sprintf(`insert into artifacts (id, project_key, slug, name, kind, created_by)
				values ('%s'::uuid, '%s', 'author-only-held-test', 'Author only.md', 'doc', '{"kind":"user","id":"alice"}')`, authorDocID, rlsOpen),
			fmt.Sprintf(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
				values ('artifact', '%s', 'artifact', 'author', 'live', now(), '{"kind":"user","id":"alice"}', 0, '%s')`, authorDocRef, rlsOpen),
			fmt.Sprintf(`insert into refs (from_kind, from_id, to_kind, to_id, kind)
				values ('artifact', '%s', 'issue', '%s', 'mentions')`, authorDocID, open.issue),
		}
		for _, reader := range []struct {
			who       string
			actor     model.Actor
			viewer    model.Viewer
			hushDelta int
			openDelta int
		}{
			{"alice, who sees OPEN and HUSH", model.Actor{Kind: "user", ID: rlsOwner},
				model.Viewer{Person: rlsOwner, Open: true, Sees: []string{rlsOpen, rlsHush}, AnyPrivate: true}, 1, 2},
			{"bob, who sees OPEN and not HUSH", model.Actor{Kind: "user", ID: rlsMember},
				model.Viewer{Person: rlsMember, Open: true, Sees: []string{rlsOpen}, AnyPrivate: true}, 0, 0},
			{"lena, a limited member seeing HUSH alone", model.Actor{Kind: "user", ID: rlsGrouped},
				model.Viewer{Person: rlsGrouped, Open: false, Sees: []string{rlsHush}, AnyPrivate: true}, 0, 0},
		} {
			tx, err := w.deps.Store.Pool.Begin(store.WithViewer(ctx, reader.viewer))
			if err != nil {
				t.Fatalf("begin %s's transaction for held-mention backlink counts: %v", reader.who, err)
			}
			setLocalRole(t, tx, store.RequestRole)
			before, err := refs.BacklinkCounts(ctx, tx, reader.actor, "issue", []string{hush.issue, open.issue}, nil)
			if err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("%s before-seed backlink counts: %v", reader.who, err)
			}
			setLocalRole(t, tx, "none")
			for _, write := range writes {
				if _, err := tx.Exec(ctx, write); err != nil {
					_ = tx.Rollback(ctx)
					t.Fatalf("seed held-mention backlinks (%s): %v", write, err)
				}
			}
			setLocalRole(t, tx, store.RequestRole)
			for _, shape := range []struct {
				name string
				ids  []string
			}{
				{"one address (HUSH)", []string{hush.issue}},
				{"one address (OPEN)", []string{open.issue}},
				{"array of addresses", []string{hush.issue, open.issue}},
			} {
				got, err := refs.BacklinkCounts(ctx, tx, reader.actor, "issue", shape.ids, nil)
				if err != nil {
					_ = tx.Rollback(ctx)
					t.Fatalf("%s backlink counts (%s): %v", reader.who, shape.name, err)
				}
				for _, id := range shape.ids {
					want := before[id]
					if id == hush.issue {
						want += reader.hushDelta
					} else {
						want += reader.openDelta
					}
					if got[id] != want {
						t.Errorf("%s (%s): %s backlink count = %d (before %d), want %d", reader.who, shape.name, id, got[id], before[id], want)
					}
				}
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("roll back %s's transaction: %v", reader.who, err)
			}
		}
	})
	t.Run("graph_edges_ask_arms_hold_no_hidden_edge", func(t *testing.T) {
		// A viewer who cannot see a private ask's project reads no graph_edges row from any ask
		// arm - legacy asks (anchored_to, owned_by) and ask_followers (followed_by) where
		// node_kind is null, and the tuple arm's ask cases (anchored_to, owned_by, followed_by,
		// shaped) where node_kind = 'ask' - while a viewer who sees the private project reads
		// every one of them under dispatch_app. Each target end that can be public (OPEN's spec,
		// OPEN's block and a non-private follower session) is visible to bob, so only the private
		// ask's visibility hides the edge.
		ctx := context.Background()
		var openSpecRef, hushSpecRef string
		if err := w.database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`, open.spec).Scan(&openSpecRef); err != nil {
			t.Fatalf("read OPEN's spec ref_key: %v", err)
		}
		if err := w.database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`, hush.spec).Scan(&hushSpecRef); err != nil {
			t.Fatalf("read HUSH's spec ref_key: %v", err)
		}
		const (
			legacyAnchorAsk = "00000000-0000-4000-a100-000000000001"
			legacyOwnedAsk  = "00000000-0000-4000-a100-000000000002"
			nodeAnchorAsk   = "00000000-0000-4000-a100-000000000003"
			nodeOwnedAsk    = "00000000-0000-4000-a100-000000000004"
		)
		followerSession := open.session
		openBlock := openSpecRef + "#b-shaped"
		writes := []string{
			// Record followerSession in OPEN so both alice and bob see the session end of followed_by.
			fmt.Sprintf(`insert into session_projects (session_id, project_key, first_at) values ('%s', '%s', now()) on conflict do nothing`, followerSession, rlsOpen),
			// Legacy rows (node_kind is null): anchored_to, owned_by, followed_by.
			fmt.Sprintf(`insert into asks (id, issue_key, author, question, anchor) values ('%s', '%s', '{"kind":"user","id":"alice"}', 'Legacy anchor?', jsonb_build_object('artifact_id', '%s'))`, legacyAnchorAsk, hush.issue, open.spec),
			fmt.Sprintf(`insert into asks (id, artifact_id, author, question) values ('%s', '%s', '{"kind":"user","id":"alice"}', 'Legacy owned?')`, legacyOwnedAsk, hush.spec),
			fmt.Sprintf(`insert into ask_followers (ask_id, session_id) values ('%s', '%s')`, legacyAnchorAsk, followerSession),
			// Projected nodes and rows (node_kind = 'ask'): anchored_to, owned_by, followed_by, shaped.
			fmt.Sprintf(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key) values
				('ask', '%s', 'ask', 'project', 'live', now(), '{}'::jsonb, 0, '%s'),
				('ask', '%s', 'ask', 'project', 'live', now(), '{}'::jsonb, 0, '%s'),
				('artifact', '%s', 'artifact', 'project', 'live', now(), '{}'::jsonb, 0, '%s'),
				('artifact', '%s', 'artifact', 'project', 'live', now(), '{}'::jsonb, 0, '%s'),
				('session', '%s', 'session', 'project', 'live', now(), '{}'::jsonb, 0, null),
				('block', '%s', 'block', 'project', 'live', now(), '{}'::jsonb, 0, '%s')
				on conflict (kind, id) do nothing`,
				nodeAnchorAsk, rlsHush, nodeOwnedAsk, rlsHush,
				openSpecRef, rlsOpen, hushSpecRef, rlsHush,
				followerSession, openBlock, rlsOpen),
			fmt.Sprintf(`insert into asks (id, issue_key, author, question, anchor, node_kind, node_address) values ('%s', '%s', '{"kind":"user","id":"alice"}', 'Node anchor?', jsonb_build_object('artifact_id', '%s'), 'ask', '%s')`, nodeAnchorAsk, hush.issue, open.spec, nodeAnchorAsk),
			fmt.Sprintf(`insert into asks (id, artifact_id, author, question, node_kind, node_address) values ('%s', '%s', '{"kind":"user","id":"alice"}', 'Node owned?', 'ask', '%s')`, nodeOwnedAsk, hush.spec, nodeOwnedAsk),
			fmt.Sprintf(`insert into ask_followers (ask_id, session_id, node_kind, node_address) values ('%s', '%s', 'ask', '%s')`, nodeAnchorAsk, followerSession, nodeAnchorAsk),
			fmt.Sprintf(`insert into block_refs (artifact_id, block_id, from_node, kind, to_kind, to_id, created_version, node_kind, node_address) values ('%s', 'b-shaped', '%s', 'shaped', 'block', '%s', 1, 'ask', '%s')`, hush.spec, nodeAnchorAsk, openBlock, nodeAnchorAsk),
			fmt.Sprintf(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
				('ask', '%s', 'anchored_to', 'artifact', '%s', now(), '{}'::jsonb, 0),
				('ask', '%s', 'owned_by', 'artifact', '%s', now(), '{}'::jsonb, 0),
				('ask', '%s', 'followed_by', 'session', '%s', now(), '{}'::jsonb, 0),
				('ask', '%s', 'shaped', 'block', '%s', now(), '{}'::jsonb, 0)`,
				nodeAnchorAsk, openSpecRef, nodeOwnedAsk, hushSpecRef,
				nodeAnchorAsk, followerSession, nodeAnchorAsk, openBlock),
		}
		cases := []struct {
			what, fromID, kind, toKind, toID string
		}{
			{"legacy asks anchored_to", legacyAnchorAsk, "anchored_to", "artifact", openSpecRef},
			{"legacy asks owned_by", legacyOwnedAsk, "owned_by", "artifact", hushSpecRef},
			{"legacy ask_followers followed_by", legacyAnchorAsk, "followed_by", "session", followerSession},
			{"tuple arm ask anchored_to", nodeAnchorAsk, "anchored_to", "artifact", openSpecRef},
			{"tuple arm ask owned_by", nodeOwnedAsk, "owned_by", "artifact", hushSpecRef},
			{"tuple arm ask followed_by", nodeAnchorAsk, "followed_by", "session", followerSession},
			{"tuple arm ask shaped", nodeAnchorAsk, "shaped", "block", openBlock},
		}
		// Each viewer reads in a transaction of its own, which seeds the rows as the owner, reads
		// them as dispatch_app under that viewer and rolls back.
		for _, reader := range []struct {
			who    string
			viewer model.Viewer
			want   int
		}{
			{"alice, who sees HUSH", model.Viewer{Person: rlsOwner, Open: true, Sees: []string{rlsOpen, rlsHush}, AnyPrivate: true}, 1},
			{"bob, who sees OPEN and not HUSH", model.Viewer{Person: rlsMember, Open: true, Sees: []string{rlsOpen}, AnyPrivate: true}, 0},
		} {
			tx, err := w.deps.Store.Pool.Begin(store.WithViewer(ctx, reader.viewer))
			if err != nil {
				t.Fatalf("begin %s's transaction for graph_edges' ask arms: %v", reader.who, err)
			}
			setLocalRole(t, tx, "none")
			for _, write := range writes {
				if _, err := tx.Exec(ctx, write); err != nil {
					_ = tx.Rollback(ctx)
					t.Fatalf("seed graph_edges' ask arms (%s): %v", write, err)
				}
			}
			setLocalRole(t, tx, store.RequestRole)
			for _, c := range cases {
				if got := lookupRowCount(t, ctx, tx, `select 1 from graph_edges where from_kind = 'ask' and from_id = $1 and kind = $2 and to_kind = $3 and to_id = $4`, c.fromID, c.kind, c.toKind, c.toID); got != reader.want {
					t.Errorf("%s: %s reads %d rows, want %d", c.what, reader.who, got, reader.want)
				}
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("roll back %s's transaction: %v", reader.who, err)
			}
		}
	})
	t.Run("references_hold_no_hidden_source", func(t *testing.T) {
		target := "/api/v1/issues/" + open.issue + "/references"
		requireNothingHidden(t, "bob's references of "+open.issue, w.asOK(t, rlsMember, http.MethodGet, target, nil, http.StatusOK).Body.String(), hidden)
		requireHolds(t, "alice's references of "+open.issue, w.asOK(t, rlsOwner, http.MethodGet, target, nil, http.StatusOK).Body.String(), hush.cite)
	})
	t.Run("graph_reads_hold_no_hidden_node", func(t *testing.T) {
		ref := func(key string) string { return url.QueryEscape("dispatch://" + key) }
		for _, read := range []struct{ what, hidden, missing string }{
			{"the reference targets", "/api/v1/reference-targets?ref=" + ref(hush.issue) + "&ref=" + ref(open.issue), "/api/v1/reference-targets?ref=" + ref(rlsMissingIssue) + "&ref=" + ref(open.issue)},
			{"the block links", "/api/v1/block-links?from=" + ref(hush.issue+"/spec") + "&to=" + ref(open.issue+"/spec"), "/api/v1/block-links?from=" + ref(rlsMissingIssue+"/spec") + "&to=" + ref(open.issue+"/spec")},
			{"the node's backlinks", "/api/v1/references?to=" + ref(hush.issue), "/api/v1/references?to=" + ref(rlsMissingIssue)},
		} {
			answeredAsMissing(t, "bob's read of "+read.what+" of a hidden node", bob(t, http.MethodGet, read.hidden, nil), bob(t, http.MethodGet, read.missing, nil), hush.issue, rlsMissingIssue)
		}
		missing := missingUUID()
		answeredAsMissing(t, "bob's read of a hidden document's references", bob(t, http.MethodGet, "/api/v1/artifacts/"+hush.spec+"/references", nil),
			bob(t, http.MethodGet, "/api/v1/artifacts/"+missing+"/references", nil), hush.spec, missing)
	})
	t.Run("related_and_duplicate_advice_names_no_hidden_issue", func(t *testing.T) {
		query := "?" + url.Values{"title": {"The " + hush.word + " " + rlsCommonWord + " issue"}, "text": {"The " + hush.word + " " + rlsCommonWord + " spec."}}.Encode()
		answeredAsMissing(t, "bob's related advice of a hidden project", bob(t, http.MethodGet, "/api/v1/projects/"+rlsHush+"/related"+query, nil),
			bob(t, http.MethodGet, "/api/v1/projects/"+rlsMissingProject+"/related"+query, nil), rlsHush, rlsMissingProject)
		answeredAsMissing(t, "bob's near-copy checks of a hidden project", bob(t, http.MethodGet, "/api/v1/near-copy-checks?project="+rlsHush, nil),
			bob(t, http.MethodGet, "/api/v1/near-copy-checks?project="+rlsMissingProject, nil), rlsHush, rlsMissingProject)
		related := bob(t, http.MethodGet, "/api/v1/projects/"+rlsOpen+"/related"+query, nil)
		if related.Code != http.StatusOK {
			t.Fatalf("bob's related advice of OPEN: status=%d body=%s", related.Code, related.Body.String())
		}
		if strings.Contains(related.Body.String(), rlsHush+"-") {
			t.Errorf("bob's related advice of OPEN names an issue of HUSH: %s", cutBody(related.Body.String()))
		}
	})
	t.Run("legion_board_holds_no_hidden_project", func(t *testing.T) {
		nameLegionDaemon(t, w.handler, rlsHush, "http://legion-hush.internal:13370")
		nameLegionDaemon(t, w.handler, rlsOpen, "http://legion-open.internal:13370")
		answeredAsMissing(t, "bob's board of a hidden project", bob(t, http.MethodGet, "/api/v1/projects/"+rlsHush+"/legion/board", nil),
			bob(t, http.MethodGet, "/api/v1/projects/"+rlsMissingProject+"/legion/board", nil), rlsHush, rlsMissingProject)
		board := bob(t, http.MethodGet, "/api/v1/projects/"+rlsOpen+"/legion/board", nil)
		if board.Code != http.StatusOK {
			t.Fatalf("bob's board of OPEN: status=%d body=%s", board.Code, board.Body.String())
		}
		requireNothingHidden(t, "bob's board of OPEN", board.Body.String(), hidden)
	})
	// Both versions of a project's Legion observations read the project as every Legion route of
	// one project does (legionProject: loadProject on the request store, under the caller's
	// viewer), and their history reads use that viewer too. Bob reads HUSH's history on each
	// version as the 404 PROJECT_NOT_FOUND of a project nobody holds, and OPEN's observation;
	// alice reads HUSH's. The fixture uses a known scalar field, which the reads filter on.
	//
	// Control: legionProject reading the project on the system store (s.deps.System.Pool) fails the
	// row: bob's read of HUSH passes the project check and answers 200 with an empty page, the
	// table's policy hiding HUSH's observation, where a project nobody holds answers 404.
	t.Run("legion_observations_hold_no_hidden_project", func(t *testing.T) {
		const field = legion.FieldStepRole
		at := time.Now().UTC().Truncate(time.Microsecond)
		seedLegionObservation(t, w.database, rlsHush, hush.issue, field, `"hushed"`, at)
		seedLegionObservation(t, w.database, rlsOpen, open.issue, field, `"open"`, at)
		query := "?" + url.Values{
			"from": {at.Add(-time.Hour).Format(time.RFC3339)}, "to": {at.Add(time.Hour).Format(time.RFC3339)}, "field": {field},
		}.Encode()
		for _, version := range []string{"v1", "v2"} {
			observations := func(project string) string {
				return "/api/" + version + "/projects/" + project + "/legion/observations" + query
			}
			answeredAsMissing(t, "bob's "+version+" observations of a hidden project", bob(t, http.MethodGet, observations(rlsHush), nil),
				bob(t, http.MethodGet, observations(rlsMissingProject), nil), rlsHush, rlsMissingProject)
			for _, read := range []struct{ login, project, issue string }{{rlsMember, rlsOpen, open.issue}, {rlsOwner, rlsHush, hush.issue}} {
				items := decodeBody[page[legionObservationItem]](t, w.asOK(t, read.login, http.MethodGet, observations(read.project), nil, http.StatusOK)).Items
				if len(items) != 1 || items[0].Issue != read.issue {
					t.Errorf("%s's %s observations of %s = %+v, want the one observation of %s", read.login, version, read.project, items, read.issue)
				}
			}
		}
	})
	t.Run("viewer_resolved_once_per_request", func(t *testing.T) {
		recorder := &storetest.StatementRecorder{}
		traced := newRLSServer(t, w.database, rlsServerConfig{system: storetest.TracedStore(t, w.database, recorder)})
		resolutions := func() int {
			count := 0
			for _, statement := range recorder.Statements() {
				if statement == access.VisibleProjectsSQL() {
					count++
				}
			}
			return count
		}
		for _, request := range []struct {
			method, target string
			body           any
			status         int
		}{
			{http.MethodGet, "/api/v1/issues/" + open.issue, nil, http.StatusOK},
			{http.MethodPost, "/api/v1/issues/" + open.issue + "/comments", map[string]any{"body": "One more remark."}, http.StatusCreated},
		} {
			before := resolutions()
			traced.asOK(t, rlsMember, request.method, request.target, request.body, request.status)
			if got := resolutions() - before; got != 1 {
				t.Errorf("%s %s resolved bob's viewer %d times on the system store (access.Resolve), want once", request.method, request.target, got)
			}
		}
	})
	t.Run("a_request_context_carries_no_system_work_mark", func(t *testing.T) {
		// Each wrapper a request's context is made by: the route table's (routeContext), the
		// websockets' (trackTransactions) and the live socket's whole chain (liveSocketHandler).
		// A request whose base context carries the system-work mark reaches a handler whose
		// context carries none, so a statement it sends on the request store with no viewer is
		// refused (store.ErrNoViewer) rather than run on the system pool as the owner.
		for _, wrapper := range []struct {
			what string
			wrap func(http.HandlerFunc) http.Handler
		}{
			{"routeContext", func(probe http.HandlerFunc) http.Handler { return routeContext(probe) }},
			{"trackTransactions", func(probe http.HandlerFunc) http.Handler { return trackTransactions(probe) }},
			{"liveSocketHandler", func(probe http.HandlerFunc) http.Handler { return w.served.liveSocketHandler(probe) }},
		} {
			var err error
			ran := false
			probe := func(rw http.ResponseWriter, r *http.Request) {
				ran = true
				_, err = w.deps.Store.Pool.Exec(r.Context(), `select 1`)
				rw.WriteHeader(http.StatusNoContent)
			}
			request := withPerson(httptest.NewRequestWithContext(store.WithSystemWork(t.Context()), http.MethodGet, liveSocketPattern, nil), rlsMember)
			wrapper.wrap(probe).ServeHTTP(httptest.NewRecorder(), request)
			if !ran {
				t.Errorf("%s did not run the probe", wrapper.what)
				continue
			}
			if !errors.Is(err, store.ErrNoViewer) {
				t.Errorf("a statement with no viewer behind %s, on a request whose base context is marked as system work, answered %v, want store.ErrNoViewer", wrapper.what, err)
			}
		}
	})

	// Writes: a write to an object of a hidden project answers as if it does not exist.
	t.Run("hidden_update_answers_as_missing", func(t *testing.T) {
		missing := missingUUID()
		answeredAsMissing(t, "bob's retitle of a hidden issue", bob(t, http.MethodPatch, "/api/v1/issues/"+hush.issue, map[string]any{"title": "Bob's retitle"}),
			bob(t, http.MethodPatch, "/api/v1/issues/"+rlsMissingIssue, map[string]any{"title": "Bob's retitle"}), hush.issue, rlsMissingIssue)
		answeredAsMissing(t, "bob's edit of his own comment on a hidden issue", bob(t, http.MethodPatch, "/api/v1/comments/"+hush.bobComment, map[string]any{"body": "Bob's edit."}),
			bob(t, http.MethodPatch, "/api/v1/comments/"+missing, map[string]any{"body": "Bob's edit."}), hush.bobComment, missing)
		var title, body string
		if err := w.database.Pool.QueryRow(context.Background(), `select (select title from issues where key = $1), (select body from comments where id = $2::uuid)`,
			hush.issue, hush.bobComment).Scan(&title, &body); err != nil {
			t.Fatalf("read the hidden issue and comment: %v", err)
		}
		if strings.Contains(title, "Bob's") || strings.Contains(body, "Bob's edit") {
			t.Errorf("bob's refused updates wrote the hidden rows: title %q, comment %q", title, body)
		}
	})
	t.Run("hidden_delete_answers_as_missing", func(t *testing.T) {
		missing := missingUUID()
		answeredAsMissing(t, "bob's delete of his own comment on a hidden issue", bob(t, http.MethodDelete, "/api/v1/comments/"+hush.bobDoomed, nil),
			bob(t, http.MethodDelete, "/api/v1/comments/"+missing, nil), hush.bobDoomed, missing)
		var deleted bool
		if err := w.database.Pool.QueryRow(context.Background(), `select deleted_at is not null from comments where id = $1::uuid`, hush.bobDoomed).Scan(&deleted); err != nil {
			t.Fatalf("read the hidden comment: %v", err)
		}
		if deleted {
			t.Errorf("bob's refused delete deleted the hidden comment %s", hush.bobDoomed)
		}
	})
	t.Run("insert_under_a_hidden_parent_answers_as_missing", func(t *testing.T) {
		counts := func() string {
			var held string
			if err := w.database.Pool.QueryRow(context.Background(), `
				select (select count(*) from comments where issue_key = $1) || ' comments, ' || (select count(*) from issues where project_key = $2) || ' issues'
			`, hush.issue, rlsHush).Scan(&held); err != nil {
				t.Fatalf("count the hidden project's rows: %v", err)
			}
			return held
		}
		before := counts()
		answeredAsMissing(t, "bob's comment on a hidden issue", bob(t, http.MethodPost, "/api/v1/issues/"+hush.issue+"/comments", map[string]any{"body": "Bob's remark."}),
			bob(t, http.MethodPost, "/api/v1/issues/"+rlsMissingIssue+"/comments", map[string]any{"body": "Bob's remark."}), hush.issue, rlsMissingIssue)
		answeredAsMissing(t, "bob's issue filed into a hidden project",
			bob(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": rlsHush, "title": "Bob's issue", "force": true}),
			bob(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": rlsMissingProject, "title": "Bob's issue", "force": true}), rlsHush, rlsMissingProject)
		if after := counts(); after != before {
			t.Errorf("bob's refused inserts changed the hidden project from %s to %s", before, after)
		}
	})
	t.Run("an_update_or_upsert_moving_a_row_into_a_hidden_project_answers_as_missing", func(t *testing.T) {
		// Bob wrote his state of HUSH's session's conversation while HUSH was public. The session
		// wrote only in HUSH, so bob reads it no more, and his upsert of that row meets its
		// existing row under the policy's USING expression: PostgreSQL answers 42501 "new row
		// violates row-level security policy (USING expression)", which is the answer of a row
		// that is not there (writeHandlerError), never a 500 and never a write.
		var before time.Time
		read := func() time.Time {
			var cleared time.Time
			if err := w.database.Pool.QueryRow(context.Background(), `select cleared_before from user_agent_state where login = $1 and session_id = $2`,
				rlsMember, hush.session).Scan(&cleared); err != nil {
				t.Fatalf("read bob's state of %s: %v", hush.session, err)
			}
			return cleared
		}
		before = read()
		response := bob(t, http.MethodPut, "/api/v1/me/agents/"+hush.session+"/state", map[string]any{"cleared_before": cutAtNow(t, w.database)})
		missing := httptest.NewRecorder()
		w.served.writeHandlerError(missing, nil, pgx.ErrNoRows)
		if response.Code != missing.Code || response.Body.String() != missing.Body.String() {
			t.Errorf("bob's upsert of his state of a hidden session answered %d %s, want the missing row's %d %s",
				response.Code, response.Body.String(), missing.Code, missing.Body.String())
		}
		if after := read(); !after.Equal(before) {
			t.Errorf("bob's refused upsert moved his state of %s from %s to %s", hush.session, before, after)
		}
	})
	t.Run("scoped_broker_token_gets_project_scope_for_hidden_as_for_missing", func(t *testing.T) {
		answer := liveNamedToken(w.caller.jkt)
		answer.Projects = []string{rlsOpen}
		token := w.brokerToken(answer)
		comment := func(issue string) *httptest.ResponseRecorder {
			return w.presenting(t, token, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A remark."})
		}
		hidden, missing := comment(hush.issue), comment(rlsMissingIssue)
		if hidden.Code != http.StatusForbidden || !strings.Contains(hidden.Body.String(), apicode.ProjectScope.V1Name()) {
			t.Errorf("the token naming OPEN commenting on %s: status=%d body=%s, want 403 %s", hush.issue, hidden.Code, hidden.Body.String(), apicode.ProjectScope.V1Name())
		}
		answeredAsMissing(t, "the token naming OPEN commenting on a hidden issue", hidden, missing, hush.issue, rlsMissingIssue)
	})
	t.Run("a_hidden_id_prefix_answers_as_missing_not_ambiguous", func(t *testing.T) {
		// A comment of HUSH whose id starts as OPEN's remark's does: the short id both carry
		// names OPEN's remark alone for bob, who does not see HUSH, and is ambiguous for alice.
		shared := open.comment[:sharedCommentLength]
		var twin string
		if err := w.database.Pool.QueryRow(context.Background(), `select $1 || substr(gen_random_uuid()::text, $2)`, shared, sharedCommentLength+1).Scan(&twin); err != nil {
			t.Fatalf("draw the twin's id: %v", err)
		}
		if _, err := w.database.Pool.Exec(context.Background(), `
			insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}', $3)
		`, twin, hush.issue, "A "+hush.word+" "+rlsCommonWord+" twin."); err != nil {
			t.Fatalf("write HUSH's twin comment: %v", err)
		}
		read := bob(t, http.MethodGet, "/api/v1/comments/"+shared, nil)
		if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), open.comment) {
			t.Errorf("bob's read of the short id %s: status=%d body=%s, want OPEN's remark %s", shared, read.Code, cutBody(read.Body.String()), open.comment)
		}
		if both := w.as(t, rlsOwner, http.MethodGet, "/api/v1/comments/"+shared, nil); both.Code != http.StatusConflict {
			t.Errorf("alice's read of the short id %s both comments carry: status=%d body=%s, want 409", shared, both.Code, cutBody(both.Body.String()))
		}
		own := hush.comment[:sharedCommentLength]
		var nobody string
		for _, candidate := range []string{"ffffffff-ffff", "eeeeeeee-eeee", "dddddddd-dddd"} {
			var held bool
			if err := w.database.Pool.QueryRow(context.Background(), `select exists (select 1 from comments where id::text like $1 || '%')`, candidate).Scan(&held); err != nil {
				t.Fatalf("read whether a comment carries %s: %v", candidate, err)
			}
			if !held {
				nobody = candidate
				break
			}
		}
		answeredAsMissing(t, "bob's read of a short id only HUSH's remark carries", bob(t, http.MethodGet, "/api/v1/comments/"+own, nil),
			bob(t, http.MethodGet, "/api/v1/comments/"+nobody, nil), own, nobody)
	})
	t.Run("delivery_reads_hold_no_hidden_pull_request_or_repository_run", func(t *testing.T) {
		// The deploy repository is HUSH's alone: only an issue of HUSH resolves to it, so its runs
		// and its pull requests are rows of a repository bob does not see (the repository rule).
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsHush+"/default-repository", map[string]any{"repo": "acme/widgets"}, http.StatusOK)
		if _, err := delivery.PutSettings(t.Context(), w.database.Pool, pipelineSettings(), model.Actor{Kind: "system", ID: "test"}); err != nil {
			t.Fatalf("seed the delivery settings: %v", err)
		}
		now := time.Now().UTC().Truncate(time.Second)
		const run = 9401
		at := now.Add(-10 * time.Hour)
		seedPipelineRun(t, w.database.Pool, delivery.DeliveryRun{
			RunID: run, Kind: delivery.DeliveryRunKindDeploy, StartedAt: at, CompletedAt: new(at.Add(10 * time.Minute)),
			Conclusion: new(delivery.DeliveryRunConclusionSuccess), HeadBranch: new("main"), Event: new("push"),
		}, []pipelineFixtureJob{{name: "widgets-release / widgets-release", conclusion: "success", start: at, end: at.Add(5 * time.Minute)}})
		merged, issue := at.Add(-time.Hour), hush.issue
		if err := delivery.UpsertPullRequest(t.Context(), w.database.Pool, delivery.DeliveryPullRequest{
			Repo: "acme/widgets", Number: 77, Title: "The " + hush.word + " " + rlsCommonWord + " pull request", Author: "octocat",
			URL: "https://github.com/acme/widgets/pull/77", CreatedAt: &merged, MergedAt: &merged, IssueKey: &issue,
		}); err != nil {
			t.Fatalf("seed the hidden pull request: %v", err)
		}
		window := url.Values{"from": {at.Add(-time.Hour).Format(time.RFC3339)}, "to": {at.Add(time.Hour).Format(time.RFC3339)}}.Encode()
		marks := append(slices.Clone(hidden), "/actions/runs/9401", "/pull/77")
		for _, read := range []string{"/api/v1/delivery/timeline?" + window, "/api/v1/delivery/measures?" + window, "/api/v1/delivery/pipeline?at=" + url.QueryEscape(now.Format(time.RFC3339))} {
			response := bob(t, http.MethodGet, read, nil)
			if response.Code != http.StatusOK {
				t.Errorf("bob's GET %s: status=%d body=%s", read, response.Code, cutBody(response.Body.String()))
				continue
			}
			requireNothingHidden(t, "bob's "+read, response.Body.String(), marks)
		}
		w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/delivery/runs/9401", nil, http.StatusOK)
		answeredAsMissing(t, "bob's read of a run of a hidden repository", bob(t, http.MethodGet, "/api/v1/delivery/runs/9401", nil),
			bob(t, http.MethodGet, "/api/v1/delivery/runs/9499", nil), "9401", "9499")
	})
	t.Run("a_cycle_through_a_hidden_issue_is_still_refused", func(t *testing.T) {
		file := func(project, title string) string {
			return createdIssue(t, "file "+title, w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": title, "force": true})).Key
		}
		head, tail := file(rlsOpen, "The head of a wait"), file(rlsOpen, "The tail of a wait")
		middle := file(rlsHush, "The hidden middle of a wait")
		w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+head, map[string]any{"blocked_by": []string{middle}}, http.StatusOK)
		w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+middle, map[string]any{"blocked_by": []string{tail}}, http.StatusOK)
		closing := bob(t, http.MethodPatch, "/api/v1/issues/"+tail, map[string]any{"blocked_by": []string{head}})
		if code, _ := refusalOf(t, closing); closing.Code != http.StatusConflict || code != "DEPENDENCY_CYCLE" {
			t.Fatalf("bob's link closing a ring through %s: status=%d body=%s, want 409 DEPENDENCY_CYCLE", middle, closing.Code, closing.Body.String())
		}
		if strings.Contains(closing.Body.String(), middle) {
			t.Errorf("the refusal names the hidden issue %s: %s", middle, closing.Body.String())
		}
		var links int
		if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from issue_links where issue_key = $1`, tail).Scan(&links); err != nil {
			t.Fatalf("count %s's links: %v", tail, err)
		}
		if links != 0 {
			t.Errorf("the refused link left %d links of %s, want none", links, tail)
		}
	})
	t.Run("architecture_sync_of_a_hidden_project_answers_as_missing", func(t *testing.T) {
		// HUSH and OPEN each read an architecture source through a GitHub App at a fake GitHub,
		// as architecture_source_test.go's servers do, so a sync of either has a source to read:
		// bob's sync of OPEN is taken, and his sync of HUSH answers as a project nobody holds, on
		// each of the three sync routes, before the importer, which runs as the owner, reads it.
		fake := twoSourceFake()
		options := architectureAppOptions(t, fake)
		server := newRLSServer(t, w.database, rlsServerConfig{app: options.app, githubAPIBase: options.githubAPIBase})
		sources := map[string]string{rlsHush: "legion/arch", rlsOpen: "acme/infra"}
		for _, project := range []string{rlsHush, rlsOpen} {
			server.asOK(t, rlsOwner, http.MethodPut, sourcePath(project, sources[project]), map[string]any{"branch": "main"}, http.StatusOK)
		}
		for _, route := range []string{"/architecture-source/sync", "/architecture-sources/sync", "/architecture-sources/" + sources[rlsHush] + "/sync"} {
			if synced := server.as(t, rlsMember, http.MethodPost, "/api/v1/projects/"+rlsOpen+strings.Replace(route, sources[rlsHush], sources[rlsOpen], 1), nil); synced.Code != http.StatusOK {
				t.Errorf("bob's sync %s of OPEN, which reads a source: status=%d body=%s, want 200", route, synced.Code, cutBody(synced.Body.String()))
			}
			answeredAsMissing(t, "bob's sync "+route+" of a hidden project", server.as(t, rlsMember, http.MethodPost, "/api/v1/projects/"+rlsHush+route, nil),
				server.as(t, rlsMember, http.MethodPost, "/api/v1/projects/"+rlsMissingProject+route, nil), rlsHush, rlsMissingProject)
		}
	})
	t.Run("spec_sources_of_a_hidden_project_answer_as_missing_for_reads_and_writes", func(t *testing.T) {
		// HUSH and OPEN each have a repository the GitHub App reads: alice, who sees HUSH, lists,
		// writes and removes HUSH's spec source; bob, who does not see HUSH, reads none of HUSH's
		// spec sources and cannot write or remove one, each answering as for a project nobody
		// holds, while he still reads and writes OPEN's.
		fake := specSourceFake("legion/arch", "acme/infra")
		options := architectureAppOptions(t, fake)
		server := newRLSServer(t, w.database, rlsServerConfig{app: options.app, githubAPIBase: options.githubAPIBase})
		hushRepo, openRepo := "legion/arch", "acme/infra"
		server.asOK(t, rlsOwner, http.MethodPut, specSourcePath(rlsHush, hushRepo), map[string]any{"branch": "main"}, http.StatusOK)
		server.asOK(t, rlsOwner, http.MethodPut, specSourcePath(rlsOpen, openRepo), map[string]any{"branch": "main"}, http.StatusOK)

		if got := specSourceStrings(decodeBody[[]specSourceRead](t, server.asOK(t, rlsOwner, http.MethodGet, "/api/v1/projects/"+rlsHush+"/spec-sources", nil, http.StatusOK))); !slices.Equal(got, []string{hushRepo + "@main"}) {
			t.Errorf("alice's spec sources of HUSH = %v, want [%s@main]", got, hushRepo)
		}
		if got := specSourceStrings(decodeBody[[]specSourceRead](t, server.asOK(t, rlsMember, http.MethodGet, "/api/v1/projects/"+rlsOpen+"/spec-sources", nil, http.StatusOK))); !slices.Equal(got, []string{openRepo + "@main"}) {
			t.Errorf("bob's spec sources of OPEN = %v, want [%s@main]", got, openRepo)
		}
		answeredAsMissing(t, "bob's list of a hidden project's spec sources",
			server.as(t, rlsMember, http.MethodGet, "/api/v1/projects/"+rlsHush+"/spec-sources", nil),
			server.as(t, rlsMember, http.MethodGet, "/api/v1/projects/"+rlsMissingProject+"/spec-sources", nil), rlsHush, rlsMissingProject)
		answeredAsMissing(t, "bob's write of a hidden project's spec source",
			server.as(t, rlsMember, http.MethodPut, specSourcePath(rlsHush, openRepo), map[string]any{"branch": "main"}),
			server.as(t, rlsMember, http.MethodPut, specSourcePath(rlsMissingProject, openRepo), map[string]any{"branch": "main"}), rlsHush, rlsMissingProject)
		answeredAsMissing(t, "bob's removal of a hidden project's spec source",
			server.as(t, rlsMember, http.MethodDelete, specSourcePath(rlsHush, hushRepo), nil),
			server.as(t, rlsMember, http.MethodDelete, specSourcePath(rlsMissingProject, hushRepo), nil), rlsHush, rlsMissingProject)
		// Direct SQL as dispatch_app under bob's viewer: spec_sources' own policy hides HUSH's row
		// and refuses a direct insert into HUSH even without the handler's project lookup. The
		// refusal must be that policy's (42501 naming spec_sources' row-level security policy), not
		// a missing grant, a changed column or a constraint.
		bobViewer := personViewer(t, w.database, rlsMember)
		bobCtx := store.WithViewer(context.Background(), bobViewer)
		var bobCount int
		if err := server.deps.Store.Pool.QueryRow(bobCtx, `select count(*) from spec_sources where project_key = $1`, rlsHush).Scan(&bobCount); err != nil {
			t.Fatalf("bob's direct count of HUSH's spec_sources: %v", err)
		}
		if bobCount != 0 {
			t.Errorf("bob reads %d rows of HUSH in spec_sources under dispatch_app, want 0", bobCount)
		}
		_, err := server.deps.Store.Pool.Exec(bobCtx, `
			insert into spec_sources (project_key, repo, branch, enabled, created_by)
			values ($1, 'acme/intruder', 'main', true, '{"kind":"user","id":"bob"}')`, rlsHush)
		const specSourcesRefusal = `new row violates row-level security policy for table "spec_sources"`
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" || pgErr.Message != specSourcesRefusal {
			t.Errorf("bob's direct insert of a spec_sources row for HUSH under dispatch_app answered %v, want 42501 %q", err, specSourcesRefusal)
		}
		// A viewer who sees HUSH (alice) still updates and removes HUSH's spec source.
		server.asOK(t, rlsOwner, http.MethodPut, specSourcePath(rlsHush, hushRepo), map[string]any{"branch": "release"}, http.StatusOK)
		server.asOK(t, rlsOwner, http.MethodDelete, specSourcePath(rlsHush, hushRepo), nil, http.StatusNoContent)
		server.asOK(t, rlsMember, http.MethodPut, specSourcePath(rlsOpen, openRepo), map[string]any{"branch": "release"}, http.StatusOK)
	})
	t.Run("a_hidden_projects_controller_reads_as_missing_and_its_row_is_hidden", func(t *testing.T) {
		// HUSH and OPEN each hold a controller, written straight to the table as their daemons'
		// PUTs leave it. Bob, who does not see HUSH, reads OPEN's controller and reads HUSH's as
		// the 404 a project nobody holds answers; alice, who sees HUSH, reads it. Under dispatch_app,
		// project_controllers' own policy hides HUSH's row from bob even without the handler's
		// check of the viewer, and refuses his insert of one for VEIL.
		ctx := context.Background()
		if _, err := w.database.Pool.Exec(ctx, `
			insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
			select key, $3 || key, now(), 1, $3 || key from projects where key in ($1, $2)`,
			rlsHush, rlsOpen, legionDaemonSessionPrefix); err != nil {
			t.Fatalf("write the controllers of HUSH and OPEN: %v", err)
		}
		read := func(login, project string) projectControllerRecord {
			t.Helper()
			return decodeBody[projectControllerRecord](t, w.asOK(t, login, http.MethodGet, "/api/v2/projects/"+project+"/controller", nil, http.StatusOK))
		}
		if got := read(rlsMember, rlsOpen); got.Session == nil || *got.Session != legionDaemonSessionPrefix+rlsOpen {
			t.Errorf("bob's read of OPEN's controller answered session %v, want %s", got.Session, legionDaemonSessionPrefix+rlsOpen)
		}
		if got := read(rlsOwner, rlsHush); got.Session == nil || *got.Session != legionDaemonSessionPrefix+rlsHush {
			t.Errorf("alice's read of HUSH's controller answered session %v, want %s", got.Session, legionDaemonSessionPrefix+rlsHush)
		}
		answeredAsMissing(t, "bob's read of a hidden project's controller",
			w.as(t, rlsMember, http.MethodGet, "/api/v2/projects/"+rlsHush+"/controller", nil),
			w.as(t, rlsMember, http.MethodGet, "/api/v2/projects/"+rlsMissingProject+"/controller", nil), rlsHush, rlsMissingProject)
		for _, row := range []struct {
			login string
			want  int
		}{{rlsMember, 0}, {rlsOwner, 1}} {
			var count int
			if err := w.deps.Store.Pool.QueryRow(store.WithViewer(ctx, personViewer(t, w.database, row.login)),
				`select count(*) from project_controllers where project_key = $1`, rlsHush).Scan(&count); err != nil {
				t.Fatalf("%s's direct count of HUSH's project_controllers: %v", row.login, err)
			}
			if count != row.want {
				t.Errorf("%s reads %d rows of HUSH in project_controllers under dispatch_app, want %d", row.login, count, row.want)
			}
		}
		_, err := w.deps.Store.Pool.Exec(store.WithViewer(ctx, personViewer(t, w.database, rlsMember)),
			`insert into project_controllers (project_key, session) values ($1, 'ses_intruder')`, rlsVeil)
		const controllersRefusal = `new row violates row-level security policy for table "project_controllers"`
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" || pgErr.Message != controllersRefusal {
			t.Errorf("bob's direct insert of VEIL's controller under dispatch_app answered %v, want 42501 %q", err, controllersRefusal)
		}
	})
	t.Run("a_hidden_projects_legion_facts_and_filings_read_as_missing_and_their_rows_are_hidden", func(t *testing.T) {
		// HUSH and OPEN each have a Legion daemon, an open issue_facts row and an issue_filings
		// row, written on the system pool as legionfacts.Run writes them. Bob, who sees OPEN and
		// not HUSH, reads OPEN's board with OPEN-1's facts and reads HUSH's board as the 404 a
		// missing project answers; alice reads HUSH's board with HUSH-1's facts. Under
		// dispatch_app, issue_facts' and issue_filings' own policies hide HUSH's rows from bob and
		// refuse his inserts for VEIL, while a write to OPEN under dispatch_app fires the outbox
		// triggers into delivery_changes_pending (class N) without error.
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Microsecond)
		for _, project := range []string{rlsHush, rlsOpen} {
			w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+project+"/legion/daemon",
				map[string]any{"state_url": "http://legion-" + strings.ToLower(project) + ".internal:13370"}, http.StatusOK)
		}
		if _, err := w.database.Pool.Exec(ctx, `
			insert into issue_facts (project_key, issue_key, opened_at, root_key, tree_depth, updated_at) values
				($1, $2, $5, $2, 0, $5),
				($3, $4, $5, $4, 0, $5)`,
			rlsHush, hush.issue, rlsOpen, open.issue, now); err != nil {
			t.Fatalf("seed issue_facts for HUSH and OPEN: %v", err)
		}
		if _, err := w.database.Pool.Exec(ctx, `
			insert into issue_filings (project_key, issue_key, filed_at, filer_role, class) values
				($1, $2, $5, 'architect', 'in_tree_at_design'),
				($3, $4, $5, 'architect', 'in_tree_at_design')`,
			rlsHush, hush.issue, rlsOpen, open.issue, now); err != nil {
			t.Fatalf("seed issue_filings for HUSH and OPEN: %v", err)
		}
		readBoard := func(login, project string) legionBoardResponse {
			t.Helper()
			return decodeBody[legionBoardResponse](t, w.asOK(t, login, http.MethodGet, "/api/v2/projects/"+project+"/legion/board", nil, http.StatusOK))
		}
		if got := readBoard(rlsMember, rlsOpen); got.Issues[open.issue].RootKey != open.issue {
			t.Errorf("bob's read of OPEN's board answered issues[%s]=%+v, want root %s", open.issue, got.Issues[open.issue], open.issue)
		}
		if got := readBoard(rlsOwner, rlsHush); got.Issues[hush.issue].RootKey != hush.issue {
			t.Errorf("alice's read of HUSH's board answered issues[%s]=%+v, want root %s", hush.issue, got.Issues[hush.issue], hush.issue)
		}
		answeredAsMissing(t, "bob's read of a hidden project's Legion board",
			w.as(t, rlsMember, http.MethodGet, "/api/v2/projects/"+rlsHush+"/legion/board", nil),
			w.as(t, rlsMember, http.MethodGet, "/api/v2/projects/"+rlsMissingProject+"/legion/board", nil), rlsHush, rlsMissingProject)
		asBob := store.WithViewer(ctx, personViewer(t, w.database, rlsMember))
		asAlice := store.WithViewer(ctx, personViewer(t, w.database, rlsOwner))
		if rows, _, err := legionfacts.ReadOpen(asBob, w.deps.Store.Pool, rlsHush, now); err != nil {
			t.Fatalf("bob's legionfacts.ReadOpen of HUSH under dispatch_app: %v", err)
		} else if len(rows) != 0 {
			t.Errorf("bob reads %d open issue_facts rows of HUSH through legionfacts.ReadOpen under dispatch_app, want 0", len(rows))
		}
		if rows, _, err := legionfacts.ReadOpen(asAlice, w.deps.Store.Pool, rlsHush, now); err != nil {
			t.Fatalf("alice's legionfacts.ReadOpen of HUSH under dispatch_app: %v", err)
		} else if len(rows) != 1 {
			t.Errorf("alice reads %d open issue_facts rows of HUSH through legionfacts.ReadOpen under dispatch_app, want 1", len(rows))
		}
		for _, table := range []string{"issue_facts", "issue_filings"} {
			for _, row := range []struct {
				who    string
				viewer context.Context
				want   int
			}{{"bob", asBob, 0}, {"alice", asAlice, 1}} {
				var count int
				if err := w.deps.Store.Pool.QueryRow(row.viewer,
					`select count(*) from `+table+` where project_key = $1`, rlsHush).Scan(&count); err != nil {
					t.Fatalf("%s's direct count of HUSH's %s: %v", row.who, table, err)
				}
				if count != row.want {
					t.Errorf("%s reads %d rows of HUSH in %s under dispatch_app, want %d", row.who, count, table, row.want)
				}
			}
		}
		for _, refusal := range []struct {
			table, sql string
			args       []any
		}{
			{"issue_facts", `insert into issue_facts (project_key, issue_key, opened_at, root_key, tree_depth, updated_at) values ($1, $2, $3, $2, 0, $3)`,
				[]any{rlsVeil, rlsVeil + "-999", now}},
			{"issue_filings", `insert into issue_filings (project_key, issue_key, filed_at, filer_role, class) values ($1, $2, $3, 'architect', 'out_of_tree')`,
				[]any{rlsVeil, rlsVeil + "-999", now}},
		} {
			_, err := w.deps.Store.Pool.Exec(asBob, refusal.sql, refusal.args...)
			wantMsg := fmt.Sprintf(`new row violates row-level security policy for table %q`, refusal.table)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "42501" || pgErr.Message != wantMsg {
				t.Errorf("bob's direct insert into %s for VEIL under dispatch_app answered %v, want 42501 %q", refusal.table, err, wantMsg)
			}
		}
		// Writing a visible project's issue_facts and issue_filings under dispatch_app fires the
		// row triggers (issue_facts_changed, issue_filings_changed -> delivery_change_log_pending)
		// into delivery_changes_pending (class N).
		tx, err := w.deps.Store.Pool.Begin(asBob)
		if err != nil {
			t.Fatalf("begin bob's trigger check transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(asBob, `
			insert into issue_facts (project_key, issue_key, opened_at, root_key, tree_depth, updated_at)
			values ($1, $2, $3, $2, 0, $3)`, rlsOpen, rlsOpen+"-999", now); err != nil {
			t.Fatalf("bob's insert into OPEN's issue_facts under dispatch_app: %v", err)
		}
		if _, err := tx.Exec(asBob, `
			insert into issue_filings (project_key, issue_key, filed_at, filer_role, class)
			values ($1, $2, $3, 'architect', 'out_of_tree')`, rlsOpen, rlsOpen+"-999", now); err != nil {
			t.Fatalf("bob's insert into OPEN's issue_filings under dispatch_app: %v", err)
		}
		var pending int
		if err := tx.QueryRow(asBob, `
			select count(*) from delivery_changes_pending where repo = $1 and ref = $2`, rlsOpen, rlsOpen+"-999").Scan(&pending); err != nil {
			t.Fatalf("count bob's pending changes under dispatch_app: %v", err)
		}
		if pending != 2 {
			t.Errorf("bob's writes to OPEN's issue_facts and issue_filings queued %d rows in delivery_changes_pending under dispatch_app, want 2", pending)
		}
	})
	t.Run("a_search_record_and_its_opened_hits_pass_only_their_maker_within_the_projects_it_sees", func(t *testing.T) {
		// Alice searches HUSH and OPEN and opens the first hit of each; bob searches OPEN. Bob's own
		// record of a search over HUSH, written as dispatch_app under his viewer, is stored, since a
		// record's check is its maker alone, and bob cannot write one in alice's name. Under
		// dispatch_app each viewer reads only the records it made over projects it sees, and their
		// opened hits: bob reads his record over OPEN and nothing of alice's, nor his own over
		// HUSH, and alice reads her two and nothing of bob's. Bob's opened hit on alice's search
		// over OPEN, a project he sees, answers as one on a record no search has.
		ctx := context.Background()
		aliceHush, hushHits := searchPage(t, w.handler, "/api/v1/search?q="+hush.word+"&project="+rlsHush, 1)
		aliceOpen, openHits := searchPage(t, w.handler, "/api/v1/search?q="+open.word+"&project="+rlsOpen, 1)
		bobTarget := "/api/v1/search?q=" + open.word + "&project=" + rlsOpen
		bobOpen := searchIDOf(t, "bob's search of OPEN", serveSearch(w.handler, searchAs(bobTarget, rlsMember, "")))
		w.served.detached.Wait()
		for search, hit := range map[string]displaymodel.SearchResult{aliceHush: hushHits[0], aliceOpen: openHits[0]} {
			if opened := openHit(t, w.handler, "/api/v1", search, rlsOwner, uuid.NewString(), openedHitOf(hit, 1)); opened.Code != http.StatusCreated {
				t.Fatalf("alice's own first hit of search %s answered %d %s, want 201", search, opened.Code, opened.Body.String())
			}
		}
		asBob := store.WithViewer(ctx, personViewer(t, w.database, rlsMember))
		asAlice := store.WithViewer(ctx, personViewer(t, w.database, rlsOwner))
		const insertRecord = `
			insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters,
				keywords_only, page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
			values ($1::uuid, now(), '/api/v1/search', 'user', $2, '', $3, false, $4::jsonb,
				false, 20, 0, false, '', '{}', '{}', '[]', 0, 'ok', 'rls')`
		bobHush := uuid.NewString()
		if _, err := w.deps.Store.Pool.Exec(asBob, insertRecord, bobHush, rlsMember, hush.word, `{"projects":["`+rlsHush+`"],"project_count":1}`); err != nil {
			t.Fatalf("bob's record of his own search over HUSH under dispatch_app: %v", err)
		}
		_, err := w.deps.Store.Pool.Exec(asBob, insertRecord, uuid.NewString(), rlsOwner, open.word, `{"projects":["`+rlsOpen+`"],"project_count":1}`)
		const recordsRefusal = `new row violates row-level security policy for table "search_records"`
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" || pgErr.Message != recordsRefusal {
			t.Errorf("bob's record in alice's name under dispatch_app answered %v, want 42501 %q", err, recordsRefusal)
		}
		every := []string{aliceHush, aliceOpen, bobOpen, bobHush}
		readIDs := func(viewer context.Context, statement string) []string {
			t.Helper()
			rows, err := w.deps.Store.Pool.Query(viewer, statement, every)
			if err != nil {
				t.Fatalf("read %q under dispatch_app: %v", statement, err)
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("collect %q under dispatch_app: %v", statement, err)
			}
			slices.Sort(ids)
			return ids
		}
		sorted := func(ids ...string) []string {
			ids = slices.Clone(ids)
			slices.Sort(ids)
			return ids
		}
		const records = `select id::text from search_records where id = any($1::uuid[])`
		const openedHits = `select search_id::text from search_opened_hits where search_id = any($1::uuid[])`
		for _, row := range []struct {
			who             string
			viewer          context.Context
			records, opened []string
		}{
			{"bob", asBob, sorted(bobOpen), nil},
			{"alice", asAlice, sorted(aliceHush, aliceOpen), sorted(aliceHush, aliceOpen)},
		} {
			if got := readIDs(row.viewer, records); !slices.Equal(got, row.records) {
				t.Errorf("%s reads the search records %v under dispatch_app, want %v (alice's over HUSH %s and OPEN %s, bob's over OPEN %s and HUSH %s)",
					row.who, got, row.records, aliceHush, aliceOpen, bobOpen, bobHush)
			}
			if got := readIDs(row.viewer, openedHits); !slices.Equal(got, row.opened) {
				t.Errorf("%s reads opened hits of the search records %v under dispatch_app, want %v", row.who, got, row.opened)
			}
		}
		_, err = w.deps.Store.Pool.Exec(asBob, `insert into search_opened_hits (search_id, rank, kind, item_id) values ($1::uuid, 1, $2, $3)`,
			aliceOpen, openHits[0].Kind, openHits[0].ID)
		const hitsRefusal = `new row violates row-level security policy for table "search_opened_hits"`
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" || pgErr.Message != hitsRefusal {
			t.Errorf("bob's direct opened hit on alice's search under dispatch_app answered %v, want 42501 %q", err, hitsRefusal)
		}
		missing := uuid.NewString()
		answeredAsMissing(t, "bob's opened hit on alice's search over OPEN",
			openHit(t, w.handler, "/api/v1", aliceOpen, rlsMember, uuid.NewString(), openedHitOf(openHits[0], 1)),
			openHit(t, w.handler, "/api/v1", missing, rlsMember, uuid.NewString(), openedHitOf(openHits[0], 1)), aliceOpen, missing)
	})
	t.Run("a_limited_members_search_with_no_project_filter_keeps_her_opened_hit_and_no_other_viewer_reads_it", func(t *testing.T) {
		// Lena, a limited member, searches with no project filter, the command bar's usual search, so
		// her record names no project, and opens its first hit: 201, as on main. A record that names no
		// project passes its own maker by a strict match (dispatch_search_record_maker_is_viewer), so
		// storeSearchOpenedHit reads it under her viewer. Bob, an open full member, and liam, another
		// limited member, read no row of the record or of its hit under dispatch_app, and the store
		// holds the record, so their count of none is no record missing.
		ctx := context.Background()
		response := serveSearch(w.handler, searchAs("/api/v1/search?q="+hush.word, rlsGrouped, ""))
		search := searchIDOf(t, "lena's search with no project filter", response)
		hits := decodeBody[displaymodel.SearchResponse](t, response).Results
		if len(hits) == 0 {
			t.Fatalf("lena's search of %q with no project filter answered no hit, so the row proves nothing", hush.word)
		}
		w.served.detached.Wait()
		if opened := openHit(t, w.handler, "/api/v1", search, rlsGrouped, uuid.NewString(), openedHitOf(hits[0], 1)); opened.Code != http.StatusCreated {
			t.Errorf("lena's own first hit of her search with no project filter answered %d %s, want 201", opened.Code, opened.Body.String())
		}
		const counts = `select (select count(*) from search_records where id = $1::uuid and not filters ? 'projects' and not filters ? 'number_project'),
			(select count(*) from search_opened_hits where search_id = $1::uuid)`
		var stored, storedHits int
		if err := w.database.Pool.QueryRow(ctx, counts, search).Scan(&stored, &storedHits); err != nil {
			t.Fatalf("read lena's record as the owner: %v", err)
		}
		if stored != 1 {
			t.Fatalf("the store holds %d records of lena's search %s that name no project, want 1", stored, search)
		}
		for _, other := range []string{rlsMember, rlsListed} {
			var records, opened int
			if err := w.deps.Store.Pool.QueryRow(store.WithViewer(ctx, personViewer(t, w.database, other)), counts, search).Scan(&records, &opened); err != nil {
				t.Fatalf("read lena's record as %s under dispatch_app: %v", other, err)
			}
			if records != 0 || opened != 0 {
				t.Errorf("%s reads %d rows of lena's search record %s and %d of its %d opened hits under dispatch_app, want none", other, records, search, opened, storedHits)
			}
		}
	})
	t.Run("a_private_project_its_owner_creates_passes_her_browser_and_no_agent_credential_whose_list_does_not_name_it", func(t *testing.T) {
		// projects' policy admits the row a request writes for its own person as the visible
		// projects' formula admits a project (access.VisibleProjectsSQL): its owner is the viewer's
		// person, and it is public or the credential is the person's browser. The viewer's list is
		// read before the row exists, so only this arm can pass it. Alice's browser inserts a
		// private project of her own under dispatch_app, and it is stored; her personal token,
		// whose list cannot name a project that does not exist yet, is refused the same insert.
		// Each insert is rolled back.
		ctx := context.Background()
		browser := personViewer(t, w.database, rlsOwner)
		browser.Credential = &model.CallerCredential{Kind: "user", ID: rlsOwner}
		agent := aliceTokenViewer()
		const insert = `insert into projects (key, name, default_assignee, visibility) values ($1, $2, $3, 'private') returning key`
		create := func(viewer model.Viewer, key string) error {
			tx, err := w.deps.Store.Pool.Begin(store.WithViewer(ctx, viewer))
			if err != nil {
				t.Fatalf("begin under dispatch_app: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var stored string
			return tx.QueryRow(ctx, insert, key, "Alice's own private project", rlsOwner).Scan(&stored)
		}
		if err := create(browser, "OWNB"); err != nil {
			t.Errorf("alice's browser insert of a private project of her own under dispatch_app answered %v, want it stored", err)
		}
		const refusal = `new row violates row-level security policy for table "projects"`
		var pgErr *pgconn.PgError
		if err := create(agent, "OWNA"); !errors.As(err, &pgErr) || pgErr.Code != "42501" || pgErr.Message != refusal {
			t.Errorf("alice's personal token's insert of a private project its list does not name answered %v, want 42501 %q", err, refusal)
		}
	})
	t.Run("an_agent_token_whose_list_names_no_project_reads_no_private_project_its_person_owns", func(t *testing.T) {
		// Alice owns HUSH and VEIL, both private. Her personal token lists no project, so it reads
		// the public projects alone: an owner's own project passes a credential only as the formula
		// passes it, public or through her browser. The route lists what the token's viewer sees,
		// and under dispatch_app the token's viewer reads no row of either project.
		w.requireSight(t, "alice's personal token that lists no project", w.personal(w.personalToken(t, rlsOwner)), rlsList, rlsOpen)
		var read int
		if err := w.deps.Store.Pool.QueryRow(store.WithViewer(context.Background(), aliceTokenViewer()),
			`select count(*) from projects where key = any($1)`, []string{rlsHush, rlsVeil}).Scan(&read); err != nil {
			t.Fatalf("read HUSH and VEIL as alice's token under dispatch_app: %v", err)
		}
		if read != 0 {
			t.Errorf("alice's personal token that lists no project reads %d rows of HUSH and VEIL, her own private projects, under dispatch_app, want none", read)
		}
	})
	t.Run("a_document_cited_only_from_a_hidden_project_can_be_deleted_without_changing_the_citation", func(t *testing.T) {
		cited := emptyDocument(t, w.handler, open.issue, "Cited from a hidden project")
		uncited := emptyDocument(t, w.handler, open.issue, "Cited from nowhere")
		comment := createThreadComment(t, w.handler, hush.issue, map[string]any{
			"body": "The " + hush.word + " " + rlsCommonWord + " cites dispatch://" + open.issue + "/artifact/" + cited.Slug + ".",
		}, rlsOwner)
		removed := bob(t, http.MethodDelete, "/api/v1/artifacts/"+cited.ID, nil)
		if removed.Code != http.StatusNoContent || removed.Body.Len() != 0 {
			t.Errorf("bob's deletion of a document HUSH's remark cites: status=%d body=%s, want empty 204", removed.Code, removed.Body.String())
		}
		requireNothingHidden(t, "the delete's answer", removed.Body.String(), append(slices.Clone(hidden), rlsHush+"-"))
		if removed := bob(t, http.MethodDelete, "/api/v1/artifacts/"+uncited.ID, nil); removed.Code != http.StatusNoContent {
			t.Errorf("bob's removal of a document nothing cites: status=%d body=%s, want 204", removed.Code, removed.Body.String())
		}
		var still bool
		if err := w.database.Pool.QueryRow(context.Background(), `select exists (select 1 from artifacts where id = $1::uuid)`, cited.ID).Scan(&still); err != nil {
			t.Fatalf("read the cited document: %v", err)
		}
		if !still {
			t.Errorf("the cited document %s is gone", cited.ID)
		}
		var body string
		if err := w.database.Pool.QueryRow(context.Background(), `select body from comments where id = $1::uuid`, comment.ID).Scan(&body); err != nil {
			t.Fatalf("read the hidden citation after the delete: %v", err)
		}
		if body != comment.Body {
			t.Errorf("the hidden citation changed after the delete: got %q, want %q", body, comment.Body)
		}
	})
	t.Run("a_missing_grant_is_a_500_not_a_404", func(t *testing.T) {
		// A database of its own, since the grant this row takes away would break every row after
		// it: dispatch_app may not insert a comment there, which is a 42501 that is no row
		// security's, so the write answers 500 INTERNAL and not the 404 of a row that is not there.
		database := storetest.Open(t)
		seedPeople(t, database, rlsOwner)
		server := newRLSServer(t, database, rlsServerConfig{})
		server.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": "GRANT", "name": "Grant"}, http.StatusCreated)
		issue := createdIssue(t, "file the grant's issue", server.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{"project": "GRANT", "title": "A remark nobody may make", "force": true}))
		if _, err := database.Pool.Exec(context.Background(), `revoke insert on comments from dispatch_app`); err != nil {
			t.Fatalf("take dispatch_app's insert on comments away: %v", err)
		}
		response := server.as(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "A remark."})
		if code, _ := refusalOf(t, response); response.Code != http.StatusInternalServerError || code != apicode.InternalError.V1Name() {
			t.Errorf("a comment dispatch_app may not insert: status=%d body=%s, want 500 %s", response.Code, response.Body.String(), apicode.InternalError.V1Name())
		}
	})

	// The owner-run rules of the policies that no route reaches on its own (dispatch_node_visible,
	// dispatch_tuple_end_visible, dispatch_broadcast_visible, dispatch_workflow_node_visible and
	// dispatch_message_visible), each read through the request store under a viewer while HUSH and
	// VEIL are private. alice sees every project; bob, an open full member, sees OPEN and LIST.
	ctx := context.Background()
	aliceSees := model.Viewer{Person: rlsOwner, Open: true, Sees: []string{rlsHush, rlsList, rlsOpen, rlsVeil}, AnyPrivate: true}
	bobSees := model.Viewer{Person: rlsMember, Open: true, Sees: []string{rlsList, rlsOpen}, AnyPrivate: true}
	countAs := func(t *testing.T, viewer model.Viewer, sql string, args ...any) int {
		t.Helper()
		var count int
		if err := w.deps.Store.Pool.QueryRow(store.WithViewer(ctx, viewer), sql, args...).Scan(&count); err != nil {
			t.Fatalf("count under %s's viewer: %v", viewer.Person, err)
		}
		return count
	}
	seed := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := w.database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed (%s): %v", strings.Join(strings.Fields(sql), " "), err)
		}
	}
	seedSessions := func(t *testing.T) {
		t.Helper()
		seed(t, `insert into session_projects (session_id, project_key, first_at) values ($1, $2, now()), ($3, $4, now()) on conflict do nothing`,
			open.session, rlsOpen, hush.session, rlsHush)
	}

	t.Run("person_session_and_role_nodes_stay_visible_to_the_viewers_their_clauses_admit_while_a_project_is_private", func(t *testing.T) {
		seedSessions(t)
		seed(t, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key) values
			('issue', $1, 'issue', 'project', 'live', now(), '{}', 0, $2),
			('person', 'rls-dora', 'person', 'project', 'live', now(), '{}', 0, null),
			('session', $3, 'session', 'project', 'live', now(), '{}', 0, null),
			('session', $4, 'session', 'project', 'live', now(), '{}', 0, null),
			('role', 'rls-role-open', 'role', 'project', 'live', now(), '{}', 0, null),
			('role', 'rls-role-hush', 'role', 'project', 'live', now(), '{}', 0, null)
			on conflict do nothing`, open.issue, rlsOpen, open.session, hush.session)
		seed(t, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
			('role', 'rls-role-open', 'held_by', 'session', $2, now(), '{}', 0),
			('role', 'rls-role-hush', 'held_by', 'session', $3, now(), '{}', 0),
			('issue', $1, 'authored_by', 'person', 'rls-dora', now(), '{}', 0),
			('issue', $1, 'delivered_to', 'session', $3, now(), '{}', 0)`, open.issue, open.session, hush.session)
		seenNodes := `select count(*) from graph_nodes where (kind, id) in (('person', 'rls-dora'), ('session', $1), ('role', 'rls-role-open'))`
		hiddenNodes := `select count(*) from graph_nodes where (kind, id) in (('session', $1), ('role', 'rls-role-hush'))`
		seenTuples := `select count(*) from graph_tuples where from_id = 'rls-role-open' or (from_id = $1 and to_id = 'rls-dora')`
		hiddenTuples := `select count(*) from graph_tuples where from_id = 'rls-role-hush' or (from_id = $1 and kind = 'delivered_to' and to_id = $2)`
		for _, read := range []struct {
			viewer                                   model.Viewer
			nodes, hiddenNodes, tuples, hiddenTuples int
		}{{bobSees, 3, 0, 2, 0}, {aliceSees, 3, 2, 2, 2}} {
			got := []int{
				countAs(t, read.viewer, seenNodes, open.session), countAs(t, read.viewer, hiddenNodes, hush.session),
				countAs(t, read.viewer, seenTuples, open.issue), countAs(t, read.viewer, hiddenTuples, open.issue, hush.session),
			}
			if want := []int{read.nodes, read.hiddenNodes, read.tuples, read.hiddenTuples}; !slices.Equal(got, want) {
				t.Errorf("%s reads [the person, OPEN's session and its role; HUSH's session and the role only it holds; the tuples ending at the first; at the second] %v times, want %v",
					read.viewer.Person, got, want)
			}
		}
	})

	t.Run("with_no_private_project_the_node_rule_function_is_called_for_no_row", func(t *testing.T) {
		// The node rules are replaced, in a transaction rolled back at the end, by functions that
		// refuse every call, and the graph is read as dispatch_app with viewer_private false: the
		// fast path answers every row before either is called. The same read with viewer_private
		// true calls them, which shows the replacement is the function the policies call.
		tx, err := w.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `
			create or replace function public.dispatch_node_visible(node_kind text, node_id text, node_project text, node_parties text[]) returns boolean
			language plpgsql as $$ begin raise exception 'dispatch_node_visible was called'; end $$;
			create or replace function public.dispatch_tuple_end_visible(end_kind text, end_id text) returns boolean
			language plpgsql as $$ begin raise exception 'dispatch_tuple_end_visible was called'; end $$`); err != nil {
			t.Fatalf("replace the node rules with refusing functions: %v", err)
		}
		read := func(private string) (nodes, tuples int, err error) {
			nested, err := tx.Begin(ctx)
			if err != nil {
				return 0, 0, err
			}
			defer func() { _ = nested.Rollback(ctx) }()
			// The viewer settings sent by hand, in the transaction that replaced the node rules as
			// the owner, which a request store's transaction cannot be: every setting of a viewer
			// with no credential, viewer_private the read's own.
			if _, err := nested.Exec(ctx, `select set_config('role', 'dispatch_app', true), set_config('dispatch.viewer_sees', '', true),
				set_config('dispatch.viewer_person', $1, true), set_config('dispatch.viewer_open', 'true', true),
				set_config('dispatch.viewer_session', '', true), set_config('dispatch.viewer_private', $2, true),
				set_config('dispatch.viewer_credential', '', true)`, rlsMember, private); err != nil {
				return 0, 0, err
			}
			err = nested.QueryRow(ctx, `select (select count(*) from graph_nodes), (select count(*) from graph_tuples)`).Scan(&nodes, &tuples)
			return nodes, tuples, err
		}
		nodes, tuples, err := read("false")
		if err != nil {
			t.Fatalf("with no private project the graph read as dispatch_app called a node rule: %v", err)
		}
		if nodes == 0 || tuples == 0 {
			t.Fatalf("the graph read as dispatch_app holds %d nodes and %d tuples, so the read proves nothing", nodes, tuples)
		}
		if _, _, err := read("true"); err == nil || !strings.Contains(err.Error(), "was called") {
			t.Errorf("with a private project the graph read answered %v, want the refusing node rule's error: the replacement is not what the policies call", err)
		}
	})

	t.Run("a_viewer_whose_broadcast_clause_refuses_reads_no_broadcast", func(t *testing.T) {
		seedSessions(t)
		seed(t, `insert into broadcasts (id, author, body, delivery, created_at) values
			('00000000-0000-4000-8000-00000000b001', '{"kind":"user","id":"alice"}', 'to both', 'btw', now()),
			('00000000-0000-4000-8000-00000000b002', '{"kind":"user","id":"alice"}', 'to OPEN', 'btw', now())`)
		seed(t, `insert into messages (id, author, body, target, broadcast_id, broadcast_position, created_at) values
			('00000000-0000-4000-8000-00000000b011', '{"kind":"user","id":"alice"}', 'to both', 'session:' || $1, '00000000-0000-4000-8000-00000000b001', 0, now()),
			('00000000-0000-4000-8000-00000000b012', '{"kind":"user","id":"alice"}', 'to both', 'session:' || $2, '00000000-0000-4000-8000-00000000b001', 1, now()),
			('00000000-0000-4000-8000-00000000b021', '{"kind":"user","id":"alice"}', 'to OPEN', 'session:' || $1, '00000000-0000-4000-8000-00000000b002', 0, now())`,
			open.session, hush.session)
		const both = `select count(*) from broadcasts where id = '00000000-0000-4000-8000-00000000b001'`
		const toOpen = `select count(*) from broadcasts where id = '00000000-0000-4000-8000-00000000b002'`
		if refused, read := countAs(t, bobSees, both), countAs(t, bobSees, toOpen); refused != 0 || read != 1 {
			t.Errorf("bob, who does not see HUSH's session a copy went to, reads that broadcast %d times (want 0) and the one to OPEN's alone %d (want 1)", refused, read)
		}
		if read := countAs(t, aliceSees, both); read != 1 {
			t.Errorf("alice, who sent it and sees every session it went to, reads the broadcast %d times, want 1", read)
		}
	})

	t.Run("a_pull_request_of_no_issue_reads_as_its_repository_however_github_spells_it", func(t *testing.T) {
		// HUSH's default repository is stored lower case, acme/widgets; GitHub spells it
		// Acme/Widgets in the rows its deliveries write. A pull request of no issue is read by the
		// repository rule, which compares the two without case, as GitHub does: bob, an open
		// member HUSH does not list, reads neither row, and lena, a limited member it lists, both.
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsHush+"/default-repository", map[string]any{"repo": "acme/widgets"}, http.StatusOK)
		seed(t, `insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at)
			values ('Acme/Widgets', 79, 'A pull request of no issue', 'https://github.com/Acme/Widgets/pull/79', 'octocat', now(), now())`)
		seed(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
			values ('Acme/Widgets', 79, 'c0ffee79c0ffee79c0ffee79c0ffee79c0ffee79', 'feature/capitals', 'main', 'open', null)`)
		const pulls = `select (select count(*) from delivery_pull_requests where repo = 'Acme/Widgets' and number = 79)
			+ (select count(*) from pull_request_heads where repo = 'Acme/Widgets' and number = 79)`
		if read := countAs(t, bobSees, pulls); read != 0 {
			t.Errorf("bob, whom HUSH does not list, reads %d of the pull request rows of Acme/Widgets, HUSH's acme/widgets, want none", read)
		}
		if read := countAs(t, personViewer(t, w.database, rlsGrouped), pulls); read != 2 {
			t.Errorf("lena, a limited member HUSH lists, reads %d of the pull request rows of Acme/Widgets, HUSH's acme/widgets, want both", read)
		}
	})

	t.Run("a_merge_window_row_of_hushs_repository_is_read_only_by_a_viewer_who_sees_hush", func(t *testing.T) {
		// HUSH's default repository is acme/widgets (class R-repo): alice (and lena, a limited
		// member HUSH lists) reads HUSH's merge-window rows, and bob, an unlisted open viewer while
		// HUSH is private, reads none.
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsHush+"/default-repository", map[string]any{"repo": "acme/widgets"}, http.StatusOK)
		seed(t, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ('acme/widgets', 'main', 'base-81', '{}', now())`)
		seed(t, `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha)
			values ('acme/widgets', 'group-81', 'gh-readonly-queue/main/pr-81', 'base-81')`)
		seed(t, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
			values ('acme/widgets', 81, 'alice', 8101, 'APPROVED', 'head-81', now(), true)`)
		seed(t, `insert into pull_request_window_facts (repo, number, head_sha)
			values ('acme/widgets', 81, 'head-81')`)
		seed(t, `insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks)
			values ('acme/widgets', 81, 'head-81', '{}'::jsonb, '{}')`)
		const windowRows = `select (select count(*) from merge_window_repositories where repo = 'acme/widgets')
			+ (select count(*) from merge_window_merge_groups where repo = 'acme/widgets' and head_sha = 'group-81')
			+ (select count(*) from pull_request_reviews where repo = 'acme/widgets' and number = 81)
			+ (select count(*) from pull_request_window_facts where repo = 'acme/widgets' and number = 81)
			+ (select count(*) from pull_request_window_checks where repo = 'acme/widgets' and number = 81)`
		if read := countAs(t, bobSees, windowRows); read != 0 {
			t.Errorf("bob, an unlisted open viewer while HUSH is private, reads %d of HUSH's merge-window rows, want none", read)
		}
		if read := countAs(t, aliceSees, windowRows); read != 5 {
			t.Errorf("alice, who sees HUSH, reads %d of HUSH's merge-window rows, want all 5", read)
		}
		if read := countAs(t, personViewer(t, w.database, rlsGrouped), windowRows); read != 5 {
			t.Errorf("lena, a limited member HUSH lists, reads %d of HUSH's merge-window rows, want all 5", read)
		}
	})

	t.Run("priority_members_passes_no_request_while_hush_is_private_and_passes_every_row_when_every_project_is_public", func(t *testing.T) {
		// priority_members (class FP) passes every role but dispatch_app, and dispatch_app on the
		// fast path alone (an open viewer while no project is private): with HUSH private, neither
		// bob, alice nor lena reads a row of it; with every project public (AnyPrivate false), an
		// open viewer reads all of its rows. The rows name a priority no priority node holds, so no
		// read of the priorities counts them.
		seed(t, `insert into priority_members (priority_id, issue_key, own, inherited) values
			('prio-rls-fp', $1, true, false), ('prio-rls-fp', $2, false, true)`, hush.issue, open.issue)
		const members = `select count(*) from priority_members where priority_id = 'prio-rls-fp'`
		for _, viewer := range []struct {
			who    string
			viewer model.Viewer
		}{
			{"bob, an unlisted open viewer while HUSH is private", bobSees},
			{"alice, who sees every project while HUSH is private", aliceSees},
			{"lena, a limited member HUSH lists", personViewer(t, w.database, rlsGrouped)},
		} {
			if read := countAs(t, viewer.viewer, members); read != 0 {
				t.Errorf("%s, reads %d priority_members rows, want none", viewer.who, read)
			}
		}
		allPublic := model.Viewer{Person: rlsMember, Open: true, Sees: []string{rlsHush, rlsList, rlsOpen, rlsVeil}, AnyPrivate: false}
		if read := countAs(t, allPublic, members); read != 2 {
			t.Errorf("bob, an open viewer with every project public, reads %d priority_members rows, want all 2", read)
		}
	})

	t.Run("a_row_of_githubs_reads_of_a_pull_request_is_read_by_its_repository_or_the_issue_it_is_of", func(t *testing.T) {
		// The four tables of GitHub's reads of a pull request (class R-repo). HUSH's default
		// repository is acme/widgets, and no issue or project names acme/elsewhere, which every
		// open viewer reads. Pull request 83 of acme/widgets is of no issue and 86 has no head
		// row, so their rows go by the repository. 84 of acme/elsewhere is HUSH-1's and 85 of
		// acme/widgets is OPEN-1's: the texts and the owed read of each go by the issue its head
		// row names, and a queued move by each issue it names. alice sees every project; bob, an
		// unlisted open viewer while HUSH is private, sees OPEN; lena, a limited member HUSH
		// lists, sees HUSH alone.
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsHush+"/default-repository", map[string]any{"repo": "acme/widgets"}, http.StatusOK)
		seed(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key) values
			('acme/widgets', 83, 'head-83', 'feature/83', 'main', 'open', null),
			('acme/elsewhere', 84, 'head-84', 'feature/84', 'main', 'open', $1),
			('acme/widgets', 85, 'head-85', 'feature/85', 'main', 'open', $2)`, hush.issue, open.issue)
		seed(t, `insert into pull_request_texts (repo, number, head_sha, head_ref, head_repo, base_ref, title, body)
			select repo, number, head_sha, head_ref, repo, base_ref, 'Pull request ' || number, 'Its body.' from pull_request_heads
			where (repo, number) in (('acme/widgets', 83), ('acme/elsewhere', 84), ('acme/widgets', 85))`)
		seed(t, `insert into pull_request_reads_owed (repo, number, reason) values
			('acme/widgets', 83, 'failure'), ('acme/elsewhere', 84, 'failure'), ('acme/widgets', 85, 'failure'), ('acme/widgets', 86, 'refusal')`)
		seed(t, `insert into pull_request_attribution_moves (repo, number, from_key, to_key, source) values
			('acme/widgets', 83, null, null, 'none'), ('acme/elsewhere', 84, $2, $1, 'branch'), ('acme/widgets', 85, null, $2, 'branch')`,
			hush.issue, open.issue)
		seed(t, `insert into commit_pull_reads (repo, sha, not_before) values
			('acme/widgets', 'head-83', now()), ('acme/elsewhere', 'head-84', now())`)
		pull := func(table, repo string, number int) string {
			return fmt.Sprintf(`select count(*) from %s where repo = '%s' and number = %d`, table, repo, number)
		}
		rows := []struct{ name, count string }{
			{"commit_pull_reads of acme/widgets", `select count(*) from commit_pull_reads where repo = 'acme/widgets' and sha = 'head-83'`},
			{"commit_pull_reads of acme/elsewhere", `select count(*) from commit_pull_reads where repo = 'acme/elsewhere' and sha = 'head-84'`},
			{"pull_request_texts 83", pull("pull_request_texts", "acme/widgets", 83)},
			{"pull_request_texts 84", pull("pull_request_texts", "acme/elsewhere", 84)},
			{"pull_request_texts 85", pull("pull_request_texts", "acme/widgets", 85)},
			{"pull_request_reads_owed 83", pull("pull_request_reads_owed", "acme/widgets", 83)},
			{"pull_request_reads_owed 84", pull("pull_request_reads_owed", "acme/elsewhere", 84)},
			{"pull_request_reads_owed 85", pull("pull_request_reads_owed", "acme/widgets", 85)},
			{"pull_request_reads_owed 86", pull("pull_request_reads_owed", "acme/widgets", 86)},
			{"pull_request_attribution_moves 83", pull("pull_request_attribution_moves", "acme/widgets", 83)},
			{"pull_request_attribution_moves 84", pull("pull_request_attribution_moves", "acme/elsewhere", 84)},
			{"pull_request_attribution_moves 85", pull("pull_request_attribution_moves", "acme/widgets", 85)},
		}
		readBy := func(viewer model.Viewer) []string {
			read := []string{}
			for _, row := range rows {
				if countAs(t, viewer, row.count) == 1 {
					read = append(read, row.name)
				}
			}
			return read
		}
		every := make([]string, len(rows))
		for i, row := range rows {
			every[i] = row.name
		}
		if read := readBy(aliceSees); !slices.Equal(read, every) {
			t.Errorf("alice, who sees every project, reads %v, want every row: %v", read, every)
		}
		// bob reads acme/elsewhere and not acme/widgets, and OPEN-1 and not HUSH-1: of HUSH's
		// repository he reads only the rows of 85, OPEN-1's pull request, and of acme/elsewhere
		// no row of 84, HUSH-1's.
		bobs := []string{"commit_pull_reads of acme/elsewhere", "pull_request_texts 85", "pull_request_reads_owed 85", "pull_request_attribution_moves 85"}
		if read := readBy(bobSees); !slices.Equal(read, bobs) {
			t.Errorf("bob, an unlisted open viewer while HUSH is private, reads %v, want %v", read, bobs)
		}
		// lena reads acme/widgets and HUSH-1, and neither acme/elsewhere nor OPEN-1: the move of
		// 84 names OPEN-1 too, so she does not read it.
		lenas := []string{"commit_pull_reads of acme/widgets", "pull_request_texts 83", "pull_request_texts 84",
			"pull_request_reads_owed 83", "pull_request_reads_owed 84", "pull_request_reads_owed 86", "pull_request_attribution_moves 83"}
		if read := readBy(personViewer(t, w.database, rlsGrouped)); !slices.Equal(read, lenas) {
			t.Errorf("lena, a limited member HUSH lists, reads %v, want %v", read, lenas)
		}
	})

	t.Run("a_head_write_the_viewer_reads_by_its_issue_owes_its_read_under_the_request_role", func(t *testing.T) {
		// The triggers of pull_request_heads owe a read, a row of pull_request_reads_owed, as
		// their invoker. Pull request 87 of acme/widgets, HUSH's repository, is OPEN-1's, and a
		// read of GitHub answered for it: bob reads its head row by its issue and not by its
		// repository, so the read his write owes passes pull_request_reads_owed's policy only by
		// the rule of that head row. The first trigger inserts the owed row and the second owes it
		// again, an update of that row.
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsHush+"/default-repository", map[string]any{"repo": "acme/widgets"}, http.StatusOK)
		seed(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, title, event_at, github_read_at)
			values ('acme/widgets', 87, 'head-87', 'feature/87', 'main', 'open', $1, 'As GitHub read it', now(), now())`, open.issue)
		const head = `select count(*) from pull_request_heads where repo = 'acme/widgets' and number = 87`
		if byRepository, byIssue := countAs(t, bobSees, `select dispatch_repo_visible('acme/widgets')::int`), countAs(t, bobSees, head); byRepository != 0 || byIssue != 1 {
			t.Fatalf("bob reads acme/widgets by the repository rule %d times (want 0) and the head of its pull request 87, %s's, %d times (want 1), so his write proves nothing",
				byRepository, open.issue, byIssue)
		}
		tag, err := w.deps.Store.Pool.Exec(store.WithViewer(ctx, bobSees), `update pull_request_heads set title = 'As a later write has it' where repo = 'acme/widgets' and number = 87`)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("bob's write of the head of acme/widgets#87, %s's pull request: %v, %d rows; want 1 row and no refusal of the read it owes", open.issue, err, tag.RowsAffected())
		}
		var owed int
		var unread bool
		if err := w.database.Pool.QueryRow(ctx, `select (select count(*) from pull_request_reads_owed where repo = 'acme/widgets' and number = 87 and reason = 'failure'),
			(select github_read_at is null from pull_request_heads where repo = 'acme/widgets' and number = 87)`).Scan(&owed, &unread); err != nil {
			t.Fatal(err)
		}
		if owed != 1 || !unread {
			t.Errorf("after bob's write the stored rows hold %d owed reads of acme/widgets#87 (want 1) and its head unread: %t (want true): the triggers did not run, so the write proves nothing", owed, unread)
		}
		if read := countAs(t, bobSees, `select count(*) from pull_request_reads_owed where repo = 'acme/widgets' and number = 87`); read != 1 {
			t.Errorf("bob reads the read his own write owes %d times, want 1", read)
		}
	})

	t.Run("an_owed_link_read_of_a_pull_request_is_read_by_its_repository_or_its_pull_request", func(t *testing.T) {
		// pull_request_link_reads (class R-repo) holds a read of a pull request the merge window is
		// owed, keyed by its repository's name in lower case and its number; it names no issue.
		// HUSH's default repository is acme/widgets, whose pull request 88 is HUSH-1's, and OPEN's
		// is acme/gadgets, whose pull request 89 has no head row, so its read goes by the repository.
		// bob, an unlisted open viewer while HUSH is private, sees neither acme/widgets nor HUSH-1,
		// so he reads the owed read of 89 alone; alice, who sees every project, reads both; lena, a
		// limited member HUSH lists, reads the one of 88 alone. OPEN's default repository is cleared
		// after the row, so the rows after it find OPEN with none.
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsHush+"/default-repository", map[string]any{"repo": "acme/widgets"}, http.StatusOK)
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsOpen+"/default-repository", map[string]any{"repo": "acme/gadgets"}, http.StatusOK)
		testcleanup.Add(t, func() {
			w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsOpen+"/default-repository", map[string]any{"repo": nil}, http.StatusOK)
		})
		seed(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
			values ('acme/widgets', 88, 'head-88', 'feature/88', 'main', 'open', $1)`, hush.issue)
		seed(t, `insert into pull_request_link_reads (repo, number, generation, due_at) values
			('acme/widgets', 88, nextval('pull_request_link_read_generations'), now()),
			('acme/gadgets', 89, nextval('pull_request_link_read_generations'), now())`)
		const owed = `select count(*) from pull_request_link_reads where repo = $1 and number = $2`
		readBy := func(viewer model.Viewer) []int {
			return []int{countAs(t, viewer, owed, "acme/widgets", 88), countAs(t, viewer, owed, "acme/gadgets", 89)}
		}
		for _, reader := range []struct {
			who    string
			viewer model.Viewer
			want   []int
		}{
			{"bob, an unlisted open viewer while HUSH is private,", bobSees, []int{0, 1}},
			{"alice, who sees every project,", aliceSees, []int{1, 1}},
			{"lena, a limited member HUSH lists,", personViewer(t, w.database, rlsGrouped), []int{1, 0}},
		} {
			if read := readBy(reader.viewer); !slices.Equal(read, reader.want) {
				t.Errorf("%s reads the owed link reads of [HUSH's acme/widgets#88, OPEN's acme/gadgets#89] %v times, want %v", reader.who, read, reader.want)
			}
		}
	})

	// The merge window's read that an issue write owes for each pull request whose link it changes
	// (delivery.Attributor.QueueLinkedReads) is a row of pull_request_link_reads that holds only the
	// repository and number of the caller's own link. The write inserts it as the owner, last in its
	// own transaction, so the table's policy, which passes a row by its repository or by its pull
	// request, refuses no link the caller makes, and the statement reads the head rows as with every
	// project public. windowed is a server of the same world whose merge window runs for
	// acme/outside, acme/widgets and acme/sprockets.
	windowed := newRLSServer(t, w.database, rlsServerConfig{mergeWindowRepos: []string{"acme/outside", "acme/widgets", "acme/sprockets"}})
	const owedLinkRead = `select count(*) from pull_request_link_reads where repo = $1 and number = $2`
	ownerCount := func(t *testing.T, sql string, args ...any) int {
		t.Helper()
		var count int
		if err := w.database.Pool.QueryRow(ctx, sql, args...).Scan(&count); err != nil {
			t.Fatalf("count as the owner: %v", err)
		}
		return count
	}
	pullLink := func(repo string, number int) []map[string]string {
		return []map[string]string{{"url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)}}
	}
	unlink := func(t *testing.T, issues ...string) {
		t.Helper()
		for _, issue := range issues {
			w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"external_links": []map[string]string{}}, http.StatusOK)
		}
	}
	t.Run("a_limited_members_link_to_a_pull_request_of_a_repository_outside_her_list_commits_with_the_merge_window_on", func(t *testing.T) {
		// lena, a limited member HUSH lists through crew, links pull request 7 of acme/outside on
		// HUSH-1. acme/outside is the repository of no project, so she sees it by no rule, and
		// Dispatch holds no head row of it: the owed read's row passes neither arm of the policy
		// for her.
		lena := personViewer(t, w.database, rlsGrouped)
		if seen := countAs(t, lena, `select dispatch_repo_visible('acme/outside')::int`); seen != 0 {
			t.Fatalf("lena sees acme/outside by the repository rule (%d), so her link proves nothing", seen)
		}
		testcleanup.Add(t, func() {
			unlink(t, hush.issue)
			seed(t, `delete from pull_request_link_reads where repo = 'acme/outside' and number = 7`)
		})
		linked := windowed.as(t, rlsGrouped, http.MethodPatch, "/api/v1/issues/"+hush.issue, map[string]any{"external_links": pullLink("acme/outside", 7)})
		if linked.Code != http.StatusOK {
			t.Errorf("lena's link of acme/outside#7 on %s with the merge window on: status=%d body=%s, want 200 as with every project public", hush.issue, linked.Code, cutBody(linked.Body.String()))
		}
		if stored := ownerCount(t, `select count(*) from issue_external_links where issue_key = $1 and url = 'https://github.com/acme/outside/pull/7'`, hush.issue); stored != 1 {
			t.Errorf("%s holds the link to acme/outside#7 %d times after lena's write, want 1", hush.issue, stored)
		}
		if owed := ownerCount(t, owedLinkRead, "acme/outside", 7); owed != 1 {
			t.Errorf("the merge window is owed %d reads of acme/outside#7 after lena's link, want 1", owed)
		}
		if read := countAs(t, lena, owedLinkRead, "acme/outside", 7); read != 0 {
			t.Errorf("lena reads the owed read of acme/outside#7 %d times, want 0: the policy still guards every read of the request role", read)
		}
	})
	t.Run("an_open_viewers_link_to_a_pull_request_of_a_private_projects_repository_commits_with_the_merge_window_on", func(t *testing.T) {
		// HUSH's default repository is acme/widgets, which HUSH-1 resolves to, so bob, an unlisted
		// open viewer while HUSH is private, sees it by no rule. He links its pull request 90, of
		// which Dispatch holds no head row, on OPEN-1: the owed read's row passes neither arm of the
		// policy for him. Then he links pull request 91 of acme/sprockets on LIST-1. No issue
		// resolves to acme/sprockets, so he sees it, and its head row is merged and credited to
		// HUSH-1, so he does not read that row. With every project public the write reads the head
		// merged and owes no read of it, and so does his, since the statement reads the head as the
		// owner.
		list := w.content[rlsList]
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsHush+"/default-repository", map[string]any{"repo": "acme/widgets"}, http.StatusOK)
		seed(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
			values ('acme/sprockets', 91, 'head-91', 'feature/91', 'main', 'merged', $1)`, hush.issue)
		testcleanup.Add(t, func() {
			unlink(t, open.issue, list.issue)
			seed(t, `delete from pull_request_link_reads where (repo, number) in (('acme/widgets', 90), ('acme/sprockets', 91))`)
			seed(t, `delete from pull_request_heads where repo = 'acme/sprockets' and number = 91`)
		})
		const mergedHead = `select count(*) from pull_request_heads where repo = 'acme/sprockets' and number = 91`
		widgets, sprockets, head := countAs(t, bobSees, `select dispatch_repo_visible('acme/widgets')::int`),
			countAs(t, bobSees, `select dispatch_repo_visible('acme/sprockets')::int`), countAs(t, bobSees, mergedHead)
		if widgets != 0 || sprockets != 1 || head != 0 {
			t.Fatalf("bob sees acme/widgets %d times (want 0) and acme/sprockets %d (want 1), and reads the merged head of acme/sprockets#91 %d times (want 0), so his links prove nothing",
				widgets, sprockets, head)
		}
		linked := windowed.as(t, rlsMember, http.MethodPatch, "/api/v1/issues/"+open.issue, map[string]any{"external_links": pullLink("acme/widgets", 90)})
		if linked.Code != http.StatusOK {
			t.Errorf("bob's link of acme/widgets#90 on %s with the merge window on: status=%d body=%s, want 200 as with every project public", open.issue, linked.Code, cutBody(linked.Body.String()))
		}
		if owed := ownerCount(t, owedLinkRead, "acme/widgets", 90); owed != 1 {
			t.Errorf("the merge window is owed %d reads of acme/widgets#90 after bob's link, want 1", owed)
		}
		if read := countAs(t, bobSees, owedLinkRead, "acme/widgets", 90); read != 0 {
			t.Errorf("bob reads the owed read of acme/widgets#90 %d times, want 0: the policy still guards every read of the request role", read)
		}
		linked = windowed.as(t, rlsMember, http.MethodPatch, "/api/v1/issues/"+list.issue, map[string]any{"external_links": pullLink("acme/sprockets", 91)})
		if linked.Code != http.StatusOK {
			t.Errorf("bob's link of acme/sprockets#91 on %s with the merge window on: status=%d body=%s, want 200", list.issue, linked.Code, cutBody(linked.Body.String()))
		}
		if owed := ownerCount(t, owedLinkRead, "acme/sprockets", 91); owed != 0 {
			t.Errorf("the merge window is owed %d reads of acme/sprockets#91, whose head is merged, after bob's link, want 0 as with every project public", owed)
		}
	})
	t.Run("a_head_write_the_viewer_reads_by_its_issue_unparks_its_owed_link_read", func(t *testing.T) {
		// A results read's head write runs under its caller's viewer (delivery.UpsertPullRequestHead,
		// through delivery.Attributor.ReadThroughCommitPulls) and makes the merge window's parked
		// read of that pull request due (unparkLinkedRead). The parked row is keyed acme/outside, in
		// lower case, and GitHub spells the head Acme/Outside: lena, a limited member HUSH lists,
		// reads the head by HUSH-1, its issue, and the row by no rule, since acme/outside is the
		// repository of no project and the rule of the row's pull request finds no head row of that
		// spelling. The unpark runs as the owner, so her write makes the read due as with every
		// project public.
		lena := personViewer(t, w.database, rlsGrouped)
		seed(t, `insert into pull_request_link_reads (repo, number, generation, due_at)
			values ('acme/outside', 8, nextval('pull_request_link_read_generations'), 'infinity')`)
		testcleanup.Add(t, func() {
			seed(t, `delete from pull_request_link_reads where repo = 'acme/outside' and number = 8`)
			seed(t, `delete from pull_request_heads where repo = 'Acme/Outside' and number = 8`)
		})
		if read := countAs(t, lena, owedLinkRead, "acme/outside", 8); read != 0 {
			t.Fatalf("lena reads the parked read of acme/outside#8 %d times, so her write proves nothing", read)
		}
		issue, read := hush.issue, time.Now()
		if err := delivery.UpsertPullRequestHead(store.WithViewer(ctx, lena), w.deps.Store.Pool, nil, delivery.PullRequestHead{
			Repo: "Acme/Outside", Number: 8, HeadSHA: "head-8", HeadRef: "feature/8", BaseRef: "main", State: "open",
			IssueKey: &issue, AttributionSource: "title_body", AttributionComplete: true, Title: issue + ": the work",
			URL: "https://github.com/Acme/Outside/pull/8", CheckedAt: &read,
		}); err != nil {
			t.Fatalf("lena's write of the head of Acme/Outside#8, %s's pull request: %v", issue, err)
		}
		if stored := countAs(t, lena, `select count(*) from pull_request_heads where repo = 'Acme/Outside' and number = 8`); stored != 1 {
			t.Fatalf("lena reads the head of Acme/Outside#8 her write stored %d times, want 1", stored)
		}
		if parked := ownerCount(t, `select count(*) from pull_request_link_reads where repo = 'acme/outside' and number = 8 and due_at = 'infinity'`); parked != 0 {
			t.Errorf("lena's head write of Acme/Outside#8 left its owed link read parked, where with every project public the write makes it due")
		}
	})
	t.Run("a_link_change_leaves_unread_the_head_row_of_a_pull_request_the_caller_does_not_see", func(t *testing.T) {
		// An issue write that adds or removes a link to a pull request leaves that pull request's
		// open or merged head row unread after its commit, so the delivery reconcile reads it again
		// with the links as they now stand (delivery.Attributor.LeaveLinkedHeadsUnread). The mark is
		// the write's own bookkeeping and runs as the owner, so it reaches a head row the caller does
		// not see, as with every project public. lena, a limited member HUSH lists, links on HUSH-1
		// pull requests of acme/outside, the repository of no project, whose head rows credit no
		// issue; bob, an unlisted open viewer while HUSH is private, links on OPEN-1 pull requests of
		// acme/widgets, HUSH's repository, whose head rows credit HUSH-1, one open and one merged.
		// Neither reads the heads he links. First with the merge window off (the world's server):
		// every head is left unread. Then with it on (windowed) for four more: every head is left
		// unread, and the window is owed a read of each but the merged one.
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsHush+"/default-repository", map[string]any{"repo": "acme/widgets"}, http.StatusOK)
		seed(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, checked_at) values
			('acme/outside', 17, 'head-17', 'feature/17', 'main', 'open', null, now()),
			('acme/outside', 18, 'head-18', 'feature/18', 'main', 'open', null, now()),
			('acme/widgets', 93, 'head-93', 'feature/93', 'main', 'open', $1, now()),
			('acme/widgets', 94, 'head-94', 'feature/94', 'main', 'merged', $1, now()),
			('acme/widgets', 95, 'head-95', 'feature/95', 'main', 'open', $1, now()),
			('acme/widgets', 96, 'head-96', 'feature/96', 'main', 'merged', $1, now())`, hush.issue)
		testcleanup.Add(t, func() {
			unlink(t, hush.issue, open.issue)
			seed(t, `delete from pull_request_link_reads where (repo, number) in
				(('acme/outside', 17), ('acme/outside', 18), ('acme/widgets', 93), ('acme/widgets', 94), ('acme/widgets', 95), ('acme/widgets', 96))`)
			seed(t, `delete from pull_request_heads where (repo, number) in
				(('acme/outside', 17), ('acme/outside', 18), ('acme/widgets', 93), ('acme/widgets', 94), ('acme/widgets', 95), ('acme/widgets', 96))`)
		})
		lena := personViewer(t, w.database, rlsGrouped)
		const outsideHeads = `select count(*) from pull_request_heads where repo = 'acme/outside' and number in (17, 18)`
		const widgetsHeads = `select count(*) from pull_request_heads where repo = 'acme/widgets' and number in (93, 94, 95, 96)`
		if lenas, bobs := countAs(t, lena, outsideHeads), countAs(t, bobSees, widgetsHeads); lenas != 0 || bobs != 0 {
			t.Fatalf("lena reads %d of the heads of acme/outside#17-18 and bob %d of acme/widgets#93-96, want none, so their links prove nothing", lenas, bobs)
		}
		links := func(urls ...string) []map[string]string {
			out := make([]map[string]string, len(urls))
			for i, url := range urls {
				out[i] = map[string]string{"url": url}
			}
			return out
		}
		const outside, widgets = "https://github.com/acme/outside/pull/", "https://github.com/acme/widgets/pull/"
		unread := func(t *testing.T, repo string, number int) bool {
			t.Helper()
			return ownerCount(t, `select count(*) from pull_request_heads where repo = $1 and number = $2 and checked_at is null`, repo, number) == 1
		}
		for _, pass := range []struct {
			window       string
			server       *rlsServer
			lenas, bobs  []map[string]string
			outside      int
			open, merged int
		}{
			{"off", w.rlsServer, links(outside + "17"), links(widgets+"93", widgets+"94"), 17, 93, 94},
			{"on", windowed, links(outside+"17", outside+"18"), links(widgets+"93", widgets+"94", widgets+"95", widgets+"96"), 18, 95, 96},
		} {
			if linked := pass.server.as(t, rlsGrouped, http.MethodPatch, "/api/v1/issues/"+hush.issue, map[string]any{"external_links": pass.lenas}); linked.Code != http.StatusOK {
				t.Errorf("window %s: lena's link of acme/outside#%d on %s: status=%d body=%s, want 200", pass.window, pass.outside, hush.issue, linked.Code, cutBody(linked.Body.String()))
			}
			if linked := pass.server.as(t, rlsMember, http.MethodPatch, "/api/v1/issues/"+open.issue, map[string]any{"external_links": pass.bobs}); linked.Code != http.StatusOK {
				t.Errorf("window %s: bob's links of acme/widgets#%d and #%d on %s: status=%d body=%s, want 200", pass.window, pass.open, pass.merged, open.issue, linked.Code, cutBody(linked.Body.String()))
			}
			for _, head := range []struct {
				repo   string
				number int
			}{{"acme/outside", pass.outside}, {"acme/widgets", pass.open}, {"acme/widgets", pass.merged}} {
				if !unread(t, head.repo, head.number) {
					t.Errorf("window %s: the head row of %s#%d is still read after a link to it changed, where with every project public the write leaves it unread", pass.window, head.repo, head.number)
				}
			}
		}
		owed := []int{ownerCount(t, owedLinkRead, "acme/outside", 18), ownerCount(t, owedLinkRead, "acme/widgets", 95), ownerCount(t, owedLinkRead, "acme/widgets", 96)}
		if !slices.Equal(owed, []int{1, 1, 0}) {
			t.Errorf("with the window on, the window is owed %v reads of [acme/outside#18, acme/widgets#95, acme/widgets#96 (merged)], want [1 1 0] as with every project public", owed)
		}
	})

	// The per-repository CI read of a check CI proves that names its repository in ci_repo
	// (deriveCIResults, ciHeadsOf): the check is read at the heads of its issue's pull requests in
	// that repository alone, read under the caller's viewer. #c1 names acme/veiled, VEIL's default
	// repository, and OPEN-1 links pull request 97 there, whose open head row VEIL-1 holds. alice,
	// who sees VEIL, is read that head and go-checks' run at it. bob sees neither acme/veiled nor
	// VEIL-1, so he is read no head there: #c1 answers him what a check naming a repository that
	// holds no pull request of OPEN-1 answers him, the case no_head naming the repository, and
	// Dispatch reads no check run for him. The block is handed to the read as the results route
	// hands it, since this build creates no ci_repo in a document (pmdoc's creatable_since).
	t.Run("a_check_naming_a_private_projects_repository_in_ci_repo_is_read_at_no_head_there_for_a_viewer_who_does_not_see_it", func(t *testing.T) {
		const sha = "c97c97c97c97c97c97c97c97c97c97c97c97c97c"
		veil := w.content[rlsVeil]
		github := newCIEachHeadGitHub()
		github.set("acme/veiled", sha, completedRun(9701, "go-checks", "success"))
		options := resultsGitHubOptions(t, map[string]bool{"acme/veiled": true}, nil, "main",
			func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
		ci := newRLSServer(t, w.database, rlsServerConfig{app: options.app, githubAPIBase: options.githubAPIBase})
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsVeil+"/default-repository", map[string]any{"repo": "acme/veiled"}, http.StatusOK)
		seed(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
			values ('acme/veiled', 97, $1, 'feature/97', 'main', 'open', $2)`, sha, veil.issue)
		testcleanup.Add(t, func() {
			unlink(t, open.issue)
			seed(t, `delete from pull_request_link_reads where repo = 'acme/veiled' and number = 97`)
			seed(t, `delete from pull_request_heads where repo = 'acme/veiled' and number = 97`)
			w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsVeil+"/default-repository", map[string]any{"repo": nil}, http.StatusOK)
		})
		w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+open.issue, map[string]any{"external_links": pullLink("acme/veiled", 97)}, http.StatusOK)
		const head = `select count(*) from pull_request_heads where repo = 'acme/veiled' and number = 97`
		repository, bobs, alices := countAs(t, bobSees, `select dispatch_repo_visible('acme/veiled')::int`), countAs(t, bobSees, head), countAs(t, aliceSees, head)
		if repository != 0 || bobs != 0 || alices != 1 {
			t.Fatalf("bob sees acme/veiled %d times (want 0) and reads the head of its pull request 97 %d times (want 0), and alice %d times (want 1), so the row proves nothing",
				repository, bobs, alices)
		}
		read := func(viewer model.Viewer, repo string) *model.CheckCI {
			t.Helper()
			viewed := store.WithViewer(ctx, viewer)
			checks := []displaymodel.CheckBlock{{BlockID: "c1", NegativeControl: "A build whose server does not build.", CICheck: "go-checks", CIRepo: repo}}
			if _, err := ci.served.deriveCIResults(viewed, newComparisonReader(viewed, ci.served, noCommitNamed), open.issue, checks); err != nil {
				t.Fatalf("read #c1 of %s naming %s under %s's viewer: %v", open.issue, repo, viewer.Person, err)
			}
			if checks[0].CI == nil {
				t.Fatalf("#c1 of %s naming %s carries no ci under %s's viewer", open.issue, repo, viewer.Person)
			}
			return checks[0].CI
		}
		if seen := read(aliceSees, "acme/veiled"); seen.Commit != sha || seen.Repo != "acme/veiled" || seen.State != model.CIStatePass {
			t.Fatalf("alice's read of #c1 naming acme/veiled is %+v, want the pass of go-checks at acme/veiled@%s, so bob's read proves nothing", *seen, sha)
		}
		asked := github.requests("acme/veiled", sha)
		hidden, missing := read(bobSees, "acme/veiled"), read(bobSees, "acme/nowhere")
		if hidden.Case != ciCaseNoHead || hidden.Commit != "" || hidden.Repo != "acme/veiled" {
			t.Errorf("bob's read of #c1 naming acme/veiled is %+v, want the case %s naming acme/veiled and no commit", *hidden, ciCaseNoHead)
		}
		hiddenJSON, err := json.Marshal(hidden)
		if err != nil {
			t.Fatal(err)
		}
		missingJSON, err := json.Marshal(missing)
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.ReplaceAll(string(missingJSON), "acme/nowhere", "acme/veiled"); string(hiddenJSON) != want {
			t.Errorf("bob's read of #c1 naming acme/veiled is %s, and naming acme/nowhere, which holds no pull request of %s, %s: want one answer",
				hiddenJSON, open.issue, missingJSON)
		}
		if again := github.requests("acme/veiled", sha); again != asked {
			t.Errorf("bob's read of #c1 asked GitHub for the check runs at acme/veiled@%s %d times, want none", sha, again-asked)
		}
	})

	t.Run("a_results_read_exposes_no_hidden_repository_or_head_through_request_answers", func(t *testing.T) {
		const (
			sha       = "c98c98c98c98c98c98c98c98c98c98c98c98c98c"
			recordSHA = "c99c99c99c99c99c99c99c99c99c99c99c99c99c"
			// mergeSHA is the commit acme/veiled#99 merged into veiled-secret as.
			mergeSHA = "c9ec9ec9ec9ec9ec9ec9ec9ec9ec9ec9ec9ec9ec"
			// holdCommit and holdMerge are a pair of acme/veiled only the direct holds row asks about,
			// so no stored answer spares its compare.
			holdCommit = "c9bc9bc9bc9bc9bc9bc9bc9bc9bc9bc9bc9bc9bc"
			holdMerge  = "c9dc9dc9dc9dc9dc9dc9dc9dc9dc9dc9dc9dc9dc"
		)
		veil := w.content[rlsVeil]
		var pullReads, stateReads, commitReads, compareReads, heldCompares atomic.Int32
		checkRuns := newCIEachHeadGitHub()
		checkRuns.set("acme/veiled", sha, completedRun(9901, "go-checks", "success"))
		options := resultsGitHubOptions(t, map[string]bool{
			"acme/gadgets": true, "acme/veiled": true, "acme/unreadable": true,
		}, map[string]bool{}, "veiled-secret",
			func(string, string) (int, string) { return http.StatusOK, "diverged" }, checkRuns.serve,
			gitHubRoute{
				pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls",
				handler: func(rw http.ResponseWriter, r *http.Request) {
					if r.PathValue("owner")+"/"+r.PathValue("repo") != "acme/veiled" {
						fmt.Fprint(rw, `[]`)
						return
					}
					pullReads.Add(1)
					rw.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(rw, `[{"number":98,"state":"open","head":{"sha":%q,"ref":"feature/98","repo":{"full_name":"acme/veiled"}},"base":{"ref":"veiled-secret"},"title":"%s: secret","html_url":"https://github.com/acme/veiled/pull/98","updated_at":"2026-12-09T00:00:00Z"}]`,
						r.PathValue("sha"), veil.issue)
				},
			},
			gitHubRoute{
				pattern: "GET /repos/acme/veiled/commits/{sha}",
				handler: func(rw http.ResponseWriter, r *http.Request) {
					commitReads.Add(1)
					fmt.Fprintf(rw, `{"sha":%q}`, r.PathValue("sha"))
				},
			},
			gitHubRoute{
				pattern: "GET /repos/{owner}/{repo}/pulls/{number}",
				handler: func(rw http.ResponseWriter, r *http.Request) {
					if r.PathValue("owner")+"/"+r.PathValue("repo") != "acme/veiled" {
						rw.WriteHeader(http.StatusForbidden)
						fmt.Fprint(rw, `{"message":"Resource not accessible by integration"}`)
						return
					}
					stateReads.Add(1)
					fmt.Fprint(rw, `{"number":98,"state":"open","merged":false,"merged_at":null}`)
				},
			},
			// Every commit asked about is on every branch of acme/veiled and holds every merge, so a
			// walk that reaches GitHub there places a result.
			gitHubRoute{
				pattern: "GET /repos/acme/veiled/compare/{basehead}",
				handler: func(rw http.ResponseWriter, r *http.Request) {
					compareReads.Add(1)
					if r.PathValue("basehead") == holdCommit+"..."+holdMerge {
						heldCompares.Add(1)
					}
					fmt.Fprint(rw, `{"status":"identical"}`)
				},
			})
		srv := newRLSServer(t, w.database, rlsServerConfig{app: options.app, githubAPIBase: options.githubAPIBase})
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsVeil+"/default-repository", map[string]any{"repo": "acme/veiled"}, http.StatusOK)
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsOpen+"/default-repository", map[string]any{"repo": "acme/gadgets"}, http.StatusOK)
		uploadDocument(t, srv.handler, "/api/v1/issues/"+open.issue, "verification.md", twoChecks)
		seed(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
			values ('acme/veiled', 98, $1, 'feature/98', 'veiled-secret', 'open', $2)`, sha, veil.issue)
		// Earlier subtests of this shared world attribute pull requests of acme/widgets, HUSH's
		// repository, to OPEN-1. bob sees those heads by their issue but not their repository, so a
		// record of his would take acme/widgets for an attributed repository it cannot read, which
		// proves no absence and admits any commit. They are OPEN-1's again once this subtest ends.
		detached, err := w.database.Pool.Query(ctx, `update pull_request_heads set issue_key = null
			where issue_key = $1 returning repo || '#' || number`, open.issue)
		if err != nil {
			t.Fatalf("detach the heads earlier subtests attributed to %s: %v", open.issue, err)
		}
		earlierHeads, err := pgx.CollectRows(detached, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("detach the heads earlier subtests attributed to %s: %v", open.issue, err)
		}
		testcleanup.Add(t, func() {
			seed(t, `update pull_request_heads set issue_key = $1 where repo || '#' || number = any($2::text[])`, open.issue, earlierHeads)
		})
		testcleanup.Add(t, func() {
			unlink(t, open.issue)
			seed(t, `delete from pull_request_link_reads where repo = 'acme/veiled' and number = 98`)
			seed(t, `delete from pull_request_heads where repo = 'acme/veiled' and number in (98, 99) or repo = 'acme/gadgets' and number = 96`)
			w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsVeil+"/default-repository", map[string]any{"repo": nil}, http.StatusOK)
			w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+rlsOpen+"/default-repository", map[string]any{"repo": nil}, http.StatusOK)
		})
		w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+open.issue, map[string]any{"external_links": pullLink("acme/veiled", 98)}, http.StatusOK)

		// The shared cache must not make alice's repository answer visible to bob.
		aliceCtx := store.WithViewer(ctx, aliceSees)
		aliceReader := newComparisonReader(aliceCtx, srv.served, noCommitNamed)
		if branch, read := aliceReader.defaultBranchIn(aliceCtx, "acme/veiled"); branch != "veiled-secret" || read != delivery.RepositoryReadable {
			t.Fatalf("alice's defaultBranchIn(acme/veiled) = (%q, %v), want (\"veiled-secret\", readable)", branch, read)
		}
		beforePulls := pullReads.Load()

		bobCtx := store.WithViewer(ctx, bobSees)
		bobReader := newComparisonReader(bobCtx, srv.served, noCommitNamed)
		if branch, read := bobReader.defaultBranchIn(bobCtx, "acme/veiled"); branch != "" || read != delivery.RepositoryUnseen {
			t.Errorf("bob's defaultBranchIn(acme/veiled) = (%q, %v), want (\"\", unseen)", branch, read)
		}
		linkedRepo := "acme/veiled"
		checks := []displaymodel.CheckBlock{{
			BlockID:  "c1",
			IssueKey: open.issue,
			When:     docs.CheckWhenBeforeMerge,
			Results: []displaymodel.CheckResult{{
				ID:            "res-hidden-repo",
				CheckIssueKey: open.issue,
				CommitSHA:     sha,
				CommitRepo:    &linkedRepo,
				Verdict:       "pass",
			}},
		}}
		bobReader.learn(bobCtx, checks)
		if got := pullReads.Load(); got != beforePulls {
			t.Errorf("bob's learn fetched acme/veiled commits/pulls %d times, want 0", got-beforePulls)
		}
		var answers delivery.HeadAnswers
		answers.Add(delivery.CommitPulls{Heads: []delivery.PullRequestHead{{
			Repo: "acme/veiled", Number: 98, HeadSHA: sha, HeadRef: "feature/98", BaseRef: "veiled-secret",
			State: "open", AttributionComplete: true,
		}}, AtHead: true})
		// Earlier subtests of this shared world attribute pull requests of acme/widgets to
		// open.issue, which both viewers see, so each list is judged by its acme/veiled heads.
		veiledNumbers := func(heads []delivery.AttributedHead) []int {
			var numbers []int
			for _, head := range heads {
				if head.Repo == "acme/veiled" {
					numbers = append(numbers, head.Number)
				}
			}
			return numbers
		}
		if heads, err := srv.deps.Attributor.HeadsAttributedTo(aliceCtx, srv.deps.Store.Pool, open.issue, answers); err != nil || !slices.Equal(veiledNumbers(heads), []int{98}) {
			t.Fatalf("alice's HeadsAttributedTo with laid PR #98 = %+v, %v; want #98 as its one acme/veiled head", heads, err)
		}
		if heads, err := srv.deps.Attributor.HeadsAttributedTo(bobCtx, srv.deps.Store.Pool, open.issue, answers); err != nil || len(veiledNumbers(heads)) != 0 {
			t.Errorf("bob's HeadsAttributedTo with laid hidden PR #98 = %+v, %v; want no acme/veiled head", heads, err)
		}
		if stored, unattributed, err := delivery.HeadStoredAt(bobCtx, srv.deps.Store.Pool, "acme/veiled", sha, open.issue, answers); err != nil || stored || unattributed {
			t.Errorf("bob's HeadStoredAt with laid hidden PR #98 = (%t, %t, %v), want (false, false, nil)", stored, unattributed, err)
		}

		rowsBefore, eventsBefore := resultRowsOn(t, w.database, open.issue), resultEventsOn(t, w.database, open.issue)
		// holdAppLimit records an App-scope GitHub rate limit in the limits every process obeys
		// (github_rate_limits) until release runs or t ends, and answers it as the server's client
		// reads it: the installation lookup of a repository the App is not installed on is held at
		// it then, before it is sent (githubapp.Client.HeldLimit).
		holdAppLimit := func(t *testing.T) (held *githubapp.RateLimitError, release func()) {
			t.Helper()
			if err := ratelimit.New(w.database.Pool).Record(ctx, githubapp.AppScope, time.Hour); err != nil {
				t.Fatalf("record an App-scope GitHub rate limit: %v", err)
			}
			release = func() { seed(t, `delete from github_rate_limits where scope = $1`, githubapp.AppScope) }
			testcleanup.Add(t, release)
			if held = srv.deps.GitHub.HeldLimit(ctx, githubapp.AppScope); held == nil {
				t.Fatal("the server's GitHub client holds no App-scope limit after one was recorded, so no row under it proves anything")
			}
			return held, release
		}
		// waitless is a refusal's text with the wait its Retry-After names left out: a held limit's
		// wait runs down between two records under it.
		waitless := func(response *httptest.ResponseRecorder, text string) string {
			seconds, err := strconv.Atoi(response.Header().Get("Retry-After"))
			if err != nil {
				return text
			}
			return strings.ReplaceAll(text, (time.Duration(seconds) * time.Second).String(), "<Retry-After>")
		}
		// Under a held App-scope limit the read of acme/nowhere's linked pull request is held at its
		// token mint. acme/unreadable is compared with no limit held alone: its installation and
		// token are in the client's caches by then (githubapp.Client.RepositoryToken), so the limit
		// holds none of its reads.
		for _, version := range []string{"v1", "v2"} {
			for _, limit := range []struct {
				name, under string
				held        bool
				repos       []string
				status      int
				code        string
			}{
				{"", "", false, []string{"acme/veiled", "acme/nowhere", "acme/unreadable"}, http.StatusBadRequest, "RESULT_COMMIT_UNKNOWN"},
				{"_under_a_held_App_limit", "under a held App-scope limit, ", true, []string{"acme/veiled", "acme/nowhere"}, http.StatusBadGateway, "GITHUB_UNREADABLE"},
			} {
				t.Run(version+"_record"+limit.name, func(t *testing.T) {
					if limit.held {
						holdAppLimit(t)
					}
					var hiddenText string
					for _, repo := range limit.repos {
						w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+open.issue,
							map[string]any{"external_links": pullLink(repo, 98)}, http.StatusOK)
						recorded := srv.as(t, rlsMember, http.MethodPost, "/api/"+version+"/issues/"+open.issue+"/results",
							resultBody("k1", "pass", recordSHA, nil))
						if recorded.Code != limit.status {
							t.Errorf("%sbob's %s result with %s linked: status=%d body=%s, want %d %s",
								limit.under, version, repo, recorded.Code, recorded.Body.String(), limit.status, limit.code)
							continue
						}
						code, text := refusalOf(t, recorded)
						if code != limit.code {
							t.Errorf("%sbob's %s result with %s linked: code=%s, want %s", limit.under, version, repo, code, limit.code)
						}
						text = waitless(recorded, text)
						if repo == "acme/veiled" {
							hiddenText = text
						} else if want := strings.ReplaceAll(text, repo, "acme/veiled"); hiddenText != want {
							t.Errorf("%sbob's %s result with hidden acme/veiled linked: %q; with %s linked: %q; want the same refusal apart from the caller's link",
								limit.under, version, hiddenText, repo, text)
						}
					}
				})
			}
		}
		if rows, recorded := resultRowsOn(t, w.database, open.issue), resultEventsOn(t, w.database, open.issue); rows != rowsBefore || recorded != eventsBefore {
			t.Errorf("bob's refused results left %d rows and %d result.recorded events, want none", rows-rowsBefore, recorded-eventsBefore)
		}
		if states, commits, pulls := stateReads.Load(), commitReads.Load(), pullReads.Load()-beforePulls; states != 0 || commits != 0 || pulls != 0 {
			t.Errorf("bob's records read hidden acme/veiled PR states %d times, commits %d times and commit pulls %d times, want none", states, commits, pulls)
		}
		srv.served.readThroughPullRequests(bobCtx, open.issue, recordSHA, &linkedRepo)
		if pulls := pullReads.Load() - beforePulls; pulls != 0 {
			t.Errorf("bob's post-record read-through read hidden acme/veiled commit pulls %d times, want none", pulls)
		}

		w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+open.issue,
			map[string]any{"external_links": []map[string]string{}}, http.StatusOK)
		seed(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
			values ('acme/veiled', 99, $1, 'feature/99', 'veiled-secret', 'open', $2)`, sha, open.issue)
		if seen := countAs(t, bobSees, `select count(*) from pull_request_heads where repo = 'acme/veiled' and number = 99`); seen != 1 {
			t.Fatalf("bob reads the head attributed to his visible issue %d times, want one, so attributed-repository discovery proves nothing", seen)
		}
		ownRepo := "acme/gadgets"
		if repo, err := srv.served.refuseUnknownCommit(bobCtx, srv.deps.Store.Pool, open.issue, &ownRepo, recordSHA); err != nil || repo != nil {
			t.Errorf("bob's discovery in an attributed head's hidden repository = (%v, %v), want (nil, nil), not a linked commit repository", repo, err)
		}
		// An answer that credits no issue would leave the row to acme/veiled's rule, which hides it
		// from bob, so the laid row must vanish for him while the stored one shows.
		var uncredited delivery.HeadAnswers
		uncredited.Add(delivery.CommitPulls{Heads: []delivery.PullRequestHead{{
			Repo: "acme/veiled", Number: 99, HeadSHA: sha, HeadRef: "feature/99", BaseRef: "veiled-secret",
			State: "open", AttributionComplete: true,
		}}, AtHead: true})
		// VEIL-1's pull request in OPEN's own repository is hidden from bob by its issue. An answer
		// whose attribution is incomplete keeps that issue when stored, so laying it must not show bob
		// the row that row security hides from him.
		seed(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
			values ('acme/gadgets', 96, $1, 'feature/96', 'main', 'open', $2)`, sha, veil.issue)
		var incomplete delivery.HeadAnswers
		incomplete.Add(delivery.CommitPulls{Heads: []delivery.PullRequestHead{{
			Repo: "acme/gadgets", Number: 96, HeadSHA: sha, HeadRef: "feature/96", BaseRef: "main", State: "open",
		}}, AtHead: true})
		// An answer that completes #96's attribution to bob's own issue would lay a row he may read,
		// so only the stored row's own rule keeps the laid row from him.
		credited := open.issue
		var complete delivery.HeadAnswers
		complete.Add(delivery.CommitPulls{Heads: []delivery.PullRequestHead{{
			Repo: "acme/gadgets", Number: 96, HeadSHA: sha, HeadRef: "feature/96", BaseRef: "main", State: "open",
			IssueKey: &credited, AttributionSource: "title", AttributionComplete: true,
		}}, AtHead: true})
		for _, read := range []struct {
			who, repo string
			ctx       context.Context
			answers   delivery.HeadAnswers
			want      bool
		}{
			{"bob over the stored row", "acme/veiled", bobCtx, delivery.HeadAnswers{}, true},
			{"bob with an uncredited answer laid", "acme/veiled", bobCtx, uncredited, false},
			{"alice with an uncredited answer laid", "acme/veiled", aliceCtx, uncredited, true},
			{"bob with a hidden row's incomplete answer laid", "acme/gadgets", bobCtx, incomplete, false},
			{"alice with a hidden row's incomplete answer laid", "acme/gadgets", aliceCtx, incomplete, true},
			{"bob with a hidden row's answer crediting his issue laid", "acme/gadgets", bobCtx, complete, false},
			{"alice with a hidden row's answer crediting bob's issue laid", "acme/gadgets", aliceCtx, complete, true},
		} {
			if stored, _, err := delivery.HeadStoredAt(read.ctx, srv.deps.Store.Pool, read.repo, sha, open.issue, read.answers); err != nil || stored != read.want {
				t.Errorf("HeadStoredAt of %s@%s for %s = (%t, %v), want %t", read.repo, sha, read.who, stored, err, read.want)
			}
		}
		seed(t, `delete from pull_request_heads where repo = 'acme/gadgets' and number = 96`)
		seed(t, `delete from pull_request_heads where repo = 'acme/veiled' and number = 99`)
		if states, commits, pulls := stateReads.Load(), commitReads.Load(), pullReads.Load()-beforePulls; states != 0 || commits != 0 || pulls != 0 {
			t.Errorf("bob's attributed repository discovery read hidden PR states %d times, commits %d times and commit pulls %d times, want none", states, commits, pulls)
		}

		w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+open.issue,
			map[string]any{"external_links": pullLink("acme/veiled", 98)}, http.StatusOK)
		recorded := srv.as(t, rlsOwner, http.MethodPost, "/api/v2/issues/"+open.issue+"/results",
			resultBody("k1", "pass", recordSHA, nil))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("alice's result at a commit only linked acme/veiled holds: status=%d body=%s, want 201", recorded.Code, recorded.Body.String())
		}
		result := decodeBody[recordedResult](t, recorded).Result
		if repo := storedCommitRepo(t, w.database, result); repo == nil || *repo != "acme/veiled" {
			t.Errorf("alice's result stored commit_repo %v, want acme/veiled", repo)
		}
		if rows, recorded := resultRowsOn(t, w.database, open.issue), resultEventsOn(t, w.database, open.issue); rows != rowsBefore+1 || recorded != eventsBefore+1 {
			t.Errorf("alice's result left %d rows and %d result.recorded events, want one of each", rows-rowsBefore, recorded-eventsBefore)
		}
		if states, commits, pulls := stateReads.Load(), commitReads.Load(), pullReads.Load()-beforePulls; states != 1 || commits != 1 || pulls != 1 {
			t.Errorf("alice's record read acme/veiled PR states %d times, commits %d times and commit pulls %d times, want one of each", states, commits, pulls)
		}

		// A pull request row bob reads does not open its hidden repository to his results read.
		// OPEN-1 links #99 of acme/veiled, credited to OPEN-1 and merged into veiled-secret as
		// mergeSHA, so bob reads the row by its issue while he does not see the repository. k2's
		// result at recordSHA, whose commit is of acme/veiled, is walked against that branch and
		// that merge (onBranch, holds), and #c1, a check CI proves naming acme/veiled, is read at
		// #99's head (readCIHeads). alice, who sees VEIL, has GitHub asked both, and the stand-in
		// places her result on the branch and passes go-checks at the head. bob has GitHub asked
		// neither: each answers him what it answers with #99 in acme/nowhere, a repository he sees
		// and the App is not installed on, with no rate limit held and under a held App-scope one
		// alike. The block of #c1 is handed to the read as the results route hands it, since this
		// build creates no ci_repo in a document.
		k2 := srv.as(t, rlsOwner, http.MethodPost, "/api/v2/issues/"+open.issue+"/results", resultBody("k2", "pass", recordSHA, nil))
		if k2.Code != http.StatusCreated {
			t.Fatalf("alice's k2 result at a commit only linked acme/veiled holds: status=%d body=%s, want 201", k2.Code, k2.Body.String())
		}
		walked := decodeBody[recordedResult](t, k2).Result
		if repo := storedCommitRepo(t, w.database, walked); repo == nil || *repo != "acme/veiled" {
			t.Fatalf("alice's k2 result stored commit_repo %v, want acme/veiled", repo)
		}
		testcleanup.Add(t, func() {
			seed(t, `delete from pull_request_link_reads where repo in ('acme/veiled', 'acme/nowhere') and number = 99`)
			seed(t, `delete from pull_request_heads where repo = 'acme/nowhere' and number = 99`)
			seed(t, `delete from branch_commits where lower(repo) = 'acme/veiled'`)
			seed(t, `delete from commit_holds where lower(repo) = 'acme/veiled'`)
		})
		// k1's result moves to OPEN-1's own repository, so no read-through of a commit of
		// acme/veiled (learn) can leave k2's walk there unread for alice, and #98 goes, so #99 is
		// the one head of OPEN-1 in acme/veiled whichever issue a read through #98's link credited
		// it to: each witness below turns on its own read alone.
		seed(t, `update check_results set commit_repo = null where id = $1::uuid`, result.ID)
		seed(t, `delete from pull_request_heads where repo = 'acme/veiled' and number = 98`)
		w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+open.issue, map[string]any{"external_links": pullLink("acme/veiled", 99)}, http.StatusOK)
		seed(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, merge_commit_sha, merged_at)
			values ('acme/veiled', 99, $1, 'feature/99', 'veiled-secret', 'merged', $2, $3, now())`, sha, open.issue, mergeSHA)
		if row, veiled, nowhere := countAs(t, bobSees, `select count(*) from pull_request_heads where repo = 'acme/veiled' and number = 99`),
			countAs(t, bobSees, `select dispatch_repo_visible('acme/veiled')::int`),
			countAs(t, bobSees, `select dispatch_repo_visible('acme/nowhere')::int`); row != 1 || veiled != 0 || nowhere != 1 {
			t.Fatalf("bob reads acme/veiled#99, %s's merge, %d times (want 1), and sees acme/veiled %d times (want 0) and acme/nowhere %d (want 1), so the rows prove nothing",
				open.issue, row, veiled, nowhere)
		}
		k2Of := func(login string) displaymodel.CheckBlock {
			t.Helper()
			read := srv.asOK(t, login, http.MethodGet, "/api/v1/issues/"+open.issue+"/results", nil, http.StatusOK)
			return checkOf(t, decodeBody[issueResults](t, read), "k2")
		}
		standsOf := func(check displaymodel.CheckBlock) model.ResultCommitStands {
			t.Helper()
			for _, held := range check.Results {
				if held.ID == walked.ID && held.CommitStands != nil {
					return *held.CommitStands
				}
			}
			t.Fatalf("k2 answers no commit_stands for its result %s: %+v", walked.ID, check.Results)
			return model.ResultCommitStands{}
		}
		ciOf := func(viewer model.Viewer, repo string) *model.CheckCI {
			t.Helper()
			viewed := store.WithViewer(ctx, viewer)
			checks := []displaymodel.CheckBlock{{BlockID: "c1", NegativeControl: "A build whose server does not build.", CICheck: "go-checks", CIRepo: repo}}
			if _, err := srv.served.deriveCIResults(viewed, newComparisonReader(viewed, srv.served, noCommitNamed), open.issue, checks); err != nil {
				t.Fatalf("read #c1 of %s naming %s under %s's viewer: %v", open.issue, repo, viewer.Person, err)
			}
			if checks[0].CI == nil {
				t.Fatalf("#c1 of %s naming %s carries no ci under %s's viewer", open.issue, repo, viewer.Person)
			}
			return checks[0].CI
		}
		// veiledReads counts every request about acme/veiled the stand-in counts.
		veiledReads := func() int {
			return int(compareReads.Load()+commitReads.Load()+pullReads.Load()+stateReads.Load()) + checkRuns.requests("acme/veiled", sha)
		}

		compares := compareReads.Load()
		if stands := standsOf(k2Of(rlsOwner)); stands.Answer != model.CommitAtBasis || stands.Basis == nil ||
			stands.Basis.Branch != "veiled-secret" || stands.Basis.Repo != "acme/veiled" {
			t.Errorf("alice's k2 result at acme/veiled@%s stands %+v, want at veiled-secret of acme/veiled, so bob's walk proves nothing", recordSHA, stands)
		}
		if asked := compareReads.Load() - compares; asked == 0 {
			t.Errorf("alice's read of %s's results asked GitHub no compare of acme/veiled, so bob's walk proves nothing", open.issue)
		}
		runs := checkRuns.requests("acme/veiled", sha)
		if seen := ciOf(aliceSees, "acme/veiled"); seen.State != model.CIStatePass || seen.Commit != sha || seen.Repo != "acme/veiled" {
			t.Errorf("alice's read of #c1 naming acme/veiled is %+v, want the pass of go-checks at acme/veiled@%s, so bob's read proves nothing", *seen, sha)
		}
		if asked := checkRuns.requests("acme/veiled", sha) - runs; asked == 0 {
			t.Errorf("alice's read of #c1 asked GitHub for no check run at acme/veiled@%s, so bob's read proves nothing", sha)
		}

		// with99In puts #99, OPEN-1's pull request merged into veiled-secret, in repo alone, with
		// merge as its merge commit or none where merge is "", links it on OPEN-1 and takes k2's
		// result's commit to be of repo.
		with99In := func(repo, merge string) {
			t.Helper()
			w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+open.issue, map[string]any{"external_links": pullLink(repo, 99)}, http.StatusOK)
			seed(t, `delete from pull_request_heads where repo in ('acme/veiled', 'acme/nowhere') and number = 99`)
			seed(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, merge_commit_sha, merged_at)
				values ($1, 99, $2, 'feature/99', 'veiled-secret', 'merged', $3, nullif($4, ''), now())`, repo, sha, open.issue, merge)
			seed(t, `update check_results set commit_repo = $1 where id = $2::uuid`, repo, walked.ID)
		}
		sameAnswer := func(under, what string, hidden, unreadable any) {
			t.Helper()
			hiddenJSON, err := json.Marshal(hidden)
			if err != nil {
				t.Fatal(err)
			}
			unreadableJSON, err := json.Marshal(unreadable)
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.ReplaceAll(string(unreadableJSON), "acme/nowhere", "acme/veiled"); string(hiddenJSON) != want {
				t.Errorf("%sbob's %s with #99 in acme/veiled, which he does not see, is %s, and with #99 in acme/nowhere, which the App is not installed on, %s: want one answer apart from the repository",
					under, what, hiddenJSON, unreadableJSON)
			}
		}
		// Each pass reads #99 in acme/veiled, then in acme/nowhere. Under a held App-scope limit
		// acme/nowhere's reads are held at its token mint (githubapp.Client.HeldLimit), and bob's of
		// acme/veiled must answer as they do. The held pass reads first: a read of acme/nowhere with
		// no limit held leaves its default branch unseen and veiled-secret held unseen in this
		// process for delivery.BranchCommitStaleAfter, which a read under the limit would answer
		// from. k2's result reads read_failed whether the walk answers unseen or unknown once the
		// default branch's read failed, and whatever that read said once the walk answers unknown
		// (onNamedBranch), so the default branch and the walk are each compared directly too.
		for _, limit := range []struct {
			under string
			held  bool
			// reason, read and walk are what bob's reads of acme/nowhere answer: k2's result's
			// reason, the default branch's read and the walk of veiled-secret.
			reason string
			read   delivery.RepositoryRead
			walk   delivery.BranchAnswer
		}{
			{"under a held App-scope limit, ", true, model.ReasonReadFailed, delivery.RepositoryReadFailed, delivery.BranchUnknown},
			{"", false, model.ReasonRepositoryUnreadable, delivery.RepositoryUnseen, delivery.BranchUnseen},
		} {
			with99In("acme/veiled", mergeSHA)
			// cause is the error acme/nowhere's token mint answers, which its #c1 detail names.
			cause, release := githubapp.ErrNoInstallation.Error()+" on acme/nowhere", func() {}
			if limit.held {
				var held *githubapp.RateLimitError
				held, release = holdAppLimit(t)
				cause = held.Error()
			}
			bobReads := func() *comparisonReader { return newComparisonReader(bobCtx, srv.served, noCommitNamed) }
			asked := veiledReads()
			hiddenWalk := k2Of(rlsMember)
			if again := veiledReads(); again != asked {
				t.Errorf("%sbob's read of %s's results asked GitHub about acme/veiled %d times, want none", limit.under, open.issue, again-asked)
			}
			asked = veiledReads()
			hiddenCI := ciOf(bobSees, "acme/veiled")
			if again := veiledReads(); again != asked {
				t.Errorf("%sbob's read of #c1 naming acme/veiled asked GitHub about acme/veiled %d times, want none", limit.under, again-asked)
			}
			asked = veiledReads()
			hiddenBranch, hiddenRead := bobReads().defaultBranchIn(bobCtx, "acme/veiled")
			hiddenOn := bobReads().onBranch(bobCtx, "acme/veiled", "veiled-secret", recordSHA)
			if again := veiledReads(); again != asked {
				t.Errorf("%sbob's defaultBranchIn and onBranch of acme/veiled asked GitHub about acme/veiled %d times, want none", limit.under, again-asked)
			}

			with99In("acme/nowhere", mergeSHA)
			unreadableWalk, unreadableCI := k2Of(rlsMember), ciOf(bobSees, "acme/nowhere")
			unreadableBranch, unreadableRead := bobReads().defaultBranchIn(bobCtx, "acme/nowhere")
			unreadableOn := bobReads().onBranch(bobCtx, "acme/nowhere", "veiled-secret", recordSHA)
			release()
			if stands := standsOf(unreadableWalk); stands.Answer != model.CommitUnknown || stands.Reason != limit.reason || stands.Repo != "acme/nowhere" {
				t.Errorf("%sbob's k2 result at acme/nowhere@%s, a repository the App is not installed on, stands %+v, want unknown for %s naming acme/nowhere",
					limit.under, recordSHA, stands, limit.reason)
			}
			if unreadableCI.State != model.CIStateUnread || unreadableCI.Case != ciCaseUnreadable || unreadableCI.Commit != sha || unreadableCI.Repo != "acme/nowhere" ||
				!strings.Contains(unreadableCI.Detail, cause) {
				t.Errorf("%sbob's read of #c1 naming acme/nowhere, a repository the App is not installed on, is %+v, want %s for the case %s at acme/nowhere@%s naming %q",
					limit.under, *unreadableCI, model.CIStateUnread, ciCaseUnreadable, sha, cause)
			}
			if unreadableBranch != "" || unreadableRead != limit.read || unreadableOn != limit.walk {
				t.Errorf("%sbob's defaultBranchIn(acme/nowhere) = (%q, %v) and onBranch(acme/nowhere, veiled-secret, %s) = %v, want (\"\", %v) and %v, so his reads of acme/veiled prove nothing",
					limit.under, unreadableBranch, unreadableRead, recordSHA, unreadableOn, limit.read, limit.walk)
			}
			sameAnswer(limit.under, "k2", hiddenWalk, unreadableWalk)
			sameAnswer(limit.under, "#c1", hiddenCI, unreadableCI)
			if hiddenBranch != unreadableBranch || hiddenRead != unreadableRead {
				t.Errorf("%sbob's defaultBranchIn(acme/veiled) = (%q, %v), and defaultBranchIn(acme/nowhere), which the App is not installed on, (%q, %v): want one answer",
					limit.under, hiddenBranch, hiddenRead, unreadableBranch, unreadableRead)
			}
			if hiddenOn != unreadableOn {
				t.Errorf("%sbob's onBranch(acme/veiled, veiled-secret, %s) = %v, and onBranch(acme/nowhere, veiled-secret, %s), which the App is not installed on, %v: want one answer",
					limit.under, recordSHA, hiddenOn, recordSHA, unreadableOn)
			}
		}

		// No results read of bob's reaches holds in acme/veiled while onBranch and defaultBranchIn
		// answer the repository unseen, so holds' own gate is asked directly.
		asked := veiledReads()
		if answer := newComparisonReader(bobCtx, srv.served, noCommitNamed).holds(bobCtx, "acme/veiled", holdCommit, holdMerge); answer != delivery.HoldUnknown {
			t.Errorf("bob's holds(acme/veiled, %s, %s) = %v, want %v", holdCommit, holdMerge, answer, delivery.HoldUnknown)
		}
		if again := veiledReads(); again != asked {
			t.Errorf("bob's holds of acme/veiled asked GitHub about acme/veiled %d times, want none", again-asked)
		}
		held := heldCompares.Load()
		if answer := newComparisonReader(aliceCtx, srv.served, noCommitNamed).holds(aliceCtx, "acme/veiled", holdCommit, holdMerge); answer != delivery.Holds || heldCompares.Load() == held {
			t.Errorf("alice's holds(acme/veiled, %s, %s) = %v after %d compares of %s...%s, want %v after one, so bob's proves nothing",
				holdCommit, holdMerge, answer, heldCompares.Load()-held, holdCommit, holdMerge, delivery.Holds)
		}

		// #99 now names no merge commit, so the merge of OPEN-1's work, which counts every merged
		// pull request credited to it whatever its repository (MergeOfIssue), refreshes #99 from
		// GitHub (mergeCommitOf, refreshMerge) before any walk of acme/veiled is gated. bob reads
		// first: alice's refresh is a writer's, and a merge commit it stored would leave his read
		// none to refresh.
		with99In("acme/veiled", "")
		asked = veiledReads()
		unrefreshed := k2Of(rlsMember)
		if again := veiledReads(); again != asked {
			t.Errorf("bob's read of %s's results, whose merged #99 names no merge commit, asked GitHub about acme/veiled %d times, want none", open.issue, again-asked)
		}
		states := stateReads.Load()
		k2Of(rlsOwner)
		if stateReads.Load() == states {
			t.Errorf("alice's read of %s's results asked GitHub for no state of acme/veiled#99, whose merge commit Dispatch does not hold, so bob's read proves nothing", open.issue)
		}
		with99In("acme/nowhere", "")
		sameAnswer("", "k2, whose #99 names no merge commit,", unrefreshed, k2Of(rlsMember))
	})

	t.Run("a_reference_to_a_component_or_a_block_is_judged_by_its_project_or_its_item", func(t *testing.T) {
		// lena, a limited member HUSH lists, cites a component of HUSH in a remark on HUSH-1: the
		// write answers 201 and she reads the reference back.
		component := rlsHush + "/svc"
		written := w.as(t, rlsGrouped, http.MethodPost, "/api/v1/issues/"+hush.issue+"/comments", map[string]any{
			"body": "Lena's note on dispatch://" + rlsHush + "/component/svc.",
		})
		if written.Code != http.StatusCreated {
			t.Fatalf("lena's remark on %s citing the component %s: status=%d body=%s, want 201", hush.issue, component, written.Code, cutBody(written.Body.String()))
		}
		const toComponent = `select count(*) from refs where from_kind = 'comment' and from_id = $1 and to_kind = 'component' and to_id = $2`
		if read := countAs(t, personViewer(t, w.database, rlsGrouped), toComponent, decodeBody[model.Comment](t, written).ID, component); read != 1 {
			t.Errorf("lena reads her own remark's reference to %s, a component of her project, %d times, want 1", component, read)
		}
		// alice's remark on OPEN-1 cites that component and a block of each of HUSH's remark, ask
		// and message: bob sees OPEN-1 and not HUSH, so he reads none of the four references.
		seed(t, `insert into refs (from_kind, from_id, to_kind, to_id, created_at) values
			('comment', $1, 'component', $2, now()), ('comment', $1, 'comment_block', 'comment/' || $3 || '#b-1', now()),
			('comment', $1, 'ask_block', 'ask/' || $4 || '#question', now()), ('comment', $1, 'message_block', 'message/' || $5 || '#b-1', now())`,
			open.comment, component, hush.comment, hush.ask, hush.message)
		const fromOpen = `select count(*) from refs where from_kind = 'comment' and from_id = $1 and to_kind in ('component', 'comment_block', 'ask_block', 'message_block')`
		if hidden, seen := countAs(t, bobSees, fromOpen, open.comment), countAs(t, aliceSees, fromOpen, open.comment); hidden != 0 || seen != 4 {
			t.Errorf("the references of %s's remark to a component and to blocks of HUSH's remark, ask and message read %d times for bob (want 0) and %d for alice (want 4)",
				open.issue, hidden, seen)
		}
	})

	t.Run("a_workflow_node_insert_and_its_update_pass_in_one_transaction_and_a_viewer_who_cannot_see_its_issue_reads_no_node", func(t *testing.T) {
		viewed := store.WithViewer(ctx, aliceSees)
		tx, err := w.deps.Store.Pool.Begin(viewed)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		const node = `00000000-0000-4000-8000-00000000e001`
		if _, err := tx.Exec(viewed, `insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('step', $1, 'step', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0)`, node); err != nil {
			t.Fatalf("alice's insert of a step that names no issue yet: %v", err)
		}
		var held []byte
		if err := tx.QueryRow(viewed, `select attributes from workflow_nodes where kind = 'step' and id = $1 for update`, node).Scan(&held); err != nil {
			t.Fatalf("alice's read of the step she just inserted: %v", err)
		}
		if tag, err := tx.Exec(viewed, `update workflow_nodes set attributes = attributes || jsonb_build_object('issue', $2::text) where kind = 'step' and id = $1`, node, hush.issue); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("alice's update stating the step's issue %s: %v, %d rows", hush.issue, err, tag.RowsAffected())
		}
		if err := tx.Commit(viewed); err != nil {
			t.Fatal(err)
		}
		const read = `select count(*) from workflow_nodes where id = '00000000-0000-4000-8000-00000000e001'`
		if hidden, seen := countAs(t, bobSees, read), countAs(t, aliceSees, read); hidden != 0 || seen != 1 {
			t.Errorf("the step of %s reads %d times for bob (want 0) and %d for alice (want 1)", hush.issue, hidden, seen)
		}
	})

	t.Run("a_viewer_neither_sender_nor_recipient_reads_neither_the_message_nor_its_node", func(t *testing.T) {
		seedSessions(t)
		// alice's credential proved HUSH's session (session_owners), so its content rule passes her.
		seed(t, `insert into session_owners (session_id, login, first_at) values ($1, $2, now()) on conflict do nothing`, hush.session, rlsOwner)
		const message = `00000000-0000-4000-8000-00000000d101`
		if _, err := w.deps.Store.Pool.Exec(store.WithViewer(ctx, aliceSees), `insert into messages (id, author, body, target, created_at)
			values ($1, '{"kind":"user","id":"alice"}', 'a direct message', 'session:' || $2, now())`, message, hush.session); err != nil {
			t.Fatalf("alice's insert of a message on no issue whose node is not written yet: %v", err)
		}
		seed(t, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
			values ('message', $1, 'message', 'project', 'live', now(), '{}', 0, array['person:alice', 'session:' || $2])`, message, hush.session)
		const messages = `select count(*) from messages where id = '00000000-0000-4000-8000-00000000d101'`
		const nodes = `select count(*) from graph_nodes where kind = 'message' and id = '00000000-0000-4000-8000-00000000d101'`
		if hidden, hiddenNode := countAs(t, bobSees, messages), countAs(t, bobSees, nodes); hidden != 0 || hiddenNode != 0 {
			t.Errorf("bob, neither sender nor recipient, reads the message %d times and its node %d, want neither", hidden, hiddenNode)
		}
		if seen, seenNode := countAs(t, aliceSees, messages), countAs(t, aliceSees, nodes); seen != 1 || seenNode != 1 {
			t.Errorf("alice, its sender, reads the message %d times and its node %d, want each once", seen, seenNode)
		}
	})

	t.Run("a_message_whose_node_is_not_written_yet_passes_its_writer_by_the_canonical_login", func(t *testing.T) {
		// A message on no issue whose node is not written yet passes by the parties its own author
		// and target give it (dispatch_message_visible), its author a person by the canonical login
		// (dispatch_canonical_login), the one access.Resolve names the viewer's person by
		// (model.CanonicalLogin). This author's login holds a non-ASCII capital, which lower()
		// would fold, and a no-break space after it, which a btrim of ASCII space would keep; the
		// message names no target, so its one party is that person. The writer's viewer, a limited
		// member's, which no other arm of the party rule passes, reads it, and bob's does not.
		const message = `00000000-0000-4000-8000-00000000d201`
		const login = "\u00d6laf@example.com\u00a0"
		seed(t, `insert into messages (id, author, body, target, created_at)
			values ($1, jsonb_build_object('kind', 'user', 'id', $2::text), 'a note no session holds yet', '', now())`, message, login)
		const read = `select count(*) from messages where id = '00000000-0000-4000-8000-00000000d201'`
		writer := model.Viewer{Person: model.CanonicalLogin(login), AnyPrivate: true}
		other := model.Viewer{Person: rlsMember, AnyPrivate: true}
		if seen, hidden := countAs(t, writer, read), countAs(t, other, read); seen != 1 || hidden != 0 {
			t.Errorf("the message %q wrote reads %d times for the writer's viewer %q (want 1) and %d for %s's (want 0)", login, seen, writer.Person, hidden, other.Person)
		}
	})

	// The going rule (dispatch_going_request_visible): a going request about every project ('') or about a
	// key no project holds passes only to its own author, the viewer's caller
	// (dispatch.viewer_credential) compared as goingRunIsTheCallers compares a run's reader with
	// the run's author. Each run is asked through a server whose model searches HUSH's word and
	// OPEN's and answers an item and a text for each hit (rlsGoingAnswerer), while HUSH and VEIL
	// are private.
	issuer := newServiceTokenIssuer(t)
	goingServer := newRLSServer(t, w.database, rlsServerConfig{
		embedder: w.embedder, broker: w.broker, oidc: issuer.verifier(t),
		answerer: rlsGoingAnswerer{queries: []string{rlsWord[rlsHush], rlsWord[rlsOpen]}},
	})
	browserOn := func(login string) rlsSend {
		return func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
			t.Helper()
			return goingServer.as(t, login, method, target, body)
		}
	}
	brokeredOn := func(token string) rlsSend {
		return func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
			t.Helper()
			return goingServer.serve(t, w.caller.presenting(t, method, target, token, body))
		}
	}
	bearerOn := func(token string) rlsSend {
		return func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
			t.Helper()
			return goingServer.bearer(t, token, method, target, body)
		}
	}
	// brokerSession is a broker token of bob's, bound to the world's caller, proving session.
	brokerSession := func(session string) string {
		answer := personScopedTokenAnswer(w.caller.jkt)
		answer.Person, answer.Session = rlsMember, session
		return w.brokerToken(answer)
	}
	// askEvery asks a question about every project as send's caller, who, waits until its run has
	// stored its ending, and answers the run's id.
	askEvery := func(t *testing.T, who string, send rlsSend) string {
		t.Helper()
		asked := send(t, http.MethodPost, "/api/v1/going/requests", map[string]any{"words": "What is going on, asked by " + who + "?", "project": ""})
		if asked.Code != http.StatusCreated {
			t.Fatalf("%s's question about every project: status=%d body=%s, want 201", who, asked.Code, asked.Body.String())
		}
		id := decodeBody[askedRun](t, asked).ID
		goingFrames(t, w.database, id)
		return id
	}
	// readsBack fails t unless send's caller, who, reads the run id back from its stream to its
	// end, or, with reads false, unless it is answered as for a run nobody holds.
	readsBack := func(t *testing.T, who string, send rlsSend, id string, reads bool) {
		t.Helper()
		stream := send(t, http.MethodGet, "/api/v1/going/requests/"+id+"/stream", nil)
		if reads {
			if stream.Code != http.StatusOK || !strings.Contains(stream.Body.String(), "event: "+contracts.GoingEventEnd) {
				t.Errorf("%s's stream of the run %s: status=%d body=%s, want its frames to its end", who, id, stream.Code, cutBody(stream.Body.String()))
			}
			return
		}
		if code, _ := refusalOf(t, stream); stream.Code != http.StatusNotFound || code != apicode.GoingRequestNotFound.V1Name() {
			t.Errorf("%s's stream of the run %s: status=%d body=%s, want 404 %s", who, id, stream.Code, cutBody(stream.Body.String()), apicode.GoingRequestNotFound.V1Name())
		}
	}
	// goingRowsAs is what the request store reads of the run id under a viewer whose caller is
	// credential, while projects are private: its request, its frames and its posts.
	goingRowsAs := func(t *testing.T, credential *model.CallerCredential, id string) [3]int {
		t.Helper()
		var rows [3]int
		viewer := model.Viewer{Open: true, AnyPrivate: true, Credential: credential}
		if err := w.deps.Store.Pool.QueryRow(store.WithViewer(ctx, viewer), `
			select (select count(*) from going_requests where id = $1::uuid), (select count(*) from going_events where request_id = $1::uuid),
				(select count(*) from going_request_posts where request_id = $1::uuid)`, id).Scan(&rows[0], &rows[1], &rows[2]); err != nil {
			t.Fatalf("read the run %s under a viewer: %v", id, err)
		}
		return rows
	}

	t.Run("a_going_run_about_every_project_names_nothing_of_a_project_its_author_cannot_see", func(t *testing.T) {
		// bob does not see HUSH, and alice does. Each asks about every project, and each run's model
		// searches HUSH's word and OPEN's: alice's run finds HUSH's issue and remark, so bob's would
		// find them too were the run's reads, on the copy of the request's context the run keeps
		// (createGoingRequest's context.WithoutCancel), not under his viewer. bob's run's frames and
		// posts name nothing of HUSH and VEIL, and hold OPEN's issue and remark.
		marks := append(slices.Clone(hidden), rlsHush+"-", rlsVeil+"-")
		bobs := askEvery(t, "bob", browserOn(rlsMember))
		frames, posts := goingFrames(t, w.database, bobs), goingPosts(t, w.database, bobs)
		requireNothingHidden(t, "bob's run's frames", frames, marks)
		requireNothingHidden(t, "bob's run's posts", posts, marks)
		requireHolds(t, "bob's run's frames", frames, open.issue)
		requireHolds(t, "bob's run's posts", posts, open.comment)
		alices := askEvery(t, "alice", browserOn(rlsOwner))
		requireHolds(t, "alice's run's frames", goingFrames(t, w.database, alices), hush.issue)
		requireHolds(t, "alice's run's posts", goingPosts(t, w.database, alices), hush.comment)
	})
	t.Run("a_going_request_about_every_project_is_accepted_and_read_back_by_each_credential_kind", func(t *testing.T) {
		for _, kind := range []struct {
			name string
			send rlsSend
		}{
			{"a_person_at_a_browser", browserOn(rlsMember)},
			{"a_broker_session", brokeredOn(brokerSession("ses_0c0c0c0c0c0c"))},
			{"a_personal_token", bearerOn(w.personalToken(t, rlsMember))},
			{"a_workload", bearerOn(issuer.mint(t, serviceTokenAudience))},
		} {
			t.Run(kind.name, func(t *testing.T) {
				readsBack(t, kind.name, kind.send, askEvery(t, kind.name, kind.send), true)
			})
		}
	})
	t.Run("a_going_request_about_every_project_passes_only_to_its_author", func(t *testing.T) {
		// alice's personal token asks about every project. Every other credential, a personal token
		// of another owner and the deployment's shared token among them, is answered as for a run
		// nobody holds, and reads neither the request nor its frames and posts under row security.
		run := askEvery(t, "alice's personal token", bearerOn(w.personalToken(t, rlsOwner)))
		if own := goingRowsAs(t, goingAuthorOf(t, w.database, run), run); own[0] != 1 || own[1] == 0 || own[2] == 0 {
			t.Fatalf("alice's personal token reads [the request, its frames, its posts] of its own run %v times, want the request and some of each", own)
		}
		for _, other := range []struct {
			name       string
			send       rlsSend
			credential *model.CallerCredential
		}{
			{"bob's personal token", bearerOn(w.personalToken(t, rlsMember)), &model.CallerCredential{Kind: "session", Owner: new(rlsMember)}},
			{"the deployment's shared token", bearerOn("agent-token"), &model.CallerCredential{}},
			{"alice at a browser", browserOn(rlsOwner), &model.CallerCredential{Kind: "user", ID: rlsOwner}},
			{"a broker session of bob's", brokeredOn(brokerSession("ses_0d0d0d0d0d0d")), &model.CallerCredential{Kind: "session", ID: "ses_0d0d0d0d0d0d", Owner: new(rlsMember)}},
			{"a workload", bearerOn(issuer.mint(t, serviceTokenAudience)), &model.CallerCredential{Service: new(serviceTokenSubject)}},
		} {
			readsBack(t, other.name, other.send, run, false)
			if rows := goingRowsAs(t, other.credential, run); rows != [3]int{} {
				t.Errorf("%s reads [the request, its frames, its posts] of alice's personal token's run %v times, want none", other.name, rows)
			}
		}
	})
	t.Run("a_going_run_is_read_back_only_as_SameCredential_decides", func(t *testing.T) {
		// bob at a browser and bob's personal token do not read each other's run; two broker
		// sessions of bob's with different ids do not read each other's run; two personal tokens of
		// bob's each read the other's run, as on main. Each reader's credential is the author its
		// own run records, which is the caller its viewer carried.
		type credential struct {
			name string
			send rlsSend
			run  string
		}
		browser := &credential{name: "bob at a browser", send: browserOn(rlsMember)}
		first := &credential{name: "bob's first personal token", send: bearerOn(w.personalToken(t, rlsMember))}
		second := &credential{name: "bob's second personal token", send: bearerOn(w.personalToken(t, rlsMember))}
		sessionA := &credential{name: "bob's broker session ses_0a0a0a0a0a0a", send: brokeredOn(brokerSession("ses_0a0a0a0a0a0a"))}
		sessionB := &credential{name: "bob's broker session ses_0b0b0b0b0b0b", send: brokeredOn(brokerSession("ses_0b0b0b0b0b0b"))}
		for _, asker := range []*credential{browser, first, second, sessionA, sessionB} {
			asker.run = askEvery(t, asker.name, asker.send)
		}
		for _, pair := range []struct {
			reader, author *credential
			reads          bool
		}{
			{first, browser, false}, {browser, first, false},
			{sessionB, sessionA, false}, {sessionA, sessionB, false},
			{second, first, true}, {first, second, true},
		} {
			readsBack(t, pair.reader.name, pair.reader.send, pair.author.run, pair.reads)
			if rows := goingRowsAs(t, goingAuthorOf(t, w.database, pair.reader.run), pair.author.run); (rows[0] == 1) != pair.reads || (rows[1] > 0) != pair.reads {
				t.Errorf("%s reads [the request, its frames, its posts] of %s's run %v times under row security, want them read %t", pair.reader.name, pair.author.name, rows, pair.reads)
			}
		}
	})
	t.Run("the_going_author_rule_answers_as_goingRunIsTheCallers", func(t *testing.T) {
		// Every author and caller of every credential kind, logins in another case or with white
		// space around them, a sign that Postgres's lower() would fold and model.CanonicalLogin does
		// not, and session ids and workloads that differ in one byte: under dispatch_app the rule's
		// answer for a run about every project is goingRunIsTheCallers' for each pair.
		// A missing project fails for every pair; with the caller's credential ''
		// or never set, no author passes, the viewer's person and session notwithstanding.
		actors := []model.Actor{
			{Kind: "user", ID: "bob"}, {Kind: "user", ID: " Bob\t"}, {Kind: "user", ID: "\u00a0BOB\u3000"},
			{Kind: "user", ID: "kate"}, {Kind: "user", ID: "\u212aate"}, {Kind: "user", ID: "bob", Owner: new("bob")},
			{Kind: "session", ID: "ses_a1"}, {Kind: "session", ID: "SES_A1"}, {Kind: "session", ID: " ses_a1"},
			{Kind: "session", ID: "ses_a1", Owner: new("bob")}, {Kind: "session", ID: "ses_b2", Owner: new("bob")},
			{Kind: "session", Owner: new("bob")}, {Kind: "session", Owner: new(" BOB\u2003")}, {Kind: "session", Owner: new("carol")},
			{Kind: "session", Owner: new("")},
			{Service: new("system:serviceaccount:legion:worker")}, {Service: new("system:serviceaccount:legion:Worker")},
			{},
		}
		authors := make([]string, len(actors))
		for index, actor := range actors {
			encoded, err := json.Marshal(actor)
			if err != nil {
				t.Fatalf("encode %+v: %v", actor, err)
			}
			authors[index] = string(encoded)
		}
		const rule = `select array_agg(dispatch_going_request_visible($2, author::jsonb) order by at)
			from unnest($1::text[]) with ordinality as listed (author, at)`
		for _, project := range []string{"", rlsMissingProject} {
			for _, caller := range actors {
				var answers []bool
				viewer := model.Viewer{Open: true, AnyPrivate: true, Credential: model.CallerCredentialOf(caller)}
				if err := w.deps.Store.Pool.QueryRow(store.WithViewer(ctx, viewer), rule, authors, project).Scan(&answers); err != nil {
					t.Fatalf("ask the going rule as %+v: %v", caller, err)
				}
				for index, author := range actors {
					if want := project == "" && goingRunIsTheCallers(author, caller); answers[index] != want {
						t.Errorf("the going rule answers %t for a run about %q of %s read by %+v, want %t as goingRunIsTheCallers answers",
							answers[index], project, authors[index], *model.CallerCredentialOf(caller), want)
					}
				}
			}
		}

		// The caller's credential '' (a viewer that carries none) and never set (a connection of its
		// own, on which no transaction set it), with the viewer's person bob and session ses_a1.
		var answers []bool
		if err := w.deps.Store.Pool.QueryRow(store.WithViewer(ctx, model.Viewer{Person: "bob", Session: "ses_a1", Open: true, AnyPrivate: true}),
			rule, authors, "").Scan(&answers); err != nil {
			t.Fatalf("ask the going rule with the credential '': %v", err)
		}
		if slices.Contains(answers, true) {
			t.Errorf("with the credential '' the going rule passes the authors %v of %v, want none", answers, authors)
		}
		connection, err := pgx.ConnectConfig(ctx, w.database.Pool.Config().ConnConfig.Copy())
		if err != nil {
			t.Fatalf("open a connection of its own: %v", err)
		}
		defer connection.Close(ctx)
		tx, err := connection.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer tx.Rollback(ctx)
		// Every viewer setting but dispatch.viewer_credential, which this case leaves unset
		// on purpose: it is the reader's answer with the credential never set that it holds.
		if _, err := tx.Exec(ctx, `select set_config('role', 'dispatch_app', true), set_config('dispatch.viewer_sees', '', true),
			set_config('dispatch.viewer_person', 'bob', true), set_config('dispatch.viewer_open', 'true', true),
			set_config('dispatch.viewer_session', 'ses_a1', true), set_config('dispatch.viewer_private', 'true', true)`); err != nil {
			t.Fatalf("send every setting but the credential: %v", err)
		}
		var unset bool
		if err := tx.QueryRow(ctx, `select dispatch_viewer_credential() is null, (`+rule+`)`, authors, "").Scan(&unset, &answers); err != nil {
			t.Fatalf("ask the going rule with the credential unset: %v", err)
		}
		if !unset || slices.Contains(answers, true) {
			t.Errorf("with the credential never set the reader answers null %t and the going rule passes the authors %v of %v, want null and none", unset, answers, authors)
		}

		// The rule compares each login by dispatch_canonical_login, the one login fold of the rules,
		// whose body is graphcensus.CanonicalLoginSQL (store.TestDispatchCanonicalLoginIsCanonicalLoginSQL),
		// and by no second spelling of it.
		var source string
		if err := w.database.Pool.QueryRow(ctx, `select prosrc from pg_proc where proname = 'dispatch_going_request_visible' and pronamespace = 'public'::regnamespace`).Scan(&source); err != nil {
			t.Fatalf("read dispatch_going_request_visible: %v", err)
		}
		logins := []string{"coalesce($2->>'id', '')", "coalesce(caller.credential->>'id', '')", "$2->>'owner'", "caller.credential->>'owner'"}
		for _, login := range logins {
			if folded := "public.dispatch_canonical_login(" + login + ")"; !strings.Contains(source, folded) {
				t.Errorf("dispatch_going_request_visible does not compare %s as dispatch_canonical_login folds it (%s):\n%s", login, folded, source)
			}
		}
		if folds := strings.Count(source, "dispatch_canonical_login("); folds != len(logins) || strings.Contains(source, "translate(") {
			t.Errorf("dispatch_going_request_visible folds a login %d times, want the %d of dispatch_canonical_login and no other spelling:\n%s", folds, len(logins), source)
		}
	})

	// What a write cites: while HUSH is private, bob writes a visible issue's spec
	// and a remark on it, each citing a key nobody holds, HUSH-1, which he does not see, and
	// OPEN-1, which he does. Each write succeeds and answers as on main, naming nothing of HUSH:
	// the reference rows and the spec's mention tuples a write derives from its own text are
	// written as the owner inside its transaction (store.QueueAsOwner). Bob reads OPEN-1's
	// citation alone, alice, who sees HUSH, reads the backlink HUSH-1 gains, and once bob edits
	// the citations out that backlink is gone.
	t.Run("a_write_citing_a_missing_a_hidden_and_a_visible_issue_succeeds_and_its_edit_drops_the_hidden_backlink", func(t *testing.T) {
		cites := "The missing dispatch://" + rlsMissingIssue + ".\n\nThe hidden dispatch://" + hush.issue + ".\n\nThe visible dispatch://" + open.issue + ".\n"
		filed := bob(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": rlsOpen, "title": "Bob's citing issue", "spec": "# Spec\n\n" + cites, "force": true})
		if filed.Code != http.StatusCreated {
			t.Fatalf("bob's issue whose spec cites %s, %s and %s: status=%d body=%s, want 201", rlsMissingIssue, hush.issue, open.issue, filed.Code, cutBody(filed.Body.String()))
		}
		requireNothingHidden(t, "bob's answer to the issue he filed", filed.Body.String(), hidden)
		issue := decodeBody[model.Issue](t, filed)
		commented := bob(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Bob's citations.\n\n" + cites})
		if commented.Code != http.StatusCreated {
			t.Fatalf("bob's remark on %s citing %s, %s and %s: status=%d body=%s, want 201", issue.Key, rlsMissingIssue, hush.issue, open.issue, commented.Code, cutBody(commented.Body.String()))
		}
		requireNothingHidden(t, "bob's answer to his remark", commented.Body.String(), hidden)
		remark := decodeBody[model.Comment](t, commented).ID
		awaitSettledDocuments(t, w.database)

		const stored = `select count(*) from refs where from_kind = $1 and from_id = $2 and to_kind = 'issue' and to_id = any($3)`
		citedKeys := []string{rlsMissingIssue, hush.issue, open.issue}
		sources := []struct{ what, kind, id, ref string }{
			{"spec", "artifact", issue.PrimaryArtifactID, "dispatch://" + issue.Key + "/spec"},
			{"remark", "comment", remark, "dispatch://" + issue.Key + "/comment/" + remark},
		}
		for _, source := range sources {
			if held := countAs(t, aliceSees, stored, source.kind, source.id, citedKeys); held != 2 {
				t.Errorf("alice reads %d of the references bob's %s holds to %v, want the 2 to the issues she sees", held, source.what, citedKeys)
			}
			var held int
			if err := w.database.Pool.QueryRow(ctx, stored, source.kind, source.id, citedKeys).Scan(&held); err != nil || held != 3 {
				t.Errorf("bob's %s holds %d reference rows to %v (%v), want all 3, as on main", source.what, held, citedKeys, err)
			}
			response := bob(t, http.MethodGet, "/api/v1/references?from="+url.QueryEscape(source.ref), nil)
			if response.Code != http.StatusOK {
				t.Fatalf("bob's read of what his %s cites: status=%d body=%s", source.what, response.Code, cutBody(response.Body.String()))
			}
			var issues []string
			for _, edge := range decodeBody[model.GraphReferences](t, response).Edges {
				if edge.Node.Kind == "issue" && slices.Contains(citedKeys, edge.Node.ID) && !slices.Contains(issues, edge.Node.ID) {
					issues = append(issues, edge.Node.ID)
				}
			}
			if !slices.Equal(issues, []string{open.issue}) {
				t.Errorf("bob reads his %s citing the issues %v, want %s alone", source.what, issues, open.issue)
			}
		}
		backlinks := func(t *testing.T) string {
			t.Helper()
			return w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/references?to="+url.QueryEscape("dispatch://"+hush.issue), nil, http.StatusOK).Body.String()
		}
		held := backlinks(t)
		requireHolds(t, "alice's backlinks of "+hush.issue, held, remark)
		requireHolds(t, "alice's backlinks of "+hush.issue, held, issue.PrimaryArtifactID)
		// The spec's blocks' links to HUSH-1 the store asserts now, as alice reads them.
		const assertedLinks = `select count(*) from (
			select distinct on (t.from_id, t.kind) t.asserted from graph_tuples t
			where t.from_kind = 'block' and t.to_kind = 'issue' and t.to_id = $2
			  and t.from_id like (select a.ref_key from artifacts a where a.id = $1::uuid) || '#%'
			order by t.from_id, t.kind, t.seq desc) current
			where current.asserted`
		if links := countAs(t, aliceSees, assertedLinks, issue.PrimaryArtifactID, hush.issue); links == 0 {
			t.Errorf("alice reads no link of bob's spec's blocks to %s while the spec cites it", hush.issue)
		}

		edited := bob(t, http.MethodPatch, "/api/v1/comments/"+remark, map[string]any{"body": "Bob's citations, withdrawn."})
		if edited.Code != http.StatusOK {
			t.Fatalf("bob's edit of his remark: status=%d body=%s, want 200", edited.Code, cutBody(edited.Body.String()))
		}
		ops := []map[string]any{}
		for _, key := range citedKeys {
			ops = append(ops, map[string]any{"op": "replace", "find": "dispatch://" + key + ".", "with": "issue, uncited."})
		}
		if specEdit := bob(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{"ops": ops}); specEdit.Code/100 != 2 {
			t.Fatalf("bob's edit of his spec: status=%d body=%s", specEdit.Code, cutBody(specEdit.Body.String()))
		}
		awaitSettledDocuments(t, w.database)
		for _, source := range sources {
			var left int
			if err := w.database.Pool.QueryRow(ctx, stored, source.kind, source.id, citedKeys).Scan(&left); err != nil || left != 0 {
				t.Errorf("bob's %s, its citations edited out, still holds %d reference rows to %v (%v), want none", source.what, left, citedKeys, err)
			}
		}
		held = backlinks(t)
		if strings.Contains(held, remark) || strings.Contains(held, issue.PrimaryArtifactID) {
			t.Errorf("alice's backlinks of %s still name bob's remark or spec once he edited the citations out: %s", hush.issue, cutBody(held))
		}
		if links := countAs(t, aliceSees, assertedLinks, issue.PrimaryArtifactID, hush.issue); links != 0 {
			t.Errorf("alice reads %d links of bob's spec's blocks to %s once he edited the citation out, want none", links, hush.issue)
		}
	})
	// Bare issue keys resolve existence as the owner on every path (Reader.Issues), matching
	// dispatch:// and the re-index paths: editing a bare-key comment written while the target's
	// project was public keeps its refs row after the project turns private, writing a bare key
	// while the project is private stores the same row as dispatch://, and bob's write answer and
	// reads afterwards are identical whether the bare key names a hidden issue or no issue at all.
	t.Run("a_bare_issue_key_keeps_its_row_across_privacy_and_answers_as_missing_to_a_blind_writer", func(t *testing.T) {
		const targetProject = "VEILED"
		w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": targetProject, "name": "The VEILED project"}, http.StatusCreated)
		target := createdIssue(t, "file VEILED's issue", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": targetProject, "title": "The veiled target", "force": true,
		})).Key
		// While VEILED is public, bob writes a bare-key comment on OPEN's issue.
		created := bob(t, http.MethodPost, "/api/v1/issues/"+open.issue+"/comments", map[string]any{
			"body": "Written while public: see " + target + ".",
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("bob's bare-key comment while %s is public: status=%d body=%s", targetProject, created.Code, cutBody(created.Body.String()))
		}
		preComment := decodeBody[model.Comment](t, created).ID
		const hasRef = `select count(*) from refs where from_kind = 'comment' and from_id = $1 and to_kind = 'issue' and to_id = $2`
		var before int
		if err := w.database.Pool.QueryRow(ctx, hasRef, preComment, target).Scan(&before); err != nil || before != 1 {
			t.Fatalf("before %s turns private, bob's bare-key comment holds %d refs to %s (%v), want 1", targetProject, before, target, err)
		}
		// VEILED becomes private, bob is not listed, and bob fixes a typo in the comment.
		makeRLSPrivate(t, w.database, w.deps.Events, targetProject)
		edited := bob(t, http.MethodPatch, "/api/v1/comments/"+preComment, map[string]any{
			"body": "Edited after private: still see " + target + ".",
		})
		if edited.Code != http.StatusOK {
			t.Fatalf("bob's edit of his bare-key comment after %s turned private: status=%d body=%s", targetProject, edited.Code, cutBody(edited.Body.String()))
		}
		var after int
		if err := w.database.Pool.QueryRow(ctx, hasRef, preComment, target).Scan(&after); err != nil || after != 1 {
			t.Errorf("after bob edited his comment while %s is private, refs to %s = %d (%v), want 1 kept", targetProject, target, after, err)
		}
		aliceBacklinks := w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/references?to="+url.QueryEscape("dispatch://"+target), nil, http.StatusOK).Body.String()
		requireHolds(t, "alice's backlinks of "+target+" after bob's edit", aliceBacklinks, preComment)

		// While HUSH is private, a bare HUSH-1 from bob stores the same row as dispatch://HUSH-1.
		bareWrite := bob(t, http.MethodPost, "/api/v1/issues/"+open.issue+"/comments", map[string]any{
			"body": "Bare citation of " + hush.issue + ".",
		})
		if bareWrite.Code != http.StatusCreated {
			t.Fatalf("bob's bare %s comment: status=%d body=%s", hush.issue, bareWrite.Code, cutBody(bareWrite.Body.String()))
		}
		bareID := decodeBody[model.Comment](t, bareWrite).ID
		fullWrite := bob(t, http.MethodPost, "/api/v1/issues/"+open.issue+"/comments", map[string]any{
			"body": "Full citation of dispatch://" + hush.issue + ".",
		})
		if fullWrite.Code != http.StatusCreated {
			t.Fatalf("bob's dispatch://%s comment: status=%d body=%s", hush.issue, fullWrite.Code, cutBody(fullWrite.Body.String()))
		}
		fullID := decodeBody[model.Comment](t, fullWrite).ID
		var bareCount, fullCount int
		if err := w.database.Pool.QueryRow(ctx, hasRef, bareID, hush.issue).Scan(&bareCount); err != nil {
			t.Fatalf("count bare ref: %v", err)
		}
		if err := w.database.Pool.QueryRow(ctx, hasRef, fullID, hush.issue).Scan(&fullCount); err != nil {
			t.Fatalf("count full ref: %v", err)
		}
		if bareCount != 1 || fullCount != 1 {
			t.Errorf("stored refs to %s: bare=%d dispatch://=%d, want 1 and 1", hush.issue, bareCount, fullCount)
		}

		// Bob's write answer and every read he makes afterwards are identical whether the bare
		// key names a hidden issue (HUSH-1) or a key no issue holds (HUSH-999).
		const nonexistent = "HUSH-999"
		missingWrite := bob(t, http.MethodPost, "/api/v1/issues/"+open.issue+"/comments", map[string]any{
			"body": "Bare citation of " + nonexistent + ".",
		})
		if missingWrite.Code != http.StatusCreated {
			t.Fatalf("bob's bare %s comment: status=%d body=%s", nonexistent, missingWrite.Code, cutBody(missingWrite.Body.String()))
		}
		missingID := decodeBody[model.Comment](t, missingWrite).ID
		var missingCount int
		if err := w.database.Pool.QueryRow(ctx, hasRef, missingID, nonexistent).Scan(&missingCount); err != nil || missingCount != 0 {
			t.Errorf("stored refs to nonexistent bare key %s = %d (%v), want 0", nonexistent, missingCount, err)
		}

		// Each write has its own events, so only the values of write_recipients.event_ids differ:
		// each id is named by its place, and the array's presence and length stay compared, so an
		// extra event the hidden citation caused still fails the row.
		normalize := func(body, id, key string) *httptest.ResponseRecorder {
			s := strings.ReplaceAll(body, id, "COMMENT-ID")
			s = strings.ReplaceAll(s, key, "CITED-KEY")
			var answer map[string]any
			if err := json.Unmarshal([]byte(s), &answer); err != nil {
				t.Fatalf("decode bob's write answer: %v: %s", err, cutBody(s))
			}
			if recipients, ok := answer["write_recipients"].(map[string]any); ok {
				if ids, ok := recipients["event_ids"].([]any); ok {
					for place := range ids {
						ids[place] = fmt.Sprintf("EVENT-%d", place)
					}
				}
			}
			encoded, err := json.Marshal(answer)
			if err != nil {
				t.Fatalf("encode bob's write answer: %v", err)
			}
			return &httptest.ResponseRecorder{Code: http.StatusOK, Body: bytes.NewBuffer(encoded)}
		}
		commentVolatile := []volatileMember{
			{"created_at", "distinct write times"},
			{"updated_at", "distinct write times"},
		}
		if diff := allPublicDifference(
			normalize(bareWrite.Body.String(), bareID, hush.issue),
			normalize(missingWrite.Body.String(), missingID, nonexistent),
			commentVolatile,
		); diff != "" {
			t.Errorf("bob's write answer for bare %s differs from bare %s: %s", hush.issue, nonexistent, diff)
		}
		// Bob reads back each comment and its outbound references, each the same for either key,
		// and the issue's references and events, which name nothing hidden. Among those events,
		// each comment's comment.created is the same for either key, references_changed included:
		// the write names the issue a bare key cites only when bob sees that issue. Every read must
		// answer 200, since normalize answers 200 for any body.
		readOK := func(target string) *httptest.ResponseRecorder {
			t.Helper()
			return w.asOK(t, rlsMember, http.MethodGet, target, nil, http.StatusOK)
		}
		bareRead := readOK("/api/v1/comments/" + bareID)
		missingRead := readOK("/api/v1/comments/" + missingID)
		if diff := allPublicDifference(
			normalize(bareRead.Body.String(), bareID, hush.issue),
			normalize(missingRead.Body.String(), missingID, nonexistent),
			[]volatileMember{{"comment.created_at", "distinct write times"}, {"comment.updated_at", "distinct write times"}},
		); diff != "" {
			t.Errorf("bob's read of his bare %s comment differs from bare %s: %s", hush.issue, nonexistent, diff)
		}
		bareOut := readOK("/api/v1/references?from=" + url.QueryEscape("dispatch://"+open.issue+"/comment/"+bareID))
		missingOut := readOK("/api/v1/references?from=" + url.QueryEscape("dispatch://"+open.issue+"/comment/"+missingID))
		if diff := allPublicDifference(
			normalize(bareOut.Body.String(), bareID, hush.issue),
			normalize(missingOut.Body.String(), missingID, nonexistent),
			[]volatileMember{{"as_of", "distinct read times"}, {"node.made_at", "distinct write times"}, {"node.changed_at", "distinct write times"}},
		); diff != "" {
			t.Errorf("bob's outbound references for bare %s differ from bare %s: %s", hush.issue, nonexistent, diff)
		}
		bareRefs := readOK("/api/v1/issues/" + open.issue + "/references")
		requireNothingHidden(t, "bob's issue references after bare "+hush.issue, bareRefs.Body.String(), hidden)
		// The newest events first, so the page holds the two comments' events however long the
		// issue's log has grown.
		eventsRead := readOK("/api/v1/issues/" + open.issue + "/events?order=desc")
		requireNothingHidden(t, "bob's issue events after bare "+hush.issue, eventsRead.Body.String(), hidden)
		issueEvents := decodeBody[[]json.RawMessage](t, eventsRead)
		// createdEvent is commentID's comment.created among bob's events.
		createdEvent := func(commentID string) string {
			t.Helper()
			for _, event := range issueEvents {
				var head struct {
					Type    string `json:"type"`
					Payload struct {
						ID string `json:"id"`
					} `json:"payload"`
				}
				if err := json.Unmarshal(event, &head); err != nil {
					t.Fatalf("decode an event of %s: %v", open.issue, err)
				}
				if head.Type == "comment.created" && head.Payload.ID == commentID {
					return string(event)
				}
			}
			t.Fatalf("bob's events of %s hold no comment.created of %s: %s", open.issue, commentID, cutBody(eventsRead.Body.String()))
			return ""
		}
		bareEvent, missingEvent := createdEvent(bareID), createdEvent(missingID)
		if diff := allPublicDifference(
			normalize(bareEvent, bareID, hush.issue),
			normalize(missingEvent, missingID, nonexistent),
			[]volatileMember{
				{"id", "distinct events"},
				{"seq", "distinct places in the issue's log"},
				{"created_at", "distinct write times"},
				{"payload.created_at", "distinct write times"},
				{"payload.updated_at", "distinct write times"},
			},
		); diff != "" {
			t.Errorf("bob's comment.created for bare %s differs from bare %s: %s\nthe event for bare %s: %s", hush.issue, nonexistent, diff, hush.issue, cutBody(bareEvent))
		}
	})
	// The approval carry answers an open approval request in its approver's name, inside the
	// request of whoever uploads the approved text again (docs.CarryUploadedApproval,
	// answerApprovalAsk), so the answer's person node and its answered_by and decided_by tuples
	// name a person that writer may not see. vera, a full member no list names, approves SEAL's
	// spec while SEAL is public; the agent's edit stales the approval and alice requests approval
	// of that version; SEAL turns private, listing lena, who then uploads the approved text. The
	// settle appends the answerer's facts as the owner (graphstore.UncausedTuple.ToActor), so
	// the upload is lena's own write and succeeds, and each viewer then reads those facts as its
	// rules read them. It lists lena on a project of its own, so it stands after every row that
	// reads what she sees.
	t.Run("a_limited_members_upload_of_the_approved_text_answers_the_request_in_the_name_of_an_approver_she_does_not_see", func(t *testing.T) {
		const project, approver = "SEAL", "vera"
		seed(t, `insert into people (email, member_kind) values ($1, 'full')`, approver)
		w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The SEAL project"}, http.StatusCreated)
		issue := createdIssue(t, "file SEAL's issue", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "The sealed plan", "spec": restoreSpec, "force": true,
		}))
		spec := issue.PrimaryArtifactID
		waitForArtifactVersion(t, w.handler, spec, 1)
		if review := decodeBody[model.ArtifactReview](t, w.asOK(t, approver, http.MethodPost, "/api/v1/artifacts/"+spec+"/reviews",
			map[string]any{"state": "approved"}, http.StatusCreated)); review.Version != 1 {
			t.Fatalf("vera's review = %#v, want an approval of version 1", review)
		}
		reviseDocument(t, w.handler, spec, "behind a flag.", "behind a flag and a canary.", 2)
		request := decodeBody[struct {
			Ask carriedAsk `json:"ask"`
		}](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests", nil, http.StatusCreated)).Ask
		if request.Approval.Version != 2 || request.Approval.Approved == nil || request.Approval.Approved.Version != 1 {
			t.Fatalf("request = %#v, want one at version 2 following vera's approval of version 1", request.Approval)
		}
		listOnProject(t, w.database, project, "person", rlsGrouped)
		makeRLSPrivate(t, w.database, w.deps.Events, project)

		uploaded := w.as(t, rlsGrouped, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"name": "spec.md", "content": versionMarkdown(t, w.handler, spec, 1), "precondition": uploadBase(t, w.handler, spec),
		})
		if uploaded.Code != http.StatusCreated {
			t.Fatalf("lena's upload of the approved text under the open request: status=%d body=%s, want 201", uploaded.Code, cutBody(uploaded.Body.String()))
		}
		if answered := readBlockAsk(t, w.handler, request.ID); answered.State != "answered" || answered.Answer == nil || answered.Answer.User != approver {
			t.Fatalf("the request after lena's upload = state %q answer %#v, want answered in vera's name", answered.State, answered.Answer)
		}
		ownerCount := func(t *testing.T, sql string, args ...any) int {
			t.Helper()
			var count int
			if err := w.database.Pool.QueryRow(ctx, sql, args...).Scan(&count); err != nil {
				t.Fatalf("count as the owner: %v", err)
			}
			return count
		}
		const answerer = `select count(*) from graph_tuples
			where from_kind = 'ask' and from_id = $1 and kind = $2 and to_kind = 'person' and to_id = $3 and asserted`
		if stored := ownerCount(t, answerer, request.ID, "answered_by", approver); stored != 1 {
			t.Errorf("the request's node holds %d answered_by tuples to vera, want 1", stored)
		}
		// The answer made vera's node and moved it onto its event: a node the move missed would
		// keep the node write's mark, a negative source_event.
		if made := ownerCount(t, `select count(*) from graph_nodes where kind = 'person' and id = $1 and source_event > 0`, approver); made != 1 {
			t.Errorf("the store holds %d person nodes of vera caused by an event, want 1", made)
		}

		t.Run("a_viewer_who_does_not_see_the_approver_or_the_project_reads_no_answerer_fact", func(t *testing.T) {
			lenaSees := model.Viewer{Person: rlsGrouped, Sees: []string{rlsHush, project}, AnyPrivate: true}
			unaSees := model.Viewer{Person: rlsUnlisted, AnyPrivate: true}
			// alice owns SEAL, which aliceSees, written before SEAL was, does not name.
			aliceSeesSeal := model.Viewer{Person: rlsOwner, Open: true, Sees: []string{rlsHush, rlsList, rlsOpen, project, rlsVeil}, AnyPrivate: true}
			const facts = `select count(*) from graph_tuples
				where from_kind = 'ask' and from_id = $1 and kind in ('answered_by', 'decided_by') and to_kind = 'person' and to_id = $2`
			const node = `select count(*) from graph_nodes where kind = 'person' and id = $1`
			for _, read := range []struct {
				who          string
				viewer       model.Viewer
				facts, nodes int
			}{
				{"lena, who sees SEAL and not vera,", lenaSees, 0, 0},
				{"una, who sees neither SEAL nor vera,", unaSees, 0, 0},
				{"bob, an open member who does not see SEAL,", bobSees, 0, 1},
				{"alice, who sees SEAL and vera,", aliceSeesSeal, 2, 1},
			} {
				got := []int{countAs(t, read.viewer, facts, request.ID, approver), countAs(t, read.viewer, node, approver)}
				if want := []int{read.facts, read.nodes}; !slices.Equal(got, want) {
					t.Errorf("%s reads [the request's answered_by and decided_by tuples to vera; vera's person node] %v, want %v", read.who, got, want)
				}
			}
		})
	})

	// The reads of an ask's events at a cut (asof.AskEventsAtCut: an ask's edits and answers, the
	// asks' opening events, a copied ask's history and a session's answers at a cut) read each ask
	// by its id under the viewer's row security before its events: an id of an ask of a project
	// the viewer does not see names no event, as an id no ask holds names none, and an ask the
	// viewer sees names its events at the cut.
	t.Run("an_asks_events_at_a_cut_hold_no_hidden_ask", func(t *testing.T) {
		cut := asof.CutAt(databaseNow(t, w.database.Pool).UTC())
		events := `select count(*) from ` + asof.AskEventsAtCut("$1::text[]", cut.Literal())
		for _, read := range []struct {
			who    string
			viewer model.Viewer
			ask    string
			some   bool
		}{
			{"bob, of HUSH's ask,", bobSees, hush.ask, false},
			{"bob, of an ask nobody holds,", bobSees, missingUUID(), false},
			{"bob, of OPEN's ask,", bobSees, open.ask, true},
			{"alice, of HUSH's ask,", aliceSees, hush.ask, true},
		} {
			if got := countAs(t, read.viewer, events, []string{read.ask}); (got > 0) != read.some {
				t.Errorf("%s reads %d of its events at a cut of now, want some: %t", read.who, got, read.some)
			}
		}
	})

	// A keyword search at a cut keeps a version its words match only where that version held at
	// the cut (store.TextVersions.Holds): it reads the version under the viewer's row security, and
	// its item's later version at the cut through dispatch_text_version_later_at, keyed by the
	// version's row. OPEN's and HUSH's remarks each take an edit before the cut, so each has a
	// version at the cut and an earlier one that it replaced: bob, who does not see HUSH, reads
	// neither of HUSH's, so no later version of HUSH's remark reaches him, as none of a remark
	// nobody holds does; of OPEN's he reads the one that holds and one it replaced; alice reads
	// HUSH's as bob reads OPEN's.
	t.Run("a_keyword_versions_later_version_at_a_cut_stays_hidden_with_its_project", func(t *testing.T) {
		alice := w.browser(rlsOwner)
		for _, content := range []rlsContent{open, hush} {
			target := "/api/v1/comments/" + content.comment
			body := map[string]any{"body": fmt.Sprintf("A %s %s remark, edited.", content.word, rlsCommonWord)}
			if response := alice(t, http.MethodPatch, target, body); response.Code != http.StatusOK {
				t.Fatalf("alice's PATCH %s: status=%d body=%s", target, response.Code, cutBody(response.Body.String()))
			}
		}
		at := databaseNow(t, w.database.Pool).UTC()
		fillTextVersionsPast(t, w.database, asof.CutAt(at))
		versions := store.TextVersions{Cut: at}
		started := `select count(*) from public.search_text_versions v where v.kind = 'comment' and v.id = $1 and v.started_at <= $2`
		held, replaced := started+` and `+versions.Holds("v"), started+` and not (`+versions.Holds("v")+`)`
		for _, read := range []struct {
			who     string
			viewer  model.Viewer
			comment string
			sees    bool
		}{
			{"bob, of HUSH's remark,", bobSees, hush.comment, false},
			{"bob, of a remark nobody holds,", bobSees, missingUUID(), false},
			{"bob, of OPEN's remark,", bobSees, open.comment, true},
			{"alice, of HUSH's remark,", aliceSees, hush.comment, true},
		} {
			holds, before := countAs(t, read.viewer, held, read.comment, at), countAs(t, read.viewer, replaced, read.comment, at)
			if read.sees && (holds != 1 || before == 0) || !read.sees && (holds != 0 || before != 0) {
				t.Errorf("%s reads %d of its versions that hold at the cut and %d that a later version replaced by it; want 1 and some where it sees the remark, none of either where it does not: %t",
					read.who, holds, before, read.sees)
			}
		}
	})

	// A search at a past time, naming no project and naming one, of keywords and of meaning. The
	// cut is taken first and the keyword index of past text filled after it, so the fill has
	// reached the cut (textversions.FillToHorizon); then OPEN's and HUSH's issues each take a
	// remark, so each issue's updated_at passes the cut and each meaning arm at the cut reads the
	// issue from the viewer's issues shadow (searchAsOfIssueThen). Post rows and the keyword
	// versions they are compared with remain under the viewer's row security too.
	// A search naming one project runs the meaning statement that walks every project's windows
	// while the fill of embeddings.project_key runs, and the one that walks that project's windows
	// alone once it is done (meaningStatementAtACut), so each is run. bob, who does not see HUSH,
	// gets no hit of HUSH or VEIL naming no project, and naming HUSH the answer a project nobody
	// holds gets; alice, who sees HUSH, gets HUSH's issue either way. This row is the function's
	// last, so the remarks and the fill's mark change no other row's world.
	t.Run("a_search_at_a_cut_answers_a_hidden_project_as_a_missing_one", func(t *testing.T) {
		at := databaseNow(t, w.database.Pool).UTC()
		fillTextVersionsPast(t, w.database, asof.CutAt(at))
		for _, project := range []string{rlsOpen, rlsHush} {
			createThreadComment(t, w.handler, w.content[project].issue, map[string]any{"body": "A remark after the cut."}, rlsOwner)
		}
		cut := url.QueryEscape(at.Format(time.RFC3339Nano))
		alice := w.browser(rlsOwner)
		search := func(t *testing.T, who string, send rlsSend, target string) (*httptest.ResponseRecorder, displaymodel.SearchResponse) {
			t.Helper()
			response := send(t, http.MethodGet, target, nil)
			if response.Code != http.StatusOK {
				t.Fatalf("%s's search %s: status=%d body=%s", who, target, response.Code, cutBody(response.Body.String()))
			}
			return response, decodeBody[displaymodel.SearchResponse](t, response)
		}
		for _, filled := range []bool{false, true} {
			if filled {
				if _, err := w.database.Pool.Exec(ctx, `update embeddings_project_key_backfill set done = true`); err != nil {
					t.Fatalf("mark the fill of embeddings.project_key done: %v", err)
				}
			}
			for _, query := range []struct {
				name, words string
				meaning     bool
			}{{"keywords", rlsCommonWord, false}, {"meaning", rlsMeaningQuery, true}} {
				t.Run(fmt.Sprintf("%s, project_key fill done %t", query.name, filled), func(t *testing.T) {
					target := func(project string) string {
						target := "/api/v1/search/results?q=" + url.QueryEscape(query.words) + "&limit=50&as_of=" + cut
						if project != "" {
							target += "&project=" + project
						}
						return target
					}
					every, found := search(t, "bob", bob, target(""))
					if query.meaning && found.Degraded != "" {
						t.Fatalf("bob's meaning search at the cut answered degraded %q: the meaning leg did not run", found.Degraded)
					}
					requireNothingHidden(t, "bob's search at the cut naming no project", every.Body.String(), hidden)
					requireHolds(t, "bob's search at the cut naming no project", every.Body.String(), open.issue)

					_, hushed := search(t, "bob", bob, target(rlsHush))
					_, missing := search(t, "bob", bob, target(rlsMissingProject))
					if !slices.EqualFunc(hushed.Results, missing.Results, func(a, b displaymodel.SearchResult) bool { return a.ID == b.ID && a.Kind == b.Kind }) ||
						hushed.Total != missing.Total || hushed.Degraded != missing.Degraded {
						t.Errorf("bob's search at the cut naming HUSH answers %d results of %d (degraded %q), naming %s %d of %d (degraded %q): want one answer",
							len(hushed.Results), hushed.Total, hushed.Degraded, rlsMissingProject, len(missing.Results), missing.Total, missing.Degraded)
					}

					for _, project := range []string{"", rlsHush} {
						named := "no project"
						if project != "" {
							named = project
						}
						seen, _ := search(t, "alice", alice, target(project))
						requireHolds(t, "alice's search at the cut naming "+named, seen.Body.String(), hush.issue)
					}
				})
			}
		}
	})
}

// embeddingsWaiter is a backend of database's own database that waits for a lock on embeddings,
// 0 where none does. On a search's path only the meaning statement reads that table
// (holdMeaningStatements).
func embeddingsWaiter(t *testing.T, ctx context.Context, database *store.Store) int {
	t.Helper()
	var pid int
	err := database.Pool.QueryRow(ctx, `
		select l.pid from pg_locks l
		 where not l.granted and l.relation = 'embeddings'::regclass
		   and l.database = (select oid from pg_database where datname = current_database())
		 limit 1`).Scan(&pid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the waiters on embeddings: %v", err)
	}
	return pid
}

// rlsGoingAnswerer is the model of the going rows of TestDispatchRLSReadsWritesAndSearch: it
// searches each of its queries through the run's search, reads the bodies of what each found
// through the run's body read, which records the comments and messages among them as the run's
// posts, and answers an item frame for each hit and a text frame of each body it read, then its
// end, so a run's frames and posts name what its reads found and nothing else.
type rlsGoingAnswerer struct{ queries []string }

func (a rlsGoingAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	items := 0
	for _, query := range a.queries {
		hits, err := request.Search(ctx, query)
		if err != nil {
			return emit(going.Fault(contracts.GoingErrorAnswerFailed))
		}
		bodies, err := request.Bodies(ctx, hits)
		if err != nil {
			return emit(going.Fault(contracts.GoingErrorAnswerFailed))
		}
		for _, hit := range hits {
			if err := emit(going.Item(hit)); err != nil {
				return err
			}
			items++
			if body, read := bodies[hit.Key()]; read {
				if err := emit(going.Text(body)); err != nil {
					return err
				}
			}
		}
	}
	return emit(going.End(0, items))
}

// goingFrames waits until the going run id has stored its ending and answers every frame it holds,
// one line each, "<name> <data>", read as the owner.
func goingFrames(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	return testwait.Until(t, "the going run "+id+" to store its ending", func() (string, bool) {
		var ended bool
		var frames string
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce(bool_or(name = any($2::text[])), false), coalesce(string_agg(name || ' ' || data::text, E'\n' order by sequence), '')
			from going_events where request_id = $1::uuid
		`, id, []string{contracts.GoingEventEnd, contracts.GoingEventError}).Scan(&ended, &frames); err != nil {
			t.Fatalf("read the going run %s's frames: %v", id, err)
		}
		return frames, ended
	})
}

// goingPosts is the id of every comment and message the going run id recorded as read for its
// model, joined with spaces, read as the owner.
func goingPosts(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	var posts string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(coalesce(comment_id::text, message_id::text), ' '), '') from going_request_posts where request_id = $1::uuid
	`, id).Scan(&posts); err != nil {
		t.Fatalf("read the going run %s's posts: %v", id, err)
	}
	return posts
}

// goingAuthorOf is the caller that asked the going run id as its row records it (the actor the
// POST records, model.Actor.Recorded), which is the credential the caller's viewer carried.
func goingAuthorOf(t *testing.T, database *store.Store, id string) *model.CallerCredential {
	t.Helper()
	var author []byte
	if err := database.Pool.QueryRow(context.Background(), `select author from going_requests where id = $1::uuid`, id).Scan(&author); err != nil {
		t.Fatalf("read the author of the going run %s: %v", id, err)
	}
	var actor model.Actor
	if err := json.Unmarshal(author, &actor); err != nil {
		t.Fatalf("decode the author %s of the going run %s: %v", author, id, err)
	}
	return model.CallerCredentialOf(actor)
}

// requireLookupHidesHush writes writes and reads with read in one transaction the world's request
// store begins under bob's viewer, who does not see HUSH (the begin sends the request
// role and his settings), rolled back at the end: the writes, then the read as the owner
// (setLocalRole), which must read one row or more, and then the read as the request role, which
// must read none. what names the read.
func requireLookupHidesHush(t *testing.T, w *rlsWorld, what string, writes []string, read func(ctx context.Context, tx pgx.Tx) int) {
	t.Helper()
	ctx := context.Background()
	tx, err := w.deps.Store.Pool.Begin(store.WithViewer(ctx, model.Viewer{Person: rlsMember, Open: true, AnyPrivate: true}))
	if err != nil {
		t.Fatalf("begin the transaction of %s under bob's viewer: %v", what, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	setLocalRole(t, tx, "none")
	for _, write := range writes {
		if _, err := tx.Exec(ctx, write); err != nil {
			t.Fatalf("write the rows of %s (%s): %v", what, write, err)
		}
	}
	if owner := read(ctx, tx); owner == 0 {
		t.Fatalf("%s as the owner reads no row, so the read under bob's viewer would show nothing", what)
	}
	setLocalRole(t, tx, store.RequestRole)
	if bob := read(ctx, tx); bob != 0 {
		t.Errorf("%s under bob's viewer, who does not see HUSH, reads %d of HUSH's rows through the owner lookup, want none", what, bob)
	}
}

// lookupRowCount is how many rows statement, bound to arguments, answers on tx.
func lookupRowCount(t *testing.T, ctx context.Context, tx pgx.Tx, statement string, arguments ...any) int {
	t.Helper()
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		t.Fatalf("run %s: %v", statement, err)
	}
	count := 0
	for rows.Next() {
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", statement, err)
	}
	return count
}

// aliceTokenViewer is the viewer of a personal token of alice's whose list names no project, as
// access.Resolve answers an agent credential of a full member: the public projects alone, open,
// with the credential a token's, not her browser's.
func aliceTokenViewer() model.Viewer {
	owner := rlsOwner
	return model.Viewer{Person: rlsOwner, Open: true, Sees: []string{rlsList, rlsOpen}, AnyPrivate: true,
		Credential: &model.CallerCredential{Kind: "token", ID: "alice-token", Owner: &owner}}
}

// A search of the present that reads around missing search indexes keeps each item policy before
// every depth and count limit, as the search of every index does
// (TestDispatchRLSReadsWritesAndSearch's bm25_visibility_precedes_each_lists_depth_and_count).
// With the index over every kind's text, the GIN index the count reads and the comments' text
// index missing, as while a deploy builds them, the owner renderer scores each body candidate from
// its own kind's scan, writes no comment scan, and the page counts the hits it found
// (searchBM25Totals). HUSH, which bob is left off, holds one past the depth of issues whose titles
// hold the word more often than any of OPEN's two, so a body scan that tested visibility after its
// limit would fill bob's list with HUSH's issues. bob's candidates, read as dispatch_app under his
// viewer, hold OPEN's two alone, and his answer finds and counts them alone; alice's hold and count
// HUSH's. Both answers are marked degraded indexes_building.
func TestASearchReadAroundMissingIndexesKeepsVisibilityBeforeEachLimit(t *testing.T) {
	t.Parallel()
	w := newRLSWorld(t)
	ctx := context.Background()
	const word = "wqz"
	padded := 2*contracts.SearchKindDepth + 30
	var keys []string
	for _, corpus := range []struct {
		project      string
		terms, count int
	}{
		{rlsHush, padded, contracts.SearchKindDepth + 1},
		{rlsOpen, contracts.SearchKindDepth + 29, 2},
	} {
		rows, err := w.database.Pool.Query(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			select $1 || '-' || (94000 + n), $1, 94000 + n,
			       repeat($2::text || ' ', $4::int - n + 1) || repeat('x ', $5::int - $4::int + n - 1),
			       '{"kind":"user","id":"alice"}', 'U' || n
			  from generate_series(1, $3::int) n
			returning key`, corpus.project, word, corpus.count, corpus.terms, padded)
		if err != nil {
			t.Fatalf("write %s's synthetic issues: %v", corpus.project, err)
		}
		made, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read %s's synthetic issue keys: %v", corpus.project, err)
		}
		keys = append(keys, made...)
	}
	slices.Sort(keys)
	drainSearchItems(t, ctx, w.database)
	of := func(project string) []string {
		var held []string
		for _, key := range keys {
			if strings.HasPrefix(key, project+"-") {
				held = append(held, key)
			}
		}
		return held
	}

	// The lists rest on strict orders in the indexes that stay built: in the issues' text index
	// and in both name indexes, every HUSH issue above every OPEN one and no two issues of a
	// project tied.
	var bodyAhead, nameAhead, strictOrder bool
	if err := w.database.Pool.QueryRow(ctx, `
		with scored as (
			select id, project_key,
			       bm25_text_bm25query_score(text, to_bm25query($2, $5)) as body,
			       bm25_text_bm25query_score(name, to_bm25query($2, $6)) as name,
			       bm25_text_bm25query_score(name, to_bm25query($2, $7)) as name_scan
			  from search_items where kind = 'issue' and id = any($1::text[])
		), ordered as (
			select lag(body) over by_key < body and lag(name) over by_key < name
			       and lag(name_scan) over by_key < name_scan as strict
			  from scored
			window by_key as (partition by project_key order by id)
		)
		select max(body) filter (where project_key = $3) < min(body) filter (where project_key = $4),
		       max(name) filter (where project_key = $3) < min(name) filter (where project_key = $4),
		       (select bool_and(coalesce(strict, true)) from ordered)
		  from scored`, keys, word, rlsHush, rlsOpen, searchBM25KindIndex("issue"), searchBM25NameIndex,
		searchBM25KindNameIndex("issue")).Scan(&bodyAhead, &nameAhead, &strictOrder); err != nil {
		t.Fatalf("read the synthetic corpus's BM25 score boundaries: %v", err)
	}
	if !bodyAhead || !nameAhead || !strictOrder {
		t.Fatalf("HUSH ahead in the issues' text index=%t and the name index=%t, untied key order=%t; want every order strict", bodyAhead, nameAhead, strictOrder)
	}

	dropped := []string{searchBM25Index, searchBM25CountIndex, searchBM25KindIndex("comment")}
	for _, name := range dropped {
		dropSearchIndex(t, w.database, name)
	}
	missing, err := w.database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, index := range store.SearchIndexes() {
		if slices.Contains(dropped, index.Name) {
			want = append(want, index.Name)
		}
	}
	if !slices.Equal(missing.Names(), want) {
		t.Fatalf("the catalog reads %v missing, want %v, the three this row drops", missing.Names(), want)
	}

	for _, reader := range []struct {
		login, project string
		keyword        []string
	}{
		{rlsMember, rlsOpen, of(rlsOpen)},
		{rlsOwner, rlsHush, of(rlsHush)[:contracts.SearchKindDepth]},
	} {
		request := store.WithViewer(ctx, personViewer(t, w.database, reader.login))
		arguments := []any{word, []string{}, "", "", "", nil, nil,
			refs.VisibilityArg(model.Actor{Kind: "user", ID: reader.login}), store.SearchNameWords(word),
			[]string{"issue", "document", "comment", "ask", "message"}, contracts.SearchKindDepth, searchTotalCap, missing.Names()}
		lists := map[string][]string{}
		func() {
			tx, err := w.served.beginSearchRead(request, searchKeywordScan, SearchStatementBound, true)
			if err != nil {
				t.Fatalf("begin %s's BM25 candidate read: %v", reader.login, err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(request, searchBM25ReadPlanSettings); err != nil {
				t.Fatalf("set %s's BM25 read settings: %v", reader.login, err)
			}
			rows, err := tx.Query(request, `
				select list, kind, id
				  from public.dispatch_bm25_candidates($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
				 order by list, rank desc, kind, id`, arguments...)
			if err != nil {
				t.Fatalf("read %s's BM25 candidates as dispatch_app: %v", reader.login, err)
			}
			defer rows.Close()
			for rows.Next() {
				var list, kind, id string
				if err := rows.Scan(&list, &kind, &id); err != nil {
					t.Fatalf("scan %s's BM25 candidate: %v", reader.login, err)
				}
				if kind != "issue" || !slices.Contains(keys, id) || !strings.HasPrefix(id, reader.project+"-") {
					t.Errorf("%s's %s list holds %s/%s; want only synthetic issues of %s", reader.login, list, kind, id, reader.project)
				}
				lists[list] = append(lists[list], id)
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("read %s's BM25 candidate lists: %v", reader.login, err)
			}
		}()
		if !slices.Equal(lists[searchListKeyword], reader.keyword) {
			t.Errorf("%s's body list holds %v, want %v, the best issues of %s up to the depth",
				reader.login, lists[searchListKeyword], reader.keyword, reader.project)
		}

		query := url.Values{"q": {word}, "keywords_only": {"true"}, "limit": {fmt.Sprint(searchMaxLimit)}}
		found := decodeBody[displaymodel.SearchResponse](t, w.asOK(t, reader.login, http.MethodGet, "/api/v1/search?"+query.Encode(), nil, http.StatusOK))
		reached := len(reader.keyword)
		if found.Degraded != contracts.SearchDegradedIndexesBuilding || found.Total != reached || found.Reachable != reached || found.TotalCapped {
			t.Errorf("%s's search read around %v: degraded=%q total=%d reachable=%d capped=%t, want %q and the %d hits it found counted",
				reader.login, missing.Names(), found.Degraded, found.Total, found.Reachable, found.TotalCapped,
				contracts.SearchDegradedIndexesBuilding, reached)
		}
		var hits []string
		for _, hit := range found.Results {
			if hit.Kind != "issue" || !slices.Contains(keys, hit.ID) || !strings.HasPrefix(hit.ID, reader.project+"-") {
				t.Errorf("%s's answer holds %s/%s; want only synthetic issues of %s", reader.login, hit.Kind, hit.ID, reader.project)
			}
			hits = append(hits, hit.ID)
		}
		if len(hits) != min(reached, searchMaxLimit) || !slices.Contains(hits, reader.keyword[0]) {
			t.Errorf("%s's answer holds %v; want %d hits, %s among them", reader.login, hits, min(reached, searchMaxLimit), reader.keyword[0])
		}
	}
}

// TestACIResultsRefusalNamesNoProjectTheViewerCannotSee holds a recorded refusal to the same
// viewer rule as the project's results: a run of a repository shared with a hidden project
// must not disclose that project's key through the read's reason.
func TestACIResultsRefusalNamesNoProjectTheViewerCannotSee(t *testing.T) {
	t.Parallel()
	w := newRLSWorld(t)
	const repository = "acme/shared-ci"
	commit := strings.Repeat("d6", 20)
	for _, project := range []string{rlsOpen, rlsVeil} {
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+project+"/default-repository",
			map[string]any{"repo": repository}, http.StatusOK)
	}
	options := resultsGitHubOptions(t, map[string]bool{repository: true}, nil, "main", nil, nil,
		gitHubRoute{"GET /repos/{owner}/{repo}/actions/runs/{run}", func(out http.ResponseWriter, _ *http.Request) {
			WriteJSON(out, http.StatusOK, map[string]any{
				"id": 9651, "run_attempt": 1, "head_sha": commit, "status": "completed",
				"repository": map[string]string{"full_name": repository},
				"path":       contracts.CIResultsPath, "event": "schedule", "head_branch": "main",
			})
		}})
	github, err := githubapp.New(options.app, options.githubAPIBase)
	if err != nil {
		t.Fatalf("open the CI-results reader's GitHub client: %v", err)
	}
	projects, err := specresults.DefaultRepositoryProjects(t.Context(), w.database.Pool, repository)
	if err != nil || !slices.Equal(projects, []string{rlsOpen, rlsVeil}) {
		t.Fatalf("the projects sharing %s = %v, %v, want [OPEN VEIL] in that order", repository, projects, err)
	}
	read, err := delivery.NewCIResults(w.database.Pool, github).Read(t.Context(), projects[0],
		specresults.RunKey{Repository: repository, RunID: 9651, Attempt: 1})
	if err != nil || read.Outcome != specresults.ReadRefused {
		t.Fatalf("read the shared repository's run for %s: %+v, %v, want its recorded refusal", projects[0], read, err)
	}
	response := w.asOK(t, rlsMember, http.MethodGet, "/api/v1/projects/"+rlsOpen+"/results?commit="+commit, nil, http.StatusOK)
	t.Logf("bob's GET results: status=%d body=%s", response.Code, response.Body.String())
	answer := decodeBody[specCheckResults](t, response)
	if len(answer.RunReads) != 1 {
		t.Fatalf("bob reads %d run reads, want the one refusal", len(answer.RunReads))
	}
	if strings.Contains(answer.RunReads[0].Reason, rlsVeil) {
		t.Errorf("bob's run_reads[0].reason names the hidden project %s: %s", rlsVeil, answer.RunReads[0].Reason)
	}
}

// Stored refusals predate the reader's current viewer and repository settings. Every branch of
// REPOSITORY_NOT_THE_PROJECTS must give a true reason without using those stored words.
func TestStoredCIResultsRefusalsUseTheReadersProjectVisibility(t *testing.T) {
	t.Parallel()
	w := newRLSWorld(t)
	const repository = "acme/legacy-ci"
	commit := strings.Repeat("e7", 20)
	for _, project := range []string{rlsOpen, rlsVeil} {
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+project+"/default-repository",
			map[string]any{"repo": repository}, http.StatusOK)
	}
	cases := []struct{ name, code, words string }{
		{"GitHub named a different repository", "REPOSITORY_NOT_THE_PROJECTS",
			`GitHub names "acme/other" as the repository of run 9661, which was read as a run of acme/legacy-ci: a run's results are recorded as a run of its own repository alone, which must be the default repository of project OPEN`},
		{"the repository was not the project's default", "REPOSITORY_NOT_THE_PROJECTS",
			"acme/legacy-ci, the repository GitHub names run 9662 by, is not the default repository of project OPEN"},
		{"a legacy refusal named a hidden project", "REPOSITORY_NOT_THE_PROJECTS",
			"acme/legacy-ci, the repository GitHub names run 9663 by, is the default repository of the projects OPEN, VEIL: a run's results are recorded for the one project whose default repository the run's repository is, so Dispatch records them for none of these until one of them defaults to another repository"},
		{"a refusal that names no project", "RUN_NOT_THE_PAIRS", "the run is not a CI-results workflow on its required event"},
	}
	for index, row := range cases {
		read := specresults.RunRead{
			RunKey:  specresults.RunKey{Repository: repository, RunID: int64(9661 + index), Attempt: 1},
			Project: rlsOpen, WorkflowPath: contracts.CIResultsPath, Event: "schedule", HeadSHA: commit,
		}
		if alreadyRead, err := specresults.RefuseRead(t.Context(), w.database.Pool, read, row.code, row.words); err != nil || alreadyRead {
			t.Fatalf("store %s: already read %v, %v", row.name, alreadyRead, err)
		}
	}
	response := w.asOK(t, rlsMember, http.MethodGet, "/api/v1/projects/"+rlsOpen+"/results?commit="+commit, nil, http.StatusOK)
	answer := decodeBody[specCheckResults](t, response)
	if len(answer.RunReads) != len(cases) {
		t.Fatalf("bob reads %d run reads, want %d", len(answer.RunReads), len(cases))
	}
	for index, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			read := answer.RunReads[len(cases)-1-index]
			if read.ReasonCode != row.code {
				t.Fatalf("reason_code = %q, want %q", read.ReasonCode, row.code)
			}
			if row.code == "REPOSITORY_NOT_THE_PROJECTS" {
				if !strings.Contains(read.Reason, rlsOpen) || strings.Contains(read.Reason, rlsVeil) ||
					!strings.Contains(read.Reason, "Projects visible to you") || read.Reason == row.words {
					t.Errorf("bob's reason = %q, want a reason rebuilt from OPEN and an explicitly viewer-limited project list, without VEIL or the stored words", read.Reason)
				}
			} else if read.Reason != row.words {
				t.Errorf("bob's reason = %q, want the unchanged project-free reason %q", read.Reason, row.words)
			}
		})
	}
}

// With no private project and no limited member the results response keeps the stored reasons
// byte for byte, as a read of the raw rows on the system store spells them.
func TestAllPublicCIResultsReasonsKeepTheStoredResponseByteForByte(t *testing.T) {
	t.Parallel()
	rig := newSpecResultsRig(t)
	if viewer := personViewer(t, rig.database, brokerTestPerson); !viewer.ReadsEveryRow() {
		t.Fatal("the control's viewer does not read every row")
	}
	const words = "the repository is shared by projects ACME, OTHER; these are the stored words"
	if alreadyRead, err := specresults.RefuseRead(t.Context(), rig.database.Pool, specresults.RunRead{
		RunKey:  specresults.RunKey{Repository: specResultsRepository, RunID: 9671, Attempt: 1},
		Project: specResultsProject, WorkflowPath: contracts.CIResultsPath, Event: "schedule", HeadSHA: specResultsCommit,
	}, "REPOSITORY_NOT_THE_PROJECTS", words); err != nil || alreadyRead {
		t.Fatalf("store the control's refusal: already read %v, %v", alreadyRead, err)
	}
	results, err := specresults.Results(t.Context(), rig.database.Pool, specResultsProject, specResultsCommit, "")
	if err != nil {
		t.Fatalf("read the control's stored results: %v", err)
	}
	reads, err := specresults.ReadsAt(t.Context(), rig.database.Pool, specResultsProject, specResultsCommit)
	if err != nil {
		t.Fatalf("read the control's stored run reads: %v", err)
	}
	want := httptest.NewRecorder()
	WriteJSON(want, http.StatusOK, specCheckResults{Results: results, RunReads: reads})
	got := rig.asPerson(t, http.MethodGet, "/api/v1/projects/"+specResultsProject+"/results?commit="+specResultsCommit, nil)
	if difference := allPublicDifference(got, want, nil); difference != "" {
		t.Fatal(difference)
	}
}
