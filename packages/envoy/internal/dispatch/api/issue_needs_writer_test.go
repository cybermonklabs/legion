// issue_needs_writer_test.go holds the issue writers to the needs tuples of an issue's dependency
// list (issue_parent.go: heldIssueNeeds, planIssueNeeds, validateIssueWaits, queueIssueBlockedBy),
// through POST and PATCH of /api/v1/issues and /api/v2/issues on the server and the database
// newTestServer builds. A write that sends a dependency list, under either name, appends the
// difference between the needs tuples that stand and the list it sends, caused by its own issue
// event and signed by its writer, before the blocked_by rows that project the tuples, in its one
// transaction. A write that sends no list appends nothing and rewrites no row. The walks that refuse
// a cycle read the rows, with the list a write sends in place of its own issue's rows.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestNeedsWriterCauses: each version's create and PATCH, under each name of the dependency list,
// appends the difference between the needs tuples that stand and the list it sends. A create
// states each target, a replacement retracts what it leaves out and states what it adds, a clear
// retracts every target, and a repeat of the list states nothing, writes no row, so the issue's
// rank revision stays (TestIssuePatchKeepsRankRevisionForAnUnchangedBlockerSet), and still
// appends its event. Every tuple is (issue, key, needs, issue, target), caused by the write's
// own issue.created, issue.updated or issue.closed and signed by the actor that event records, at
// the create's moment or the PATCH's. A write that sends null, a retitle and a close alone append
// no tuple and rewrite no row. The answer, the event's payload, a read back and the rows each hold
// the list the write sent. A close that also reparents the issue, releases its claim, withdraws its
// ask and replaces its list binds its tuples to its issue.closed and to none of the events beside
// it.
func TestNeedsWriterCauses(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	ctx := context.Background()
	targets := createListedIssues(t, handler, "CAUSE", 3)
	a, b, c := targets[0], targets[1], targets[2]
	for _, version := range []string{"v1", "v2"} {
		for _, spelling := range []string{"needs", "blocked_by"} {
			t.Run(version+" "+spelling, func(t *testing.T) {
				path := "/api/" + version + "/issues"
				step := func(what string) string { return version + " " + spelling + ": " + what }

				// A create states each target once, dated as the issue's node is.
				seq := lastTupleSeq(t, database)
				created := needsWrite(t, handler, http.MethodPost, path, needsBody(spelling, []string{c, a, c}, map[string]any{
					"project": "CAUSE", "title": "Waits under " + version + " " + spelling, "force": true,
				}), http.StatusCreated)
				key := writtenKey(t, created)
				requireIssueWaits(t, step("the create's answer"), created, []string{a, c})
				stated := requireNeedsDelta(t, database, step("the create"), key, seq,
					eventOf(t, database, "issue.created", "issue_key", key), nil, []string{a, c})
				node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindIssue, key)
				if err != nil || !held {
					t.Fatalf("%s: read the node of %s: held %t, err %v", step("the create"), key, held, err)
				}
				for _, tuple := range stated {
					if !tuple.At.Equal(node.MadeAt) {
						t.Errorf("%s: the tuple to %s is dated %v, want the create's moment %v, its node's", step("the create"), tuple.ToID, tuple.At, node.MadeAt)
					}
				}
				requireIssueWaits(t, step("issue.created"), newestEventPayload[map[string]json.RawMessage](t, database, "issue.created", key), []string{a, c})
				requireNeedsHeld(t, handler, database, step("the create"), key, []string{a, c})

				// A replacement retracts what it leaves out and states what it adds, at the PATCH's
				// own moment.
				seq = lastTupleSeq(t, database)
				before := time.Now()
				replaced := needsWrite(t, handler, http.MethodPatch, path+"/"+key, needsBody(spelling, []string{c, b}, nil), http.StatusOK)
				after := time.Now()
				requireIssueWaits(t, step("the replacement's answer"), replaced, []string{b, c})
				for _, tuple := range requireNeedsDelta(t, database, step("the replacement"), key, seq,
					eventOf(t, database, "issue.updated", "issue_key", key), []string{a}, []string{b}) {
					if tuple.At.Before(before.Truncate(time.Microsecond)) || tuple.At.After(after) {
						t.Errorf("%s: the tuple to %s is dated %v, want a moment of the PATCH, from %v to %v", step("the replacement"), tuple.ToID, tuple.At, before, after)
					}
				}
				requireIssueWaits(t, step("issue.updated"), newestEventPayload[map[string]json.RawMessage](t, database, "issue.updated", key), []string{b, c})
				requireNeedsHeld(t, handler, database, step("the replacement"), key, []string{b, c})

				// A repeat states nothing and writes no row, and still appends its event, which
				// changes no field.
				seq = lastTupleSeq(t, database)
				rows := blockedByRowVersions(t, database, key)
				lastSeq := readTestIssue(t, handler, key).LastSeq
				needsWrite(t, handler, http.MethodPatch, path+"/"+key, needsBody(spelling, []string{b, c}, nil), http.StatusOK)
				requireNeedsDelta(t, database, step("the repeat"), key, seq, eventOf(t, database, "issue.updated", "issue_key", key), nil, nil)
				if read := readTestIssue(t, handler, key); read.LastSeq != lastSeq+1 {
					t.Errorf("%s: last_seq moved from %d to %d, want the one issue.updated the write appends", step("the repeat"), lastSeq, read.LastSeq)
				}
				if changed := newestEventPayload[issueEventFields](t, database, "issue.updated", key).Changed; slices.Contains(changed, "blocked_by") {
					t.Errorf("%s: issue.updated names %v changed, want no blocked_by", step("the repeat"), changed)
				}
				if again := blockedByRowVersions(t, database, key); again != rows {
					t.Errorf("%s: the rows moved from %s to %s, want them left", step("the repeat"), rows, again)
				}
				requireNeedsHeld(t, handler, database, step("the repeat"), key, []string{b, c})

				// A clear retracts every target.
				seq = lastTupleSeq(t, database)
				cleared := needsWrite(t, handler, http.MethodPatch, path+"/"+key, needsBody(spelling, []string{}, nil), http.StatusOK)
				requireIssueWaits(t, step("the clear's answer"), cleared, []string{})
				requireNeedsDelta(t, database, step("the clear"), key, seq, eventOf(t, database, "issue.updated", "issue_key", key), []string{b, c}, nil)
				requireNeedsHeld(t, handler, database, step("the clear"), key, []string{})

				// Null, a retitle and a close alone state nothing and rewrite no row.
				needsWrite(t, handler, http.MethodPatch, path+"/"+key, needsBody(spelling, []string{a}, nil), http.StatusOK)
				seq = lastTupleSeq(t, database)
				rows = blockedByRowVersions(t, database, key)
				for _, body := range []map[string]any{
					needsBody(spelling, nil, nil),
					{"title": "Retitled under " + version + " " + spelling},
					{"status": "done"},
				} {
					needsWrite(t, handler, http.MethodPatch, path+"/"+key, body, http.StatusOK)
				}
				if appended := needsAppended(t, database, key, seq); len(appended) != 0 {
					t.Errorf("%s: null, a retitle and a close appended %v, want no needs tuple", step("the writes that send no list"), appended)
				}
				if again := blockedByRowVersions(t, database, key); again != rows {
					t.Errorf("%s: the rows moved from %s to %s, want them left", step("the writes that send no list"), rows, again)
				}
				requireIssueWaits(t, step("issue.closed"), newestEventPayload[map[string]json.RawMessage](t, database, "issue.closed", key), []string{a})
				requireNeedsHeld(t, handler, database, step("the writes that send no list"), key, []string{a})

				// A close that moves the issue, releases its claim, withdraws its ask and replaces its
				// list binds its tuples to its issue.closed.
				leaving := writtenKey(t, needsWrite(t, handler, http.MethodPost, path, map[string]any{
					"project": "CAUSE", "title": "Left under " + version + " " + spelling, "force": true,
				}, http.StatusCreated))
				joining := writtenKey(t, needsWrite(t, handler, http.MethodPost, path, map[string]any{
					"project": "CAUSE", "title": "Joined under " + version + " " + spelling, "force": true,
				}, http.StatusCreated))
				moving := writtenKey(t, needsWrite(t, handler, http.MethodPost, path, needsBody(spelling, []string{a}, map[string]any{
					"project": "CAUSE", "title": "Moves and closes under " + version + " " + spelling, "force": true, "parent": leaving,
				}), http.StatusCreated))
				openRelatedAsk(t, handler, moving, "Which way does it close?")
				claimIssueFor(t, database, moving, "ses-needs-"+version+"-"+strings.ReplaceAll(spelling, "_", "-"))
				seq = lastTupleSeq(t, database)
				lastEvent := lastEventID(t, database)
				closedAnswer := needsWrite(t, handler, http.MethodPatch, path+"/"+moving, needsBody(spelling, []string{b}, map[string]any{
					"status": "done", "parent": joining,
				}), http.StatusOK)
				requireIssueWaits(t, step("the moving close's answer"), closedAnswer, []string{b})
				closedEvent := eventOf(t, database, "issue.closed", "issue_key", moving)
				requireNeedsDelta(t, database, step("the moving close"), moving, seq, closedEvent, []string{a}, []string{b})
				appended := eventsAfter(t, database, lastEvent)
				for _, beside := range []struct {
					eventType, issue string
					afterTheClose    bool
				}{
					{"ask.resolved", moving, false},
					{"issue.released", moving, true},
					{"child.status", joining, true},
					{"child.removed", leaving, true},
					{"child.added", joining, true},
				} {
					at := slices.IndexFunc(appended, func(event writtenEvent) bool {
						return event.eventType == beside.eventType && event.issue == beside.issue
					})
					if at < 0 {
						t.Fatalf("%s: the write appended %v, with no %s on %s to tell its cause from", step("the moving close"), appended, beside.eventType, beside.issue)
					}
					if (appended[at].id > closedEvent) != beside.afterTheClose {
						t.Errorf("%s: %s on %s is event %d and issue.closed is %d, want it after the close %t",
							step("the moving close"), beside.eventType, beside.issue, appended[at].id, closedEvent, beside.afterTheClose)
					}
				}
				requireNeedsHeld(t, handler, database, step("the moving close"), moving, []string{b})
			})
		}
	}
}

// TestNeedsStoreFirst: a dependency write appends its needs tuples right after its own issue event
// and before the statements that rewrite the blocked_by rows they project, with no event between,
// all in the write's one transaction. What it appends is the difference from the tuples that
// stand, read from the store under the write's locks and not from the rows: a target the tuples
// hold and the rows lack is stated again by nobody while the rows take it, a target the rows hold
// and the tuples lack is stated, a clear retracts only what the tuples hold, a tuple whose ends
// are of another kind is none of the issue's, and the newest of a target's tuples decides. A write
// that sends null, a retitle and a close leave both sides as they disagree. A failure after the
// tuples are appended, at the row they project or at an event after the rows, leaves neither
// side.
func TestNeedsStoreFirst(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "FIRST", 14)
	t1, t2, t3 := keys[0], keys[1], keys[2]
	installNeedsWriteOrder(t, database)

	t.Run("the tuples follow the event and the rows follow the tuples", func(t *testing.T) {
		logged := lastNeedsOrderSeq(t, database)
		key := writtenKey(t, needsWrite(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "FIRST", "title": "Written store first", "force": true, "needs": []string{t1, t2},
		}, http.StatusCreated))
		var entries []needsOrderEntry
		entries, logged = needsOrderAfter(t, database, logged)
		requireStoreFirst(t, "the create", entries, "event issue.created "+key,
			[]string{"tuple " + key + " needs " + t1, "tuple " + key + " needs " + t2}, []string{"rows delete", "rows insert"})
		for _, row := range []struct {
			name           string
			body           map[string]any
			tuples, writes []string
		}{
			{"the replacement", map[string]any{"needs": []string{t2, t3}},
				[]string{"tuple " + key + " drops " + t1, "tuple " + key + " needs " + t3}, []string{"rows delete", "rows insert"}},
			{"the repeat", map[string]any{"blocked_by": []string{t3, t2}}, nil, []string{"rows delete", "rows insert"}},
			{"the clear", map[string]any{"needs": []string{}},
				[]string{"tuple " + key + " drops " + t2, "tuple " + key + " drops " + t3}, []string{"rows delete"}},
		} {
			needsWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, row.body, http.StatusOK)
			entries, logged = needsOrderAfter(t, database, logged)
			requireStoreFirst(t, row.name, entries, "event issue.updated "+key, row.tuples, row.writes)
		}
		needsWrite(t, handler, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"title": "Retitled store first"}, http.StatusOK)
		entries, _ = needsOrderAfter(t, database, logged)
		requireStoreFirst(t, "the retitle", entries, "event issue.updated "+key, nil, nil)
	})

	t.Run("the difference is read from the tuples, not from the rows", func(t *testing.T) {
		staleTuple, rowAlone, rowCleared, tupleCleared, otherEnds, retracted, reasserted, closed :=
			keys[3], keys[4], keys[5], keys[6], keys[7], keys[8], keys[9], keys[10]
		seedNeedsTuple(t, database, graphstore.KindIssue, staleTuple, graphstore.KindIssue, t1, true)
		seedBlockedByRow(t, database, rowAlone, t1)
		seedBlockedByRow(t, database, rowCleared, t1)
		seedNeedsTuple(t, database, graphstore.KindIssue, tupleCleared, graphstore.KindIssue, t1, true)
		seedNeedsTuple(t, database, graphstore.KindIssue, otherEnds, refs.BlockNodeKind, t1, true)
		seedNeedsTuple(t, database, refs.BlockNodeKind, otherEnds, graphstore.KindIssue, t1, true)
		seedNeedsTuple(t, database, graphstore.KindIssue, retracted, graphstore.KindIssue, t1, true)
		seedNeedsTuple(t, database, graphstore.KindIssue, retracted, graphstore.KindIssue, t1, false)
		seedNeedsTuple(t, database, graphstore.KindIssue, reasserted, graphstore.KindIssue, t2, false)
		seedNeedsTuple(t, database, graphstore.KindIssue, reasserted, graphstore.KindIssue, t2, true)
		seedNeedsTuple(t, database, graphstore.KindIssue, closed, graphstore.KindIssue, t2, true)
		seedBlockedByRow(t, database, closed, t3)

		// Null, a retitle and a close send no list, so neither side is mended toward the other.
		seq := lastTupleSeq(t, database)
		for _, write := range []struct {
			key  string
			body map[string]any
		}{
			{staleTuple, map[string]any{"needs": nil}},
			{staleTuple, map[string]any{"title": "Holds a tuple and no row"}},
			{rowAlone, map[string]any{"title": "Holds a row and no tuple"}},
			{closed, map[string]any{"status": "done"}},
		} {
			needsWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+write.key, write.body, http.StatusOK)
		}
		requireNoNeedsAppended(t, database, "writes that send no list", seq, t.Fatalf)
		for _, held := range []struct {
			key           string
			tuples, rowed []string
		}{
			{staleTuple, []string{t1}, []string{}},
			{rowAlone, []string{}, []string{t1}},
			{closed, []string{t2}, []string{t3}},
		} {
			if got := standingNeeds(t, database, held.key); !slices.Equal(got, held.tuples) {
				t.Errorf("%s's tuples hold %v after writes that send no list, want %v", held.key, got, held.tuples)
			}
			if got := blockedByRows(t, database, held.key); !slices.Equal(got, held.rowed) {
				t.Errorf("%s's rows hold %v after writes that send no list, want %v", held.key, got, held.rowed)
			}
		}

		// A target the tuples hold is stated by nobody again, and the rows still take it.
		logged := lastNeedsOrderSeq(t, database)
		seq = lastTupleSeq(t, database)
		needsWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+staleTuple, map[string]any{"needs": []string{t1}}, http.StatusOK)
		requireNeedsDelta(t, database, "the write of a list the tuples hold", staleTuple, seq,
			eventOf(t, database, "issue.updated", "issue_key", staleTuple), nil, nil)
		entries, _ := needsOrderAfter(t, database, logged)
		requireStoreFirst(t, "the write of a list the tuples hold", entries, "event issue.updated "+staleTuple, nil, []string{"rows delete", "rows insert"})
		requireNeedsHeld(t, handler, database, "the write of a list the tuples hold", staleTuple, []string{t1})

		for _, write := range []struct {
			name, key            string
			list, dropped, added []string
			held                 []string
		}{
			{"a list the rows hold and the tuples lack", rowAlone, []string{t1}, nil, []string{t1}, []string{t1}},
			{"a clear of rows no tuple states", rowCleared, []string{}, nil, nil, []string{}},
			{"a clear of tuples no row projects", tupleCleared, []string{}, []string{t1}, nil, []string{}},
			{"a list beside tuples of other ends", otherEnds, []string{t1}, nil, []string{t1}, []string{t1}},
			{"a clear beside tuples of other ends", otherEnds, []string{}, []string{t1}, nil, []string{}},
			{"a list whose target's newest tuple retracts it", retracted, []string{t1}, nil, []string{t1}, []string{t1}},
			{"a list whose target's newest tuple states it again", reasserted, []string{t2}, nil, nil, []string{t2}},
		} {
			seq := lastTupleSeq(t, database)
			needsWrite(t, handler, http.MethodPatch, "/api/v2/issues/"+write.key, map[string]any{"needs": write.list}, http.StatusOK)
			requireNeedsDelta(t, database, write.name, write.key, seq,
				eventOf(t, database, "issue.updated", "issue_key", write.key), write.dropped, write.added)
			requireNeedsHeld(t, handler, database, write.name, write.key, write.held)
			if others := countRows(t, database, `
				select count(*) from graph_tuples
				where kind = $1 and seq > $2 and ((from_kind = $3 and from_id = $4) or to_kind = $3)
			`, graphstore.TupleNeeds, seq, refs.BlockNodeKind, write.key); others != 0 {
				t.Errorf("%s appended %d needs tuples of block ends, want none", write.name, others)
			}
		}
	})

	t.Run("a failure after the tuples leaves neither side", func(t *testing.T) {
		marked, failing, released := keys[11], keys[12], keys[13]
		needsWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+failing, map[string]any{"needs": []string{t1}}, http.StatusOK)
		seedExec(t, database, "a refusal of a blocked_by row whose needs tuple stands", fmt.Sprintf(`
			create function needs_refuse_row() returns trigger language plpgsql as $$
			begin
				if exists (
					select 1 from graph_tuples
					where from_kind = 'issue' and from_id = new.issue_key and kind = 'needs'
					  and to_kind = 'issue' and to_id = new.target_key and asserted
				) then
					raise exception 'the test refuses the blocked_by row whose needs tuple stands';
				end if;
				return new;
			end $$;
			create trigger needs_refuse_row before insert on issue_links for each row
				when (new.target_key = %s) execute function needs_refuse_row()`, quoteLiteral(marked)))

		// The refusal reads the needs tuple the failing write appended in its own transaction, so
		// the tuple came before the row, and the failure takes both back.
		lastSeq := readTestIssue(t, handler, failing).LastSeq
		refused := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+failing, map[string]any{"needs": []string{marked}}, "alice")
		if refused.Code != http.StatusInternalServerError {
			t.Fatalf("the PATCH whose row fails after its tuple: status=%d body=%s, want 500", refused.Code, refused.Body.String())
		}
		requireNeedsHeld(t, handler, database, "the PATCH whose row failed", failing, []string{t1})
		if read := readTestIssue(t, handler, failing); read.LastSeq != lastSeq {
			t.Errorf("the PATCH whose row failed moved last_seq from %d to %d, want no event", lastSeq, read.LastSeq)
		}
		refused = dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]any{
			"project": "FIRST", "title": "A create refused at its row", "force": true, "blocked_by": []string{marked},
		}, "alice")
		if refused.Code != http.StatusInternalServerError {
			t.Fatalf("the create whose row fails after its tuple: status=%d body=%s, want 500", refused.Code, refused.Body.String())
		}
		if created := countRows(t, database, `select count(*) from issues where title = 'A create refused at its row'`); created != 0 {
			t.Errorf("the create whose row failed left %d issues, want none", created)
		}
		if held := countRows(t, database, `select count(*) from graph_tuples where kind = $1 and to_kind = $2 and to_id = $3`,
			graphstore.TupleNeeds, graphstore.KindIssue, marked); held != 0 {
			t.Errorf("the failed writes left %d needs tuples to %s, want none", held, marked)
		}

		// An event after the rows fails the close that releases the issue's claim: its tuple and its
		// row, both written by then, go back with it.
		claimIssueFor(t, database, released, "ses-needs-release")
		seedExec(t, database, "a refusal of the release after the needs tuple and its row", fmt.Sprintf(`
			create function needs_refuse_release() returns trigger language plpgsql as $$
			begin
				if exists (
					select 1 from graph_tuples
					where from_kind = 'issue' and from_id = new.issue_key and kind = 'needs'
					  and to_kind = 'issue' and to_id = tg_argv[0] and asserted
				) and exists (
					select 1 from issue_links where issue_key = new.issue_key and kind = 'blocked_by' and target_key = tg_argv[0]
				) then
					raise exception 'the test refuses the release after the needs tuple and its row';
				end if;
				return new;
			end $$;
			create trigger needs_refuse_release before insert on events for each row
				when (new.type = 'issue.released' and new.issue_key = %s) execute function needs_refuse_release(%s)`,
			quoteLiteral(released), quoteLiteral(t2)))
		refused = dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+released, map[string]any{"status": "done", "needs": []string{t2}}, "alice")
		if refused.Code != http.StatusInternalServerError {
			t.Fatalf("the close whose release fails after its tuple and row: status=%d body=%s, want 500", refused.Code, refused.Body.String())
		}
		requireNeedsHeld(t, handler, database, "the close whose release failed", released, []string{})
		if read := readTestIssue(t, handler, released); read.Status == "done" {
			t.Errorf("the close whose release failed left %s done, want it open", released)
		}
	})
}

// TestNeedsChecksAndPendingSet: a list the write refuses - its own issue, an issue that does not
// exist, more targets than the cap, a ring, a graph deeper than the walk's bound, a private target
// the credential does not name - appends no tuple and leaves the rows. A reparent that also clears
// or replaces the issue's list is walked with the list it leaves, while every walk sees the parent
// row the same write gives the issue, so a create or a PATCH under P that names P, or an issue that
// waits on P, is refused. A target is read from its issue row and needs no node in the store. The
// answer, the event's payload, its changed fields and the edges it names hold the list the write
// sends, though its rows are written after the event.
func TestNeedsChecksAndPendingSet(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	ctx := context.Background()

	t.Run("a refused list appends no tuple", func(t *testing.T) {
		keys := createListedIssues(t, handler, "REFUSE", 3)
		subject, held, waiter := keys[0], keys[1], keys[2]
		needsWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+subject, map[string]any{"needs": []string{held}}, http.StatusOK)
		needsWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+waiter, map[string]any{"needs": []string{subject}}, http.StatusOK)
		tooMany := make([]string, contracts.MaxIssueBlockers+1)
		for index := range tooMany {
			tooMany[index] = fmt.Sprintf("REFUSE-%d", index+100)
		}
		for _, version := range []string{"v1", "v2"} {
			cycle := "DEPENDENCY_CYCLE"
			if version == "v2" {
				cycle = "ISSUE_CYCLE"
			}
			for _, spelling := range []string{"needs", "blocked_by"} {
				code := "NEEDS_INPUT"
				if spelling == "blocked_by" {
					code = "BLOCKED_BY_INPUT"
				}
				path := "/api/" + version + "/issues"
				for _, row := range []struct {
					name, method, target string
					body                 map[string]any
					status               int
					code                 string
				}{
					{"its own issue", http.MethodPatch, path + "/" + subject, needsBody(spelling, []string{subject}, nil), http.StatusBadRequest, code},
					{"an issue that does not exist", http.MethodPatch, path + "/" + subject, needsBody(spelling, []string{"REFUSE-999"}, nil), http.StatusBadRequest, code},
					{"more targets than the cap", http.MethodPatch, path + "/" + subject, needsBody(spelling, tooMany, nil), http.StatusBadRequest, code},
					{"an issue that waits on it", http.MethodPatch, path + "/" + subject, needsBody(spelling, []string{waiter}, nil), http.StatusConflict, cycle},
					{"a create naming an issue that does not exist", http.MethodPost, path, needsBody(spelling, []string{"REFUSE-999"}, map[string]any{
						"project": "REFUSE", "title": "A refused dependency create", "force": true,
					}), http.StatusBadRequest, code},
				} {
					what := version + " " + spelling + ": " + row.name
					seq := lastTupleSeq(t, database)
					response := dispatchRequest(t, handler, row.method, row.target, row.body, "alice")
					if got := decodeBody[errorBody](t, response); response.Code != row.status || got.Code != row.code {
						t.Fatalf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), row.status, row.code)
					}
					requireNoNeedsAppended(t, database, what, seq, t.Errorf)
					requireNeedsHeld(t, handler, database, what, subject, []string{held})
				}
			}
		}
		if created := countRows(t, database, `select count(*) from issues where title = 'A refused dependency create'`); created != 0 {
			t.Errorf("the refused creates left %d issues, want none", created)
		}
	})

	t.Run("the walk refuses a graph deeper than its bound and appends nothing", func(t *testing.T) {
		chain := createListedIssues(t, handler, "DEEP", parentDepthCap+3)
		subject, links := chain[0], chain[1:]
		// links[0] waits on links[1] and so on, parentDepthCap+1 links in all, as rows alone, as a
		// build before this one leaves them: the walk reads the rows.
		seedExec(t, database, "a chain of blocked_by rows", `
			insert into issue_links (issue_key, kind, target_key)
			select waiter, 'blocked_by', target from unnest($1::text[], $2::text[]) as chain (waiter, target)
		`, links[:len(links)-1], links[1:])
		seq := lastTupleSeq(t, database)
		deep := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+subject, map[string]any{"needs": []string{links[0]}}, "alice")
		requireCycle(t, "a list whose walk passes the bound", deep, "DEPENDENCY_CYCLE")
		if !strings.Contains(deep.Body.String(), fmt.Sprintf("deeper than %d links", parentDepthCap)) {
			t.Fatalf("a list whose walk passes the bound: %s, want the refusal that names the bound", deep.Body.String())
		}
		requireNoNeedsAppended(t, database, "the refused list", seq, t.Errorf)
		requireNeedsHeld(t, handler, database, "the refused list", subject, []string{})
		// One link fewer stands inside the bound.
		needsWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+subject, map[string]any{"needs": []string{links[1]}}, http.StatusOK)
		requireNeedsDelta(t, database, "a list whose walk stays in the bound", subject, seq,
			eventOf(t, database, "issue.updated", "issue_key", subject), nil, []string{links[1]})
	})

	t.Run("a private target the credential does not name answers as a missing one and appends nothing", func(t *testing.T) {
		rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
		private := rig.issue(t, privateTestProject, "A private project's issue", nil)
		own := rig.issue(t, brokerTestProject, "Waits on a private project's issue", nil)
		rig.makePrivate(t)
		seq := lastTupleSeq(t, rig.database)
		refused := rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+own, map[string]any{"needs": []string{private}})
		if got := decodeBody[errorBody](t, refused); refused.Code != http.StatusBadRequest || got.Code != "NEEDS_INPUT" {
			t.Fatalf("the write of a private target: status=%d body=%s, want 400 NEEDS_INPUT", refused.Code, refused.Body.String())
		}
		requireNoNeedsAppended(t, rig.database, "the refused write", seq, t.Errorf)
		taken := rig.send(t, namingToken, http.MethodPatch, "/api/v1/issues/"+own, map[string]any{"needs": []string{private}})
		requireTaken(t, "the write of the token that names the private project", taken, http.StatusOK)
		requireNeedsDelta(t, rig.database, "the write of the token that names the private project", own, seq,
			eventOf(t, rig.database, "issue.updated", "issue_key", own), nil, []string{private})
	})

	t.Run("a reparent walks the list the write leaves and sees the parent it gives", func(t *testing.T) {
		keys := createListedIssues(t, handler, "MOVE", 7)
		parent, through, other := keys[0], keys[1], keys[2]
		cleared, replaced, closing, onParent := keys[3], keys[4], keys[5], keys[6]
		needsWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+through, map[string]any{"needs": []string{parent}}, http.StatusOK)
		needsWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+cleared, map[string]any{"needs": []string{through}}, http.StatusOK)
		needsWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+replaced, map[string]any{"needs": []string{through}}, http.StatusOK)

		// Under parent, an issue that waits on through waits on its own parent's done: the move
		// alone is refused, which is what the clear below takes away.
		alone := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+cleared, map[string]any{"parent": parent}, "alice")
		requireCycle(t, "the move of an issue that waits on through", alone, "DEPENDENCY_CYCLE")
		if read := readTestIssue(t, handler, cleared); read.Parent != nil {
			t.Fatalf("the refused move left %s under %s, want no parent", cleared, *read.Parent)
		}

		// A move that clears the list leaves the issue waiting on nothing: its old rows take no
		// part in the walk.
		seq := lastTupleSeq(t, database)
		moved := needsWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+cleared, map[string]any{"parent": parent, "needs": []string{}}, http.StatusOK)
		requireIssueWaits(t, "the move that clears the list", moved, []string{})
		requireNeedsDelta(t, database, "the move that clears the list", cleared, seq,
			eventOf(t, database, "issue.updated", "issue_key", cleared), []string{through}, nil)
		requireNeedsHeld(t, handler, database, "the move that clears the list", cleared, []string{})
		if read := readTestIssue(t, handler, cleared); read.Parent == nil || *read.Parent != parent {
			t.Fatalf("the move that clears the list left %s under %v, want %s", cleared, read.Parent, parent)
		}

		// A move that replaces the list is walked with the list it leaves.
		seq = lastTupleSeq(t, database)
		needsWrite(t, handler, http.MethodPatch, "/api/v2/issues/"+replaced, map[string]any{"parent": parent, "blocked_by": []string{other}}, http.StatusOK)
		requireNeedsDelta(t, database, "the move that replaces the list", replaced, seq,
			eventOf(t, database, "issue.updated", "issue_key", replaced), []string{through}, []string{other})
		requireNeedsHeld(t, handler, database, "the move that replaces the list", replaced, []string{other})

		// A list that waits on parent, or on through, under parent closes a ring through the parent
		// row the same write gives the issue.
		for _, row := range []struct {
			name, method, target string
			body                 map[string]any
			code                 string
		}{
			{"a PATCH under parent naming through", http.MethodPatch, "/api/v1/issues/" + closing,
				map[string]any{"parent": parent, "needs": []string{through}}, "DEPENDENCY_CYCLE"},
			{"a PATCH under parent naming parent", http.MethodPatch, "/api/v2/issues/" + onParent,
				map[string]any{"parent": parent, "blocked_by": []string{parent}}, "ISSUE_CYCLE"},
			{"a create under parent naming parent", http.MethodPost, "/api/v1/issues",
				map[string]any{"project": "MOVE", "title": "A refused child", "force": true, "parent": parent, "needs": []string{parent}}, "DEPENDENCY_CYCLE"},
			{"a create under parent naming parent", http.MethodPost, "/api/v2/issues",
				map[string]any{"project": "MOVE", "title": "A refused child", "force": true, "parent": parent, "blocked_by": []string{parent}}, "ISSUE_CYCLE"},
			{"a create under parent naming through", http.MethodPost, "/api/v1/issues",
				map[string]any{"project": "MOVE", "title": "A refused child", "force": true, "parent": parent, "needs": []string{through}}, "DEPENDENCY_CYCLE"},
		} {
			seq := lastTupleSeq(t, database)
			requireCycle(t, row.name, dispatchRequest(t, handler, row.method, row.target, row.body, "alice"), row.code)
			requireNoNeedsAppended(t, database, row.name, seq, t.Errorf)
		}
		for _, key := range []string{closing, onParent} {
			if read := readTestIssue(t, handler, key); read.Parent != nil {
				t.Errorf("a refused move left %s under %s, want no parent", key, *read.Parent)
			}
			requireNeedsHeld(t, handler, database, "a refused move", key, []string{})
		}
		if created := countRows(t, database, `select count(*) from issues where title = 'A refused child'`); created != 0 {
			t.Errorf("the refused creates left %d issues, want none", created)
		}
	})

	t.Run("a target with no node in the store is taken as its row is", func(t *testing.T) {
		keys := createListedIssues(t, handler, "LEGACY", 2)
		subject, legacy := keys[0], keys[1]
		seedExec(t, database, "the legacy issue's tuples", `delete from graph_tuples where from_kind = $1 and from_id = $2`, graphstore.KindIssue, legacy)
		seedExec(t, database, "the legacy issue's node", `delete from graph_nodes where kind = $1 and id = $2`, graphstore.KindIssue, legacy)
		seq := lastTupleSeq(t, database)
		needsWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+subject, map[string]any{"needs": []string{legacy}}, http.StatusOK)
		requireNeedsDelta(t, database, "a PATCH naming a legacy issue", subject, seq,
			eventOf(t, database, "issue.updated", "issue_key", subject), nil, []string{legacy})
		requireNeedsHeld(t, handler, database, "a PATCH naming a legacy issue", subject, []string{legacy})
		seq = lastTupleSeq(t, database)
		created := writtenKey(t, needsWrite(t, handler, http.MethodPost, "/api/v2/issues", map[string]any{
			"project": "LEGACY", "title": "Waits on a legacy issue", "force": true, "blocked_by": []string{legacy},
		}, http.StatusCreated))
		requireNeedsDelta(t, database, "a create naming a legacy issue", created, seq,
			eventOf(t, database, "issue.created", "issue_key", created), nil, []string{legacy})
		if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindIssue, legacy); err != nil || held {
			t.Fatalf("the store holds a node of %s after the writes naming it (held %t, err %v), want none: a write admits no node of its target", legacy, held, err)
		}
	})

	t.Run("the answer, the event and the edges it names hold the list the write sends", func(t *testing.T) {
		keys := createListedIssues(t, handler, "PENDING", 4)
		y, z, w, v := keys[0], keys[1], keys[2], keys[3]
		created := needsWrite(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "PENDING", "title": "Waits and moves on", "force": true, "needs": []string{z, y},
		}, http.StatusCreated)
		key := writtenKey(t, created)
		requireIssueWaits(t, "the create's answer", created, []string{y, z})
		requirePendingEvent(t, database, "the create", "issue.created", key, []string{y, z}, true, []string{y, z})
		for _, row := range []struct {
			name    string
			body    map[string]any
			waits   []string
			changed bool
			edges   []string
		}{
			{"a replacement", map[string]any{"needs": []string{w, y}}, []string{y, w}, true, []string{z, w}},
			{"a retitle beside a replacement", map[string]any{"title": "Waits and moves on again", "blocked_by": []string{v}}, []string{v}, true, []string{v, w, y}},
			{"a repeat", map[string]any{"needs": []string{v}}, []string{v}, false, nil},
		} {
			answered := needsWrite(t, handler, http.MethodPatch, "/api/v2/issues/"+key, row.body, http.StatusOK)
			requireIssueWaits(t, row.name+"'s answer", answered, row.waits)
			requirePendingEvent(t, database, row.name, "issue.updated", key, row.waits, row.changed, row.edges)
		}
	})
}

// TestNeedsWriterMergesNeedsAddAndRemove: a PATCH of needs_add and needs_remove, in each version,
// states the change it makes as needs tuples, as a replacement does: an assertion of each key it
// adds and a retraction of each key it removes, caused by its own issue.updated and signed by its
// writer, right after that event and before the blocked_by statements that project them, in its
// one transaction. What it states is its keys merged into the tuples that stand, not into the
// rows: a key the rows hold and no tuple states is stated by nobody where the write does not name
// it, and a key only a tuple holds is retracted where the write removes it beside a key it adds.
// A write that changes no link appends no event, states nothing and writes no row. The answer,
// the event and a read back hold the links the merge leaves.
func TestNeedsWriterMergesNeedsAddAndRemove(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "MERGE", 6)
	a, b, c, d := keys[0], keys[1], keys[2], keys[3]
	installNeedsWriteOrder(t, database)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			step := func(what string) string { return version + ": " + what }
			key := writtenKey(t, needsWrite(t, handler, http.MethodPost, "/api/"+version+"/issues", map[string]any{
				"project": "MERGE", "title": "Merges its links under " + version, "force": true, "needs": []string{a},
			}, http.StatusCreated))

			// An add asserts the key it adds alone, after the write's event and before the rows.
			seq, logged := lastTupleSeq(t, database), lastNeedsOrderSeq(t, database)
			answer := sendBlockerChange(t, handler, version, key, map[string]any{"needs_add": []string{b}})
			requireBlockerChange(t, step("the add"), answer, []string{a, b}, []string{b}, nil)
			requireNeedsDelta(t, database, step("the add"), key, seq, eventOf(t, database, "issue.updated", "issue_key", key), nil, []string{b})
			entries, _ := needsOrderAfter(t, database, logged)
			requireStoreFirst(t, step("the add"), entries, "event issue.updated "+key,
				[]string{"tuple " + key + " needs " + b}, []string{"rows delete", "rows insert"})
			requirePendingEvent(t, database, step("the add"), "issue.updated", key, []string{a, b}, true, []string{b})
			requireNeedsHeld(t, handler, database, step("the add"), key, []string{a, b})

			// An add and a remove in one write retract the key removed and assert the key added.
			seq = lastTupleSeq(t, database)
			answer = sendBlockerChange(t, handler, version, key, map[string]any{"needs_add": []string{c}, "needs_remove": []string{a}})
			requireBlockerChange(t, step("the add and remove"), answer, []string{b, c}, []string{c}, []string{a})
			requireNeedsDelta(t, database, step("the add and remove"), key, seq,
				eventOf(t, database, "issue.updated", "issue_key", key), []string{a}, []string{c})
			requirePendingEvent(t, database, step("the add and remove"), "issue.updated", key, []string{b, c}, true, []string{a, c})
			requireNeedsHeld(t, handler, database, step("the add and remove"), key, []string{b, c})

			// A write that changes no link appends no event, states nothing and writes no row.
			seq = lastTupleSeq(t, database)
			rows := blockedByRowVersions(t, database, key)
			lastSeq := readTestIssue(t, handler, key).LastSeq
			answer = sendBlockerChange(t, handler, version, key, map[string]any{"needs_add": []string{b}, "needs_remove": []string{d}})
			requireBlockerChange(t, step("the write that changes no link"), answer, []string{b, c}, nil, nil)
			requireNoNeedsAppended(t, database, step("the write that changes no link"), seq, t.Errorf)
			if read := readTestIssue(t, handler, key); read.LastSeq != lastSeq {
				t.Errorf("%s: last_seq moved from %d to %d, want no event", step("the write that changes no link"), lastSeq, read.LastSeq)
			}
			if again := blockedByRowVersions(t, database, key); again != rows {
				t.Errorf("%s: the rows moved from %s to %s, want them left", step("the write that changes no link"), rows, again)
			}
			requireNeedsHeld(t, handler, database, step("the write that changes no link"), key, []string{b, c})
		})
	}

	t.Run("the keys merge into the tuples that stand, not into the rows", func(t *testing.T) {
		rowAlone, tupleAlone := keys[4], keys[5]
		seedBlockedByRow(t, database, rowAlone, a)
		seedNeedsTuple(t, database, graphstore.KindIssue, tupleAlone, graphstore.KindIssue, a, true)

		// A key the rows hold and no tuple states is stated by nobody: the write does not name it.
		seq := lastTupleSeq(t, database)
		answer := sendBlockerChange(t, handler, "v2", rowAlone, map[string]any{"needs_add": []string{b}})
		requireBlockerChange(t, "the add beside a row no tuple states", answer, []string{a, b}, []string{b}, nil)
		requireNeedsDelta(t, database, "the add beside a row no tuple states", rowAlone, seq,
			eventOf(t, database, "issue.updated", "issue_key", rowAlone), nil, []string{b})
		if got := standingNeeds(t, database, rowAlone); !slices.Equal(got, []string{b}) {
			t.Errorf("the add beside a row no tuple states left the tuples of %s holding %v, want %v", rowAlone, got, []string{b})
		}
		if got := blockedByRows(t, database, rowAlone); !slices.Equal(got, []string{a, b}) {
			t.Errorf("the add beside a row no tuple states left the rows of %s holding %v, want %v", rowAlone, got, []string{a, b})
		}

		// A key only a tuple holds is retracted where the write removes it beside a key it adds,
		// though the rows held no link of it to remove.
		seq = lastTupleSeq(t, database)
		answer = sendBlockerChange(t, handler, "v2", tupleAlone, map[string]any{"needs_add": []string{b}, "needs_remove": []string{a}})
		requireBlockerChange(t, "the remove of a tuple no row projects", answer, []string{b}, []string{b}, nil)
		requireNeedsDelta(t, database, "the remove of a tuple no row projects", tupleAlone, seq,
			eventOf(t, database, "issue.updated", "issue_key", tupleAlone), []string{a}, []string{b})
		requireNeedsHeld(t, handler, database, "the remove of a tuple no row projects", tupleAlone, []string{b})
	})
}

// needsBody is a write body that names targets under spelling, the member a write names its
// dependency list by, needs or blocked_by, beside fields. A nil targets sends the member as JSON
// null.
func needsBody(spelling string, targets []string, fields map[string]any) map[string]any {
	body := map[string]any{spelling: targets}
	for name, value := range fields {
		body[name] = value
	}
	return body
}

// needsWrite sends one write as alice and fails unless it answers want, answering the body.
func needsWrite(t *testing.T, handler http.Handler, method, target string, body map[string]any, want int) map[string]json.RawMessage {
	t.Helper()
	response := dispatchRequest(t, handler, method, target, body, "alice")
	if response.Code != want {
		t.Fatalf("%s %s %v: status=%d body=%s, want %d", method, target, body, response.Code, response.Body.String(), want)
	}
	return decodeBody[map[string]json.RawMessage](t, response)
}

// writtenKey is the key of the issue a write answers.
func writtenKey(t *testing.T, fields map[string]json.RawMessage) string {
	t.Helper()
	var key string
	if err := json.Unmarshal(fields["key"], &key); err != nil || key == "" {
		t.Fatalf("the write answers the key %s, err %v", fields["key"], err)
	}
	return key
}

// requireCycle fails unless response is the 409 of a dependency cycle under code.
func requireCycle(t *testing.T, what string, response *httptest.ResponseRecorder, code string) {
	t.Helper()
	if got := decodeBody[errorBody](t, response); response.Code != http.StatusConflict || got.Code != code {
		t.Fatalf("%s: status=%d body=%s, want 409 %s", what, response.Code, response.Body.String(), code)
	}
}

// lastTupleSeq is the newest seq of the store's log, 0 for an empty log: every tuple a later write
// appends comes after it.
func lastTupleSeq(t *testing.T, database *store.Store) int64 {
	t.Helper()
	return countRows(t, database, `select coalesce(max(seq), 0) from graph_tuples`)
}

// requireNoNeedsAppended fails through fail unless no needs tuple was appended past seq after.
// Each caller keeps its assertion fatal or nonfatal by passing t.Fatalf or t.Errorf.
func requireNoNeedsAppended(t *testing.T, database *store.Store, what string, after int64, fail func(string, ...any)) {
	t.Helper()
	if appended := countRows(t, database, `select count(*) from graph_tuples where kind = $1 and seq > $2`, graphstore.TupleNeeds, after); appended != 0 {
		fail("%s appended %d needs tuples, want none", what, appended)
	}
}

// needsAppended is every needs tuple out of the issue key appended after seq, in log order, of any
// far end.
func needsAppended(t *testing.T, database *store.Store, key string, after int64) []graphstore.Tuple {
	t.Helper()
	history, err := graphstore.History(context.Background(), database.Pool, graphstore.KindIssue, key, graphstore.TupleNeeds)
	if err != nil {
		t.Fatalf("read the needs tuples out of %s: %v", key, err)
	}
	appended := []graphstore.Tuple{}
	for _, tuple := range history {
		if tuple.Seq > after {
			appended = append(appended, tuple)
		}
	}
	return appended
}

// requireNeedsDelta fails unless the needs tuples out of key appended after seq are a retraction of
// each target of dropped and an assertion of each target of added, and no other, each from the
// issue key to an issue, caused by event and signed by the actor that event records. It answers the
// tuples.
func requireNeedsDelta(t *testing.T, database *store.Store, what, key string, after, event int64, dropped, added []string) []graphstore.Tuple {
	t.Helper()
	appended := needsAppended(t, database, key, after)
	got := make([]string, 0, len(appended))
	for _, tuple := range appended {
		sign := "retracts"
		if tuple.Asserted {
			sign = "asserts"
		}
		got = append(got, sign+" "+tuple.ToKind+":"+tuple.ToID)
	}
	want := make([]string, 0, len(dropped)+len(added))
	for _, target := range dropped {
		want = append(want, "retracts "+graphstore.KindIssue+":"+target)
	}
	for _, target := range added {
		want = append(want, "asserts "+graphstore.KindIssue+":"+target)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s appended the needs tuples %v out of %s, want %v", what, got, key, want)
	}
	if len(appended) == 0 {
		return appended
	}
	actor := eventActor(t, database, event)
	for _, tuple := range appended {
		if tuple.FromKind != graphstore.KindIssue || tuple.FromID != key || tuple.SourceEvent != event || !reflect.DeepEqual(tuple.Who, actor) {
			t.Errorf("%s appended %+v, want a tuple out of issue %s caused by event %d and signed by %+v", what, tuple, key, event, actor)
		}
	}
	return appended
}

// eventActor is the actor the event id records.
func eventActor(t *testing.T, database *store.Store, id int64) model.Actor {
	t.Helper()
	return scanEventActor(t, database, "select actor from events where id = $1", id)
}

// standingNeeds is the far end of each needs tuple from the issue key to an issue whose newest
// tuple asserts it, sorted: the dependency list the store holds, read from the whole log here
// rather than through the writer's own read.
func standingNeeds(t *testing.T, database *store.Store, key string) []string {
	t.Helper()
	history, err := graphstore.History(context.Background(), database.Pool, graphstore.KindIssue, key, graphstore.TupleNeeds)
	if err != nil {
		t.Fatalf("read the needs tuples out of %s: %v", key, err)
	}
	newest := map[string]bool{}
	for _, tuple := range history {
		if tuple.ToKind == graphstore.KindIssue {
			newest[tuple.ToID] = tuple.Asserted
		}
	}
	standing := []string{}
	for target, asserted := range newest {
		if asserted {
			standing = append(standing, target)
		}
	}
	slices.Sort(standing)
	return standing
}

// blockedByRows is the target of each blocked_by row of the issue key, in byte order.
func blockedByRows(t *testing.T, database *store.Store, key string) []string {
	t.Helper()
	var targets []string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(target_key order by target_key collate "C"), '{}')
		from issue_links where issue_key = $1 and kind = 'blocked_by'
	`, key).Scan(&targets); err != nil {
		t.Fatalf("read the blocked_by rows of %s: %v", key, err)
	}
	return targets
}

// blockedByRowVersions is each blocked_by row of the issue key with the transaction that wrote it,
// so a write that writes the rows again, even to the same targets, moves it.
func blockedByRowVersions(t *testing.T, database *store.Store, key string) string {
	t.Helper()
	var versions string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(target_key || '@' || xmin::text, ',' order by target_key), '')
		from issue_links where issue_key = $1 and kind = 'blocked_by'
	`, key).Scan(&versions); err != nil {
		t.Fatalf("read the blocked_by rows of %s: %v", key, err)
	}
	return versions
}

// requireNeedsHeld fails unless the store's tuples, the blocked_by rows and a read of the issue key
// each hold want as its dependency list.
func requireNeedsHeld(t *testing.T, handler http.Handler, database *store.Store, what, key string, want []string) {
	t.Helper()
	if got := standingNeeds(t, database, key); !slices.Equal(got, want) {
		t.Errorf("%s: the needs tuples of %s hold %v, want %v", what, key, got, want)
	}
	if got := blockedByRows(t, database, key); !slices.Equal(got, want) {
		t.Errorf("%s: the blocked_by rows of %s hold %v, want %v", what, key, got, want)
	}
	if read := readTestIssue(t, handler, key); !slices.Equal(read.BlockedBy, want) || !slices.Equal(read.Needs, want) {
		t.Errorf("%s: a read of %s answers needs %v and blocked_by %v, want both %v", what, key, read.Needs, read.BlockedBy, want)
	}
}

// requirePendingEvent fails unless the newest eventType event of the issue key carries waits under
// both names, names blocked_by among its changed fields exactly when changed says, and names the
// issues edges among the references it moved, and no other issue.
func requirePendingEvent(t *testing.T, database *store.Store, what, eventType, key string, waits []string, changed bool, edges []string) {
	t.Helper()
	requireIssueWaits(t, what+"'s "+eventType, newestEventPayload[map[string]json.RawMessage](t, database, eventType, key), waits)
	fields := newestEventPayload[issueEventFields](t, database, eventType, key)
	if slices.Contains(fields.Changed, "blocked_by") != changed {
		t.Errorf("%s's %s names %v changed, want blocked_by among them %t", what, eventType, fields.Changed, changed)
	}
	named := []string{}
	for _, reference := range fields.ReferencesChanged {
		if reference.Kind == "issue" {
			named = append(named, reference.ID)
		}
	}
	slices.Sort(named)
	want := slices.Sorted(slices.Values(edges))
	if !slices.Equal(named, want) {
		t.Errorf("%s's %s names the issues %v among the references it moved, want %v", what, eventType, named, want)
	}
}

// writtenEvent is one event of the log: its id, its type and the issue it is on, "" for none.
type writtenEvent struct {
	id        int64
	eventType string
	issue     string
}

// eventsAfter is every event after the event id, in log order.
func eventsAfter(t *testing.T, database *store.Store, after int64) []writtenEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select id, type, coalesce(issue_key, '') from events where id > $1 order by id`, after)
	if err != nil {
		t.Fatalf("read the events after %d: %v", after, err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (writtenEvent, error) {
		var event writtenEvent
		return event, row.Scan(&event.id, &event.eventType, &event.issue)
	})
	if err != nil {
		t.Fatalf("read the events after %d: %v", after, err)
	}
	return events
}

// seedNeedsTuple appends one needs tuple from fromKind/from to toKind/to, asserting it or
// retracting it, at the sentinel and in a transaction of its own: a fact a writer of no event left,
// which a write of from's dependency list reads as it reads its own.
func seedNeedsTuple(t *testing.T, database *store.Store, fromKind, from, toKind, to string, asserted bool) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{
			FromKind: fromKind, FromID: from, Kind: graphstore.TupleNeeds, ToKind: toKind, ToID: to,
			At: time.Now().UTC(), Who: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent, Asserted: asserted,
		}})
	}); err != nil {
		t.Fatalf("seed the needs tuple %s/%s to %s/%s, asserted %t: %v", fromKind, from, toKind, to, asserted, err)
	}
}

// writeNeedsTwins writes, in tx, what the store states of blocked_by rows a fixture writes as SQL
// right after it in the same transaction, as an issue write states it before the rows that project
// it (graphstore.Write, as cmd/seed-issue-shape's seed writes them): the node of each issue of
// nodes, and an asserted needs tuple out of each waiter of waits into its target, each pair
// {waiter, target}, signed by who at at and at the sentinel, since no event records a fixture's
// rows. nodes names only the issues the fixture wrote as rows: an issue the API made holds the node
// its create wrote, which a write here must not state again with another writer and time.
func writeNeedsTwins(ctx context.Context, tx pgx.Tx, nodes []graphstore.Node, waits [][2]string, who model.Actor, at time.Time) error {
	tuples := make([]graphstore.Tuple, len(waits))
	for index, wait := range waits {
		tuples[index] = graphstore.Tuple{
			FromKind: graphstore.KindIssue, FromID: wait[0], Kind: graphstore.TupleNeeds,
			ToKind: graphstore.KindIssue, ToID: wait[1],
			At: at, Who: who, SourceEvent: graphstore.NoEvent, Asserted: true,
		}
	}
	return graphstore.Write(ctx, tx, nodes, tuples)
}

// seedBlockedByRow writes one blocked_by row of the issue key on target and no tuple, as a build
// before the needs tuples writes its rows.
func seedBlockedByRow(t *testing.T, database *store.Store, key, target string) {
	t.Helper()
	seedExec(t, database, "a blocked_by row of "+key+" alone", `
		insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)
	`, key, target)
}

// installNeedsWriteOrder installs, in the test's own database, triggers that log what a dependency
// write does, in the order it does it and with the transaction each step runs in: the insert of
// every event, every needs tuple from an issue to an issue, and every statement that deletes or
// inserts blocked_by rows, a statement that touches none included.
func installNeedsWriteOrder(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "the log of a dependency write's steps", `
		create table needs_write_order (seq bigserial primary key, what text not null, xact bigint not null default txid_current());
		create function needs_write_order_event() returns trigger language plpgsql as $$
		begin
			insert into needs_write_order (what) values ('event ' || new.type || ' ' || coalesce(new.issue_key, ''));
			return null;
		end $$;
		create trigger needs_write_order_event after insert on events for each row execute function needs_write_order_event();
		create function needs_write_order_tuple() returns trigger language plpgsql as $$
		begin
			insert into needs_write_order (what) values (
				'tuple ' || new.from_id || case when new.asserted then ' needs ' else ' drops ' end || new.to_id);
			return null;
		end $$;
		create trigger needs_write_order_tuple after insert on graph_tuples for each row
			when (new.kind = 'needs' and new.from_kind = 'issue' and new.to_kind = 'issue')
			execute function needs_write_order_tuple();
		create function needs_write_order_rows() returns trigger language plpgsql as $$
		begin
			insert into needs_write_order (what) values ('rows ' || lower(tg_op));
			return null;
		end $$;
		create trigger needs_write_order_rows after insert or delete on issue_links for each statement
			execute function needs_write_order_rows();
	`)
}

// needsOrderEntry is one step of the log installNeedsWriteOrder keeps, and its transaction.
type needsOrderEntry struct {
	what string
	xact int64
}

// lastNeedsOrderSeq is the newest seq of that log, 0 for none.
func lastNeedsOrderSeq(t *testing.T, database *store.Store) int64 {
	t.Helper()
	return countRows(t, database, `select coalesce(max(seq), 0) from needs_write_order`)
}

// needsOrderAfter is every step of that log after seq, in order, and the newest seq it read.
func needsOrderAfter(t *testing.T, database *store.Store, after int64) ([]needsOrderEntry, int64) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select seq, what, xact from needs_write_order where seq > $1 order by seq`, after)
	if err != nil {
		t.Fatalf("read the steps logged after %d: %v", after, err)
	}
	defer rows.Close()
	var entries []needsOrderEntry
	last := after
	for rows.Next() {
		var entry needsOrderEntry
		if err := rows.Scan(&last, &entry.what, &entry.xact); err != nil {
			t.Fatalf("read a step logged after %d: %v", after, err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the steps logged after %d: %v", after, err)
	}
	return entries, last
}

// requireStoreFirst fails unless entries, the steps one write logged, hold the event primary, then,
// in primary's transaction and with no step between them, the needs tuples tuples, in any order,
// then the blocked_by statements rows, in that order, and no needs tuple or blocked_by statement
// before primary, after those, or in another transaction.
func requireStoreFirst(t *testing.T, what string, entries []needsOrderEntry, primary string, tuples, rows []string) {
	t.Helper()
	at := slices.IndexFunc(entries, func(entry needsOrderEntry) bool { return entry.what == primary })
	if at < 0 {
		t.Fatalf("%s logged %v, with no %s", what, entries, primary)
	}
	writes := func(step string) bool { return strings.HasPrefix(step, "tuple ") || strings.HasPrefix(step, "rows ") }
	var following []string
	for index, entry := range entries {
		switch {
		case index > at && entry.xact == entries[at].xact:
			following = append(following, entry.what)
		case writes(entry.what):
			t.Fatalf("%s logged %q before its %s or in another transaction: %v", what, entry.what, primary, entries)
		}
	}
	held := len(tuples) + len(rows)
	if len(following) < held ||
		!slices.Equal(slices.Sorted(slices.Values(following[:len(tuples)])), slices.Sorted(slices.Values(tuples))) ||
		!slices.Equal(following[len(tuples):held], rows) {
		t.Fatalf("%s logged %v after its %s, want the needs tuples %v and then %v", what, following, primary, tuples, rows)
	}
	for _, step := range following[held:] {
		if writes(step) {
			t.Fatalf("%s logged %q after its blocked_by statements: %v", what, step, following)
		}
	}
}
