package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var gcController = dispatch.Actor{Kind: "session", ID: "ses-gc-controller"}

type gcProof int

const (
	gcProven gcProof = iota
	gcProofMissing
	gcProofFalse
)

func (b *gcBoard) setProof(actor dispatch.Actor, proof gcProof) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.proofs == nil {
		b.proofs = map[string]gcProof{}
	}
	b.proofs[actor.ID] = proof
}

func (b *gcBoard) labelsOf(key string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.issues[key].labeled {
		return []string{dispatch.LegionLabel}
	}
	return []string{}
}

func (r *gcRig) handOver(key string) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.t.Context(), `update issues set handed_over = true where key = $1`, key); err != nil {
		r.t.Fatalf("hand over %s: %v", key, err)
	}
	r.board.mu.Lock()
	r.board.issues[key].labeled = true
	r.board.mu.Unlock()
}

func (r *gcRig) localEdit(write gcLaterWrite) intake.IssueHint {
	r.board.mu.Lock()
	issue := r.board.issues[gcStopped]
	if write.labelRemoved {
		issue.labeled = false
	}
	status := issue.status
	r.board.mu.Unlock()
	changed := write.changed
	if changed == nil {
		changed = []string{}
	}
	payload := map[string]any{"key": gcStopped, "title": gcStopped, "status": status, "rank": "V", "labels": r.board.labelsOf(gcStopped),
		"resolved_repo": gcRepo, "changed": changed, "parent": gcParent, "status_rights": write.statusRights}
	if write.role != "" {
		payload["status_role"] = write.role
	}
	if write.labelRemoved {
		payload["legion_label_change"] = "removed"
	}
	return r.board.store(gcStopped, "issue.updated", write.actor, payload)
}

func (r *gcRig) readFirstBy(route string) {
	r.t.Helper()
	switch route {
	case "the listing":
		r.applyListed(gcStopped)
		r.settle()
	case "a numbered reload":
		r.read(intake.IssueHint{Issue: gcStopped, Reload: true, Revision: r.board.revision(gcStopped)})
	case "a reload with no revision":
		r.read(intake.IssueHint{Issue: gcStopped, Reload: true})
	default:
		r.walk()
	}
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

func (b *gcBoard) nameNoStatusWriter() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.unnamed = true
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

func TestAListingTakesTheStopTheCurrentFactsNameWithItsWriter(t *testing.T) {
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
			r.applyListed(gcStopped)
			r.settle()
			stage := "after the listing read " + tc.name + " that the current facts name"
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

type gcLaterWrite struct {
	status       string
	changed      []string
	actor        dispatch.Actor
	role         string
	statusRights bool
	labelRemoved bool
}

func TestAnExplicitBacklogAfterAManagingParentsParkDecidesTheChildsMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		handedOver bool
		later      []gcLaterWrite
		want       string
		actorWant  string
	}{
		{name: "a person's explicit backlog", want: gcStopped, actorWant: "user:" + gcPerson.ID,
			later: []gcLaterWrite{{actor: gcPerson, statusRights: true}}},
		{name: "the controller's explicit backlog", want: gcStopped, actorWant: record.StopActorController,
			later: []gcLaterWrite{{actor: gcController, role: "controller", statusRights: true}}},
		{name: "a person's title edit", later: []gcLaterWrite{{changed: []string{"title"}, actor: gcPerson}}},
		{name: "a person's removal of the legion label", want: gcStopped, actorWant: "user:" + gcPerson.ID,
			later: []gcLaterWrite{{changed: []string{"labels"}, actor: gcPerson, labelRemoved: true}}},
		{name: "a person's removal of the legion label from the handed-over child", handedOver: true, want: gcStopped,
			actorWant: "user:" + gcPerson.ID, later: []gcLaterWrite{{changed: []string{"labels"}, actor: gcPerson, labelRemoved: true}}},
		{name: "the controller's removal of the legion label from the handed-over child", handedOver: true, want: gcStopped,
			actorWant: record.StopActorController,
			later:     []gcLaterWrite{{changed: []string{"labels"}, actor: gcController, role: "controller", labelRemoved: true}}},
		{name: "a person's explicit backlog, then the person's todo and the managing parent's park again",
			later: []gcLaterWrite{{actor: gcPerson, statusRights: true}, {status: "todo", actor: gcPerson},
				{status: "backlog", actor: gcManager, role: "managing_parent"}}},
	} {
		for _, named := range []bool{false, true} {
			source := "no named writer"
			if named {
				source = "the last status move named"
			}
			for _, route := range []string{"delivered", "the daemon's walk", "the listing", "a numbered reload"} {
				for _, admitted := range []bool{false, true} {
					handlers := "the engine alone"
					if admitted {
						handlers = "production's handlers"
					}
					t.Run(tc.name+"/"+source+"/"+route+"/"+handlers, func(t *testing.T) {
						t.Parallel()
						r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
						if admitted {
							r.queue.lifecycleHandlers = r.admitted
						}
						if tc.handedOver {
							r.handOver(gcStopped)
						}
						last, notices := r.localStop(gcLocalPark)
						hints := append([]intake.IssueHint{last}, notices...)
						writer := gcLaterWrite{actor: gcManager, role: "managing_parent"}
						for _, write := range tc.later {
							if write.status == "" {
								hints = append(hints, r.localEdit(write))
								continue
							}
							last, writer = r.localMove(write.status, write.actor, write.role), write
							hints = append(hints, last)
						}
						if named {
							r.board.nameStatusWriter(gcStopped, last, writer.actor, writer.role)
						} else {
							r.board.nameNoStatusWriter()
						}
						if route == "delivered" {
							r.readAll(hints)
						} else {
							r.readFirstBy(route)
						}
						stage := fmt.Sprintf("after the managing parent's park, %s, with %s, read first by %s with %s", tc.name, source, route, handlers)
						r.requireStoppedBy(stage, gcStopped, tc.want)
						if tc.actorWant != "" {
							if got := backlogStopActor(t, r.pool, gcStopped); got != tc.actorWant {
								t.Errorf("%s: the stop of %s keeps the actor %q, want %q", stage, gcStopped, got, tc.actorWant)
							}
						}
						r.requireGrandchildStopped(stage)
						r.requireBystandersUntouched(stage)
					})
				}
			}
		}
	}
}

func TestAnExplicitStopAfterAManagingParentsParkHoldsAcrossLaterWrites(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct {
		name      string
		write     gcLaterWrite
		actorWant string
	}{
		{name: "a person's explicit backlog", write: gcLaterWrite{actor: gcPerson, statusRights: true}, actorWant: "user:" + gcPerson.ID},
		{name: "the controller's explicit backlog", write: gcLaterWrite{actor: gcController, role: "controller", statusRights: true},
			actorWant: record.StopActorController},
	} {
		for _, admitted := range []bool{false, true} {
			handlers := "the engine alone"
			if admitted {
				handlers = "production's handlers"
			}
			t.Run(writer.name+"/"+handlers, func(t *testing.T) {
				t.Parallel()
				r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
				if admitted {
					r.queue.lifecycleHandlers = r.admitted
				}
				move, notices := r.localStop(gcLocalPark)
				r.read(move)
				r.readAll(notices)
				explicit := r.localEdit(writer.write)
				r.read(explicit)
				stage := "after the managing parent's park and " + writer.name
				r.requireGrandchildStopped(stage)
				stopped := readIssue(t, r.pool, gcStopped)
				if stopped == nil || stopped.StoppedBy != gcStopped || stopped.StopSeq != explicit.Revision {
					t.Fatalf("%s: %s is %+v, want it stopped by itself at %d", stage, gcStopped, stopped, explicit.Revision)
				}
				if got := backlogStopActor(t, r.pool, gcStopped); got != writer.actorWant {
					t.Fatalf("%s: the stop of %s keeps the actor %q, want %q", stage, gcStopped, got, writer.actorWant)
				}
				fence := r.stopsSeen(gcGrandchild)
				for _, later := range []struct {
					name  string
					write func() intake.IssueHint
				}{
					{name: "a retitle", write: func() intake.IssueHint {
						return r.localEdit(gcLaterWrite{changed: []string{"title"}, actor: writer.write.actor})
					}},
					{name: "a move to icebox", write: func() intake.IssueHint { return r.localMove("icebox", writer.write.actor, writer.write.role) }},
					{name: "a move back to backlog", write: func() intake.IssueHint { return r.localMove("backlog", writer.write.actor, writer.write.role) }},
					{name: "the managing parent's todo", write: func() intake.IssueHint { return r.localMove("todo", gcManager, "") }},
				} {
					r.read(later.write())
					stage := stage + ", then " + later.name
					if got := readIssue(t, r.pool, gcStopped); got == nil || got.StoppedBy != gcStopped || got.StopSeq != stopped.StopSeq {
						t.Errorf("%s: %s is %+v, want it stopped by itself at %d", stage, gcStopped, got, stopped.StopSeq)
					}
					if got := backlogStopActor(t, r.pool, gcStopped); got != writer.actorWant {
						t.Errorf("%s: the stop of %s keeps the actor %q, want %q", stage, gcStopped, got, writer.actorWant)
					}
					r.requireFenceKept(stage, fence)
				}
			})
		}
	}
}

func TestAnExplicitBacklogAfterAManagingParentsParkLeavesWorkThatJoinedAfterItRunning(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct {
		name      string
		write     gcLaterWrite
		actorWant string
	}{
		{name: "a person's explicit backlog", write: gcLaterWrite{actor: gcPerson, statusRights: true}, actorWant: "user:" + gcPerson.ID},
		{name: "the controller's explicit backlog", write: gcLaterWrite{actor: gcController, role: "controller", statusRights: true},
			actorWant: record.StopActorController},
	} {
		for _, route := range []string{"delivered", "the daemon's walk", "the listing", "a numbered reload"} {
			for _, recorded := range []bool{false, true} {
				where := "Dispatch alone"
				if recorded {
					where = "Dispatch and the records"
				}
				t.Run(writer.name+"/"+route+"/moved in "+where, func(t *testing.T) {
					t.Parallel()
					r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
					r.queue.lifecycleHandlers = r.admitted
					r.runningRoot(sjaLate, "", "Y4")
					move, notices := r.localStop(gcLocalPark)
					r.read(move)
					r.readAll(notices)
					r.joinAfterStop(sjaLate, gcStopped, recorded)
					explicit := r.localEdit(writer.write)
					if route == "delivered" {
						r.read(explicit)
					} else {
						r.readFirstBy(route)
					}
					stage := fmt.Sprintf("after the managing parent's park, %s moved beneath %s in %s, and %s read by %s",
						sjaLate, gcStopped, where, writer.name, route)
					r.requireStoppedBy(stage, gcStopped, gcStopped)
					if got := backlogStopActor(t, r.pool, gcStopped); got != writer.actorWant {
						t.Errorf("%s: the stop of %s keeps the actor %q, want %q", stage, gcStopped, got, writer.actorWant)
					}
					r.requireGrandchildStopped(stage)
					r.requireJoinedUntouched(stage, sjaLate)
					r.requireBystandersUntouched(stage)
				})
			}
		}
	}
}

func TestAParkWhoseNamedWriterIsAnotherSessionIsTakenAsAParkWithoutProof(t *testing.T) {
	t.Parallel()
	gcOther := dispatch.Actor{Kind: "session", ID: "ses-gc-other-architect"}
	view := func(r *gcRig) string {
		r.t.Helper()
		child, grandchild := readIssue(r.t, r.pool, gcStopped), readIssue(r.t, r.pool, gcGrandchild)
		if child == nil || grandchild == nil {
			r.t.Fatalf("%s is %+v and %s is %+v, want both recorded", gcStopped, child, gcGrandchild, grandchild)
		}
		fences := map[string]int64{}
		for by, seen := range r.stopsSeen(gcStopped) {
			fences[by] = seen.BySeq
		}
		return fmt.Sprintf("%s stopped by %q at %d by %q, at %v/%s, fences %v; %s stopped by %q, at %v/%s, %d session ends",
			gcStopped, child.StoppedBy, child.StopSeq, backlogStopActor(r.t, r.pool, gcStopped), child.Phase, child.Status, fences,
			gcGrandchild, grandchild.StoppedBy, grandchild.Phase, grandchild.Status, r.sessionEnds(gcGrandchild, 0))
	}
	for _, route := range []string{"the daemon's walk", "the listing", "a numbered reload", "a reload with no revision"} {
		for _, admitted := range []bool{false, true} {
			handlers := "the engine alone"
			if admitted {
				handlers = "production's handlers"
			}
			t.Run(route+"/"+handlers, func(t *testing.T) {
				t.Parallel()
				read := func(proof gcProof, named dispatch.Actor) string {
					r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
					if admitted {
						r.queue.lifecycleHandlers = r.admitted
					}
					r.board.setProof(gcManager, proof)
					move, _ := r.localStop(gcLocalPark)
					r.board.nameStatusWriter(gcStopped, move, named, "managing_parent")
					r.readFirstBy(route)
					r.requireStoppedBy("after "+route+" read the park", gcStopped, gcStopped)
					return view(r)
				}
				want := read(gcProofFalse, gcManager)
				if got := read(gcProven, gcOther); got != want {
					t.Errorf("after %s read a proven park whose named writer is another session: %s; want it as the park its proof denies leaves it: %s",
						route, got, want)
				}
			})
		}
	}
}

func TestAManagingParentsParkCountsOnlyWithItsProofHoweverItIsRead(t *testing.T) {
	t.Parallel()
	gcOther := dispatch.Actor{Kind: "session", ID: "ses-gc-other-architect"}
	type gcParkWay struct {
		name  string
		named *dispatch.Actor
		route string
		marks bool
	}
	ways := []gcParkWay{{name: "delivered"}, {name: "delivered after its notices"}}
	for _, route := range []string{"the daemon's walk", "the listing", "a numbered reload", "a reload with no revision"} {
		ways = append(ways, gcParkWay{name: "read with its own session named", named: &gcManager, route: route},
			gcParkWay{name: "read with no writer named", route: route},
			gcParkWay{name: "read with another session named", named: &gcOther, route: route, marks: true})
	}
	for _, proof := range []struct {
		name  string
		proof gcProof
		marks bool
	}{
		{name: "the proven park", proof: gcProven},
		{name: "the park without proof", proof: gcProofMissing, marks: true},
		{name: "the park its proof denies", proof: gcProofFalse, marks: true},
	} {
		for _, way := range ways {
			for _, admitted := range []bool{false, true} {
				handlers := "the engine alone"
				if admitted {
					handlers = "production's handlers"
				}
				name := proof.name + "/" + way.name
				if way.route != "" {
					name += "/" + way.route
				}
				name += "/" + handlers
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
					if admitted {
						r.queue.lifecycleHandlers = r.admitted
					}
					r.board.setProof(gcManager, proof.proof)
					move, notices := r.localStop(gcLocalPark)
					want := ""
					if proof.marks || way.marks {
						want = gcStopped
					}
					first := "after " + name
					switch {
					case way.name == "delivered":
						r.read(move)
						stage := first + ", before its notices"
						r.requireStoppedBy(stage, gcStopped, want)
						r.requireGrandchildStopped(stage)
						r.readAll(notices)
					case way.route == "":
						r.readAll(notices)
						r.read(move)
					default:
						if way.named != nil {
							r.board.nameStatusWriter(gcStopped, move, *way.named, "managing_parent")
						} else {
							r.board.nameNoStatusWriter()
						}
						r.readFirstBy(way.route)
					}
					for _, stage := range []string{first, first + ", then the daemon's walk"} {
						if stage != first {
							r.walk()
						}
						r.requireStoppedBy(stage, gcStopped, want)
						r.requireGrandchildStopped(stage)
						r.requireBystandersUntouched(stage)
					}
				})
			}
		}
	}
}
