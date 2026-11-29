package workflow

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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
// and "session" an event a session wrote.
func todoBy(who string, seq int64) intake.DispatchIssue {
	fact := intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: "todo", Title: waitChild, Parent: waitRoot,
		Rank: "V", ResolvedRepo: waitRepo, ClaimKnown: true}
	switch who {
	case "controller":
		fact.DaemonActor, fact.StatusMove, fact.Requester = true, true, claim.RoleController
	case "architect":
		fact.DaemonActor, fact.StatusMove, fact.Requester = true, true, claim.RoleArchitect
	case "operator":
		fact.DaemonActor, fact.StatusMove, fact.Requester, fact.PersonActor = true, true, record.RequesterPerson, "operator"
	case "person":
		fact.PersonActor = "a-person"
	case "session":
		fact.ActorSession = "ses-elsewhere"
	}
	return fact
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
// record.Defect.Person) through the read. A person's later request makes the pending request the
// person's, before the read's first turn and after its fact was prepared. A later request of a
// session, the controller's or an architect's, changes neither the person nor the text, and
// neither does an event a session wrote.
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
// no pull request: the issue stands in verifying again.
//
// The request's row keeps who asked (record.Defect.Person), and only that person's own done ends
// it. Another person's done, and a session's done the daemon takes as a person's move, close the
// issue and end the change but leave the request open, and the close's message names it and who
// ends it. That session's done is the controller's on a next-change root that waits for its slot,
// where no tree runs (sessionStatusWrite). A request whose door named nobody ends on any person's
// own done, never on a session's. A request of the controller or of an architect ends on any done
// that closes the issue, as before.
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

	// closedBy is the child's done at seq by closer: a Dispatch user's event, or, where closer is
	// empty, an event a session wrote, which the daemon takes as a person's move on a child.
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
		name, asker string
		role        claim.Role
		// person is the asker the row keeps, and closer the person whose done closes the issue,
		// empty for a session's done.
		person, closer string
		ends           bool
	}{
		{name: "the asker's own done ends a person's request", asker: "person", role: record.RequesterPerson, person: "a-person",
			closer: "a-person", ends: true},
		{name: "another person's done leaves a person's request open", asker: "person", role: record.RequesterPerson, person: "a-person",
			closer: "b-person"},
		{name: "any person's done ends a request whose door named nobody", asker: "session", role: record.RequesterPerson, closer: "b-person",
			ends: true},
		{name: "a session's done leaves a request whose door named nobody open", asker: "session", role: record.RequesterPerson},
		{name: "another person's done ends a request of the controller", asker: "controller", role: claim.RoleController, closer: "b-person",
			ends: true},
		{name: "a session's done ends a request of an architect", asker: "architect", role: claim.RoleArchitect, ends: true},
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
			if got := rig.issue(waitChild); got.Phase != phase.Done || got.NextChange != 0 {
				t.Fatalf("%s stands in %s with change %d open after the done, want done with no change open: the close stands whoever wrote it",
					waitChild, got.Phase, got.NextChange)
			}
			want := ""
			if tc.ends {
				want = record.DefectClosedByPerson
			}
			if got := rig.requests(waitChild); len(got) != 1 || got[0].withdrawn != want {
				t.Fatalf("the request after the done of %q = %+v, want its withdrawal %q", tc.closer, got, want)
			}
			closeMessage(t, rig, waitChild, request[0], !tc.ends)
		})
	}

	t.Run("the controller's done on a next-change root that waits for its slot leaves a person's request open", func(t *testing.T) {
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
		if got := rig.issue(waitRoot); got.NextChange != 0 {
			t.Fatalf("%s holds change %d open after the controller's done, want none: the daemon takes that done as a person's move where no tree runs",
				waitRoot, got.NextChange)
		}
		if got := rig.requests(waitRoot); len(got) != 1 || got[0].withdrawn != "" {
			t.Fatalf("the request after the controller's done = %+v, want it open: only a-person's own done ends it", got)
		}
		closeMessage(t, rig, waitRoot, request[0], true)
	})
}

// closeMessage fails the test unless the one message of the done that closed issue, which names
// what its close waited for, names request left open and who ends it, where open says so, and
// names it as left open nowhere otherwise.
func closeMessage(t *testing.T, rig *waitRig, issue string, request requestSeen, open bool) {
	t.Helper()
	var found []string
	for _, body := range messageBodies(t, rig.pool) {
		if strings.HasPrefix(body, "A person closed "+issue+" ") {
			found = append(found, body)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the messages of the close of %s = %q, want one", issue, found)
	}
	if !open {
		if left := fmt.Sprintf("Request %d stays open", request.id); strings.Contains(found[0], left) {
			t.Fatalf("the message of the close of %s = %q, which names request %d left open, want it ended", issue, found[0], request.id)
		}
		return
	}
	left := fmt.Sprintf("Request %d stays open: only a person's own done ends it with no pull request.", request.id)
	if request.person != "" {
		left = fmt.Sprintf("Request %d stays open: only %s, who asked for it, ends it with no pull request.", request.id, request.person)
	}
	if !strings.Contains(found[0], left) {
		t.Fatalf("the message of the close of %s = %q, want it to say %q", issue, found[0], left)
	}
}

// A request the operator makes through its grant (`legion issue status`) is a person's request
// whose door names no person: the operator's bearer names no one, so the row keeps the placeholder
// the route writes, and no Dispatch event of a done can carry it. The operator's route writes only
// todo, backlog and icebox, and a person's done names that person's own Dispatch id. Where a door
// cannot name who asked, any person's own done ends the request with no pull request, and a
// session's done never does (dispatch://INFRA-6369/comment/e364cfd1-82ef-4839-b6e8-d956469ec214,
// rule 3). Kept as a request of the person "operator", it ended on no done at all: the operator's
// own done in Dispatch left it open, and the owner's withdrawal is refused for a person's request,
// so only a later merge could end it, while the close's message told the reader that the
// operator's own done ends it.
func TestAnOperatorsRequestEndsOnAPersonsOwnDone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// closer is the person whose done closes the issue, empty for a session's done.
		closer string
		ends   bool
	}{
		{name: "the operator's own done in Dispatch ends it", closer: "operator@example.com", ends: true},
		{name: "a session's done leaves it open"},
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
			if got := rig.issue(waitChild); got.Phase != phase.Done || got.NextChange != 0 {
				t.Fatalf("%s stands in %s with change %d open after the done, want done with no change open", waitChild, got.Phase, got.NextChange)
			}
			want := ""
			if tc.ends {
				want = record.DefectClosedByPerson
			}
			if got := rig.requests(waitChild); len(got) != 1 || got[0].withdrawn != want {
				t.Fatalf("the operator's request after the done of %q = %+v, want its withdrawal %q", tc.closer, got, want)
			}
			if tc.ends {
				closeMessage(t, rig, waitChild, request[0], false)
			}
		})
	}
}
