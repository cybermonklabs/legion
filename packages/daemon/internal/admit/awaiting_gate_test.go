package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

var (
	alice     = dispatch.Actor{Kind: "user", ID: "alice"}
	architect = dispatch.Actor{Kind: "session", ID: "session-architect"}
	outsider  = dispatch.Actor{Kind: "session", ID: "session-elsewhere"}
	settler   = dispatch.Actor{Kind: "system", ID: "document-settlement"}
)

var (
	handedBackAt = fixedNow.Add(-time.Hour)
	handBack     = record.EventMark{Seq: 10, At: handedBackAt}
)

func architectToken(t *testing.T, root string) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatalf("project token: %v", err)
	}
	token, err := claim.NewToken(project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("architect token of %s: %v", root, err)
	}
	return token
}

func seedArchitectSession(t *testing.T, pool *pgxpool.Pool, root, session string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry, served_entry)
			values ($1, 'LEGION', $2, $2, 'architect', 1, $3, '', 'working', 0, 0, 0, 0, 1, 1)
			on conflict (token) do update set session = excluded.session, state = excluded.state`,
			string(architectToken(t, root)), root, session); err != nil {
			t.Fatalf("seed architect claim: %v", err)
		}
		if err := record.NewStore().PutPhase(context.Background(), tx, record.PhaseRow{Issue: root,
			Role: claim.RoleArchitect, Claim: architectToken(t, root), Entry: 1,
			EntryTask: root + " is yours.", EntryRaisedAt: fixedNow}); err != nil {
			t.Fatalf("seed the architect's phases row of %s: %v", root, err)
		}
	})
}

func setArchitectState(t *testing.T, pool *pgxpool.Pool, root string, state supervise.ClaimState) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(), `update claims set state = $2 where token = $1`, string(architectToken(t, root)), string(state)); err != nil {
			t.Fatalf("set the architect's state: %v", err)
		}
	})
}

func giveArchitectTask(t *testing.T, pool *pgxpool.Pool, root, task string, confirmed bool) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(), `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, delivered_at, confirmed_at)
			values ($1, 'delivery-1', $2, now(), now(), case when $3 then now() end)
			on conflict (claim_token) do update set task = excluded.task, confirmed_at = excluded.confirmed_at`,
			string(architectToken(t, root)), task, confirmed); err != nil {
			t.Fatalf("give the architect its task: %v", err)
		}
	})
}

func runQueuedArchitectStarts(t *testing.T, pool *pgxpool.Pool, root string) bool {
	t.Helper()
	var last *record.SuperviseRequest
	inTx(t, pool, func(tx pgx.Tx) {
		rows, err := tx.Query(context.Background(), `delete from outbox where kind = 'supervise' and issue = $1
			and payload->>'role' = 'architect' and payload->>'op' = 'start' returning payload`, root)
		if err != nil {
			t.Fatalf("run the architect's starts: %v", err)
		}
		for rows.Next() {
			var payload []byte
			if err := rows.Scan(&payload); err != nil {
				t.Fatalf("run the architect's starts: %v", err)
			}
			var request record.SuperviseRequest
			if err := json.Unmarshal(payload, &request); err != nil {
				t.Fatalf("decode the architect's start: %v", err)
			}
			last = &request
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("run the architect's starts: %v", err)
		}
	})
	if last != nil {
		giveArchitectTask(t, pool, root, startText(t, pool, root, config.DesignGateRootIssues, *last), false)
	}
	return last != nil
}

func takeArchitectTask(t *testing.T, pool *pgxpool.Pool, root string) {
	t.Helper()
	runQueuedArchitectStarts(t, pool, root)
	setArchitectState(t, pool, root, supervise.StateWorking)
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(), `update pending_task_deliveries set confirmed_at = now() where claim_token = $1`,
			string(architectToken(t, root))); err != nil {
			t.Fatalf("confirm the architect's task: %v", err)
		}
	})
}

func architectOps(t *testing.T, pool *pgxpool.Pool, root string) []string {
	t.Helper()
	var ops []string
	for _, effect := range effects(t, pool) {
		if request, ok := effect.payload.(record.SuperviseRequest); ok && effect.issue == root && request.Role == claim.RoleArchitect {
			ops = append(ops, string(request.Op))
		}
	}
	return ops
}

func lastArchitectTask(t *testing.T, pool *pgxpool.Pool, root string) string {
	t.Helper()
	task := ""
	for _, effect := range effects(t, pool) {
		if start, ok := effect.payload.(record.SuperviseRequest); ok && effect.issue == root && start.Op == "start" && start.Role == claim.RoleArchitect {
			task = startText(t, pool, root, config.DesignGateRootIssues, start)
		}
	}
	return task
}

func assertResumed(t *testing.T, pool *pgxpool.Pool, says ...string) {
	t.Helper()
	got := issue(t, pool, "LEGION-100")
	if got.Awaiting != nil || got.Phase != phase.Admitted && got.Phase != phase.Planning {
		t.Fatalf("root = %#v, want it resumed with its wait ended", got)
	}
	task := lastArchitectTask(t, pool, "LEGION-100")
	for _, phrase := range says {
		if !strings.Contains(task, phrase) {
			t.Fatalf("resume task = %q, want it to name %q", task, phrase)
		}
	}
}

func mirrorAsk(t *testing.T, pool *pgxpool.Pool, ask record.RootAsk) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutRootAsk(context.Background(), tx, ask); err != nil {
			t.Fatalf("mirror ask %s: %v", ask.Ask, err)
		}
	})
}

func assertNoArchitectSuspension(t *testing.T, pool *pgxpool.Pool, root string) {
	t.Helper()
	for _, op := range architectOps(t, pool, root) {
		if op == "end_session" {
			t.Fatalf("architect operations = %v, want no suspension while %s remains in the workflow", architectOps(t, pool, root), root)
		}
	}
}

func runningRoot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedSlotted(t, pool, "LEGION-100", "A")
	seedWaiting(t, pool, "LEGION-755", "B")
	seedArchitectSession(t, pool, "LEGION-100", architect.ID)
}

func seqMark(seq int64) record.EventMark { return record.EventMark{Seq: seq} }

func openedBy(ask string, seq int64) intake.DispatchAskOpened {
	return intake.DispatchAskOpened{Key: "LEGION-100", Ask: ask, Kind: "question", AuthorSession: architect.ID, Mark: seqMark(seq)}
}

func legacyQuestion(t *testing.T, pool *pgxpool.Pool, admission *Admission, id, ask string, seq int64) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().Declare(context.Background(), tx, "LEGION-100", seqMark(seq)); err != nil {
			t.Fatalf("record the hand-back that question %s made before a question stopped starting a wait: %v", ask, err)
		}
	})
	applyFact(t, pool, admission, id, openedBy(ask, seq))
}

func seedQuestionWithThePerson(t *testing.T, pool *pgxpool.Pool, key, ask string, seq int64) {
	t.Helper()
	mirrorAsk(t, pool, record.RootAsk{Issue: key, Ask: ask, Kind: record.AskQuestion, Open: true, Seq: seq, WaitingOn: "human",
		WaitingOnSeq: seq, ByTree: true})
}

func seedLegacyQuestionWait(t *testing.T, pool *pgxpool.Pool, key, ask string, seq int64) {
	t.Helper()
	seedQuestionWithThePerson(t, pool, key, ask, seq)
	root := issue(t, pool, key)
	root.Phase, root.Awaiting = phase.AwaitingPerson, &record.Awaiting{Ask: ask, Since: seqMark(seq)}
	putIssue(t, pool, root)
}

func seedRequestWithThePerson(t *testing.T, pool *pgxpool.Pool, seq int64) {
	t.Helper()
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
	mirrorAsk(t, pool, record.RootAsk{Issue: "LEGION-100", Ask: "ask-approval", Kind: record.AskApproval, Artifact: "artifact-root",
		Open: true, Seq: seq, WaitingOn: "human", WaitingOnSeq: seq, ByTree: true})
}

func answeredBy(ask string, seq int64) intake.DispatchAskClosed {
	return intake.DispatchAskClosed{Key: "LEGION-100", Ask: ask, Kind: "question", State: "answered", Actor: alice, Mark: seqMark(seq)}
}

func requestHandedBack(seq int64) intake.DispatchAskReply {
	return intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", Kind: "approval", Artifact: "artifact-root", WaitingOn: "human", Actor: architect, Mark: seqMark(seq)}
}

func nextFinished(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	apply(t, pool, admission, "next-finished", intake.DispatchIssue{Key: "LEGION-755", ResolvedRepo: "acme/widgets", Seq: 1,
		Type: "issue.closed", Status: "done", Title: "LEGION-755", Rank: "B", HandedOver: true}, admission.engine)
}

func seedChild(t *testing.T, pool *pgxpool.Pool, at phase.Phase) {
	t.Helper()
	parent := "LEGION-100"
	putIssue(t, pool, record.Issue{Key: "LEGION-752", Tree: "LEGION-100", Parent: &parent, Project: testProject, Title: "child",
		Phase: at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C", LastDispatchSeq: 1, HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
}

func backlogChild(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	apply(t, pool, admission, "child-backlog", intake.DispatchIssue{Key: "LEGION-752", ResolvedRepo: "acme/widgets", Seq: 30,
		Type: "issue.updated", Status: "backlog", Title: "child", Rank: "C", Parent: "LEGION-100", HandedOver: true}, admission.engine)
}

func assertAdmittedInItsSlot(t *testing.T, pool *pgxpool.Pool, why string) record.Issue {
	t.Helper()
	got := issue(t, pool, "LEGION-100")
	if got.Phase != phase.Admitted || got.Awaiting != nil {
		t.Fatalf("root after %s = %#v, want it admitted with no wait", why, got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
	return got
}

func personHoldsTheClaim(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedDispatchClaim(t, pool, "LEGION-100", "user:bob")
}

func applyThroughMirror(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string, fact intake.Fact) {
	t.Helper()
	applyAsTheDaemon(t, pool, admission, "dispatch", id, fact, admission.engine)
}

func awaitingRoot(t *testing.T, pool *pgxpool.Pool, waiting record.Awaiting) {
	t.Helper()
	if waiting.GateVersion != 0 && waiting.Artifact == "" {
		waiting.Artifact = "artifact-root"
	}
	seedSlotted(t, pool, "LEGION-759", "A")
	putIssue(t, pool, record.Issue{
		Key: "LEGION-100", Tree: "LEGION-100", Project: testProject, Title: "root", Phase: phase.AwaitingPerson,
		Generation: 1, Status: "in_progress", Rank: "B", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Awaiting: &waiting,
	})
	seedLifecycle(t, pool, "LEGION-100")
	takeSlot(t, pool, "LEGION-100")
	if waiting.GateVersion != 0 {
		seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: waiting.GateVersion})
	}
}

func seedRequestedGate(t *testing.T, pool *pgxpool.Pool, gate record.DesignGate) {
	t.Helper()
	seedGate(t, pool, gate)
	mirrorAsk(t, pool, record.RootAsk{Issue: gate.Issue, Ask: "ask-approval", Kind: record.AskApproval, Artifact: gate.ArtifactID})
}

func handBackOnAClosedGate(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	handBackOnAClosedGateAt(t, pool, admission, handBack)
}

func handBackOnAClosedGateAt(t *testing.T, pool *pgxpool.Pool, admission *Admission, mark record.EventMark) {
	t.Helper()
	seedSlotted(t, pool, "LEGION-100", "A")
	seedWaiting(t, pool, "LEGION-755", "B")
	seedArchitectSession(t, pool, "LEGION-100", architect.ID)
	seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
	applyFact(t, pool, admission, "hand-back", intake.DispatchAskReply{
		Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "human", Actor: architect, Mark: mark})
	if waiting := issue(t, pool, "LEGION-100"); waiting.Phase != phase.AwaitingPerson || waiting.Answered() || waiting.Awaiting.Since.Seq != mark.Seq {
		t.Fatalf("root after its architect handed the request back = %#v, want it waiting unanswered from the hand-back", waiting)
	}
}

func resumedTask(t *testing.T, pool *pgxpool.Pool, admission *Admission) string {
	t.Helper()
	apply(t, pool, admission, "run-finished", intake.DispatchIssue{
		Key: "LEGION-759", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.closed", Status: "done", Title: "LEGION-759", Rank: "A", HandedOver: true,
	}, admission.engine)
	return lastArchitectTask(t, pool, "LEGION-100")
}

func assertNoAwaitingEffects(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	for _, effect := range effects(t, pool) {
		if effect.issue != key {
			continue
		}
		switch payload := effect.payload.(type) {
		case record.SuperviseRequest:
			if payload.Op == "end_session" {
				t.Fatalf("outbox effects = %#v, want no suspend of %s", effects(t, pool), key)
			}
		case record.ControllerNotice:
			t.Fatalf("outbox effects = %#v, want no controller notice for %s, and this one is %s", effects(t, pool), key, payload.Kind)
		}
	}
}

func TestAClosedRegisteredGateKeepsItsRootsRowWhileTheNextRootWaits(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	seedSlotted(t, pool, "LEGION-100", "A")
	seedWaiting(t, pool, "LEGION-NEXT", "B")
	seedArchitectSession(t, pool, "LEGION-100", "session-architect")

	if _, err := applyRankedFact(t, context.Background(), pool, "api", "registered-closed-gate",
		intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 3, RequestAsk: "ask-approval", Since: record.EventMark{Seq: 5}},
		admission.engine, admission); err != nil {
		t.Fatalf("register closed gate: %v", err)
	}

	root := issue(t, pool, "LEGION-100")
	if root.Phase != phase.AwaitingPerson || root.Awaiting == nil || root.Awaiting.GateVersion != 3 || root.Awaiting.AnsweredAt != nil {
		t.Fatalf("root after closed gate = %#v, want unanswered awaiting_person on gate version 3", root)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
	if behind := issue(t, pool, "LEGION-NEXT"); behind.Phase != phase.Admitted || behind.Status != "todo" {
		t.Fatalf("the root waiting behind it = %#v, want it still waiting in line: the wait frees no row", behind)
	}
	assertNoArchitectSuspension(t, pool, "LEGION-100")
	var state string
	if err := pool.QueryRow(context.Background(), `select state from claims where token = $1`, string(architectToken(t, "LEGION-100"))).Scan(&state); err != nil {
		t.Fatalf("read architect state: %v", err)
	}
	if state != string(supervise.StateWorking) {
		t.Fatalf("architect state = %q, want it live while the root waits", state)
	}
	if notices := controllerNotices(t, pool); len(notices) != 0 {
		t.Fatalf("controller notices = %#v, want none for a root that waits on a person", notices)
	}
}

func TestAnApprovedGateResumesItsRootAndStartsItsFirstPhaseOnItsOwnRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	seedSlotted(t, pool, "LEGION-RUN", "A")
	root := record.Issue{
		Key: "LEGION-100", Tree: "LEGION-100", Project: testProject, Title: "root", Phase: phase.AwaitingPerson,
		Generation: 1, Status: "in_progress", Rank: "B", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Awaiting: &record.Awaiting{GateVersion: 3, Artifact: "artifact-root"},
	}
	var reads []string
	admission.UseTaskReader(func(key string) { reads = append(reads, key) })
	putIssue(t, pool, root)
	seedLifecycle(t, pool, root.Key)
	takeSlot(t, pool, root.Key)
	seedWaiting(t, pool, "LEGION-NEXT", "Z")
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutGate(context.Background(), tx, record.DesignGate{Issue: root.Key, ArtifactID: "artifact-root", LatestVersion: 3}); err != nil {
			t.Fatalf("seed closed gate: %v", err)
		}
	})

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "approved-gate",
		intake.DispatchArtifact{Key: root.Key, ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 3, Actor: alice}, admission.engine, admission); err != nil {
		t.Fatalf("approve gate: %v", err)
	}
	assertResumed(t, pool, "primary document version 3")
	assertStandsAs(t, pool, root.Key, record.LineFirstPhase, record.PartReturned, true)
	if !slices.Contains(reads, root.Key) {
		t.Fatalf("admission asked Dispatch to refresh %v, want %s ready to run its selected work", reads, root.Key)
	}
	assertSlots(t, pool, []record.Slot{
		{Issue: "LEGION-RUN", Index: 0, AdmittedAt: fixedNow},
		{Issue: root.Key, Index: 1, AdmittedAt: fixedNow},
	})
	if holdsSlot(t, pool, "LEGION-NEXT") || architectStarts(t, pool, "LEGION-NEXT") != 0 {
		t.Fatal("the root behind the resumed issue started without a free slot")
	}
	var statusWrites, architectStarts int
	for _, effect := range effects(t, pool) {
		if effect.issue != root.Key {
			continue
		}
		switch payload := effect.payload.(type) {
		case record.StatusWrite:
			statusWrites++
		case record.SuperviseRequest:
			if payload.Op == "start" && payload.Role == claim.RoleArchitect &&
				strings.Contains(startText(t, pool, root.Key, config.DesignGateRootIssues, payload), "primary document version 3") {
				architectStarts++
			}
		}
	}
	if statusWrites != 0 || architectStarts != 1 {
		t.Fatalf("root resume emitted %d status writes and %d answered architect starts, want 0 and 1; effects=%#v", statusWrites, architectStarts, effects(t, pool))
	}
}

func TestAClosedGateDoesNotReleaseASlotWhileATreeMemberIsMidPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	seedSlotted(t, pool, "LEGION-100", "A")
	seedArchitectSession(t, pool, "LEGION-100", "session-architect")
	parent := "LEGION-100"
	putIssue(t, pool, record.Issue{
		Key: "LEGION-CHILD", Tree: "LEGION-100", Parent: &parent, Project: testProject, Title: "child", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "B", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
	})

	if _, err := applyRankedFact(t, context.Background(), pool, "api", "closed-gate-with-child",
		intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 3, RequestAsk: "ask-approval", Since: record.EventMark{Seq: 5}},
		admission.engine, admission); err != nil {
		t.Fatalf("register closed gate: %v", err)
	}
	root := issue(t, pool, "LEGION-100")
	if root.Phase != phase.Admitted || root.Awaiting != nil {
		t.Fatalf("root with active child = %#v, want its slot retained at admitted", root)
	}
	assertSlots(t, pool, []record.Slot{{Issue: root.Key, Index: 0, AdmittedAt: fixedNow}})
}

func TestAResumedRootThatRegistersANewClosedVersionKeepsItsRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	seedSlotted(t, pool, "LEGION-100", "A")
	seedArchitectSession(t, pool, "LEGION-100", "session-architect")
	register := func(id string, version int, read int64) {
		t.Helper()
		if _, err := applyRankedFact(t, context.Background(), pool, "api", id,
			intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root", Version: version, RequestAsk: "ask-approval",
				Since: record.EventMark{Seq: read}}, admission.engine, admission); err != nil {
			t.Fatalf("register gate version %d: %v", version, err)
		}
	}

	register("register-v3", 3, 5)
	if got := issue(t, pool, "LEGION-100"); got.Phase != phase.AwaitingPerson || got.Awaiting.GateVersion != 3 {
		t.Fatalf("root after closed v3 = %#v, want awaiting_person on version 3", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "changes-v3",
		intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested, Version: 3, Reason: "name the rollback path",
			Mark: record.EventMark{Seq: 6}},
		admission.engine, admission); err != nil {
		t.Fatalf("request changes on v3: %v", err)
	}
	resumed := issue(t, pool, "LEGION-100")
	if resumed.Phase != phase.Admitted || resumed.Awaiting != nil {
		t.Fatalf("root after changes requested = %#v, want it resumed at admitted", resumed)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
	told := lastArchitectTask(t, pool, "LEGION-100")
	if !strings.Contains(told, "requested changes") || !strings.Contains(told, "request approval again") || strings.Contains(told, "register_gate") {
		t.Fatalf("resumed architect's task = %q, want it told of the changes and to request approval of the revised version", told)
	}

	takeArchitectTask(t, pool, "LEGION-100")
	register("register-v4", 4, 8)
	again := issue(t, pool, "LEGION-100")
	if again.Phase != phase.AwaitingPerson || again.Awaiting == nil || again.Awaiting.GateVersion != 4 || again.Awaiting.AnsweredAt != nil {
		t.Fatalf("root after closed v4 = %#v, want a new unanswered wait on version 4", again)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
	assertNoArchitectSuspension(t, pool, "LEGION-100")
}

func TestAResumeWithTheGateOpenAdvancesTheAdmittedChildren(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, nil)
	seedSlotted(t, pool, "LEGION-759", "A")
	seedLifecycle(t, pool, "LEGION-100")
	putIssue(t, pool, record.Issue{
		Key: "LEGION-100", Tree: "LEGION-100", Project: testProject, Title: "root", Phase: phase.AwaitingPerson,
		Generation: 1, Status: "in_progress", Rank: "B", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Awaiting: &record.Awaiting{GateVersion: 3, Artifact: "artifact-root"},
	})
	parent := "LEGION-100"
	putIssue(t, pool, record.Issue{
		Key: "LEGION-752", Tree: "LEGION-100", Parent: &parent, Project: testProject, Title: "child", Phase: phase.Admitted,
		Generation: 1, Status: "todo", Rank: "C", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", LastDispatchSeq: 1,
	})
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutGate(context.Background(), tx, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 3}); err != nil {
			t.Fatalf("seed closed gate: %v", err)
		}
	})

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "approved-gate",
		intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 3, Actor: alice}, admission.engine, admission); err != nil {
		t.Fatalf("approve gate: %v", err)
	}
	if got := issue(t, pool, "LEGION-752"); got.Status != "todo" || holdsSlot(t, pool, got.Key) || architectStarts(t, pool, got.Key) != 0 {
		t.Fatalf("the child before its root resumes = %+v, want todo with no slot or architect start", got)
	}

	apply(t, pool, admission, "run-finished", intake.DispatchIssue{
		Key: "LEGION-759", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.closed", Status: "done",
		Title: "LEGION-759", Rank: "A", HandedOver: true,
	}, admission.engine)
	assertResumed(t, pool, "primary document version 3")
	tickWithChildAdmissions(t, pool, admission, "current-child-admission", childAdmissionFixture{"LEGION-752", parent, 1})
	if got := issue(t, pool, "LEGION-752"); got.Status != "in_progress" || !holdsSlot(t, pool, got.Key) {
		t.Fatalf("the child after its root's resume = %+v, want it active in its own slot", got)
	}
	if starts := architectStartsOf(t, pool, "LEGION-752"); len(starts) != 1 || starts[0].Tree != parent {
		t.Fatalf("the child after its root's resume has starts %+v, want one architect of %s's tree", starts, parent)
	}
}

func TestAResumedRootIsNotSentBackByAClaimEventOrAMemberLeave(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		after func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{name: "the architect's own claim event", after: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			applyFact(t, pool, admission, "claim-again", intake.DispatchClaim{Key: "LEGION-100", Seq: 40, ClaimedBy: "session:" + architect.ID})
		}},
		{name: "a parked child", after: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			backlogChild(t, pool, admission)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			runningRoot(t, pool)
			seedChild(t, pool, phase.Admitted)
			seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
			applyFact(t, pool, admission, "hand-back", requestHandedBack(10))
			applyFact(t, pool, admission, "q1", openedBy("ask-q1", 11))
			applyFact(t, pool, admission, "q2", openedBy("ask-q2", 12))
			if got := issue(t, pool, "LEGION-100"); !got.AwaitingPerson() || got.Answered() || got.Awaiting.GateVersion != 4 || got.Awaiting.Since.Seq != 10 {
				t.Fatalf("root after the hand-back and two questions = %#v, want it waiting on version 4 from 10", got)
			}
			applyFact(t, pool, admission, "answer-q1", answeredBy("ask-q1", 20))
			nextFinished(t, pool, admission)
			assertAdmittedInItsSlot(t, pool, "the resume")
			task := lastArchitectTask(t, pool, "LEGION-100")
			for _, want := range []string{"the approval request for primary document version 4", "ask ask-q2"} {
				if !strings.Contains(task, want) {
					t.Fatalf("resume task = %q, want it to name %q, still with the person", task, want)
				}
			}

			tc.after(t, pool, admission)
			assertAdmittedInItsSlot(t, pool, tc.name)
			takeArchitectTask(t, pool, "LEGION-100")
			applyFact(t, pool, admission, "tick", intake.ControllerTick{})
			assertAdmittedInItsSlot(t, pool, "the resume task taken")
			assertNoArchitectSuspension(t, pool, "LEGION-100")
		})
	}
}

func TestAResumeKeepsItsHandBackUntilItsTaskIsTaken(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	seedChild(t, pool, phase.Admitted)
	seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
	applyFact(t, pool, admission, "hand-back", requestHandedBack(10))
	applyFact(t, pool, admission, "changes", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
		Kind: intake.DispatchArtifactChangesRequested, Version: 4, Reason: "name the rollback path", Mark: seqMark(11)})
	nextFinished(t, pool, admission)
	assertAdmittedInItsSlot(t, pool, "the resume")

	assertHeld := func(stage string) {
		t.Helper()
		assertAdmittedInItsSlot(t, pool, stage)
		if gate := storedGate(t, pool, "LEGION-100"); gate.ToldChangesVersion == nil || gate.ToldChangesReason != "name the rollback path" {
			t.Fatalf("gate %s = %#v, want the changes request still recorded as told", stage, gate)
		}
		assertNoArchitectSuspension(t, pool, "LEGION-100")
	}
	backlogChild(t, pool, admission)
	applyFact(t, pool, admission, "fresh-hand-back", requestHandedBack(13))
	assertHeld("with the resume's start queued")

	runQueuedArchitectStarts(t, pool, "LEGION-100")
	setArchitectState(t, pool, "LEGION-100", supervise.StateLaunching)
	applyFact(t, pool, admission, "tick-launching", intake.ControllerTick{})
	assertHeld("with the claim launching")

	setArchitectState(t, pool, "LEGION-100", supervise.StateReady)
	applyFact(t, pool, admission, "tick-unconfirmed", intake.ControllerTick{})
	assertHeld("with the task delivered, not yet taken")

	takeArchitectTask(t, pool, "LEGION-100")
	applyFact(t, pool, admission, "tick-taken", intake.ControllerTick{})
	got := issue(t, pool, "LEGION-100")
	if !got.AwaitingPerson() || got.Answered() || got.Awaiting.GateVersion != 4 || got.Awaiting.Since.Seq != 13 {
		t.Fatalf("root once its task was taken = %#v, want it waiting on version 4 from the hand-back at 13", got)
	}
}

func TestAHandedBackWaitStartsOnEveryGuardClearingPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		guard func(t *testing.T, pool *pgxpool.Pool)
		clear func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
		again func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{name: "a member leaves the workflow",
			guard: func(t *testing.T, pool *pgxpool.Pool) { seedChild(t, pool, phase.Implementing) },
			clear: backlogChild},
		{name: "a member set back to todo re-enters at admitted",
			guard: func(t *testing.T, pool *pgxpool.Pool) { seedChild(t, pool, phase.Implementing) },
			clear: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				apply(t, pool, admission, "child-todo", intake.DispatchIssue{Key: "LEGION-752", ResolvedRepo: "acme/widgets", Seq: 30,
					Type: "issue.updated", Status: "todo", StatusChanged: true, Title: "child", Rank: "C", Parent: "LEGION-100", HandedOver: true}, admission.engine)
			}},
		{name: "the legion label is put back",
			guard: func(t *testing.T, pool *pgxpool.Pool) {
				root := issue(t, pool, "LEGION-100")
				root.HandedOver, root.DispatchStatus = false, "in_progress"
				putIssue(t, pool, root)
			},
			clear: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				apply(t, pool, admission, "label-back", intake.DispatchIssue{Key: "LEGION-100", ResolvedRepo: "acme/widgets", Seq: 30,
					Type: "issue.updated", Status: "in_progress", Title: "LEGION-100", Rank: "A", HandedOver: true}, admission.engine)
			}},
		{name: "a claim release first seen on an issue event, then its issue.released",
			guard: personHoldsTheClaim,
			clear: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				applyThroughMirror(t, pool, admission, "released-on-an-edit", intake.DispatchIssue{Key: "LEGION-100", ResolvedRepo: "acme/widgets", Seq: 30,
					Type: "issue.updated", Status: "in_progress", Title: "LEGION-100, renamed", Rank: "A", HandedOver: true, ClaimKnown: true})
			},
			again: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				applyThroughMirror(t, pool, admission, "released", intake.DispatchClaim{Key: "LEGION-100", Seq: 30})
			}},
		{name: "issue.released", guard: personHoldsTheClaim,
			clear: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				applyThroughMirror(t, pool, admission, "released", intake.DispatchClaim{Key: "LEGION-100", Seq: 30})
			}},
		{name: "a tick, once the architect took its task",
			guard: func(t *testing.T, pool *pgxpool.Pool) {
				giveArchitectTask(t, pool, "LEGION-100", "plan the tree", false)
			},
			clear: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				takeArchitectTask(t, pool, "LEGION-100")
				applyFact(t, pool, admission, "tick", intake.ControllerTick{})
			}},
		{name: "the boot's reconcile, once the architect took its task",
			guard: func(t *testing.T, pool *pgxpool.Pool) {
				giveArchitectTask(t, pool, "LEGION-100", "plan the tree", false)
			},
			clear: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				takeArchitectTask(t, pool, "LEGION-100")
				reconcile(t, pool, admission, nil)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			runningRoot(t, pool)
			seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
			tc.guard(t, pool)
			applyFact(t, pool, admission, "hand-back", requestHandedBack(10))
			assertAdmittedInItsSlot(t, pool, "a hand-back the guard held")

			tc.clear(t, pool, admission)
			if tc.again != nil {
				tc.again(t, pool, admission)
			}
			got := issue(t, pool, "LEGION-100")
			if !got.AwaitingPerson() || got.Answered() || got.Awaiting.GateVersion != 4 || got.Awaiting.Since.Seq != 10 {
				t.Fatalf("root once the guard cleared = %#v, want it waiting on spec version 4 from the hand-back", got)
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
			assertNoArchitectSuspension(t, pool, "LEGION-100")
		})
	}
}

func TestAGateWaitHeldByAGuardIsToldDespiteAnActOnAnotherAsk(t *testing.T) {
	t.Parallel()
	t.Run("the act after the newest hand-back", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		runningRoot(t, pool)
		seedChild(t, pool, phase.Implementing)
		seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
		applyFact(t, pool, admission, "hand-back", requestHandedBack(10))
		applyFact(t, pool, admission, "question", openedBy("ask-q", 11))
		applyFact(t, pool, admission, "answer-q0", answeredBy("ask-q0", 12))
		assertAdmittedInItsSlot(t, pool, "the person's act on another ask")
		backlogChild(t, pool, admission)

		got := assertAdmittedInItsSlot(t, pool, "the member's leave")
		if got.DeclaredSeq != 0 {
			t.Fatalf("root told in place = %#v, want its hand-backs taken in by the handout", got)
		}
		task := lastArchitectTask(t, pool, "LEGION-100")
		for _, want := range []string{"ask ask-q0", "the approval request for primary document version 4", "ask ask-q", "Still with the person"} {
			if !strings.Contains(task, want) {
				t.Fatalf("task told in place = %q, want it to name %q", task, want)
			}
		}
		assertNoArchitectSuspension(t, pool, "LEGION-100")
	})
	t.Run("the act between the two hand-backs", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		runningRoot(t, pool)
		seedChild(t, pool, phase.Implementing)
		seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
		applyFact(t, pool, admission, "hand-back", requestHandedBack(10))
		applyFact(t, pool, admission, "answer-q0", answeredBy("ask-q0", 11))
		legacyQuestion(t, pool, admission, "question", "ask-q", 12)
		backlogChild(t, pool, admission)

		got := issue(t, pool, "LEGION-100")
		if !got.AwaitingPerson() || got.Answered() || got.Awaiting.GateVersion != 4 || got.Awaiting.Since.Seq != 12 {
			t.Fatalf("root once the member left = %#v, want it waiting on spec version 4 from the newest hand-back 12", got)
		}
		if task := lastArchitectTask(t, pool, "LEGION-100"); task != "" {
			t.Fatalf("architect told %q, want no task for an act it read before its newest hand-back", task)
		}
	})
}

func TestTheSameEventsInAnyOrderGiveTheArchitectTheSameTask(t *testing.T) {
	t.Parallel()
	events := []intake.Fact{requestHandedBack(10), openedBy("ask-q", 11), answeredBy("ask-q0", 12)}
	orders := [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	var first string
	for _, order := range orders {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			runningRoot(t, pool)
			seedChild(t, pool, phase.Implementing)
			seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
			for _, i := range order {
				applyFact(t, pool, admission, fmt.Sprintf("event-%d", i), events[i])
			}
			backlogChild(t, pool, admission)
			assertAdmittedInItsSlot(t, pool, "the member's leave")
			task := lastArchitectTask(t, pool, "LEGION-100")
			if task == "" {
				t.Fatal("no task told in place")
			}
			if first == "" {
				first = task
			}
			if task != first {
				t.Fatalf("task for order %v = %q, want the same as the first order's %q", order, task, first)
			}
		})
	}
}

func TestAQuestionAndARegistrationAtOneSequenceAreBothKept(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	if _, err := applyRankedFact(t, context.Background(), pool, "api", "register-v4", intake.GateRegistered{Issue: "LEGION-100",
		ArtifactID: "artifact-root", Version: 4, DispatchVersion: 4, RequestAsk: "ask-approval", Since: seqMark(50)}, admission.engine, admission); err != nil {
		t.Fatalf("register gate v4: %v", err)
	}
	applyFact(t, pool, admission, "question", openedBy("ask-q", 50))
	if got := issue(t, pool, "LEGION-100"); !got.AwaitingPerson() || got.Awaiting.GateVersion != 4 || got.Awaiting.Since.Seq != 50 {
		t.Fatalf("root after a registration and a question at one sequence = %#v, want it waiting on version 4 from 50", got)
	}
	applyFact(t, pool, admission, "approved", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
		Kind: intake.DispatchArtifactApproved, Version: 4, Mark: seqMark(51), Actor: alice})
	nextFinished(t, pool, admission)
	if task := lastArchitectTask(t, pool, "LEGION-100"); !strings.Contains(task, "Still with the person: ask ask-q") {
		t.Fatalf("resume task = %q, want the question at the registration's sequence named", task)
	}
}

func TestAnOutOfOrderQuestionIsListedAtTheResume(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
	applyFact(t, pool, admission, "hand-back", requestHandedBack(10))
	applyFact(t, pool, admission, "q1", openedBy("ask-q1", 11))
	applyFact(t, pool, admission, "q3", openedBy("ask-q3", 13))
	applyFact(t, pool, admission, "q2", openedBy("ask-q2", 12))
	applyFact(t, pool, admission, "answer-q1", answeredBy("ask-q1", 20))
	nextFinished(t, pool, admission)
	task := lastArchitectTask(t, pool, "LEGION-100")
	for _, want := range []string{"ask ask-q2", "ask ask-q3"} {
		if !strings.Contains(task, want) {
			t.Fatalf("resume task = %q, want it to name %q", task, want)
		}
	}
}

func TestAnApprovalAnswerWaitsForItsReview(t *testing.T) {
	t.Parallel()
	answer := intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-approval", Kind: "approval", State: "answered", Actor: alice, Mark: seqMark(21)}
	review := intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 4, Mark: seqMark(21), Actor: alice}
	for _, tc := range []struct {
		name   string
		order  []intake.Fact
		before bool
	}{
		{name: "the answer, then the review", order: []intake.Fact{answer, review}},
		{name: "the review, then the answer", order: []intake.Fact{review, answer}, before: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			awaitingRoot(t, pool, record.Awaiting{Ask: "ask-q", Since: seqMark(10)})
			seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
			applyFact(t, pool, admission, "first", tc.order[0])
			if got := issue(t, pool, "LEGION-100"); !got.AwaitingPerson() != tc.before {
				t.Fatalf("root after the first of the two = %#v, want its wait ended %t", got, tc.before)
			}
			applyFact(t, pool, admission, "second", tc.order[1])
			assertResumed(t, pool, "was approved")
			if task := lastArchitectTask(t, pool, "LEGION-100"); strings.Contains(task, "not approved") {
				t.Fatalf("resume task = %q, want it told of the approval with the gate open", task)
			}
		})
	}
}

func TestAPersonsAnswerOfTheApprovalRequest(t *testing.T) {
	t.Parallel()
	answer := intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-approval", Kind: "approval", State: "answered", Actor: alice, Mark: seqMark(11)}
	review := intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 4, Mark: seqMark(11), Actor: alice}
	for _, tc := range []struct {
		name     string
		gate     *record.DesignGate
		byAnswer bool
	}{
		{name: "no_gate", byAnswer: true},
		{name: "gate_already_open", gate: &record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4,
			ApprovedVersion: new(4), ApprovedMark: seqMark(5)}, byAnswer: true},
		{name: "gate_closed", gate: &record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			awaitingRoot(t, pool, record.Awaiting{Ask: "ask-root", Since: handBack})
			if tc.gate != nil {
				seedRequestedGate(t, pool, *tc.gate)
			}
			applyFact(t, pool, admission, "approval-answered", answer)
			if tc.byAnswer {
				assertResumed(t, pool)
			} else if got := issue(t, pool, "LEGION-100"); got.Awaiting == nil || got.Answered() {
				t.Fatalf("root after the person answered the approval request = %#v, want it still waiting unanswered", got)
			}
			if tc.gate == nil {
				return
			}
			applyFact(t, pool, admission, "approved", review)
			assertResumed(t, pool)
		})
	}
}

func TestANoteHandingTheAwaitedAskToTheAgentAnswersTheWait(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	seedLegacyQuestionWait(t, pool, "LEGION-100", "ask-q", 10)
	applyFact(t, pool, admission, "note", intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-q", WaitingOn: "agent", Actor: outsider, Mark: seqMark(11)})
	assertResumed(t, pool, "to your turn", "ask-q")
	if task := lastArchitectTask(t, pool, "LEGION-100"); strings.Contains(task, "ended with no answer") {
		t.Fatalf("resume task = %q, want the note that reached the wait before the first reconcile to answer it", task)
	}
}

func TestTheResumeTaskWithTheGateOpenGivesNoHandBackAdvice(t *testing.T) {
	t.Parallel()
	t.Run("the gate open", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		runningRoot(t, pool)
		seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
		applyFact(t, pool, admission, "hand-back", requestHandedBack(10))
		applyFact(t, pool, admission, "q1", openedBy("ask-q1", 11))
		applyFact(t, pool, admission, "q2", openedBy("ask-q2", 12))
		applyFact(t, pool, admission, "approved", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
			Kind: intake.DispatchArtifactApproved, Version: 4, Mark: seqMark(13), Actor: alice})
		nextFinished(t, pool, admission)
		task := lastArchitectTask(t, pool, "LEGION-100")
		if !strings.Contains(task, "ask ask-q1") || !strings.Contains(task, "ask ask-q2") || strings.Contains(task, "Handing") || strings.Contains(task, "hand") {
			t.Fatalf("resume task with the gate open = %q, want both questions named and no hand-back advice", task)
		}
		assertAdmittedInItsSlot(t, pool, "the resume")
		assertStandsAs(t, pool, "LEGION-100", record.LineFirstPhase, record.PartReturned, true)
	})
	t.Run("the request closed by a changes request", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		runningRoot(t, pool)
		seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
		applyFact(t, pool, admission, "hand-back", requestHandedBack(10))
		applyFact(t, pool, admission, "request-answered", intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-approval", Kind: "approval",
			State: "answered", Actor: alice, Mark: seqMark(11)})
		applyFact(t, pool, admission, "changes", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
			Kind: intake.DispatchArtifactChangesRequested, Version: 4, Reason: "name the rollback path", Mark: seqMark(11)})
		nextFinished(t, pool, admission)
		task := lastArchitectTask(t, pool, "LEGION-100")
		if !strings.Contains(task, "request approval again") || strings.Contains(task, "register_gate") || strings.Contains(task, "request's thread") {
			t.Fatalf("resume task after a changes request = %q, want the re-request advice without the request's thread", task)
		}
	})
}

func TestAnUnsequencedChangesReadNeitherTellsNorRecords(t *testing.T) {
	t.Parallel()
	unsequenced := record.EventMark{At: handedBackAt.Add(time.Minute)}
	for _, tc := range []struct {
		name string
		read intake.Fact
	}{
		{name: "the gate seed's read", read: intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
			Kind: intake.DispatchArtifactChangesRequested, Version: 4, Reason: "name the rollback path", Mark: unsequenced}},
		{name: "a registration's read", read: intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 4, DispatchVersion: 4,
			ChangesRequestedVersion: 4, ChangesReason: "name the rollback path", ChangesRequestedMark: unsequenced, Since: seqMark(12)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			handBackOnAClosedGate(t, pool, admission)
			source := "dispatch"
			if _, ok := tc.read.(intake.GateRegistered); ok {
				source = "api"
			}
			if _, err := applyRankedFact(t, context.Background(), pool, source, "read", tc.read, admission.engine, admission); err != nil {
				t.Fatalf("apply %s: %v", tc.name, err)
			}
			if told := gateNotices(t, pool, "LEGION-100", "design-changes-requested"); len(told) != 0 {
				t.Fatalf("notices after %s = %#v, want none", tc.name, told)
			}
			if gate := storedGate(t, pool, "LEGION-100"); gate.ToldChangesVersion != nil {
				t.Fatalf("gate after %s = %#v, want no changes request recorded as told", tc.name, gate)
			}
			if got := issue(t, pool, "LEGION-100"); got.Answered() {
				t.Fatalf("root after %s = %#v, want it still waiting", tc.name, got)
			}
			applyFact(t, pool, admission, "sequenced", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
				Kind: intake.DispatchArtifactChangesRequested, Version: 4, Reason: "name the rollback path", Mark: record.EventMark{Seq: 13, At: unsequenced.At}})
			assertResumed(t, pool, "requested changes")
			if told := gateNotices(t, pool, "LEGION-100", "design-changes-requested"); len(told) != 0 {
				t.Fatalf("notices after the sequenced event = %#v, want none: the resume task names it", told)
			}
		})
	}
}

func TestASessionsCloseOfTheAwaitedAskMovesTheWait(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	seedRequestWithThePerson(t, pool, 9)
	seedLegacyQuestionWait(t, pool, "LEGION-100", "ask-q", 10)
	seedQuestionWithThePerson(t, pool, "LEGION-100", "ask-q2", 11)
	applyFact(t, pool, admission, "resolved", intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-q", Kind: "question", State: "resolved",
		Actor: architect, Mark: seqMark(12)})
	got := issue(t, pool, "LEGION-100")
	if !got.AwaitingPerson() || got.Answered() || got.Awaiting.Ask != "" || got.Awaiting.GateVersion != 4 || got.Awaiting.Artifact != "artifact-root" ||
		got.Awaiting.Since.Seq != 10 {
		t.Fatalf("root after its architect closed the awaited question = %#v, want its wait moved to the approval request of version 4 from 10, not to ask-q2", got)
	}
	applyFact(t, pool, admission, "approved", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
		Kind: intake.DispatchArtifactApproved, Version: 4, Mark: seqMark(13), Actor: alice})
	assertResumed(t, pool, "was approved")
}

func TestAPersonsReplyOnTheRequestAnswersAQuestionWait(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	awaitingRoot(t, pool, record.Awaiting{Ask: "ask-q", Since: seqMark(10)})
	seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
	applyFact(t, pool, admission, "reply", intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: alice, Mark: seqMark(11)})
	assertResumed(t, pool, "ask-approval")
}

func TestARetractionThatOpensAnotherAskKeepsTheRootWaiting(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	seedRequestWithThePerson(t, pool, 9)
	seedLegacyQuestionWait(t, pool, "LEGION-100", "ask-q", 10)
	seedQuestionWithThePerson(t, pool, "LEGION-100", "ask-q2", 11)
	applyFact(t, pool, admission, "retracted", intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-q", Kind: "question", State: "resolved",
		Actor: settler, Mark: seqMark(12)})
	got := issue(t, pool, "LEGION-100")
	if !got.AwaitingPerson() || got.Answered() || got.Awaiting.Ask != "" || got.Awaiting.GateVersion != 4 || got.Awaiting.Since.Seq != 10 {
		t.Fatalf("root after the retraction = %#v, want it still waiting, on the approval request of version 4 from 10, not on ask-q2", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
}

func guardingMember(t *testing.T, pool *pgxpool.Pool) func() {
	t.Helper()
	putIssue(t, pool, record.Issue{Key: "LEGION-101", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: "child", Tree: "LEGION-100", Parent: new("LEGION-100"), Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "V", HandedOver: true})
	return func() {
		t.Helper()
		member := issue(t, pool, "LEGION-101")
		member.Phase, member.Status = phase.Done, "done"
		putIssue(t, pool, member)
	}
}

func TestAQuestionOpenedAfterALegacyHandBackTakesNoWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		guarded bool
	}{
		{name: "the root already waits on the legacy question"},
		{name: "the legacy wait is decided once the guard clears", guarded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			runningRoot(t, pool)
			release := func() {}
			if tc.guarded {
				release = guardingMember(t, pool)
			}
			legacyQuestion(t, pool, admission, "q", "ask-q", 10)
			applyFact(t, pool, admission, "q2", openedBy("ask-q2", 11))
			applyFact(t, pool, admission, "closed", intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-q", Kind: "question", State: "resolved",
				Actor: architect, Mark: seqMark(12)})
			if tc.guarded {
				if got := issue(t, pool, "LEGION-100"); got.AwaitingPerson() {
					t.Fatalf("root while its member works = %#v, want the guard to hold its wait", got)
				}
				release()
				tick(t, pool, admission, "tick")
			}
			got := issue(t, pool, "LEGION-100")
			if got.Awaiting != nil && !got.Answered() {
				t.Fatalf("root = %#v, want no wait on ask-q2: no hand-back declared it, and the question its legacy hand-back declared is closed", got)
			}
		})
	}
}

func TestAnAnswerADeclaredWaitOwnsTellsNoLegacyWaitOnceTheGuardClears(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	release := guardingMember(t, pool)
	seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
	applyFact(t, pool, admission, "hand-back", requestHandedBack(10))
	applyFact(t, pool, admission, "q2", openedBy("ask-q2", 11))
	owned := workflow.WithDeclaredAnswers(context.Background(), "LEGION-100", map[string]workflow.DeclaredAnswer{"ask-q2": {Revision: 11, Answered: 12}})
	if _, err := applyRankedFact(t, owned, pool, "dispatch", "answer-q2", answeredBy("ask-q2", 12), admission.engine, admission); err != nil {
		t.Fatalf("apply the answer the declared wait owns: %v", err)
	}
	if got := issue(t, pool, "LEGION-100"); got.AwaitingPerson() {
		t.Fatalf("root while its member works = %#v, want the guard to hold its wait", got)
	}
	release()
	tick(t, pool, admission, "tick")
	got := issue(t, pool, "LEGION-100")
	if !got.AwaitingPerson() || got.Answered() || got.Awaiting.GateVersion != 4 || got.Awaiting.Since.Seq != 10 {
		t.Fatalf("root once the guard cleared = %#v, task %q; want it waiting on version 4 from 10, unanswered: only the declared wait tells the architect of the answer to ask-q2",
			got, lastArchitectTask(t, pool, "LEGION-100"))
	}
	if task := lastArchitectTask(t, pool, "LEGION-100"); task != "" {
		t.Fatalf("architect told %q, want no task: the declared wait owns the answer to ask-q2", task)
	}
}

func TestAReviewARegistrationCarriesAnswersTheRootItWaitsFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		fact   intake.GateRegistered
		live   intake.DispatchArtifact
		answer string
	}{
		{
			name:   "a person approved before the registration read Dispatch",
			fact:   intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 4, ApprovedVersion: 4},
			live:   intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 4, Actor: alice},
			answer: "was approved",
		},
		{
			name: "a person requested changes before the registration read Dispatch",
			fact: intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 4,
				ChangesRequestedVersion: 4, ChangesReason: "name the rollback path", ChangesRequestedMark: record.EventMark{Seq: 11}},
			live: intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
				Kind: intake.DispatchArtifactChangesRequested, Version: 4, Reason: "name the rollback path", Mark: record.EventMark{Seq: 11}},
			answer: "requested changes",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			handBackOnAClosedGate(t, pool, admission)

			if _, err := applyRankedFact(t, context.Background(), pool, "api", "register-v4", tc.fact, admission.engine, admission); err != nil {
				t.Fatalf("register gate v4: %v", err)
			}
			assertResumed(t, pool, tc.answer)
			if row := architectRow(t, pool, "LEGION-100"); row.EntryAwaiting == nil || row.EntryAwaiting.AnsweredDocument == nil ||
				row.EntryAwaiting.AnsweredDocument.Version != 4 {
				t.Fatalf("the wait the resume answered = %+v, want it to record version 4, the version the review was of", row.EntryAwaiting)
			}
			before := architectRow(t, pool, "LEGION-100")
			starts := architectStarts(t, pool, "LEGION-100")
			applyFact(t, pool, admission, "live-review", tc.live)
			applyFact(t, pool, admission, "seeded-review", tc.live)
			assertAdmittedInItsSlot(t, pool, "replay of the same review")
			if got := architectRow(t, pool, "LEGION-100"); got.Entry != before.Entry ||
				architectStarts(t, pool, "LEGION-100") != starts || starts != 1 {
				t.Fatalf("review replay changed the architect entry from %d to %d or repeated the start", before.Entry, got.Entry)
			}
			if tc.live.Kind == intake.DispatchArtifactApproved {
				assertStandsAs(t, pool, "LEGION-100", record.LineFirstPhase, record.PartReturned, true)
			}
			if told := gateNotices(t, pool, "LEGION-100", "design-changes-requested"); len(told) != 0 {
				t.Fatalf("design-changes-requested notices = %#v, want none: the resume task names the answer", told)
			}
		})
	}
}

func TestARegistrationReadOutranksAnOlderHandBackOfItsRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	seedSlotted(t, pool, "LEGION-100", "A")
	seedWaiting(t, pool, "LEGION-NEXT", "B")
	seedArchitectSession(t, pool, "LEGION-100", architect.ID)
	read := record.EventMark{Seq: 10, At: handedBackAt.Add(time.Minute)}
	if _, err := applyRankedFact(t, context.Background(), pool, "api", "register-v4", intake.GateRegistered{
		Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 4, DispatchVersion: 4, RequestAsk: "ask-approval", RequestWaitsOnAgent: true, Since: read,
	}, admission.engine, admission); err != nil {
		t.Fatalf("register gate v4: %v", err)
	}
	if kept := issue(t, pool, "LEGION-100"); kept.Phase != phase.Admitted || kept.Awaiting != nil || kept.DeclaredSeq != 0 {
		t.Fatalf("root after a registration that kept the slot = %#v, want admitted with nothing declared", kept)
	}
	applyFact(t, pool, admission, "late-hand-back", intake.DispatchAskReply{
		Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "human", Actor: architect, Mark: record.EventMark{Seq: 9, At: handedBackAt}})
	if late := issue(t, pool, "LEGION-100"); late.Phase != phase.Admitted || late.Awaiting != nil || late.DeclaredSeq != 0 {
		t.Fatalf("root after a hand-back the registration's read covered = %#v, want it still admitted with nothing declared", late)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
}

func TestARegistrationWhoseRequestWaitsOnTheArchitectAnswersNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	handBackOnAClosedGate(t, pool, admission)
	applyFact(t, pool, admission, "session-note", intake.DispatchAskReply{
		Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: outsider})

	if _, err := applyRankedFact(t, context.Background(), pool, "api", "register-v4", intake.GateRegistered{
		Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 4, RequestWaitsOnAgent: true,
	}, admission.engine, admission); err != nil {
		t.Fatalf("register gate v4: %v", err)
	}
	got := issue(t, pool, "LEGION-100")
	if got.Phase != phase.AwaitingPerson || got.Answered() {
		t.Fatalf("root after a registration no person's act reached = %#v, want it still waiting unanswered", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
}

func TestARegistrationOfANewerVersionAnswersTheWaitWhenItsEventIsLost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		fact     intake.GateRegistered
		answered bool
	}{
		{name: "Dispatch shows version 5", answered: true,
			fact: intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 5, RequestWaitsOnAgent: true, DispatchVersion: 5}},
		{name: "only the caller names version 5",
			fact: intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 5, DispatchVersion: 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			handBackOnAClosedGate(t, pool, admission)
			if _, err := applyRankedFact(t, context.Background(), pool, "api", "register-v5", tc.fact, admission.engine, admission); err != nil {
				t.Fatalf("register gate v5: %v", err)
			}
			if tc.answered {
				assertResumed(t, pool, "version 5")
			} else if got := issue(t, pool, "LEGION-100"); got.Answered() || got.Awaiting == nil {
				t.Fatalf("root after the registration = %#v, want it still waiting unanswered", got)
			}
		})
	}
}

func TestTheArchitectsOwnEarlierVersionNeverAnswersItsWait(t *testing.T) {
	t.Parallel()
	late := intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactVersion, Version: 5,
		Mark: record.EventMark{Seq: 9, At: handedBackAt.Add(-time.Minute)}}
	registered := intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 5, DispatchVersion: 5, Since: record.EventMark{Seq: 11}}
	for _, tc := range []struct {
		name  string
		first intake.Fact
	}{
		{name: "the late version event", first: late},
		{name: "the architect's registration of that version", first: registered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			handBackOnAClosedGateAt(t, pool, admission, handBack)
			if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "first", tc.first, admission.engine, admission); err != nil {
				t.Fatalf("apply %s: %v", tc.name, err)
			}
			got := issue(t, pool, "LEGION-100")
			if !got.AwaitingPerson() || got.Answered() || got.Awaiting.GateVersion != 5 {
				t.Fatalf("root after %s = %#v, want it waiting unanswered on version 5", tc.name, got)
			}
			applyFact(t, pool, admission, "version-after", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
				Kind: intake.DispatchArtifactVersion, Version: 6, Mark: record.EventMark{Seq: 12, At: handedBackAt.Add(time.Minute)}})
			assertResumed(t, pool, "version 6")
		})
	}
}

func TestAnOlderReviewAppliedLateLeavesTheNewerWaitUnanswered(t *testing.T) {
	t.Parallel()
	for _, kind := range []intake.DispatchArtifactKind{intake.DispatchArtifactChangesRequested, intake.DispatchArtifactApproved} {
		t.Run(string(kind), func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			handBackOnAClosedGate(t, pool, admission)
			late := intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: kind, Version: 3, Reason: "name the rollback path"}
			if kind == intake.DispatchArtifactApproved {
				late.Actor = alice
			}
			applyFact(t, pool, admission, "late-v3-review", late)
			if got := issue(t, pool, "LEGION-100"); got.Phase != phase.AwaitingPerson || got.Answered() {
				t.Fatalf("root after a late v3 review over a wait on v4 = %#v, want it still waiting unanswered", got)
			}
		})
	}
}

func TestASeededChangesRequestAnswersAWaitAndClosesAGateARaceOpened(t *testing.T) {
	t.Parallel()
	seeded := intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested,
		Version: 4, Reason: "name the rollback path"}

	t.Run("a root waiting on the gate", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		awaitingRoot(t, pool, record.Awaiting{GateVersion: 4})
		applyFact(t, pool, admission, "seed-changes-v4", seeded)
		assertResumed(t, pool, "requested changes")
		if told := gateNotices(t, pool, "LEGION-100", "design-changes-requested"); len(told) != 0 {
			t.Fatalf("design-changes-requested notices = %#v, want none: the resume task tells it", told)
		}
	})

	t.Run("a gate a racing registration opened", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		approved := 4
		seedSlotted(t, pool, "LEGION-100", "A")
		seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: &approved})
		applyFact(t, pool, admission, "seed-changes-v4", seeded)
		var gate *record.DesignGate
		inTx(t, pool, func(tx pgx.Tx) {
			gates, err := record.NewStore().GatesOf(context.Background(), tx, "LEGION-100")
			if err != nil {
				t.Fatalf("read gate: %v", err)
			}
			gate = record.SpecGate(gates)
		})
		if gate == nil || gate.ApprovedVersion != nil || gate.LatestVersion != 4 {
			t.Fatalf("gate after the seed read a changes request = %#v, want closed at version 4", gate)
		}
		if told := gateNotices(t, pool, "LEGION-100", "design-changes-requested"); len(told) != 1 || told[0].Reason != "name the rollback path" {
			t.Fatalf("design-changes-requested notices = %#v, want one with the reason", told)
		}
	})
}

func TestAChangesRequestGivenBeforeTheWaitBeganAnswersNothingOnTheLivePath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		mark     record.EventMark
		answered bool
	}{
		{name: "a review whose event precedes the hand-back's", mark: record.EventMark{Seq: 9, At: handedBackAt.Add(-time.Minute)}},
		{name: "a review after the hand-back", mark: record.EventMark{Seq: 11, At: handedBackAt.Add(time.Minute)}, answered: true},
		{name: "a review whose transaction began before the hand-back's and committed after it",
			mark: record.EventMark{Seq: 11, At: handedBackAt.Add(-time.Millisecond)}, answered: true},
		{name: "a review with no sequence, given before the hand-back", mark: record.EventMark{At: handedBackAt.Add(-time.Minute)}},
		{name: "a review with no sequence, whatever its time", mark: record.EventMark{At: handedBackAt.Add(time.Minute)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			handBackOnAClosedGateAt(t, pool, admission, handBack)
			applyFact(t, pool, admission, "changes-v4", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
				Kind: intake.DispatchArtifactChangesRequested, Version: 4, Reason: "name the rollback path", Mark: tc.mark})
			if tc.answered {
				assertResumed(t, pool, "requested changes")
			} else if got := issue(t, pool, "LEGION-100"); got.Phase != phase.AwaitingPerson || got.Answered() {
				t.Fatalf("root after %s = %#v, want it still waiting unanswered", tc.name, got)
			}
		})
	}
}

func TestAChangesRequestARegistrationCarriesAnswersOnlyAWaitItFollows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		mark     record.EventMark
		answered bool
	}{
		{name: "a review whose event precedes the hand-back's", mark: record.EventMark{Seq: 9, At: handedBackAt.Add(-time.Minute)}},
		{name: "a review after the hand-back", mark: record.EventMark{Seq: 11, At: handedBackAt.Add(-time.Millisecond)}, answered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			handBackOnAClosedGateAt(t, pool, admission, handBack)
			if _, err := applyRankedFact(t, context.Background(), pool, "api", "register-v4", intake.GateRegistered{
				Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 4, DispatchVersion: 4,
				ChangesRequestedVersion: 4, ChangesReason: "name the rollback path", ChangesRequestedMark: tc.mark,
			}, admission.engine, admission); err != nil {
				t.Fatalf("register gate v4: %v", err)
			}
			if tc.answered {
				assertResumed(t, pool, "requested changes")
			} else if got := issue(t, pool, "LEGION-100"); got.Phase != phase.AwaitingPerson || got.Answered() {
				t.Fatalf("root after %s = %#v, want it still waiting unanswered", tc.name, got)
			}
		})
	}
}

func TestAChangesRequestBetweenARegistrationsReadAndItsApplyAnswersTheWait(t *testing.T) {
	t.Parallel()
	registered := intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 4, DispatchVersion: 4,
		RequestAsk: "ask-approval", Since: record.EventMark{Seq: 10}}
	review := intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested,
		Version: 4, Reason: "name the rollback path", Mark: record.EventMark{Seq: 11, At: fixedNow.Add(-time.Second)}}
	for _, source := range []string{"the live event", "the gate seed"} {
		t.Run(source, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			seedSlotted(t, pool, "LEGION-100", "A")
			seedWaiting(t, pool, "LEGION-NEXT", "B")
			seedArchitectSession(t, pool, "LEGION-100", architect.ID)
			if _, err := applyRankedFact(t, context.Background(), pool, "api", "register-v4", registered, admission.engine, admission); err != nil {
				t.Fatalf("register gate v4: %v", err)
			}
			waiting := issue(t, pool, "LEGION-100")
			if waiting.Phase != phase.AwaitingPerson || waiting.Awaiting.Since.Seq != registered.Since.Seq || waiting.Answered() {
				t.Fatalf("root after the registration = %#v, want it waiting unanswered from the read's sequence", waiting)
			}
			applyFact(t, pool, admission, source, review)
			assertResumed(t, pool, "requested changes")
		})
	}
}

func TestAnApprovalThatOpensTheGateAnswersAWaitWhateverItsTime(t *testing.T) {
	t.Parallel()
	approval := intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved,
		Version: 4, Mark: record.EventMark{Seq: 8, At: handedBackAt.Add(-time.Minute)}, Actor: alice}

	t.Run("an approval before the wait, applied by the seed and the catch-up", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		handBackOnAClosedGateAt(t, pool, admission, handBack)
		applyFact(t, pool, admission, "seed-approved-v4", approval)
		assertResumed(t, pool)
		applyFact(t, pool, admission, "catch-up-approved-v4", approval)
		assertResumed(t, pool)
		apply(t, pool, admission, "next-finished", intake.DispatchIssue{
			Key: "LEGION-755", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.closed", Status: "done",
			Title: "LEGION-755", Rank: "B", HandedOver: true,
		}, admission.engine)
		assertAdmittedInItsSlot(t, pool, "catch-up of the accepted approval")
		assertStandsAs(t, pool, "LEGION-100", record.LineFirstPhase, record.PartReturned, true)
		starts := 0
		for _, effect := range effects(t, pool) {
			if start, ok := effect.payload.(record.SuperviseRequest); ok && effect.issue == "LEGION-100" && start.Op == "start" && start.Role == claim.RoleArchitect {
				starts++
			}
		}
		if starts != 1 {
			t.Fatalf("architect starts = %d, want the root resumed once", starts)
		}
	})

	for _, tc := range []struct {
		name string
		gate record.DesignGate
		fact intake.DispatchArtifact
	}{
		{name: "an approval of an older version", gate: record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4},
			fact: intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 3, Mark: record.EventMark{Seq: 11}, Actor: alice}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			awaitingRoot(t, pool, record.Awaiting{GateVersion: 4, Since: handBack})
			seedRequestedGate(t, pool, tc.gate)
			applyFact(t, pool, admission, "approval", tc.fact)
			if got := issue(t, pool, "LEGION-100"); got.Phase != phase.AwaitingPerson || got.Answered() {
				t.Fatalf("root after %s = %#v, want it still waiting unanswered", tc.name, got)
			}
		})
	}
}

func TestAPersonsReplyOnTheRootWakesARootWaitingOnItsGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fact  intake.Fact
		wakes bool
	}{
		{name: "a person's reply on the approval request", fact: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: alice}, wakes: true},
		{name: "a person's answer to a question", fact: intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-question", Kind: "question", State: "answered", Actor: alice}, wakes: true},
		{name: "a session's progress note", fact: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: outsider}},
		{name: "the architect's own reply", fact: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "human", Actor: architect}},
		{name: "a person's hand-back", fact: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "human", Actor: alice}},
		{name: "a person's review", fact: intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-approval", Kind: "approval", Artifact: "artifact-root", State: "answered", Actor: alice, Mark: seqMark(9)}},
		{name: "a session's resolution of a question", fact: intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-question", Kind: "question", State: "resolved", Actor: architect}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			awaitingRoot(t, pool, record.Awaiting{GateVersion: 3})
			applyFact(t, pool, admission, "act", tc.fact)
			if tc.wakes {
				assertResumed(t, pool)
			} else if got := issue(t, pool, "LEGION-100"); !got.AwaitingPerson() || got.Answered() {
				t.Fatalf("root after %s = %#v, want it still waiting unanswered", tc.name, got)
			}
		})
	}
}

func TestAnArchitectsHandBackKeepsItsRowAndWaitsOnThePerson(t *testing.T) {
	t.Parallel()
	since := record.EventMark{Seq: 10}
	for _, tc := range []struct {
		name  string
		gate  *record.DesignGate
		reply intake.DispatchAskReply
		want  *record.Awaiting
	}{
		{name: "the approval request handed back on a closed gate", gate: &record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4},
			reply: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "human", Actor: architect, Mark: since},
			want:  &record.Awaiting{GateVersion: 4, Artifact: "artifact-root", Since: since}},
		{name: "a human-turn reply on a question with no gate, which starts no wait by itself",
			reply: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-question", WaitingOn: "human", Actor: architect, Mark: since}},
		{name: "a reply from outside the tree",
			reply: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-question", WaitingOn: "human", Actor: outsider, Mark: since}},
		{name: "a person's own hand-back",
			reply: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-question", WaitingOn: "human", Actor: alice, Mark: since}},
		{name: "the architect's progress note",
			reply: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-question", WaitingOn: "agent", Actor: architect, Mark: since}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			seedSlotted(t, pool, "LEGION-100", "A")
			seedWaiting(t, pool, "LEGION-NEXT", "B")
			seedArchitectSession(t, pool, "LEGION-100", architect.ID)
			mirrorAsk(t, pool, record.RootAsk{Issue: "LEGION-100", Ask: "ask-question", Kind: "question", Open: true, WaitingOn: "agent", WaitingOnSeq: 4, Seq: 4, ByTree: true, PersonSeq: 4})
			if tc.gate != nil {
				seedRequestedGate(t, pool, *tc.gate)
			}
			applyFact(t, pool, admission, "hand-back", tc.reply)

			root := issue(t, pool, "LEGION-100")
			if tc.want == nil {
				if root.Phase != phase.Admitted || root.Awaiting != nil {
					t.Fatalf("root after %s = %#v, want it still admitted", tc.name, root)
				}
				assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
				assertNoAwaitingEffects(t, pool, "LEGION-100")
				return
			}
			if root.Phase != phase.AwaitingPerson || root.Awaiting == nil || *root.Awaiting != *tc.want {
				t.Fatalf("root after %s = %#v, want awaiting_person on %#v", tc.name, root, *tc.want)
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
		})
	}
}

func TestAPersonsReviewOfTheSpecAnswersARootWaitingOnItsQuestion(t *testing.T) {
	t.Parallel()
	after := record.EventMark{Seq: 11, At: handedBackAt.Add(time.Minute)}
	for _, tc := range []struct {
		name     string
		fact     intake.Fact
		source   string
		answered bool
		task     []string
	}{
		{name: "an approval", answered: true, task: []string{"primary document version 4", "was approved"},
			fact: intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 4, Mark: after, Actor: alice}},
		{name: "a changes request", answered: true, task: []string{"requested changes", "version 4", "name the rollback path"},
			fact: intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested, Version: 4,
				Reason: "name the rollback path", Mark: after}},
		{name: "an approval a registration read", source: "api", answered: true, task: []string{"was approved"},
			fact: intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 4, DispatchVersion: 4, ApprovedVersion: 4,
				ApprovedMark: after, Since: record.EventMark{Seq: 12}}},
		{name: "a changes request a registration read", source: "api", answered: true, task: []string{"requested changes", "name the rollback path"},
			fact: intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 4, DispatchVersion: 4, ChangesRequestedVersion: 4,
				ChangesReason: "name the rollback path", ChangesRequestedMark: after, Since: record.EventMark{Seq: 12}}},
		{name: "a newer version",
			fact: intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactVersion, Version: 5, Mark: after}},
		{name: "a changes request given before the question",
			fact: intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested, Version: 4,
				Reason: "name the rollback path", Mark: record.EventMark{Seq: 9, At: handedBackAt.Add(-time.Minute)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			awaitingRoot(t, pool, record.Awaiting{Ask: "ask-question", Since: handBack})
			seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
			source := tc.source
			if source == "" {
				source = "dispatch"
			}
			if _, err := applyRankedFact(t, context.Background(), pool, source, "review", tc.fact, admission.engine, admission); err != nil {
				t.Fatalf("apply %s: %v", tc.name, err)
			}
			if tc.answered {
				assertResumed(t, pool)
			} else if got := issue(t, pool, "LEGION-100"); got.Answered() || got.Awaiting == nil {
				t.Fatalf("root waiting on its question after %s = %#v, want it still waiting unanswered", tc.name, got)
			}
			if !tc.answered {
				return
			}
			task := resumedTask(t, pool, admission)
			for _, want := range tc.task {
				if !strings.Contains(task, want) {
					t.Fatalf("resumed architect's task = %q, want it to name %q", task, want)
				}
			}
		})
	}
}

func TestTheResumeTaskNamesWhatAnsweredTheGateWait(t *testing.T) {
	t.Parallel()
	after := record.EventMark{Seq: 11, At: handedBackAt.Add(time.Minute)}
	for _, tc := range []struct {
		name string
		fact intake.Fact
		task []string
	}{
		{name: "a changes request", task: []string{"requested changes", "version 4", `"name the rollback path"`},
			fact: intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested, Version: 4,
				Reason: "name the rollback path", Mark: after}},
		{name: "a newer version", task: []string{"newer version", "version 5"},
			fact: intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactVersion, Version: 5, Mark: after}},
		{name: "a reply", task: []string{"replied", "thread", "version 4"},
			fact: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: alice, Mark: after}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			awaitingRoot(t, pool, record.Awaiting{GateVersion: 4, Since: handBack})
			applyFact(t, pool, admission, "answer", tc.fact)
			task := resumedTask(t, pool, admission)
			for _, want := range tc.task {
				if !strings.Contains(task, want) {
					t.Fatalf("resumed architect's task = %q, want it to name %q", task, want)
				}
			}
		})
	}
}

func TestAPersonsActRecordedBeforeTheWaitBeganAnswersNoWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		stale intake.Fact
		fresh intake.Fact
	}{
		{
			name:  "a reply",
			stale: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: alice, Mark: record.EventMark{Seq: 19}},
			fresh: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: alice, Mark: record.EventMark{Seq: 21}},
		},
		{
			name:  "an answered ask",
			stale: intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-question", Kind: "question", State: "answered", Actor: alice, Mark: record.EventMark{Seq: 19}},
			fresh: intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-question", Kind: "question", State: "answered", Actor: alice, Mark: record.EventMark{Seq: 21}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			awaitingRoot(t, pool, record.Awaiting{GateVersion: 4, Since: record.EventMark{Seq: 20}})

			applyFact(t, pool, admission, "act-before-the-wait", tc.stale)
			if got := issue(t, pool, "LEGION-100"); got.Answered() {
				t.Fatalf("root after an act Dispatch recorded before the wait began = %#v, want it still waiting", got)
			}
			applyFact(t, pool, admission, "act-after-the-wait", tc.fresh)
			assertResumed(t, pool)
		})
	}
}

func TestAPersonsActDeliveredBeforeTheEventThatStartsItsWaitStartsNoWait(t *testing.T) {
	t.Parallel()
	act := record.EventMark{Seq: 11, At: handedBackAt.Add(time.Minute)}
	early := record.EventMark{Seq: 9, At: handedBackAt.Add(-time.Minute)}
	opened := intake.DispatchAskOpened{Key: "LEGION-100", Ask: "ask-question", Kind: "question", AuthorSession: architect.ID, Mark: handBack}
	handedBack := intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "human", Actor: architect, Mark: handBack}
	changes := func(mark record.EventMark) intake.DispatchArtifact {
		return intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested,
			Version: 4, Reason: "name the rollback path", Mark: mark}
	}
	for _, tc := range []struct {
		name   string
		act    intake.Fact
		starts intake.Fact
		waits  bool
	}{
		{name: "a person's reply before the question it replies to",
			act: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-question", WaitingOn: "agent", Actor: alice, Mark: act}, starts: opened},
		{name: "a person's reply before the hand-back",
			act: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: alice, Mark: act}, starts: handedBack},
		{name: "a person's answer of another ask before the hand-back",
			act: intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-question", Kind: "question", State: "answered", Actor: alice, Mark: act}, starts: handedBack},
		{name: "a changes request before the hand-back", act: changes(act), starts: handedBack},
		{name: "a person's reply Dispatch recorded before the hand-back",
			act: intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "agent", Actor: alice, Mark: early}, starts: handedBack, waits: true},
		{name: "a changes request Dispatch recorded before the hand-back", act: changes(early), starts: handedBack, waits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			seedSlotted(t, pool, "LEGION-100", "A")
			seedWaiting(t, pool, "LEGION-NEXT", "B")
			seedArchitectSession(t, pool, "LEGION-100", architect.ID)
			seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})

			applyFact(t, pool, admission, "act-delivered-first", tc.act)
			applyFact(t, pool, admission, "wait-start-retried-later", tc.starts)
			got := issue(t, pool, "LEGION-100")
			if tc.waits {
				if !got.AwaitingPerson() || got.Answered() {
					t.Fatalf("root after an act before its wait's start = %#v, want it waiting unanswered", got)
				}
				return
			}
			if got.Phase != phase.Admitted || got.Awaiting != nil {
				t.Fatalf("root after %s = %#v, want it admitted with no wait", tc.name, got)
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
			assertNoAwaitingEffects(t, pool, "LEGION-100")
		})
	}
}

func TestARegistrationFencesNoQuestion(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	seedSlotted(t, pool, "LEGION-100", "A")
	seedWaiting(t, pool, "LEGION-NEXT", "B")
	seedArchitectSession(t, pool, "LEGION-100", architect.ID)
	read := record.EventMark{Seq: 20, At: handedBackAt}
	if _, err := applyRankedFact(t, context.Background(), pool, "api", "register-v4", intake.GateRegistered{
		Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 4, DispatchVersion: 4, RequestAsk: "ask-approval", RequestWaitsOnAgent: true, Since: read,
	}, admission.engine, admission); err != nil {
		t.Fatalf("register gate v4: %v", err)
	}
	if kept := issue(t, pool, "LEGION-100"); kept.Phase != phase.Admitted || kept.DeclaredSeq != 0 {
		t.Fatalf("root after a registration that kept the slot = %#v, want admitted with nothing declared", kept)
	}

	applyFact(t, pool, admission, "question-below-the-read", intake.DispatchAskOpened{
		Key: "LEGION-100", Ask: "ask-question", Kind: "question", AuthorSession: architect.ID, Mark: record.EventMark{Seq: 19}})
	got := issue(t, pool, "LEGION-100")
	if got.Phase != phase.Admitted || got.Awaiting != nil || got.DeclaredSeq != 0 {
		t.Fatalf("root after a question the approval read never saw = %#v, want it admitted: a question starts no wait by itself", got)
	}
	var row *record.RootAsk
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if row, err = record.NewStore().RootAsk(context.Background(), tx, "LEGION-100", "ask-question"); err != nil {
			t.Fatalf("read the question's row: %v", err)
		}
	})
	if row == nil || !row.WithHuman() || row.Seq != 19 {
		t.Fatalf("question row = %#v, want the question below the read recorded with the person", row)
	}
}

func TestAReviewTheGateAlreadyAppliedStillAnswersTheWaitItFollows(t *testing.T) {
	t.Parallel()
	changes := intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested,
		Version: 4, Reason: "name the rollback path", Mark: record.EventMark{Seq: 11, At: handedBackAt.Add(time.Minute)}}
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	seedSlotted(t, pool, "LEGION-100", "A")
	seedWaiting(t, pool, "LEGION-NEXT", "B")
	seedArchitectSession(t, pool, "LEGION-100", architect.ID)
	seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
	applyFact(t, pool, admission, "changes-v4", changes)
	applyFact(t, pool, admission, "hand-back", intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "human",
		Actor: architect, Mark: record.EventMark{Seq: 12, At: handedBackAt.Add(2 * time.Minute)}})
	if waiting := issue(t, pool, "LEGION-100"); !waiting.AwaitingPerson() || waiting.Answered() {
		t.Fatalf("root after the hand-back = %#v, want it waiting unanswered", waiting)
	}
	again := changes
	again.Mark = record.EventMark{Seq: 13, At: handedBackAt.Add(3 * time.Minute)}
	again.Reason = "name the rollback path"
	applyFact(t, pool, admission, "changes-v4-again", again)
	assertResumed(t, pool, "requested changes")
}

func TestARegistrationOfAnotherDocumentMovesTheWaitToIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	seedSlotted(t, pool, "LEGION-100", "A")
	seedWaiting(t, pool, "LEGION-NEXT", "B")
	seedArchitectSession(t, pool, "LEGION-100", architect.ID)
	seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
	applyFact(t, pool, admission, "hand-back", intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-approval", WaitingOn: "human", Actor: architect, Mark: handBack})
	if _, err := applyRankedFact(t, context.Background(), pool, "api", "register-other", intake.GateRegistered{
		Issue: "LEGION-100", ArtifactID: "artifact-second", Version: 1, DispatchVersion: 1, Since: record.EventMark{Seq: 11},
	}, admission.engine, admission); err != nil {
		t.Fatalf("register the second document: %v", err)
	}
	moved := issue(t, pool, "LEGION-100")
	if !moved.AwaitingPerson() || moved.Answered() || moved.Awaiting.Artifact != "artifact-second" || moved.Awaiting.GateVersion != 1 {
		t.Fatalf("root after a registration of another document = %#v, want it waiting on artifact-second version 1", moved)
	}
	applyFact(t, pool, admission, "approved-second", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-second",
		Kind: intake.DispatchArtifactApproved, Version: 1, Mark: record.EventMark{Seq: 12, At: handedBackAt.Add(time.Minute)}, Actor: alice})
	assertResumed(t, pool, "was approved")
}

func TestASeedVersionAnswersOnlyWhenDispatchShowsTheRequestWithTheAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		waitsOnAgent  bool
		wantAnswered  bool
		wantedVersion int
	}{
		{name: "the request waits on the agent", waitsOnAgent: true, wantAnswered: true, wantedVersion: 5},
		{name: "the request still waits on the person", wantedVersion: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			awaitingRoot(t, pool, record.Awaiting{GateVersion: 4, Artifact: "artifact-root", Since: handBack})
			applyFact(t, pool, admission, "seed-version", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
				Kind: intake.DispatchArtifactVersion, Version: 5, RequestWaitsOnAgent: tc.waitsOnAgent})
			if tc.wantAnswered {
				assertResumed(t, pool, "version 5")
			} else if got := issue(t, pool, "LEGION-100"); got.Answered() || got.Awaiting.GateVersion != tc.wantedVersion {
				t.Fatalf("root after the seed's version = %#v, want it still waiting on version %d", got, tc.wantedVersion)
			}
		})
	}
}

func TestAnAnsweredHandBackDoesNotStartTheNextGateWait(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
	applyFact(t, pool, admission, "p-open", intake.DispatchAskOpened{Key: "LEGION-100", Ask: "ask-p", Kind: "question", Mark: seqMark(5)})
	applyFact(t, pool, admission, "a-reply", intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-p", WaitingOn: "human", Actor: architect, Mark: seqMark(6)})
	applyFact(t, pool, admission, "p-reply", intake.DispatchAskReply{Key: "LEGION-100", Ask: "ask-p", WaitingOn: "agent", Actor: alice, Mark: seqMark(7)})
	assertAdmittedInItsSlot(t, pool, "a reply on an ask the root cannot wait on")
	applyFact(t, pool, admission, "hand-back", requestHandedBack(20))
	got := issue(t, pool, "LEGION-100")
	if !got.AwaitingPerson() || got.Answered() || got.Awaiting.GateVersion != 4 || got.Awaiting.Since.Seq != 20 {
		t.Fatalf("root = %#v, task %q, want it waiting on version 4 from 20, unanswered", got, lastArchitectTask(t, pool, "LEGION-100"))
	}
	if task := lastArchitectTask(t, pool, "LEGION-100"); task != "" {
		t.Fatalf("architect told %q, want no task in place", task)
	}
}

func TestAChangesRequestToldByNoticeIsNotToldAgainInPlace(t *testing.T) {
	t.Parallel()
	request := intake.DispatchAskClosed{Key: "LEGION-100", Ask: "ask-approval", Kind: "approval", State: "answered", Actor: alice, Mark: seqMark(12)}
	changes := intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root", Kind: intake.DispatchArtifactChangesRequested, Version: 4,
		Reason: "name the rollback path", Mark: seqMark(13)}
	for _, tc := range []struct {
		name    string
		guarded bool
		events  []intake.Fact
	}{
		{name: "in sequence, no guard", events: []intake.Fact{requestHandedBack(10), openedBy("ask-q", 11), request, changes}},
		{name: "in sequence, a member mid-phase", guarded: true, events: []intake.Fact{requestHandedBack(10), openedBy("ask-q", 11), request, changes}},
		{name: "reordered by a nak, no guard", events: []intake.Fact{changes, request, requestHandedBack(10), openedBy("ask-q", 11)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			runningRoot(t, pool)
			if tc.guarded {
				seedChild(t, pool, phase.Implementing)
			}
			seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
			for i, event := range tc.events {
				applyFact(t, pool, admission, fmt.Sprintf("event-%d", i), event)
			}
			if tc.guarded {
				backlogChild(t, pool, admission)
			}
			if issue(t, pool, "LEGION-100").Answered() {
				nextFinished(t, pool, admission)
			}
			told := len(gateNotices(t, pool, "LEGION-100", "design-changes-requested"))
			if strings.Contains(lastArchitectTask(t, pool, "LEGION-100"), "requested changes") {
				told++
			}
			if told != 1 {
				t.Fatalf("the changes request reached the architect %d times (notices %#v, task %q), want once",
					told, gateNotices(t, pool, "LEGION-100", "design-changes-requested"), lastArchitectTask(t, pool, "LEGION-100"))
			}
		})
	}
}

func TestTheClaimHoldersAnswerBeforeARegistrationIsNotToldInPlace(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	personHoldsTheClaim(t, pool)
	applyFact(t, pool, admission, "question", openedBy("ask-q", 7))
	assertAdmittedInItsSlot(t, pool, "a question to the claim's holder")
	applyFact(t, pool, admission, "answer", answeredBy("ask-q", 8))
	applyThroughMirror(t, pool, admission, "released", intake.DispatchClaim{Key: "LEGION-100", Seq: 10})
	if got := assertAdmittedInItsSlot(t, pool, "the answer and the release"); got.DeclaredSeq != 0 {
		t.Fatalf("declared_seq = %d, want the answered hand-back taken in", got.DeclaredSeq)
	}
	applyFact(t, pool, admission, "register", intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root", Version: 1, DispatchVersion: 1,
		Since: seqMark(20), RequestAsk: "ask-approval"})
	got := issue(t, pool, "LEGION-100")
	if !got.AwaitingPerson() || got.Answered() || got.Awaiting.GateVersion != 1 || got.Awaiting.Since.Seq != 20 {
		t.Fatalf("root after the registration = %#v, task %q, want it waiting on version 1 from 20", got, lastArchitectTask(t, pool, "LEGION-100"))
	}
	if task := lastArchitectTask(t, pool, "LEGION-100"); task != "" {
		t.Fatalf("architect told %q in place, want nothing", task)
	}
}

func TestARequestHandBackRecordsWhenTheGateWaitBegins(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	handBackOnAClosedGate(t, pool, admission)
	got := issue(t, pool, "LEGION-100")
	if !got.Awaiting.Since.At.Equal(handedBackAt) || got.Awaiting.Since.Seq != handBack.Seq {
		t.Fatalf("the gate wait begins at %+v, want the hand-back %d at %s", got.Awaiting.Since, handBack.Seq, handedBackAt)
	}
}

func TestAnApprovalOpeningTheGateARootWaitsOnIsToldOnceByItsResume(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	handBackOnAClosedGate(t, pool, admission)
	applyFact(t, pool, admission, "approved", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
		Kind: intake.DispatchArtifactApproved, Version: 4, Mark: record.EventMark{Seq: 11, At: handedBackAt.Add(time.Minute)}, Actor: alice})
	assertResumed(t, pool, "was approved")
	applyFact(t, pool, admission, "tick", intake.ControllerTick{})
	assertResumed(t, pool, "was approved")
	if opened := gateNotices(t, pool, "LEGION-100", "design-approved"); len(opened) != 0 {
		t.Fatalf("design-approved notices = %#v, want none for a root its resume tells", opened)
	}
	nextFinished(t, pool, admission)
	if task := lastArchitectTask(t, pool, "LEGION-100"); !strings.Contains(task, "was approved") {
		t.Fatalf("resume task = %q, want it to say the spec was approved", task)
	}
	starts := 0
	for _, op := range architectOps(t, pool, "LEGION-100") {
		if op == "start" {
			starts++
		}
	}
	if starts != 1 {
		t.Fatalf("architect starts = %d, want one resume", starts)
	}
}

func TestALateChangesRequestKeepsANewerRequestHandBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	runningRoot(t, pool)
	seedChild(t, pool, phase.Implementing)
	seedRequestedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 4})
	applyFact(t, pool, admission, "hand-back", requestHandedBack(20))
	applyFact(t, pool, admission, "changes", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
		Kind: intake.DispatchArtifactChangesRequested, Version: 4, Reason: "name the rollback path", Mark: seqMark(18)})
	if got := assertAdmittedInItsSlot(t, pool, "a guard holding the slot"); got.DeclaredSeq != 20 || got.HandoutSeq != 18 {
		t.Fatalf("declared_seq = %d, handout_seq = %d; want the hand-back at 20 kept and the handout at the review's 18", got.DeclaredSeq, got.HandoutSeq)
	}
	backlogChild(t, pool, admission)
	if got := issue(t, pool, "LEGION-100"); !got.AwaitingPerson() || got.Answered() || got.Awaiting.GateVersion != 4 || got.Awaiting.Since.Seq != 20 {
		t.Fatalf("root once the member left = %#v, want it waiting on version 4 from 20", got)
	}
}
