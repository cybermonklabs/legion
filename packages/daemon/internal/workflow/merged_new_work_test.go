package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The tests of new work on a closed issue whose work merged (D17 of the done-by-checks plan, Task
// 13) that the engine decides alone: a child of a tree that runs, the request that waits on its
// merge read, the read's fact, and how a request ends. Each drives the waitRig of
// close_wait_test.go, whose root works in implementing, so the child's tree is live.

// mnwMerge is the child's merge as GitHub answers the merge read: pull request #43 into main.
var mnwMerge = record.Merge{Number: waitChildNumber, Head: headTwo, SHA: waitChildMerge, Base: "main", Repo: waitRepo, MergedAt: waitMergedAt}

// closedChild is a rig whose root works in implementing and whose child closed at generation 3 with
// its design gate approved. With merged set the record holds the child's merge snapshot
// (ANSWERED). Without it the record holds no row that bears on the merge (NONE).
func closedChild(t *testing.T, rig *waitRig, merged bool) {
	t.Helper()
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Done, "done")
	approvedGate(t, rig, waitChild)
	if merged {
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			_, err := record.NewStore().PutMergeSnapshot(t.Context(), tx, waitChild, mnwMerge)
			return err
		})
	}
}

// todoBy is the child's move to todo at seq, as who wrote it: "controller", "architect" and
// "operator" are a route's own write (intake.OwnStatusWrite), "person" a Dispatch user's event,
// "session" an event a session wrote, and "" an event that names no actor, whose request names no
// person.
func todoBy(who string, seq int64) intake.DispatchIssue {
	fact := intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: "todo", Title: waitChild, Parent: waitRoot,
		Rank: "V", ResolvedRepo: waitRepo, ClaimKnown: true}
	switch who {
	case "controller":
		fact.DaemonActor, fact.StatusMoveSeq, fact.Requester = true, seq, claim.RoleController
	case "architect":
		fact.DaemonActor, fact.StatusMoveSeq, fact.Requester = true, seq, claim.RoleArchitect
	case "operator":
		fact.DaemonActor, fact.StatusMoveSeq, fact.Requester, fact.PersonActor = true, seq, record.RequesterPerson, "operator"
	case "person":
		fact.PersonActor = "a-person"
	case "session":
		fact.ActorSession = "ses-elsewhere"
	}
	return fact
}

func TestOnlyTheInitiatorClosesTheNextChangeAfterRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		kept bool
	}{
		{name: "fresh todo"},
		{name: "kept todo with the older person's text", kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const older, initiator = "older-person", "initiating-person"
			rig := newWaitRig(t, "")
			closedChild(t, rig, true)
			issue := rig.issue(waitChild)
			todo := todoBy("person", issue.LastDispatchSeq+1)
			todo.PersonActor = initiator
			request := RequestOf(todo)
			factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
				oldText := "Work left open by the previous change."
				if tc.kept {
					oldText = request.Text
				}
				_, err := record.NewStore().PutDefect(ctx, tx, record.Defect{
					Issue: issue.Key, Generation: issue.Generation, CarriedBy: issue.Generation,
					Kind: record.DefectKindRequest, Role: record.RequesterPerson, Person: older,
					Text: oldText, ReportedAt: rig.now,
				})
				if err != nil || !tc.kept {
					return err
				}
				return rig.engine.KeepRequest(ctx, tx, issue, request)
			})
			if tc.kept {
				request.Recorded = true
				factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
					_, err := rig.engine.StartRequestedChange(ctx, tx, issue.Key, request, ChangeInPlace(issue))
					return err
				})
			} else {
				rig.fact(todo)
			}
			started := rig.started(waitChild, changeGeneration, 1)
			carried := rig.requests(waitChild)
			if len(carried) != 2 || carried[0].person != older || carried[1].person != initiator ||
				carried[0].carriedBy != changeGeneration || carried[1].carriedBy != changeGeneration {
				t.Fatalf("carried requests = %+v, want the older request and the initiating todo", carried)
			}
			// Rebuild the workflow engine over the same database, with no state from its predecessor.
			restarted := newWaitRigOn(t, rig.pool, "")
			restarted.now, restarted.facts = rig.now, rig.facts
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				issue, err := record.NewStore().Issue(t.Context(), tx, waitChild)
				if err != nil {
					return err
				}
				waits, requester, err := restarted.engine.CloseWaits(t.Context(), tx, *issue)
				if err == nil && (!waits || requester != initiator) {
					t.Errorf("close decision after restart = (%t, %q), want (true, %q)", waits, requester, initiator)
				}
				return err
			})
			done := todoBy("person", started.LastDispatchSeq+1)
			done.Status, done.Type, done.PersonActor = "done", "issue.closed", older
			restarted.fact(done)
			held := restarted.issue(waitChild)
			if held.NextChange != changeGeneration {
				t.Fatalf("the older requester's done closed the change; only %s can close it", initiator)
			}
			done.Seq, done.StatusMoveSeq, done.PersonActor = held.LastDispatchSeq+1, held.LastDispatchSeq+1, initiator
			restarted.fact(done)
			if got := restarted.issue(waitChild); got.Phase != phase.Done || got.NextChange != 0 {
				t.Fatalf("the initiator's done left the issue in %s with change %d, want done with no open change", got.Phase, got.NextChange)
			}
		})
	}
}

func TestTheInitiatorsCloseSettlesTheirRequestAcrossLoginSpellings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, todoLogin, doneLogin string
		legacy                     bool
	}{
		{name: "new request", todoLogin: " REQUESTER\t", doneLogin: "requester"},
		{name: "request stored by an older release", todoLogin: "requester", doneLogin: " ReQuEsTeR\t", legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			closedChild(t, rig, true)
			applyStatus := func(rig *waitRig, issue record.Issue, typ, status, actorKind, actorID string) {
				t.Helper()
				seq := issue.LastDispatchSeq + 1
				raw, err := json.Marshal(map[string]any{
					"id": seq, "issue_key": issue.Key, "seq": seq, "type": typ, "notify": true,
					"actor": map[string]string{"kind": actorKind, "id": actorID},
					"payload": map[string]any{"key": issue.Key, "status": status, "title": issue.Title,
						"parent": issue.Parent, "rank": issue.Rank, "resolved_repo": issue.Repo,
						"claim": nil, "changed": []string{"status"}},
				})
				if err != nil {
					t.Fatal(err)
				}
				fact, _, err := intake.DecodeDispatchEvent(issue.Project, issue.Key, raw)
				if err != nil || fact == nil {
					t.Fatalf("decode %s by %q: got %T, error %v", typ, actorID, fact, err)
				}
				rig.fact(fact)
			}
			applyStatus(rig, rig.issue(waitChild), "issue.updated", "todo", "user", tc.todoLogin)
			started := rig.started(waitChild, changeGeneration, 1)
			requests := rig.requests(waitChild)
			if len(requests) != 1 || requests[0].id != started.NextChangeRequestID {
				t.Fatalf("premise: change initiator %d, requests %+v; want the Todo as the sole request", started.NextChangeRequestID, requests)
			}
			id := requests[0].id
			if tc.legacy {
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(t.Context(), "update defects set person = $2 where id = $1", id, " REQUESTER\t")
					return err
				})
			}
			restarted := newWaitRigOn(t, rig.pool, "")
			restarted.now, restarted.facts = rig.now, rig.facts
			applyStatus(restarted, started, "issue.closed", "done", "user", "requeſter")
			held := restarted.issue(waitChild)
			if got := restarted.requests(waitChild); held.NextChange != changeGeneration || len(got) != 1 || got[0].withdrawn != "" {
				t.Fatalf("different person's close left change %d, requests %+v; want the change and its request open", held.NextChange, got)
			}
			// Dispatch must restore todo before another person's done can change its status.
			if held.DispatchStatus != "done" || restarted.reassertions(waitChild, "todo") != 1 {
				t.Fatalf("the refused close left Dispatch at %s with %d restores to todo; want done with one restore", held.DispatchStatus, restarted.reassertions(waitChild, "todo"))
			}
			applyStatus(restarted, held, "issue.updated", "todo", "session", dispatch.DaemonSession(waitChild))
			restored := restarted.issue(waitChild)
			if restored.DispatchStatus != "todo" || restored.NextChange != changeGeneration {
				t.Fatalf("the daemon's restore left Dispatch at %s with change %d; want todo and unchanged generation", restored.DispatchStatus, restored.NextChange)
			}
			applyStatus(restarted, restored, "issue.closed", "done", "user", tc.doneLogin)
			if got := restarted.issue(waitChild); got.Phase != phase.Done || got.NextChange != 0 {
				t.Fatalf("the initiator's close left phase %s, change %d; want done and no open change", got.Phase, got.NextChange)
			}
			if got := restarted.requests(waitChild); len(got) != 1 || got[0].id != id || got[0].withdrawn != record.DefectClosedByPerson {
				t.Fatalf("the initiator closed the issue but left requests %+v; want request %d withdrawn as %s", got, id, record.DefectClosedByPerson)
			}
		})
	}
}

func TestARecordedTodoCarriesBothKeptRequestsWithoutNamingAnInitiator(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	closedChild(t, rig, true)
	issue := rig.issue(waitChild)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		issue.Status, issue.DispatchStatus, issue.LastDispatchSeq = "todo", "todo", issue.LastDispatchSeq+1
		if err := rig.engine.WriteIssue(ctx, tx, issue); err != nil {
			return err
		}
		for _, person := range []string{"alice", "bob"} {
			if err := rig.engine.KeepRequest(ctx, tx, issue, Request{
				Requester: record.RequesterPerson, Person: person, Text: "More work.",
			}); err != nil {
				return err
			}
		}
		_, err := rig.engine.StartRequestedChange(ctx, tx, issue.Key, RecordedRequest(issue), ChangeInPlace(issue))
		return err
	})
	started := rig.started(waitChild, changeGeneration, 1)
	if started.NextChangeRequestID != 0 || started.CloseWaitSince == nil {
		t.Fatalf("started with request ID %d and wait since %v; want no initiator and an anchored wait",
			started.NextChangeRequestID, started.CloseWaitSince)
	}
	requests := rig.requests(waitChild)
	if len(requests) != 2 || requests[0].person != "alice" || requests[1].person != "bob" ||
		requests[0].carriedBy != changeGeneration || requests[1].carriedBy != changeGeneration {
		t.Fatalf("requests after the recorded todo = %+v, want only the two kept requests carried into the change", requests)
	}
}

func TestAControllerChangeStillWaitsForACarriedPersonRequest(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	closedChild(t, rig, true)
	issue := rig.issue(waitChild)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.KeepRequest(ctx, tx, issue, Request{
			Requester: record.RequesterPerson, Person: "older-person", Text: "Carry this work too.",
		})
	})
	rig.fact(todoBy("controller", 2))
	change := rig.started(waitChild, changeGeneration, 1)
	requests := rig.requests(waitChild)
	if len(requests) != 2 || requests[0].person != "older-person" || requests[0].carriedBy != changeGeneration ||
		requests[1].role != claim.RoleController || change.NextChangeRequestID != requests[1].id {
		t.Fatalf("the controller's change does not carry both requests: %+v", requests)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		waits, requester, err := rig.engine.CloseWaits(t.Context(), tx, change)
		if err == nil && (!waits || requester != "") {
			t.Errorf("a controller-started change carrying a person's open request gives (%t, %q), want (true, \"\")", waits, requester)
		}
		return err
	})
}

func TestAChangeStartedByTheCloseJudgeNamesItsKeptRequester(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedChild(t, rig)
	issue := rig.issue(waitChild)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.KeepRequest(ctx, tx, issue, Request{
			Requester: record.RequesterPerson, Person: "initiating-person", Text: "Work requested while the child cannot re-enter.",
		})
	})
	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
	change := rig.started(waitChild, changeGeneration, 1)
	requests := rig.requests(waitChild)
	if len(requests) != 1 || change.NextChangeRequestID != requests[0].id {
		t.Errorf("the judge started change with request ID %d and carried %+v; want the kept request's ID", change.NextChangeRequestID, requests)
	}
	restarted := newWaitRigOn(t, rig.pool, "")
	changed := restarted.issue(waitChild)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		waits, requester, err := restarted.engine.CloseWaits(t.Context(), tx, changed)
		if err == nil && (!waits || requester != "initiating-person") {
			t.Errorf("the judge's change gives (%t, %q), want (true, \"initiating-person\")", waits, requester)
		}
		return err
	})
}

func TestAPersonsBearerCanCloseAnIssueWaitingWithoutARequester(t *testing.T) {
	t.Parallel()
	for _, key := range []string{waitRoot, waitChild} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			if key == waitRoot {
				mergedRoot(t, rig)
			} else {
				mergedChild(t, rig)
			}
			issue := rig.issue(key)
			if !issue.ObservedCloseWaits || issue.ObservedCloseWaitRequester != "" {
				t.Fatalf("premise: observed close = (%t, %q), want waiting without a requester", issue.ObservedCloseWaits, issue.ObservedCloseWaitRequester)
			}
			raw, err := json.Marshal(map[string]any{
				"type": "issue.closed", "project": "LEGION", "issue_key": key, "seq": issue.LastDispatchSeq + 1,
				"id": issue.LastDispatchSeq + 1, "notify": true,
				"actor": map[string]any{"kind": "session", "id": "person-cli", "owner": "a-person"},
				"payload": map[string]any{"key": key, "title": issue.Title, "rank": issue.Rank, "parent": issue.Parent,
					"status": "done", "closed_by_person": true, "resolved_repo": issue.Repo},
			})
			if err != nil {
				t.Fatal(err)
			}
			fact, _, err := intake.DecodeDispatchEvent("LEGION", key, raw)
			if err != nil {
				t.Fatal(err)
			}
			rig.fact(fact)
			// Admission records the board status; this rig runs the workflow alone.
			endedByAnAct(t, rig, key)
			if got := rig.reassertions(key, issue.Status); got != 0 {
				t.Fatalf("the daemon queued %d set-backs of a person's close; want none", got)
			}
		})
	}
}

// pendingRead is the issue's standing merge_read row, and whether one stands. It fails the test
// where more than one stands: one row stands for an issue at a time.
func (r *waitRig) pendingRead(issue string) (record.MergeRead, bool) {
	r.t.Helper()
	rows := issueOutboxOf(r.t, r.pool, issue, string(record.OutboxKindMergeRead))
	switch len(rows) {
	case 0:
		return record.MergeRead{}, false
	case 1:
	default:
		r.t.Fatalf("%s holds %d merge_read rows, want at most one", issue, len(rows))
	}
	var read record.MergeRead
	if err := json.Unmarshal(rows[0].payload, &read); err != nil {
		r.t.Fatalf("decode the merge_read row of %s: %v", issue, err)
	}
	return read, true
}

// waitsOn fails the test unless the request on issue waits for its merge read: the record stands
// at generation 3 at done with the status todo, no change started, and one merge_read row of that
// generation stands, asked by requester. It answers the row.
func (r *waitRig) waitsOn(issue string, requester claim.Role) record.MergeRead {
	r.t.Helper()
	got := r.issue(issue)
	if got.Generation != waitGeneration || got.Phase != phase.Done || got.Status != "todo" || got.NextChange != 0 {
		r.t.Fatalf("%s stands at generation %d in %s with status %s and change %d, want generation %d at done with todo and no change: the request waits for its merge read",
			issue, got.Generation, got.Phase, got.Status, got.NextChange, waitGeneration)
	}
	read, standing := r.pendingRead(issue)
	if !standing || read.Generation != waitGeneration || read.Requester != requester || read.Request == "" {
		r.t.Fatalf("%s's merge read = %+v (standing %t), want one of generation %d asked by %s with its text", issue, read, standing, waitGeneration, requester)
	}
	return read
}

// requestSeen is one request row (kind request) as these tests read it: person is the asker it
// keeps (record.Defect.Person).
type requestSeen struct {
	id        int64
	role      claim.Role
	text      string
	person    string
	carriedBy uint64
	withdrawn string
}

// requests is every request row of issue, oldest first.
func (r *waitRig) requests(issue string) []requestSeen {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select id, role, text, person, coalesce(carried_by, 0), coalesce(withdraw_reason, '')
		from defects where issue = $1 and kind = 'request' order by id`, issue)
	if err != nil {
		r.t.Fatalf("read the requests of %s: %v", issue, err)
	}
	defer rows.Close()
	var seen []requestSeen
	for rows.Next() {
		var row requestSeen
		var role string
		var carried int64
		if err := rows.Scan(&row.id, &role, &row.text, &row.person, &carried, &row.withdrawn); err != nil {
			r.t.Fatalf("scan a request of %s: %v", issue, err)
		}
		row.role, row.carriedBy = claim.Role(role), uint64(carried)
		seen = append(seen, row)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the requests of %s: %v", issue, err)
	}
	return seen
}

// changeFor fails the test unless issue's one next change started at generation 4 carrying one
// request of role with text, and answers that request.
func (r *waitRig) changeFor(issue string, role claim.Role, text string) requestSeen {
	r.t.Helper()
	r.started(issue, changeGeneration, 1)
	got := r.requests(issue)
	if len(got) != 1 || got[0].role != role || got[0].carriedBy != changeGeneration || got[0].text != text {
		r.t.Fatalf("the requests of %s = %+v, want one of %s carried by %d with the text %q", issue, got, role, changeGeneration, text)
	}
	return got[0]
}

// answered is the merge read's fact for issue at generation, carrying merge.
func (r *waitRig) answered(issue string, generation uint64, merge record.Merge) {
	r.t.Helper()
	r.fact(intake.MergeRead{Issue: issue, Generation: generation, Merge: merge})
}

// A request for new work on a closed child whose record shows no merge (NONE) waits for its merge
// read, and survives every later event while it waits: a rank change and a label change before the
// read lands lose nothing, and the read starts one change carrying the request as it stood. Each
// request keeps who asked, its text and the person who asked (record.MergeRead.Person, then
// record.Defect.Person) through the read. A person's later request makes the controller's pending
// request the person's, before the read's first turn and after its fact was prepared. No later
// request writes its asker over a pending request of a person: the operator's grant asking again
// keeps its own request as its row, the pending request keeps a-person, and another person's done
// ends the kept one, which names nobody, and leaves a-person's open. A later request of a session,
// the controller's or an architect's, changes neither the person nor the text, and neither does an
// event a session wrote.
func TestAPendingRequestSurvivesItsUnreadMergeRead(t *testing.T) {
	t.Parallel()

	t.Run("rank and label events while the read waits lose nothing", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, false)
		rig.fact(todoBy("controller", 2))
		read := rig.waitsOn(waitChild, claim.RoleController)
		rank := todoBy("person", 3)
		rank.Rank = "W"
		rig.fact(rank)
		label := todoBy("person", 4)
		label.Rank, label.Labels = "W", []string{"legion", "ops"}
		rig.fact(label)
		if again := rig.waitsOn(waitChild, claim.RoleController); again.Request != read.Request {
			t.Fatalf("the request after the rank and label events = %q, want it as it stood, %q", again.Request, read.Request)
		}
		rig.answered(waitChild, waitGeneration, mnwMerge)
		rig.changeFor(waitChild, claim.RoleController, read.Request)
	})

	for _, who := range []string{"person", "operator", "architect"} {
		t.Run("a request of "+who+" keeps its asker and its text through the read", func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			closedChild(t, rig, false)
			rig.fact(todoBy(who, 2))
			asker := map[string]claim.Role{"person": record.RequesterPerson, "operator": record.RequesterPerson, "architect": claim.RoleArchitect}[who]
			// The operator's grant names no person: its request is a person's whose door names none.
			person := map[string]string{"person": "a-person", "operator": "", "architect": ""}[who]
			read := rig.waitsOn(waitChild, asker)
			if read.Person != person {
				t.Fatalf("the merge read of %s's request names the person %q, want %q", who, read.Person, person)
			}
			rig.answered(waitChild, waitGeneration, mnwMerge)
			if got := rig.changeFor(waitChild, asker, read.Request); got.person != person {
				t.Fatalf("the request row of %s's request names the person %q, want %q", who, got.person, person)
			}
		})
	}

	// progress is where the read stands when the person's request comes: before its first turn, or
	// past its last GET with its answer saved, whose fact the executor has prepared.
	for _, tc := range []struct {
		name     string
		progress *record.MergeReadProgress
	}{
		{name: "before the read's first turn"},
		{name: "after the read's fact was prepared", progress: &record.MergeReadProgress{Stage: record.MergeReadStageCandidates, Attempts: 3,
			Candidates: []record.MergeReadCandidate{{Repo: waitRepo, Number: waitChildNumber, Source: record.MergeReadSourceLink,
				Answer: &record.MergeReadAnswer{Merged: true, Names: true, Head: headTwo, SHA: waitChildMerge, Base: "main", MergedAt: waitMergedAt}}}}},
	} {
		t.Run("a person's later request replaces the controller's "+tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			closedChild(t, rig, false)
			rig.fact(todoBy("controller", 2))
			controller := rig.waitsOn(waitChild, claim.RoleController)
			if tc.progress != nil {
				encoded, err := json.Marshal(tc.progress)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := rig.pool.Exec(t.Context(), `update outbox set payload = jsonb_set(payload, '{progress}', $2::jsonb)
					where issue = $1 and kind = 'merge_read'`, waitChild, string(encoded)); err != nil {
					t.Fatalf("stand the read at its prepared fact: %v", err)
				}
			}
			rig.fact(todoBy("operator", 3))
			person := rig.waitsOn(waitChild, record.RequesterPerson)
			if person.Request == controller.Request {
				t.Fatalf("the pending request kept the controller's text %q, want the operator's", controller.Request)
			}
			// The operator's grant names no person, so the takeover leaves the row naming none.
			if controller.Person != "" || person.Person != "" {
				t.Fatalf("the merge read named the person %q for the controller's request and %q after the operator's, want none for either",
					controller.Person, person.Person)
			}
			if tc.progress != nil && person.Progress.Attempts != tc.progress.Attempts {
				t.Fatalf("the read's progress after the person's request = %+v, want the executor's as it stood", person.Progress)
			}
			rig.answered(waitChild, waitGeneration, mnwMerge)
			if got := rig.changeFor(waitChild, record.RequesterPerson, person.Request); got.person != "" {
				t.Fatalf("the request row after the operator's takeover names the person %q, want none", got.person)
			}
		})
	}

	t.Run("a later request of a session or an architect, and a session's event, change neither person nor text", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, false)
		rig.fact(todoBy("person", 2))
		person := rig.waitsOn(waitChild, record.RequesterPerson)
		rig.fact(todoBy("controller", 3))
		rig.fact(todoBy("architect", 4))
		session := todoBy("session", 5)
		session.Rank = "W"
		rig.fact(session)
		if again := rig.waitsOn(waitChild, record.RequesterPerson); again.Request != person.Request || again.Person != "a-person" {
			t.Fatalf("the pending request after later requests = %q of %q, want the person's, %q of a-person", again.Request, again.Person, person.Request)
		}
		rig.answered(waitChild, waitGeneration, mnwMerge)
		if got := rig.changeFor(waitChild, record.RequesterPerson, person.Request); got.person != "a-person" {
			t.Fatalf("the request row names the person %q, want a-person", got.person)
		}
	})

	t.Run("the operator's later request keeps a person's pending request with its asker", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, false)
		rig.fact(todoBy("person", 2))
		asker := rig.waitsOn(waitChild, record.RequesterPerson)
		operator := todoBy("operator", 3)
		rig.fact(operator)
		if again := rig.waitsOn(waitChild, record.RequesterPerson); again.Request != asker.Request || again.Person != "a-person" {
			t.Fatalf("the pending request after the operator's = %q of %q, want a-person's, %q of a-person", again.Request, again.Person, asker.Request)
		}
		kept := rig.requests(waitChild)
		if len(kept) != 1 || kept[0].role != record.RequesterPerson || kept[0].person != "" || kept[0].carriedBy != 0 ||
			kept[0].text != RequestOf(operator).Text {
			t.Fatalf("the requests of %s after the operator's = %+v, want the operator's kept as its own row, naming nobody, carried by no change",
				waitChild, kept)
		}
		done := todoBy("", 4)
		done.Status, done.Type, done.PersonActor = "done", "issue.closed", "b-person"
		rig.fact(done)
		got := rig.requests(waitChild)
		if len(got) != 2 || got[0].id != kept[0].id || got[0].withdrawn != record.DefectClosedByPerson ||
			got[1].person != "a-person" || got[1].text != asker.Request || got[1].withdrawn != "" {
			t.Fatalf("the requests of %s after b-person's done = %+v, want the operator's ended %s and a-person's kept open with its asker",
				waitChild, got, record.DefectClosedByPerson)
		}
		closeMessage(t, rig, waitChild, got[1], "a-person", true)
	})
}

// A MergeRead fact of the pending row's issue and generation applies under the fact lock: it saves
// its merge through the snapshot's one writer (record.Store.PutMergeSnapshot) and starts one next
// change. Where a later merge's snapshot already stands, the fact's older merge changes no field of
// it, and one change still starts. A fact of an earlier generation, and one whose request no longer
// stands, applies nothing.
func TestAMergeReadAnswerKeepsTheNewerSnapshot(t *testing.T) {
	t.Parallel()

	t.Run("the read's merge is saved and one change starts", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, false)
		rig.fact(todoBy("controller", 2))
		read := rig.waitsOn(waitChild, claim.RoleController)
		rig.answered(waitChild, waitGeneration, mnwMerge)
		rig.changeFor(waitChild, claim.RoleController, read.Request)
		if got := rig.issue(waitChild).Merge; !got.MergedAt.Equal(mnwMerge.MergedAt) || got.Number != mnwMerge.Number || got.SHA != mnwMerge.SHA ||
			got.Head != mnwMerge.Head || got.Base != mnwMerge.Base {
			t.Fatalf("the snapshot after the read = %+v, want the read's merge %+v", got, mnwMerge)
		}
	})

	t.Run("a newer snapshot stands over the read's older merge", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, false)
		rig.fact(todoBy("controller", 2))
		read := rig.waitsOn(waitChild, claim.RoleController)
		newer := record.Merge{Number: 44, Head: headThree, SHA: waitLaterMerge, Base: "main", Repo: waitRepo, MergedAt: waitMergedAt.Add(time.Hour)}
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			_, err := record.NewStore().PutMergeSnapshot(t.Context(), tx, waitChild, newer)
			return err
		})
		rig.answered(waitChild, waitGeneration, mnwMerge)
		rig.changeFor(waitChild, claim.RoleController, read.Request)
		if got := rig.issue(waitChild).Merge; got.Number != newer.Number || got.SHA != newer.SHA || got.Head != newer.Head || !got.MergedAt.Equal(newer.MergedAt) {
			t.Fatalf("the snapshot after the read = %+v, want the newer merge %+v kept", got, newer)
		}
	})

	t.Run("a fact of an earlier generation applies nothing", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, false)
		rig.fact(todoBy("controller", 2))
		rig.waitsOn(waitChild, claim.RoleController)
		rig.answered(waitChild, waitGeneration-1, mnwMerge)
		rig.waitsOn(waitChild, claim.RoleController)
		if got := rig.issue(waitChild).Merge; got.Merged() {
			t.Fatalf("the snapshot after a fact of generation %d = %+v, want none", waitGeneration-1, got)
		}
	})

	t.Run("a fact whose request no longer stands applies nothing", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, false)
		rig.fact(todoBy("controller", 2))
		rig.waitsOn(waitChild, claim.RoleController)
		backlog := todoBy("controller", 3)
		backlog.Status = "backlog"
		rig.fact(backlog)
		if _, standing := rig.pendingRead(waitChild); standing {
			t.Fatalf("the merge read stands after the controller's backlog, want the request cancelled")
		}
		rig.answered(waitChild, waitGeneration, mnwMerge)
		rig.noChange(waitChild, waitGeneration)
		if got := rig.issue(waitChild).Merge; got.Merged() {
			t.Fatalf("the snapshot after a fact of no standing request = %+v, want none", got)
		}
	})
}

// A person's request ends with no pull request only on that person's word: the owner's withdrawal
// of it is refused DEFECT_REQUEST_OF_A_PERSON, and the change stays open. The person's done closes
// the issue, ends the change, so the record names no change open, and marks the request
// closed_by_person. A request of the controller, withdrawn with its evidence, ends the change with
// no pull request: the issue stands in verifying again. So does the request of the controller's
// set_status or of an architect's rerun_child whose write's echo, the daemon's own event naming no
// asker, applies before the route's own fact: the route recorded who asked before its write, and
// the echo takes that asker, whether the change starts at once or the request waits for its merge
// read.
//
// Another person's done may close the issue without ending the asker's request. A session's done
// does not end a named or unnamed person's request. A session may end an architect's or
// controller's change that opened no pull request.
//
// The rule holds wherever the request stands. A person's request that waits for its merge read
// outlives a move that ends the read: it is kept as its row, and only its asker's own done ends
// it, in the same transaction where that done is the move. A request of the controller ends with
// its read. A request a door kept on a stranded child at done ends on its asker's own done. Once
// another person's done closed the issue, or a move of the controller left the record holding it
// closed, the asker sets it to icebox, then to done, which ends the request, confirms nothing of
// its merge and starts no change. The icebox keeps the closed child's running production check:
// its checking role is not suspended and its pod stays, as at the close.
//
// A person's request its asker's backlog kept, with that person's confirmation that the work never
// merged, rides the rerun the asker's todo then takes as today (ReenterChild): the rerun carries it
// at its own generation, so the rerun's merge ends it and the judge of the close starts no change
// for it. A done of an agent of the running tree on a closed child the record holds closed, while
// Dispatch shows the controller's backlog, is set back as any such session's done
// (sessionStatusWrite): it ends nothing and posts no message of a close.
func TestAPersonsRequestDoesNotEndOnTheOwnersWithdrawal(t *testing.T) {
	t.Parallel()

	t.Run("a person's request", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, true)
		rig.fact(todoBy("person", 2))
		request := rig.requests(waitChild)
		rig.started(waitChild, changeGeneration, 1)
		if len(request) != 1 || request[0].role != record.RequesterPerson || request[0].person != "a-person" {
			t.Fatalf("the requests of %s = %+v, want one of a person that keeps a-person as its asker", waitChild, request)
		}
		result := rig.fact(intake.DefectWithdrawal{Issue: waitChild, Defect: request[0].id, Reason: "the work is done: #43 holds it", By: rig.rootArchitect()})
		if result.Refusal == nil || result.Refusal.Code != "DEFECT_REQUEST_OF_A_PERSON" {
			t.Fatalf("the owner's withdrawal of a person's request = %+v, want it refused DEFECT_REQUEST_OF_A_PERSON", result.Refusal)
		}
		rig.started(waitChild, changeGeneration, 1)
		started := rig.issue(waitChild)
		done := todoBy("person", started.LastDispatchSeq+1)
		done.Status, done.Type = "done", "issue.closed"
		rig.fact(done)
		if got := rig.issue(waitChild); got.Phase != phase.Done || got.NextChange != 0 {
			t.Fatalf("%s stands in %s with change %d open after the person's done, want done with no change open: the done ended it",
				waitChild, got.Phase, got.NextChange)
		}
		if got := rig.requests(waitChild); len(got) != 1 || got[0].withdrawn != record.DefectClosedByPerson {
			t.Fatalf("the request after the person's done = %+v, want it ended %s", got, record.DefectClosedByPerson)
		}
	})

	t.Run("a request of the controller", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, true)
		rig.fact(todoBy("controller", 2))
		request := rig.requests(waitChild)
		rig.started(waitChild, changeGeneration, 1)
		if len(request) != 1 || request[0].role != claim.RoleController {
			t.Fatalf("the requests of %s = %+v, want one of the controller", waitChild, request)
		}
		rig.withdraw(waitChild, request[0].id, "the work is done: #43 holds it")
		// The change opened no pull request, and the withdrawal resolved its one reason: the fresh
		// read of the change's generation, which every end with no pull request waits for, ends it.
		rig.readAt(waitChild, changeGeneration, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
		got := rig.issue(waitChild)
		if got.Phase != phase.Verifying || got.NextChange != 0 || got.Generation != changeGeneration {
			t.Fatalf("%s stands in %s with change %d at generation %d after the withdrawal, want the change %d ended in verifying",
				waitChild, got.Phase, got.NextChange, got.Generation, changeGeneration)
		}
	})

	// The route records who asked before its Dispatch write (record.Store.RecordOwnWriteAsker), at
	// the reading the write is fenced on, the child's sequence 1. Dispatch's echo of the write, the
	// daemon's own event naming no asker, applies first, at the write's sequence 2, and takes the
	// row (intake's ApplyFact); the route's own fact then comes at that same sequence and changes
	// nothing. The request keeps its asker, the controller's set_status or an architect's
	// rerun_child, whether the change starts at once or the request waits for its merge read, and
	// the owner's withdrawal with evidence ends it.
	for _, tc := range []struct {
		name, asker string
		role        claim.Role
		merged      bool
	}{
		{name: "the controller's request whose echo applies first starts the change", asker: "controller", role: claim.RoleController, merged: true},
		{name: "an architect's rerun_child whose echo applies first starts the change", asker: "architect", role: claim.RoleArchitect, merged: true},
		{name: "the controller's request whose echo applies first waits for its merge read", asker: "controller", role: claim.RoleController},
		{name: "an architect's rerun_child whose echo applies first waits for its merge read", asker: "architect", role: claim.RoleArchitect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			closedChild(t, rig, tc.merged)
			own := todoBy(tc.asker, 2)
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				_, recorded, err := record.NewStore().RecordOwnWriteAsker(t.Context(), tx, record.OwnWriteAsker{Issue: waitChild, ReadingSeq: 1,
					Status: own.Status, Requester: tc.role, Operation: "legion:route:" + waitChild + ":" + tc.asker})
				if err == nil && !recorded {
					err = fmt.Errorf("the asker of %s's write was not recorded", tc.asker)
				}
				return err
			})
			echo := todoBy("", 2)
			echo.DaemonActor = true
			rig.fact(echo)
			rig.fact(own)
			if !tc.merged {
				read := rig.waitsOn(waitChild, tc.role)
				rig.answered(waitChild, waitGeneration, mnwMerge)
				rig.changeFor(waitChild, tc.role, read.Request)
			}
			rig.started(waitChild, changeGeneration, 1)
			request := rig.requests(waitChild)
			if len(request) != 1 || request[0].role != tc.role || request[0].person != "" {
				t.Fatalf("the requests of %s = %+v, want one of %s that names no person", waitChild, request, tc.role)
			}
			var left int
			if err := rig.pool.QueryRow(t.Context(), "select count(*) from own_write_askers where issue = $1", waitChild).Scan(&left); err != nil || left != 0 {
				t.Fatalf("own_write_askers holds %d rows of %s after the echo (%v), want none: the echo took the route's", left, waitChild, err)
			}
			rig.withdraw(waitChild, request[0].id, "the work is done: #43 holds it")
			rig.readAt(waitChild, changeGeneration, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
			got := rig.issue(waitChild)
			if got.Phase != phase.Verifying || got.NextChange != 0 || got.Generation != changeGeneration {
				t.Fatalf("%s stands in %s with change %d at generation %d after the withdrawal, want the change %d ended in verifying",
					waitChild, got.Phase, got.NextChange, got.Generation, changeGeneration)
			}
		})
	}

	// closedBy is the child's done at seq by closer: a Dispatch user's event, or, where closer is
	// empty, an event a session wrote, which the daemon sets back on a next change.
	closedBy := func(closer string, seq int64) intake.DispatchIssue {
		done := todoBy("", seq)
		done.Status, done.Type = "done", "issue.closed"
		if closer == "" {
			done.ActorSession = "ses-elsewhere"
		} else {
			done.PersonActor = closer
		}
		return done
	}
	for _, tc := range []struct {
		name, asker    string
		role           claim.Role
		person, closer string
		ends, setBack  bool
	}{
		{name: "the asker's own done ends a person's request", asker: "person", role: record.RequesterPerson, person: "a-person",
			closer: "a-person", ends: true},
		{name: "another person's done is set back and leaves the asker's change open", asker: "person", role: record.RequesterPerson,
			person: "a-person", closer: "b-person", setBack: true},
		{name: "any person's done ends a request whose door named nobody", asker: "", role: record.RequesterPerson, closer: "b-person",
			ends: true},
		{name: "a session's done is set back and leaves a request whose door named nobody open", asker: "", role: record.RequesterPerson, setBack: true},
		{name: "another person's done ends a request of the controller", asker: "controller", role: claim.RoleController, closer: "b-person",
			ends: true},
		{name: "a session's done ends an architect's change with no pull request", asker: "architect", role: claim.RoleArchitect, ends: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			closedChild(t, rig, true)
			rig.fact(todoBy(tc.asker, 2))
			started := rig.started(waitChild, changeGeneration, 1)
			request := rig.requests(waitChild)
			if len(request) != 1 || request[0].role != tc.role || request[0].person != tc.person {
				t.Fatalf("the requests of %s = %+v, want one of %s that keeps %q as its asker", waitChild, request, tc.role, tc.person)
			}
			rig.fact(closedBy(tc.closer, started.LastDispatchSeq+1))
			if tc.setBack {
				setBackOnItsChange(t, rig, waitChild, started)
				if got := rig.requests(waitChild); len(got) != 1 || got[0].withdrawn != "" {
					t.Fatalf("the request after a session's done = %+v, want it open", got)
				}
				return
			}
			if got := rig.issue(waitChild); got.Phase != phase.Done || got.NextChange != 0 {
				t.Fatalf("%s stands in %s with change %d open after the accepted done, want done with no change open",
					waitChild, got.Phase, got.NextChange)
			}
			want := ""
			if tc.ends {
				want = record.DefectClosedByPerson
			}
			if got := rig.requests(waitChild); len(got) != 1 || got[0].withdrawn != want {
				t.Fatalf("the request after the done of %q = %+v, want its withdrawal %q", tc.closer, got, want)
			}
			if tc.closer != "" {
				closeMessage(t, rig, waitChild, request[0], tc.person, !tc.ends)
			} else if !slices.ContainsFunc(messageBodies(t, rig.pool), func(body string) bool {
				return strings.Contains(body, "Session ses-elsewhere closed "+waitChild)
			}) {
				t.Fatalf("the accepted close of %s did not name the session that closed it", waitChild)
			}
		})
	}

	t.Run("the controller session's done on a next-change root that waits for its slot is set back", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		mergedRoot(t, rig)
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
		rig.stands(waitRoot, phase.Verifying, "testing")
		// A labelled root's todo: the change waits for its slot at admitted, a root handed to Legion
		// whose tree no promotion opened for this generation yet (record.QueuedRoot).
		root := func(seq int64, status string) intake.DispatchIssue {
			return intake.DispatchIssue{Key: waitRoot, Seq: seq, Type: "issue.updated", Status: status, Title: "root", Rank: "U",
				ResolvedRepo: waitRepo, ClaimKnown: true, HandedOver: true, Labels: []string{"legion"}}
		}
		todo := root(2, "todo")
		todo.PersonActor = "a-person"
		rig.fact(todo)
		started := rig.started(waitRoot, changeGeneration, 1)
		if !started.HandedOver {
			t.Fatalf("%s's next change is not handed to Legion, want a root that waits for its slot", waitRoot)
		}
		request := rig.requests(waitRoot)
		if len(request) != 1 || request[0].role != record.RequesterPerson || request[0].person != "a-person" {
			t.Fatalf("the requests of %s = %+v, want one of a person that keeps a-person as its asker", waitRoot, request)
		}
		done := root(started.LastDispatchSeq+1, "done")
		done.Type, done.ActorSession = "issue.closed", "ses-controller"
		rig.fact(done)
		setBackOnItsChange(t, rig, waitRoot, started)
		if got := rig.requests(waitRoot); len(got) != 1 || got[0].withdrawn != "" {
			t.Fatalf("the request after the controller session's done = %+v, want it open: only a-person's own done ends it", got)
		}
	})

	// iceboxThenDone is closer's act that ends a request left open on the closed child, after the
	// event at seq: an icebox, which parks the issue, ends no request and confirms nothing, then a
	// done, which the daemon takes (doneOnClosed).
	iceboxThenDone := func(t *testing.T, rig *waitRig, closer string, seq int64) {
		t.Helper()
		icebox := closedBy(closer, seq+1)
		icebox.Status, icebox.Type = "icebox", "issue.updated"
		rig.observe(icebox)
		rig.observe(closedBy(closer, seq+2))
	}

	// A person's request that waits for its merge read outlives the move that ends the read: the
	// request is kept as a row with its asker, and only the asker's own done ends it.
	for _, tc := range []struct {
		name, closer string
		ends         bool
	}{
		{name: "another person's done ends the merge read and leaves the person's waiting request open", closer: "b-person"},
		{name: "the asker's own done ends the merge read and the request that waited for it", closer: "a-person", ends: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			closedChild(t, rig, false)
			rig.fact(todoBy("person", 2))
			rig.waitsOn(waitChild, record.RequesterPerson)
			rig.observe(closedBy(tc.closer, 3))
			if read, standing := rig.pendingRead(waitChild); standing {
				t.Fatalf("the merge read stands after the done (%+v), want it ended", read)
			}
			want := ""
			if tc.ends {
				want = record.DefectClosedByPerson
			}
			request := rig.requests(waitChild)
			if len(request) != 1 || request[0].role != record.RequesterPerson || request[0].person != "a-person" || request[0].carriedBy != 0 ||
				request[0].withdrawn != want {
				t.Fatalf("the requests of %s after the done of %s = %+v, want one of a person that keeps a-person, carried by no change, with its withdrawal %q",
					waitChild, tc.closer, request, want)
			}
			if tc.ends {
				if found := closeMessages(t, rig, waitChild); len(found) != 0 {
					t.Fatalf("the messages of the close of %s = %q, want none: the done left no request open", waitChild, found)
				}
				return
			}
			closeMessage(t, rig, waitChild, request[0], "a-person", true)
			iceboxThenDone(t, rig, "a-person", 3)
			if got := rig.requests(waitChild); len(got) != 1 || got[0].withdrawn != record.DefectClosedByPerson {
				t.Fatalf("the request after a-person's icebox and done = %+v, want it ended %s", got, record.DefectClosedByPerson)
			}
			var confirmed bool
			if err := rig.pool.QueryRow(t.Context(), "select never_merged_confirmed from issues where key = $1", waitChild).Scan(&confirmed); err != nil {
				t.Fatalf("read whether %s holds a confirmation that its work never merged: %v", waitChild, err)
			}
			if confirmed {
				t.Fatalf("%s holds a confirmation that its work never merged after a-person's icebox and done, want none: the act confirms nothing", waitChild)
			}
			closeMessage(t, rig, waitChild, request[0], "a-person", true)
		})
	}

	t.Run("a person's request the controller's backlog kept on a closed issue ends on the asker's icebox, then done", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, false)
		rig.fact(todoBy("person", 2))
		rig.waitsOn(waitChild, record.RequesterPerson)
		backlog := todoBy("controller", 3)
		backlog.Status = "backlog"
		rig.observe(backlog)
		if read, standing := rig.pendingRead(waitChild); standing {
			t.Fatalf("the merge read stands after the controller's backlog (%+v), want it ended", read)
		}
		request := rig.requests(waitChild)
		if len(request) != 1 || request[0].role != record.RequesterPerson || request[0].person != "a-person" || request[0].carriedBy != 0 ||
			request[0].withdrawn != "" {
			t.Fatalf("the requests of %s after the controller's backlog = %+v, want one of a person that keeps a-person, open and carried by no change",
				waitChild, request)
		}
		if got := rig.issue(waitChild); got.Status != record.DoneStatus || got.DispatchStatus != "backlog" {
			t.Fatalf("%s holds the status %s, Dispatch showing %s, after the controller's backlog, want the record to keep it done", waitChild, got.Status, got.DispatchStatus)
		}
		iceboxThenDone(t, rig, "a-person", 3)
		if got := rig.requests(waitChild); len(got) != 1 || got[0].withdrawn != record.DefectClosedByPerson {
			t.Fatalf("the request after a-person's icebox and done = %+v, want it ended %s", got, record.DefectClosedByPerson)
		}
		if found := closeMessages(t, rig, waitChild); len(found) != 0 {
			t.Fatalf("the messages of the close of %s = %q, want none: no done left a request open", waitChild, found)
		}
	})

	t.Run("a person's request its asker's backlog kept ends with the merge of the rerun the asker's todo takes", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, false)
		rig.fact(todoBy("person", 2))
		rig.waitsOn(waitChild, record.RequesterPerson)
		backlog := todoBy("person", 3)
		backlog.Status = "backlog"
		rig.observe(backlog)
		rig.observe(todoBy("person", 4))
		if got := rig.issue(waitChild); got.Generation != changeGeneration || got.Phase != phase.Admitted || got.NextChange != 0 || got.NextChanges != 0 {
			t.Fatalf("%s after a-person's backlog and todo stands at generation %d in %s, change %d of %d; want today's rerun at generation %d at admitted, no change",
				waitChild, got.Generation, got.Phase, got.NextChange, got.NextChanges, changeGeneration)
		}
		if got := rig.requests(waitChild); len(got) != 1 || got[0].person != "a-person" || got[0].carriedBy != changeGeneration || got[0].withdrawn != "" {
			t.Errorf("the requests of %s after the rerun started = %+v, want a-person's, open and carried by the rerun %d", waitChild, got, changeGeneration)
		}
		rig.changeMerges(waitChild, 44, waitLaterMerge, headThree)
		rig.readAt(waitChild, changeGeneration, answerOf(waitChild, nil, passing("c-after", waitLaterMerge)))
		rig.noChange(waitChild, changeGeneration)
		if rows := rig.defectRows(waitChild); len(rows) != 1 || rows[0].kind != record.DefectKindRequest || rows[0].carriedBy != changeGeneration ||
			!rows[0].merged || rows[0].withdrawn {
			t.Fatalf("the reasons of %s after the rerun merged = %+v, want a-person's request ended by that merge", waitChild, rows)
		}
	})

	t.Run("an agent's done on a closed child of a running tree is set back and ends nothing", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, false)
		seedClaimSession(t, rig.pool, reviewClaim, "ses-reviewer")
		rig.fact(todoBy("person", 2))
		rig.waitsOn(waitChild, record.RequesterPerson)
		backlog := todoBy("controller", 3)
		backlog.Status = "backlog"
		rig.observe(backlog)
		done := closedBy("", 4)
		done.ActorSession = "ses-reviewer"
		rig.observe(done)
		if got := rig.requests(waitChild); len(got) != 1 || got[0].person != "a-person" || got[0].withdrawn != "" {
			t.Errorf("the requests of %s after the agent's done = %+v, want a-person's open", waitChild, got)
		}
		if found := closeMessages(t, rig, waitChild); len(found) != 0 {
			t.Errorf("the messages of the close of %s = %q, want none: an agent's done on a running tree is set back", waitChild, found)
		}
		if rig.firstID(waitChild, "dispatch_status", "kind", string(record.ReassertStatusRow)) == 0 {
			t.Errorf("%s holds no status write that sets the agent's done back, want one", waitChild)
		}
		iceboxThenDone(t, rig, "a-person", 4)
		if got := rig.requests(waitChild); len(got) != 1 || got[0].withdrawn != record.DefectClosedByPerson {
			t.Fatalf("the request after a-person's icebox and done = %+v, want it ended %s", got, record.DefectClosedByPerson)
		}
	})

	t.Run("another person's done ends the controller's request that waits for its merge read", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, false)
		rig.fact(todoBy("controller", 2))
		rig.waitsOn(waitChild, claim.RoleController)
		rig.fact(closedBy("b-person", 3))
		if read, standing := rig.pendingRead(waitChild); standing {
			t.Fatalf("the merge read stands after the done (%+v), want it ended", read)
		}
		if got := rig.requests(waitChild); len(got) != 0 {
			t.Fatalf("the requests of %s after the done = %+v, want none: the controller's request ends with its read", waitChild, got)
		}
		if found := closeMessages(t, rig, waitChild); len(found) != 0 {
			t.Fatalf("the messages of the close of %s = %q, want none", waitChild, found)
		}
	})

	// keptBy stands the child todo where it stands and keeps the request of todo, a-person's, as
	// admission's door of a child its lingering tree cannot place does (admit's strandedRequest,
	// KeepRequest), and answers that request.
	keptBy := func(t *testing.T, rig *waitRig, todo intake.DispatchIssue) requestSeen {
		t.Helper()
		rig.fact(todo)
		if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			child, err := record.NewStore().Issue(ctx, tx, waitChild)
			if err != nil {
				return err
			}
			child.Status, child.DispatchStatus, child.LastDispatchSeq = "todo", "todo", todo.Seq
			if err := rig.engine.WriteIssue(ctx, tx, *child); err != nil {
				return err
			}
			return rig.engine.KeepRequest(ctx, tx, *child, RequestOf(todo))
		}); err != nil {
			t.Fatalf("keep the request on %s: %v", waitChild, err)
		}
		request := rig.requests(waitChild)
		if len(request) != 1 || request[0].person != "a-person" || request[0].carriedBy != 0 || request[0].withdrawn != "" {
			t.Fatalf("the requests of %s = %+v, want the one a door kept, of a-person, open and carried by no change", waitChild, request)
		}
		return request[0]
	}
	// lingeringRoot seeds the root at done, its tree lingering, so no request of its child starts a
	// change in place (RequestInPlace).
	lingeringRoot := func(t *testing.T, rig *waitRig) {
		t.Helper()
		until := rig.now.Add(time.Hour)
		seedIssue(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
			Title: "root", Phase: phase.Done, Generation: waitGeneration, Status: "done", DispatchStatus: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 1})
	}

	// A request a door kept on a stranded child at done ends on its asker's own done, which reaches
	// no wait of the close: the child stands at done with the status todo.
	for _, tc := range []struct {
		name, closer string
		ends         bool
	}{
		{name: "the asker's own done ends the request a door kept on a stranded child", closer: "a-person", ends: true},
		{name: "another person's done leaves the request a door kept on a stranded child open", closer: "b-person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			lingeringRoot(t, rig)
			rig.seedChild(waitChild, phase.Done, "done")
			approvedGate(t, rig, waitChild)
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				_, err := record.NewStore().PutMergeSnapshot(t.Context(), tx, waitChild, mnwMerge)
				return err
			})
			request := keptBy(t, rig, todoBy("person", 2))
			rig.fact(closedBy(tc.closer, 3))
			want := ""
			if tc.ends {
				want = record.DefectClosedByPerson
			}
			if got := rig.requests(waitChild); len(got) != 1 || got[0].withdrawn != want {
				t.Fatalf("the kept request after the done of %s = %+v, want its withdrawal %q", tc.closer, got, want)
			}
			if tc.ends {
				if found := closeMessages(t, rig, waitChild); len(found) != 0 {
					t.Fatalf("the messages of the close of %s = %q, want none: the done left no request open", waitChild, found)
				}
				return
			}
			closeMessage(t, rig, waitChild, request, "a-person", true)
		})
	}

	t.Run("after another person's done the asker's icebox, then done ends the request and starts no change", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, claim.RoleTester)
		lingeringRoot(t, rig)
		rig.seedChild(waitChild, phase.Merging, "retro")
		rig.mergeChild()
		rig.stands(waitChild, phase.Verifying, "retro")
		// The child's check of its merge runs: its look holds the checking role and the pod.
		rig.seedCheck(waitChild, waitGeneration, waitChildMerge, "")
		request := keptBy(t, rig, todoBy("person", 2))
		rig.observe(closedBy("b-person", 3))
		if got := rig.requests(waitChild); len(got) != 1 || got[0].withdrawn != "" {
			t.Fatalf("the request after b-person's done = %+v, want it open: only a-person's own done ends it", got)
		}
		body := closeMessage(t, rig, waitChild, request, "a-person", true)
		if act := "setting " + waitChild + " to icebox, then to done"; !strings.Contains(body, act) {
			t.Fatalf("the message of the close of %s = %q, want it to name the asker's act %q", waitChild, body, act)
		}
		// checkerSuspends is the number of suspends of the checking role queued on the child.
		checkerSuspends := func() int {
			count := 0
			for _, row := range superviseRowsOf(t, rig.pool, waitChild, "suspend") {
				if row.Role == claim.RoleTester {
					count++
				}
			}
			return count
		}
		suspended, pods := checkerSuspends(), len(issueSuspensions(t, rig.pool, waitChild))
		icebox := closedBy("a-person", 4)
		icebox.Status, icebox.Type = "icebox", "issue.updated"
		rig.observe(icebox)
		if got := checkerSuspends(); got != suspended {
			t.Errorf("the suspends of %s's checking role after a-person's icebox = %d, want %d: the icebox keeps its running check", waitChild, got, suspended)
		}
		if got := len(issueSuspensions(t, rig.pool, waitChild)); got != pods {
			t.Errorf("the issue suspensions of %s after a-person's icebox = %d, want %d: the running check keeps the pod", waitChild, got, pods)
		}
		if check := rig.check(waitChild); !check.Open() {
			t.Errorf("the check of %s after a-person's icebox = %+v, want it open", waitChild, check)
		}
		rig.observe(closedBy("a-person", 5))
		if got := rig.requests(waitChild); len(got) != 1 || got[0].withdrawn != record.DefectClosedByPerson {
			t.Fatalf("the request after a-person's icebox and done = %+v, want it ended %s", got, record.DefectClosedByPerson)
		}
		rig.noChange(waitChild, waitGeneration)
		closeMessage(t, rig, waitChild, request, "a-person", true)
	})

	// A merged child parked while its check runs keeps its checking role and its pod, in
	// verifying as at done (leave): the look finishes in the kept pod, and the check's close then
	// retires the claim and frees the pod. The other claims are suspended as at any park. A park
	// reads no path the check takes (checkPathsAtClose), so a merge recorded into another issue's
	// branch with no merge time, whose stacked merges the close could not follow
	// (stackedMergePath), keeps the running check the same way.
	for _, tc := range []struct {
		name string
		// unfollowable rewrites the child's merged row as a merge into the root's branch whose
		// merge time was not recorded. It writes the row with SQL: PutPullRequest keeps where a
		// merged row merged.
		unfollowable bool
	}{
		{name: "a merged child parked in verifying while its check runs keeps its checking role and its pod"},
		{name: "a merged child parked in verifying while its check runs keeps them where its stacked merge cannot be followed", unfollowable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			lingeringRoot(t, rig)
			rig.seedChild(waitChild, phase.Merging, "retro")
			rig.mergeChild()
			rig.stands(waitChild, phase.Verifying, "retro")
			rig.seedCheck(waitChild, waitGeneration, waitChildMerge, "")
			if tc.unfollowable {
				stacked := recordedPR(t, rig.pool, waitChild)
				if _, err := rig.pool.Exec(t.Context(), "update pull_requests set base = $3, merged_into_issue_base = true, merged_at = null where repo = $1 and number = $2",
					stacked.Repo, stacked.Number, "legion/"+waitRoot); err != nil {
					t.Fatal(err)
				}
				var (
					merged *record.PullRequest
					path   stackedCheckPath
				)
				seedRecord(t, rig.pool, func(tx pgx.Tx) (err error) {
					if merged, err = record.NewStore().MergePullRequestRow(t.Context(), tx, waitChild); err != nil || merged == nil {
						return err
					}
					paths, err := rig.engine.checkPathsAtClose(t.Context(), tx, []*record.PullRequest{merged})
					if err != nil {
						return err
					}
					path = paths[0]
					return nil
				})
				if merged == nil || merged.State != record.PullRequestMerged || !merged.MergedIntoIssueBase || path.carrier != nil || path.waitFor != "" {
					t.Fatalf("%s's merge pull request = %+v with the close's path %+v, want a merge into another issue's branch whose recorded merges cannot be followed",
						waitChild, merged, path)
				}
			}
			// suspends is the number of suspends queued on the child, of the checking role or of the rest.
			suspends := func(checker bool) int {
				count := 0
				for _, row := range superviseRowsOf(t, rig.pool, waitChild, "suspend") {
					if (row.Role == claim.RoleTester) == checker {
						count++
					}
				}
				return count
			}
			checkers, others, pods := suspends(true), suspends(false), len(issueSuspensions(t, rig.pool, waitChild))
			backlog := closedBy("a-person", 2)
			backlog.Status, backlog.Type = "backlog", "issue.updated"
			rig.observe(backlog)
			if got := rig.issue(waitChild); got.Phase != phase.Done || got.Status != "backlog" {
				t.Fatalf("%s after a-person's backlog stands in %s with status %s, want it parked at done", waitChild, got.Phase, got.Status)
			}
			if got := suspends(true); got != checkers {
				t.Errorf("the suspends of %s's checking role after a-person's backlog = %d, want %d: the park keeps its running check", waitChild, got, checkers)
			}
			if got := suspends(false); got <= others {
				t.Errorf("the suspends of %s's other roles after a-person's backlog = %d, want more than %d: a park suspends them", waitChild, got, others)
			}
			if got := len(issueSuspensions(t, rig.pool, waitChild)); got != pods {
				t.Errorf("the issue suspensions of %s after a-person's backlog = %d, want %d: the running check keeps the pod", waitChild, got, pods)
			}
			if check := rig.check(waitChild); !check.Open() {
				t.Errorf("the check of %s after a-person's backlog = %+v, want it open", waitChild, check)
			}
		})
	}
}

// closeMessages is every message of a done that closed issue (personClosedPast, doneOnClosed), in
// order.
func closeMessages(t *testing.T, rig *waitRig, issue string) []string {
	t.Helper()
	var found []string
	for _, body := range messageBodies(t, rig.pool) {
		if strings.HasPrefix(body, "A person closed "+issue+" ") {
			found = append(found, body)
		}
	}
	return found
}

// closeMessage fails the test unless issue holds one message of a done that closed it. Where open
// says so, a line of that message names request left open, asker as the one who ends it (any person
// where asker is empty) and how, in words this test writes rather than the close's own, so a wrong
// asker in the close's message fails here; otherwise the message names the request as left open
// nowhere. It answers that message.
func closeMessage(t *testing.T, rig *waitRig, issue string, request requestSeen, asker string, open bool) string {
	t.Helper()
	found := closeMessages(t, rig, issue)
	if len(found) != 1 {
		t.Fatalf("the messages of the close of %s = %q, want one", issue, found)
	}
	if !open {
		if left := fmt.Sprintf("Request %d stays open", request.id); strings.Contains(found[0], left) {
			t.Fatalf("the message of the close of %s = %q, which names request %d left open, want it ended", issue, found[0], request.id)
		}
		return found[0]
	}
	left := fmt.Sprintf("Request %d stays open:", request.id)
	var line string
	for each := range strings.SplitSeq(found[0], "\n") {
		if strings.HasPrefix(each, left) {
			line = each
		}
	}
	if line == "" {
		t.Fatalf("the message of the close of %s = %q, want a line that opens %q", issue, found[0], left)
	}
	ender := "only a person, not a session, ends it with no pull request,"
	if asker != "" {
		ender = "only " + asker + ", who asked for it, ends it with no pull request,"
	}
	if !strings.Contains(line, ender) {
		t.Fatalf("the line of request %d in the message of the close of %s = %q, want it to name who ends it: %q", request.id, issue, line, ender)
	}
	if act := "by setting " + issue + " to icebox, then to done."; !strings.Contains(line, act) {
		t.Fatalf("the line of request %d in the message of the close of %s = %q, want it to name the act that ends it: %q", request.id, issue, line, act)
	}
	return found[0]
}

// setBackOnItsChange fails the test unless key, whose next change before stood running, still
// holds that change at its generation after a session's done, with the daemon's status written back
// over the done once and no message of a close: a session ends no next change (closeWaitDoor;
// guarantee 5, an agent stops only for a person's move).
func setBackOnItsChange(t *testing.T, rig *waitRig, key string, before record.Issue) {
	t.Helper()
	got := rig.issue(key)
	if got.Phase == phase.Done || got.Generation != before.Generation || got.NextChange != before.NextChange || got.Status != before.Status {
		t.Fatalf("%s after a session's done stands in %s at generation %d with change %d open and status %s, want its change %d running as before at %s",
			key, got.Phase, got.Generation, got.NextChange, got.Status, before.NextChange, before.Status)
	}
	if n := rig.reassertions(key, before.Status); n != 1 {
		t.Fatalf("%s's set-backs to %s after a session's done = %d, want one", key, before.Status, n)
	}
	if found := closeMessages(t, rig, key); len(found) != 0 {
		t.Fatalf("the messages of a close of %s after a session's done = %q, want none: nothing closed it", key, found)
	}
}

// A request through the operator's grant (`legion issue status`) names no person: a person's own
// done ends it with no pull request. A session's done ends nothing: it is set back, the change runs
// on, and the request stays open.
func TestAnOperatorsRequestEndsOnAPersonsOwnDone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// closer is the person whose done closes the issue, empty for a session's done.
		closer string
	}{
		{name: "the operator's own done in Dispatch ends it", closer: "operator@example.com"},
		{name: "a session's done is set back and leaves it open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			closedChild(t, rig, true)
			rig.fact(todoBy("operator", 2))
			started := rig.started(waitChild, changeGeneration, 1)
			request := rig.requests(waitChild)
			if len(request) != 1 || request[0].role != record.RequesterPerson {
				t.Fatalf("the requests of %s = %+v, want one of a person", waitChild, request)
			}
			done := todoBy("", started.LastDispatchSeq+1)
			done.Status, done.Type = "done", "issue.closed"
			if tc.closer == "" {
				done.ActorSession = "ses-elsewhere"
			} else {
				done.PersonActor = tc.closer
			}
			rig.fact(done)
			if tc.closer == "" {
				setBackOnItsChange(t, rig, waitChild, started)
				if got := rig.requests(waitChild); len(got) != 1 || got[0].withdrawn != "" {
					t.Fatalf("the operator's request after a session's done = %+v, want it open", got)
				}
				return
			}
			if got := rig.issue(waitChild); got.Phase != phase.Done || got.NextChange != 0 {
				t.Fatalf("%s stands in %s with change %d open after the done, want done with no change open", waitChild, got.Phase, got.NextChange)
			}
			if got := rig.requests(waitChild); len(got) != 1 || got[0].withdrawn != record.DefectClosedByPerson {
				t.Fatalf("the operator's request after the done of %q = %+v, want its withdrawal %q", tc.closer, got, record.DefectClosedByPerson)
			}
			closeMessage(t, rig, waitChild, request[0], "", false)
		})
	}
}

// A next change a request starts from done, which ends with no pull request, opens the check of
// its own generation, even where the issue's check of its merge closed under an older binary that
// wrote no generation on it (opened_generation and generation 0). The change's start leaves that
// check as it is: naming no generation, it counts for none (record.ProductionCheck.CountsFor), so
// at the change's end the check of the change's generation opens (endChange, openCheck). Read as
// every generation's check, the old check stood for the change's, nothing opened one, and the
// close, which waits for a check of the issue's generation, waited for good.
func TestAChangeFromDoneOpensTheCheckOfItsGenerationOverAnOlderBinarysCheck(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	closedChild(t, rig, true)
	rig.seedCheck(waitChild, 0, waitChildMerge, record.CheckRecorded)
	rig.fact(todoBy("controller", 2))
	rig.started(waitChild, changeGeneration, 1)
	request := rig.requests(waitChild)
	if len(request) != 1 || request[0].role != claim.RoleController {
		t.Fatalf("the requests of %s = %+v, want one of the controller", waitChild, request)
	}
	rig.withdraw(waitChild, request[0].id, "the work is done: #43 holds it")
	rig.readAt(waitChild, changeGeneration, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
	if got := rig.issue(waitChild); got.Phase != phase.Verifying || got.NextChange != 0 || got.Generation != changeGeneration {
		t.Fatalf("%s stands in %s with change %d at generation %d after the withdrawal, want the change %d ended in verifying",
			waitChild, got.Phase, got.NextChange, got.Generation, changeGeneration)
	}
	if check := rig.check(waitChild); !check.Open() || check.Generation != changeGeneration || check.OpenedGeneration != changeGeneration ||
		check.MergeSHA != waitChildMerge {
		t.Fatalf("the production check of %s after the change ended = %+v, want the check of generation %d open at the merge %s",
			waitChild, check, changeGeneration, waitChildMerge)
	}
}
