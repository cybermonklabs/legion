package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var gcController = dispatch.Actor{Kind: "session", ID: "ses-gc-controller"}

func (b *gcBoard) pagesRead(key string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pages[key]
}

func (b *gcBoard) nameStatusWriter(key string, move intake.IssueHint, actor dispatch.Actor, role string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue := b.issues[key]
	status := dispatch.WorkflowStatus{Value: issue.status, IssueRevision: issue.seq,
		Changed: &dispatch.WorkflowPeopleSource{EventID: move.Event, Sequence: move.Revision, Actor: actor}}
	if role != "" {
		status.WriterRole = &role
	}
	if b.people == nil {
		b.people = map[string]*dispatch.WorkflowPeople{}
	}
	b.people[key] = &dispatch.WorkflowPeople{Status: status}
}

func (r *gcRig) applyListed(key string) {
	r.t.Helper()
	r.board.mu.Lock()
	summary := r.board.summaryLocked(key)
	r.board.mu.Unlock()
	if err := r.queue.work.applyUnseenListedStatus(r.t.Context(), intake.ListedIssue(summary)); err != nil {
		r.t.Fatalf("the listing's read of %s at revision %d: %v", key, summary.LastSeq, err)
	}
}

func (r *gcRig) requireStoppedBy(stage, key, want string) {
	r.t.Helper()
	if got := readIssue(r.t, r.pool, key); got == nil || got.StoppedBy != want {
		r.t.Errorf("%s: %s is %+v, want it stopped by %q", stage, key, got, want)
	}
}

func TestAManagingParentsParkOnlyAReadShowsLeavesWorkThatJoinedAfterItRunning(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"the daemon's walk", "the listing"} {
		for _, shape := range []gcShape{gcShapes[0], gcShapes[5]} {
			for _, recorded := range []bool{false, true} {
				where := "Dispatch alone"
				if recorded {
					where = "Dispatch and the records"
				}
				t.Run(route+"/"+shape.name+"/moved in "+where, func(t *testing.T) {
					t.Parallel()
					r := newGCRig(t, gcLocal, shape, gcStopped, "")
					r.runningRoot(sjaEarly, gcStopped, "Y3")
					r.runningRoot(sjaLate, "", "Y4")
					r.runningMember(sjaLateChild, sjaLate, "Y7")
					r.runningRoot(sjaLateBelow, "", "Y5")
					move, _ := r.localStop(gcLocalPark)
					r.notices(gcLocalPark.actor, "backlog", move.Revision, sjaEarly)
					r.joinAfterStop(sjaLate, gcStopped, recorded)
					r.joinAfterStop(sjaLateBelow, gcMiddle, recorded)
					first := "after " + route + ", the first read of the park"
					if route == "the listing" {
						r.applyListed(gcStopped)
						r.settle()
					} else {
						r.walk()
					}
					for _, stage := range []string{first, "after a restart and the daemon's walk"} {
						if stage != first {
							r.restartAndWalk()
						}
						gcLocalPark.requireSourceMark(r)(stage)
						r.requireGrandchildStopped(stage)
						r.requireRootStopped(stage, sjaEarly)
						for _, key := range []string{sjaLate, sjaLateChild, sjaLateBelow} {
							r.requireJoinedUntouched(stage, key)
						}
						r.requireIntermediateUnchanged(stage)
						r.requireBystandersUntouched(stage)
					}
				})
			}
		}
	}
}

type gcStatusMove struct {
	status string
	actor  dispatch.Actor
	role   string
}

func TestALaterMoveAfterAManagingParentsParkDecidesTheChildsMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		later []gcStatusMove
		want  string
	}{
		{name: "a person's todo, then the person's backlog", want: gcStopped,
			later: []gcStatusMove{{"todo", gcPerson, ""}, {"backlog", gcPerson, ""}}},
		{name: "a person's icebox, then the person's backlog", want: gcStopped,
			later: []gcStatusMove{{"icebox", gcPerson, ""}, {"backlog", gcPerson, ""}}},
		{name: "the controller's todo, then the controller's backlog", want: gcStopped,
			later: []gcStatusMove{{"todo", gcController, "controller"}, {"backlog", gcController, "controller"}}},
		{name: "the managing parent's own todo, then its park again",
			later: []gcStatusMove{{"todo", gcManager, ""}, {"backlog", gcManager, "managing_parent"}}},
	} {
		for _, route := range []string{"the daemon's walk", "the listing"} {
			t.Run(tc.name+"/"+route, func(t *testing.T) {
				t.Parallel()
				r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
				r.localStop(gcLocalPark)
				for _, move := range tc.later {
					r.localMove(move.status, move.actor, move.role)
				}
				if route == "the listing" {
					r.applyListed(gcStopped)
					r.settle()
				} else {
					r.walk()
				}
				stage := fmt.Sprintf("after the managing parent's park, %s, read first by %s", tc.name, route)
				r.requireStoppedBy(stage, gcStopped, tc.want)
				r.requireStoppedBy(stage, gcGrandchild, gcStopped)
				r.requireBystandersUntouched(stage)
			})
		}
	}
}

func TestAStopTheCurrentFactsNameIsTakenWithoutReadingHistory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		actor     dispatch.Actor
		role      string
		want      string
		actorWant string
	}{
		{name: "a person's backlog", actor: gcPerson, want: gcStopped, actorWant: "user:" + gcPerson.ID},
		{name: "the controller's backlog", actor: gcController, role: "controller", want: gcStopped, actorWant: record.StopActorController},
		{name: "a person's backlog whose writer role names the managing parent", actor: gcPerson, role: "managing_parent", want: gcStopped,
			actorWant: "user:" + gcPerson.ID},
		{name: "the managing parent's park", actor: gcManager, role: "managing_parent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
			move := r.localMove("backlog", tc.actor, tc.role)
			r.board.nameStatusWriter(gcStopped, move, tc.actor, tc.role)
			before := r.board.pagesRead(gcStopped)
			r.applyListed(gcStopped)
			reads := r.board.pagesRead(gcStopped) - before
			r.settle()
			stage := "after the listing read " + tc.name + " that the current facts name"
			if reads != 0 {
				t.Errorf("%s: the listing read %s's event history %d times, want none", stage, gcStopped, reads)
			}
			r.requireStoppedBy(stage, gcStopped, tc.want)
			if tc.want == "" {
				r.requireGrandchildStopped(stage)
			} else {
				if got := backlogStopActor(t, r.pool, gcStopped); got != tc.actorWant {
					t.Errorf("%s: the stop of %s keeps the actor %q, want %q", stage, gcStopped, got, tc.actorWant)
				}
				r.requireStoppedBy(stage, gcGrandchild, gcStopped)
			}
			r.requireIntermediateUnchanged(stage)
			r.requireBystandersUntouched(stage)
		})
	}
}
