//go:build !race

package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore/prioritytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestThePrioritiesReadAnswersAsTheMergeBaseAnswersAfterEachWrite holds R3 of
// dispatch://INFRA-7285 in one binary: before and after each of the read's writers, on one
// database, the four route forms answer the same bytes over the stored membership, its fields and
// its chains (priorityReadQuery, prioritySummaryQuery) as over the walk the same read sends until
// the chain fill records itself done (priorityReadWalkQuery, prioritySummaryWalkQuery), which reads
// the base tables alone, as the merge base's read does wherever its fills are not done; every count
// they answer equals the one prioritytest computes in Go from the base tables; and
// priority_members holds exactly the rows prioritytest.ExpectedMembers computes from them
// (prioritytest.CheckMembers), its chains among them, which no answer reads.
//
// It runs on the small fixture the routes write, on a clone of the corpus of production's counts
// where DISPATCH_PRIORITIES_HEAVY=1, and on the disposable copy DISPATCH_PRIORITIES_FIXTURE_URL
// names where it names one.
//
// Negative control: the migrations without the project trigger issues_priority_members_project
// leave the moved issue's rows holding the chain of its old project, and the row
// move-to-another-project fails, naming the rows CheckMembers finds differing.
//
// The row event-pair-behind appends an event in SQL as a process of the release before
// 20261125143901 appends one during a roll or after a rollback (appendLeavingThePairBehind): it
// advances last_seq and leaves the issue's newest-event pair, and its rows', naming the event
// before. The stored read then dates each priority the issue advances by its probe of the event of
// last_seq, as the walk does from the issues row. Negative control: a stored read that takes each
// row's last_event_at wherever last_seq > 0 answers the time of the event before, and that row
// fails first, naming the newest_event_at where its answer differs from the walk's.
func TestThePrioritiesReadAnswersAsTheMergeBaseAnswersAfterEachWrite(t *testing.T) {
	t.Parallel()
	t.Run("small", func(t *testing.T) {
		handler, database := newTestHandlerWithStore(t)
		seedSmallPriorityWriteFixture(t, handler, database)
		fillPriorityMembers(t, database)
		checkPriorityWrites(t, handler, database, true)
	})
	t.Run("corpus", func(t *testing.T) {
		requireHeavyPrioritiesFixture(t, "a clone of the corpus of production's counts")
		corpus := seedPrioritiesReadCorpus(t)
		t.Log(corpus.census)
		corpus.census.hold(t)
		handler, _, _ := newTestServer(t, testServerOptions{store: corpus.database, identity: headerIdentity(corpus.database)})
		checkPriorityWrites(t, handler, corpus.database, false)
	})
	t.Run("copy", func(t *testing.T) {
		database := openPrioritiesFixtureCopy(t)
		if database == nil {
			t.Skip("DISPATCH_PRIORITIES_FIXTURE_URL does not name a disposable copy")
		}
		handler, _, _ := newTestServer(t, testServerOptions{store: database, identity: headerIdentity(database)})
		checkPriorityWrites(t, handler, database, false)
	})
}

// seedSmallPriorityWriteFixture uses the API to make five live priorities, a gone priority with
// members, and issues in every status. Only the old close needs a clock adjustment in SQL.
func seedSmallPriorityWriteFixture(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	createTestProject(t, handler, "CORE", "SIDE")
	ids := []string{"compiler", "delivery", "editor", "runner", "storage", "retired"}
	for _, id := range ids {
		createTestPriority(t, handler, map[string]any{"id": id, "title": id, "description": "# Why\n\nWork for " + id + "."}, "alice")
	}
	root := seedPriorityIssue(t, handler, "CORE", "Compiler root", "in_progress", "", ids[:1])
	child := seedPriorityIssue(t, handler, "CORE", "Compiler child", "todo", root, ids[:1])
	seedPriorityIssue(t, handler, "CORE", "Compiler next step", "in_progress", child, nil)
	seedPriorityIssue(t, handler, "CORE", "Compiler finished recently", "done", root, nil)
	for _, item := range []struct{ project, title, status, id string }{
		{"SIDE", "Delivery root", "testing", "delivery"},
		{"SIDE", "Editor root", "retro", "editor"},
		{"CORE", "Runner root", "icebox", "runner"},
		{"CORE", "Storage root", "backlog", "storage"},
		{"CORE", "Retired root", "in_progress", "retired"},
	} {
		seedPriorityIssue(t, handler, item.project, item.title, item.status, "", []string{item.id})
	}
	seedPriorityIssue(t, handler, "CORE", "Compiler in review", "needs_review", root, nil)
	old := seedPriorityIssue(t, handler, "CORE", "Compiler finished long ago", "done", root, nil)
	ageSeededIssue(t, database, old, time.Now().Add(-9*24*time.Hour))
	mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/issues/"+child+"/claim", map[string]any{}, http.StatusOK)
	mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/issues/"+child+"/asks", map[string]any{"question": "Which compiler?"}, http.StatusCreated)
	mustPriorityWrite(t, handler, http.MethodDelete, "/api/v1/priorities/retired", nil, http.StatusNoContent)
	seedPriorityIssue(t, handler, "CORE", "Unplaced in-flight leaf", "in_progress", "", nil)
	independent := seedPriorityIssue(t, handler, "CORE", "Unplaced subtree root", "triage", "", nil)
	seedPriorityIssue(t, handler, "CORE", "Unplaced subtree child", "todo", independent, nil)
	parent := seedPriorityIssue(t, handler, "CORE", "Depth boundary root", "todo", "", nil)
	for depth := 1; depth <= 32; depth++ {
		parent = seedPriorityIssue(t, handler, "CORE", fmt.Sprintf("Depth boundary issue %d", depth), "", parent, nil)
	}
}

// checkPriorityWrites runs the same ordered writes in each fixture, whose three fills of
// priority_members are done. It reads through two servers over database, as the tests of the
// read's gates do (TestThePrioritiesReadWalksUntilTheChainFillIsDone): stored, opened while every
// fill's record reads done, keeps that answer for its life and sends the statements over the
// stored membership; walking, opened after the chain fill's record is set back to its start
// (resetChainFill), reads it not done for as long as it serves, since nothing records that fill
// done again here, and sends the walk. No writer reads a fill's record, so the writes are the
// same under either. The oracle reads only committed base tables after each write.
func checkPriorityWrites(t *testing.T, handler http.Handler, database *store.Store, small bool) {
	t.Helper()
	ctx := context.Background()
	stored := newFieldsFillReader(t, database)
	requirePriorityMembersRead(t, stored.server, true, true, "the fixture with its fills done")
	if !stored.server.priorityMembersChainFilled(ctx) {
		t.Fatal("the server over the fixture reads the chain fill not done, want done after its fills")
	}
	resetChainFill(t, database)
	walking := newFieldsFillReader(t, database)
	if walking.server.priorityMembersChainFilled(ctx) {
		t.Fatal("the server opened after the chain fill was set back reads it done, want not done so it walks")
	}
	var raw prioritytest.RawRows
	var members []prioritytest.Member
	check := func(t *testing.T) {
		t.Helper()
		raw = prioritytest.ReadRawRows(t, database.Pool)
		members = prioritytest.ExpectedMembers(raw)
		comparePriorityWriteReads(t, stored, walking, prioritytest.ExpectedWork(raw, members, time.Now()))
		prioritytest.CheckMembers(t, database.Pool, members)
	}
	t.Run("fixture", check)
	target := prioritytest.PickWriteTargets(t, database.Pool, raw, members)
	if small && target.ChainDepth != 32 {
		t.Fatalf("small fixture's longest chain has %d links, want 32", target.ChainDepth)
	}
	patch := func(t *testing.T, key, field string, value any) {
		t.Helper()
		mustPriorityWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{field: value}, http.StatusOK)
	}
	create := func(t *testing.T, title, field string, value any) string {
		t.Helper()
		return createAdvancingIssue(t, handler, map[string]any{
			"project": target.Project, "title": title, "force": true, field: value,
		}, "alice").Key
	}
	var askID, newOrigin string
	for _, row := range []struct {
		name  string
		write func(*testing.T)
	}{
		{"parent-set", func(t *testing.T) { patch(t, target.Unplaced, "parent", target.Member) }},
		{"parent-moved", func(t *testing.T) { patch(t, target.Moving, "parent", target.NewParent) }},
		{"parent-cleared", func(t *testing.T) { patch(t, target.Unplaced, "parent", nil) }},
		{"status", func(t *testing.T) { patch(t, target.Member, "status", "icebox") }},
		{"close", func(t *testing.T) { patch(t, target.Member, "status", "done") }},
		{"reopen", func(t *testing.T) { patch(t, target.Member, "status", "in_progress") }},
		{"advance", func(t *testing.T) { patch(t, target.Subtree, "advances", []string{target.Priority}) }},
		{"retract", func(t *testing.T) { patch(t, target.Subtree, "advances", []string{}) }},
		{"advance-on-create", func(t *testing.T) { newOrigin = create(t, "New own relation", "advances", []string{target.Priority}) }},
		// The member just created has a route-assigned rank at the end of the board.
		// The corpus's synthetic ranks sort for reads but are not base62 rank boundaries.
		{"create-under-member", func(t *testing.T) { create(t, "New inherited relation", "parent", newOrigin) }},
		{"move-to-another-project", func(t *testing.T) {
			result, err := database.Pool.Exec(t.Context(), `update issues set project_key = $1 where key = $2`, target.OtherProject, target.ProjectMove)
			if err != nil || result.RowsAffected() != 1 {
				t.Fatalf("move %s to %s: %s, %v", target.ProjectMove, target.OtherProject, result, err)
			}
		}},
		{"claim", func(t *testing.T) {
			mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/issues/"+target.Member+"/claim", map[string]any{}, http.StatusOK)
		}},
		{"release", func(t *testing.T) {
			mustPriorityWrite(t, handler, http.MethodDelete, "/api/v1/issues/"+target.Member+"/claim", nil, http.StatusOK)
		}},
		{"ask-open", func(t *testing.T) {
			response := mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/issues/"+target.Member+"/asks",
				map[string]any{"question": "Which revision should we ship?"}, http.StatusCreated)
			askID = decodeBody[model.Ask](t, response).ID
		}},
		{"ask-answer", func(t *testing.T) {
			mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{"text": "Ship the latest revision.", "expected_edited_at": nil}, http.StatusOK)
		}},
		{"event", func(t *testing.T) {
			mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/issues/"+target.Member+"/comments", map[string]any{"body": "The revision is ready."}, http.StatusCreated)
		}},
		{"event-pair-behind", func(t *testing.T) { appendLeavingThePairBehind(t, database, target.Member) }},
		{"priority-gone", func(t *testing.T) {
			mustPriorityWrite(t, handler, http.MethodDelete, "/api/v1/priorities/"+target.Priority, nil, http.StatusNoContent)
		}},
		{"priority-live", func(t *testing.T) {
			ctx := t.Context()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if err := prioritystore.SetState(ctx, tx, target.Priority, prioritystore.StateLive, model.Actor{Kind: "user", ID: "alice"}, time.Now()); err != nil {
				t.Fatalf("restore priority %s: %v", target.Priority, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the restore of %s: %v", target.Priority, err)
			}
		}},
		{"parked-origin", func(t *testing.T) { patch(t, newOrigin, "status", "backlog") }},
		{"chain-at-cap", func(t *testing.T) {
			t.Logf("state a new relation at the root of a chain of %d links", target.ChainDepth)
			patch(t, target.ChainRoot, "advances", target.ChainAdvances)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.write(t)
			check(t)
		})
	}
}

// comparePriorityWriteReads makes each of the four GETs of both servers and holds the bytes the
// stored server answers to the walking server's, and every count of the stored server's answer to
// want (prioritytest.CheckReadCounts).
func comparePriorityWriteReads(t *testing.T, stored, walking fieldsFillReader, want prioritytest.Work) {
	t.Helper()
	bytesMatch, countsMatch := true, true
	for _, form := range priorityRouteForms {
		got := priorityWriteRead(t, stored, form.target, fieldsFillText(form.summary, true), "the stored membership")
		walked := priorityWriteRead(t, walking, form.target, chainFillWalkText(form.summary), "the walk")
		if !bytes.Equal(got, walked) {
			t.Errorf("GET %s answers %d bytes over the stored membership and %d over the walk: %s",
				form.target, len(got), len(walked), firstJSONDifference(got, walked))
			bytesMatch = false
		}
		if err := prioritytest.CheckReadCounts(got, form.v2, form.summary, want); err != nil {
			t.Errorf("GET %s counts: %v", form.target, err)
			countsMatch = false
		}
	}
	if bytesMatch {
		t.Log("all four forms: the stored membership answers the walk's bytes")
	}
	if countsMatch {
		t.Log("all four forms: counts match the Go computation")
	}
}

// priorityWriteRead is one counted GET of target through reader, held to 200 OK and to sending
// text, the statement of the path the reader's server reads by (over), and the body it answers.
func priorityWriteRead(t *testing.T, reader fieldsFillReader, target, text, over string) []byte {
	t.Helper()
	reader.trace.take()
	response := listRead(t, reader.handler, target, listReadOptions{counted: true})
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s over %s: status=%d body=%.1000s", target, over, response.Code, response.Body.String())
	}
	sent, _ := reader.trace.take()
	if !slices.ContainsFunc(sent, func(statement speedStatement) bool { return statement.sql == text }) {
		t.Fatalf("GET %s over %s sent none of the statement it reads by while the fills' records read as they do", target, over)
	}
	return response.Body.Bytes()
}

// appendLeavingThePairBehind appends an event to issue in SQL as a process of the release before
// 20261125143901 appends one: it takes the next seq and advances issues.last_seq alone, so the
// issue's newest-event pair, and the pair the triggers copy onto its rows of priority_members
// (issues_priority_members_pair, 20261206010101), still name the event before. The event takes the
// clock's time at the append, later than every event the rows before wrote, so it is the newest
// under each priority the issue advances. The test stops where no row of issue is left with its
// pair behind its last_seq, since the case would then read no probe.
func appendLeavingThePairBehind(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	ctx := t.Context()
	result, err := database.Pool.Exec(ctx, `
		with appended as (
			insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
			select i.key, i.last_seq + 1, 'comment.created', $2::jsonb, '{}'::jsonb, false, clock_timestamp(), clock_timestamp()
			from issues i
			where i.key = $1
			returning issue_key, seq
		)
		update issues i set last_seq = appended.seq
		from appended
		where i.key = appended.issue_key`, issue, seededWriter)
	if err != nil || result.RowsAffected() != 1 {
		t.Fatalf("append an event to %s that leaves its newest-event pair behind: %s, %v", issue, result, err)
	}
	var behind int
	if err := database.Pool.QueryRow(ctx, `select count(*) from priority_members
		where issue_key = $1 and last_seq > 0 and last_event_at_seq is distinct from last_seq`, issue).Scan(&behind); err != nil {
		t.Fatalf("count the rows of %s whose newest-event pair is behind their last_seq: %v", issue, err)
	}
	if behind == 0 {
		t.Fatalf("no row of priority_members of %s holds its newest-event pair behind its last_seq after the append, so the read probes no event", issue)
	}
	t.Logf("%d rows of priority_members of %s hold their newest-event pair behind their last_seq", behind, issue)
}
