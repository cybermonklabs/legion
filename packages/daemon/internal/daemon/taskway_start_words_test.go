package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type storedMessages struct {
	sent   []notify.Message
	tries  []string
	refuse error
	loses  int
}

func (s *storedMessages) send(_ context.Context, msg notify.Message) error {
	s.tries = append(s.tries, msg.IdempotencyKey)
	if s.refuse != nil {
		return s.refuse
	}
	s.sent = append(s.sent, msg)
	if s.loses > 0 {
		s.loses--
		return errors.New("the answer of Envoy was lost")
	}
	return nil
}

type commandArchitect struct {
	*approvalRuns
	storedMessages
	registry *taskway.Registry
	ahead    time.Duration
	// settingEnds takes the role out of the setting: 0 leaves it there, and n takes it out after n-1 answers.
	settingEnds atomic.Int32
}

const aFactOfTheTree = "that is a fact of the same tree"

func newCommandArchitect(t *testing.T) *commandArchitect {
	t.Helper()
	r := &commandArchitect{registry: taskway.NewRegistry()}
	rig := newHeldTaskRig(t, func(rig *heldTaskRig) {
		var p plan
		cfg := config.Config{ACPRoles: []claim.Role{claim.RoleImplementer},
			WorkerBackends: map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendClaude}}
		if err := prepareAgentRuns(rig.ctx, cfg, &p, rig.trees, nil, quietLogger()); err != nil {
			t.Fatal(err)
		}
		p.agentRuns.serve(taskway.NewAgents(), r.registry, rig.sup.post, rig.trees, time.Now, quietLogger())
		rig.sup.deps.TaskByCommand = func(c supervise.Claim) bool {
			configured := p.agentProgramOf(c.Role) != ""
			switch left := r.settingEnds.Load(); left {
			case 0:
			case 1:
				configured = false
			default:
				r.settingEnds.Store(left - 1)
			}
			return supervise.TaskByCommand(c, configured, p.agentRuns.ordered(c.Token, c.Generation))
		}
		checks := &workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, dispatchProject: heldTaskProject,
			gatedSteps: rig.engine.GatedSteps()}
		rig.sup.deps.StepStands, rig.sup.deps.LookHolds = checks.stepStands, checks.lookHolds
		rig.sup.deps.RetroWakeHolds, rig.sup.deps.RetroAfterCloseHolds = checks.retroWakeHolds, checks.retroAfterCloseHolds
		rig.sup.deps.DesignNews = checks.designNews
		rig.sup.deps.StopRow = outboxStopRow(rig.trees)
		rig.sup.deps.WaitTaskCurrent = func(ctx context.Context, c supervise.Claim, id string) (bool, error) {
			return (&workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, dispatch: rig.runner.dispatch}).waitTaskCurrent(ctx, c, id)
		}
	})
	r.approvalRuns = &approvalRuns{heldTaskRig: rig, step: record.DesignStepSpec, notices: &noticesDuring{}}
	r.runner.notices = r.notices
	r.runner.reportSender = r.send
	r.runner.now = func() time.Time { return time.Now().Add(r.ahead) }
	return r
}

func (r *commandArchitect) takeTheImplementersTask() {
	r.t.Helper()
	m := r.architect()
	if err := m.EndIncompatibleTaskSession(r.ctx, m.Claim(), supervise.EndsWithIssue, claim.RoleImplementer, "the next task has another role"); err != nil {
		r.t.Fatalf("end the architect's session for its implementer task: %v", err)
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", m.Wait)
}

func (r *commandArchitect) startTheImplementersProcess() {
	r.t.Helper()
	m := r.architect()
	r.sup.deps.Conns.(*fake.Conns).Register(r.token, r.conn)
	if err := m.StartTaskProcess(r.ctx, "", false, supervise.EndsWithIssue, nil); err != nil {
		r.t.Fatalf("start the process of the implementer's task: %v", err)
	}
	r.answerAs("ses-implementer")
}

func (r *commandArchitect) recordTheRun() {
	if c := r.architect().Claim(); c.Locator != nil {
		r.registry.Ordered(r.token, taskway.Run{Generation: c.Generation, PodUID: "pod-1"})
	}
}

func (r *commandArchitect) answerAs(session string) {
	r.t.Helper()
	m := r.architect()
	r.sup.deps.Conns.(*fake.Conns).Register(r.token, r.conn)
	r.recordTheRun()
	answerLaunch(r.t, r.ctx, m, r.token, session)
	if !m.TakesTasksByCommand() {
		r.t.Fatalf("the architect with the implementer's program takes its tasks by typed words: %+v", m.Claim())
	}
}

func answerLaunch(t *testing.T, ctx context.Context, m *supervise.Machine, token claim.Token, session string) {
	t.Helper()
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	launch := m.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: launch},
		supervise.RequestRegister{Claim: token, Generation: launch, Session: session, SessionFile: "/tmp/" + session + ".jsonl"},
		supervise.RequestReady{Claim: token, Generation: launch, Session: session},
	} {
		if err := m.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
}

func (r *commandArchitect) inTx(write func(context.Context, pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, write); err != nil {
		r.t.Fatal(err)
	}
}

func (r *commandArchitect) keepTheApproval() {
	r.t.Helper()
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		return r.records.KeepReadmittedApproval(ctx, tx, heldTaskRoot, record.KeptApproval{Step: r.step, Artifact: "artifact-" + string(r.step),
			Approved: keptApprovedVersion, Latest: keptLatestVersion})
	})
}

func (r *commandArchitect) architectStart(payload record.SuperviseRequest) int64 {
	r.t.Helper()
	payload.Op, payload.Tree, payload.Role, payload.Generation = "start", r.root.Tree, claim.RoleArchitect, r.root.Generation
	return enqueueID(r.t, r.pool, r.records, mustOutboxRow(r.t, r.root.Key, payload, time.Now()))
}

func (r *commandArchitect) run(id int64) {
	r.t.Helper()
	r.ahead += 10 * time.Minute
	runLeased(r.t, r.runner, id)
	testwait.Returns(r.t, "the architect's machine's decisions in flight to end", r.architect().Wait)
	r.recordTheRun()
}

func (r *commandArchitect) saysTheApproval() (stored, notices int) {
	r.t.Helper()
	for _, msg := range r.sent {
		if strings.Contains(msg.Text, keptApprovalSaid) {
			stored++
		}
	}
	for _, sent := range r.notices.publishes() {
		text, err := json.Marshal(sent.payload)
		if err != nil {
			r.t.Fatal(err)
		}
		if strings.Contains(string(text), keptApprovalSaid) || strings.Contains(sent.message, keptApprovalSaid) {
			notices++
		}
	}
	return stored, notices
}

func (r *commandArchitect) owe(entry int64) {
	r.t.Helper()
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: r.root.Key, Role: claim.RoleArchitect, Claim: r.token, Entry: entry,
			EntryTask: "Start the tree.", EntryRaisedAt: time.Now().UTC()})
	})
}

func (r *commandArchitect) changeTheDesign() {
	r.t.Helper()
	pair := record.VersionPair{ArtifactID: "artifact-spec", From: 4, To: 5}
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: r.root.Key, Step: record.DesignStepSpec, ArtifactID: pair.ArtifactID,
			LatestVersion: 5, ApprovedVersion: new(5), ApprovedMark: record.EventMark{Seq: 30}, EverOpened: true}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into design_news_told (issue, audience, agent, versions, opening_owed, told_at)
			values ($1, $2, '', '{"spec": 4}', false, now())`, r.root.Key, string(record.AudienceArchitect)); err != nil {
			return err
		}
		return r.records.PutDesignChanges(ctx, tx, record.DesignChanges{VersionPair: pair, State: record.DesignChangesRead,
			ReadAt: time.Now().UTC(), Sections: []record.SectionChange{{Heading: "Retry limits", Change: "changed"}}})
	})
}

func (r *commandArchitect) toldVersion() (version int) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.ctx, "select (versions ->> 'spec')::int from design_news_told where issue = $1 and audience = $2",
		r.root.Key, string(record.AudienceArchitect)).Scan(&version); err != nil {
		r.t.Fatal(err)
	}
	return version
}

func enqueueID(t *testing.T, pool *store.Pool, records record.Store, row record.OutboxRow) int64 {
	t.Helper()
	var id int64
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		id, err = records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("enqueue the row: %v", err)
	}
	return id
}

func rowUnder(t *testing.T, pool *store.Pool, id int64) (record.OutboxRow, string, bool) {
	t.Helper()
	row := record.OutboxRow{ID: id}
	var kept *string
	err := pool.QueryRow(context.Background(), "select kind, issue, payload, created_at, next_at, last_error, first_publish from outbox where id = $1", id).
		Scan(&row.Kind, &row.Issue, &row.Payload, &row.CreatedAt, &row.NextAt, &kept, &row.FirstPublish)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, "", false
	}
	if err != nil {
		t.Fatalf("read outbox row %d: %v", id, err)
	}
	if kept == nil {
		return row, "", true
	}
	return row, *kept, true
}

func runLeased(t *testing.T, runner *outbox, id int64) {
	t.Helper()
	row, _, held := rowUnder(t, runner.pool, id)
	if !held {
		return
	}
	if err := runner.runRow(context.Background(), row); err != nil {
		t.Fatalf("run outbox row %d: %v", id, err)
	}
}

func oneMessage(t *testing.T, sent []notify.Message, session string, words ...string) notify.Message {
	t.Helper()
	if len(sent) != 1 {
		t.Fatalf("the agent has %d stored messages %+v, want one", len(sent), sent)
	}
	if sent[0].Target != session || !sent[0].LiveOnly || sent[0].IdempotencyKey == "" || sent[0].SourceSession == "" {
		t.Fatalf("the message is %+v, want it from the daemon, keyed, and for the live session %s", sent[0], session)
	}
	for _, word := range words {
		if !strings.Contains(sent[0].Text, word) {
			t.Fatalf("the message says %q, want it to say %q", sent[0].Text, word)
		}
	}
	return sent[0]
}

func wantRowDone(t *testing.T, pool *store.Pool, id int64) {
	t.Helper()
	if row, kept, held := rowUnder(t, pool, id); held {
		t.Fatalf("row %d is still queued as %s (%s), want it done", id, row.Kind, kept)
	}
}

func TestAKeptApprovalReachesAnArchitectOnAnImplementersClaimOnce(t *testing.T) {
	t.Parallel()
	for _, ready := range []bool{false, true} {
		t.Run(map[bool]string{false: "queued claim", true: "running claim"}[ready], func(t *testing.T) {
			t.Parallel()
			r := newCommandArchitect(t)
			r.takeTheImplementersTask()
			if ready {
				r.startTheImplementersProcess()
			}
			r.keepTheApproval()
			id := r.enqueueStart()
			r.run(id)
			if !ready {
				r.answerAs("ses-implementer")
			}
			for range 3 {
				r.run(id)
				for _, row := range catchUpRows(t, r.pool, heldTaskRoot) {
					r.run(row.ID)
				}
			}
			stored, notices := r.saysTheApproval()
			if _, kept := readKeptApproval(t, r.pool, heldTaskRoot); kept || stored+notices != 1 {
				t.Fatalf("the approval is still kept=%t, and %d messages and %d notices say it; want one of them", kept, stored, notices)
			}
			wantRowDone(t, r.pool, id)
		})
	}
}

type answeredWaitBoard struct {
	dispatch.Client
	snapshot dispatch.WorkflowSnapshot
}

func (b answeredWaitBoard) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return b.snapshot, nil
}

func answeredWait(issue string) dispatch.WorkflowSnapshot {
	const ask = "11111111-1111-4111-8111-111111111111"
	link := "dispatch://" + issue + "/ask/" + ask
	return dispatch.WorkflowSnapshot{Issue: issue, Project: heldTaskProject, Open: true, Status: "in_progress",
		People: &dispatch.WorkflowPeople{
			Asks: []dispatch.WorkflowAsk{{ID: ask, Link: link, State: "answered", Revision: 2}},
			Waits: []dispatch.WorkflowWait{{ID: "wait-1", AskID: ask, AskRevision: 2, Link: link, Current: true,
				Declared: &dispatch.WorkflowPeopleSource{EventID: 40, Sequence: 3, Actor: dispatch.Actor{Kind: "session", ID: "ses-architect"}},
				Answered: &dispatch.WorkflowPeopleSource{EventID: 44, Sequence: 5, Actor: dispatch.Actor{Kind: "user", ID: "alice"}}}},
		}}
}

const designChange = "a change of its approved design"

func TestWhatOnlyAStartRowSaysReachesAnArchitectByCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start func(*commandArchitect) record.SuperviseRequest
		says  []string
	}{
		{"a person's answer to a wait it declared", func(r *commandArchitect) record.SuperviseRequest {
			board := answeredWait(r.root.Key)
			r.runner.dispatch = answeredWaitBoard{snapshot: board}
			w := &workflowRuntime{pool: r.pool, records: r.records, dispatchProject: heldTaskProject}
			r.inTx(func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now()) on conflict do nothing`, r.root.Key)
				return err
			})
			if err := w.reconcilePersonWaits(r.ctx, board); err != nil {
				r.t.Fatal(err)
			}
			return record.SuperviseRequest{}
		}, []string{"Your wait wait-1 on dispatch://" + heldTaskRoot + "/ask/", "ended by answer", "acknowledge_wait"}},
		{"a person's answer to what the root waited for", func(r *commandArchitect) record.SuperviseRequest {
			at := time.Now().UTC()
			waiting := record.Awaiting{Ask: "ask-7", AnsweredAt: &at, AnsweredBy: record.AnsweredByAsk}
			return record.SuperviseRequest{Awaiting: &waiting}
		}, []string{"ask-7"}},
		{"the start of its tree", func(r *commandArchitect) record.SuperviseRequest {
			r.owe(1)
			var start workflow.ArchitectStart
			r.inTx(func(ctx context.Context, tx pgx.Tx) (err error) {
				start, err = workflow.ArchitectStartOf(ctx, tx, r.records, r.engine.RepositoryRenames(), r.engine.GatedSteps(), r.root)
				return err
			})
			return record.SuperviseRequest{Entry: 1, Task: workflow.ArchitectStartTask(start)}
		}, []string{heldTaskRoot, "design"}},
		{"the start of its tree beside a kept approval", func(r *commandArchitect) record.SuperviseRequest {
			r.owe(1)
			r.keepTheApproval()
			var kept record.KeptDecisions
			var decided string
			var start workflow.ArchitectStart
			r.inTx(func(ctx context.Context, tx pgx.Tx) (err error) {
				var named *record.KeptDecisions
				if decided, named, err = r.engine.ParkedDecisionTask(ctx, tx, r.root); err != nil {
					return err
				}
				kept = *named
				start, err = workflow.ArchitectStartOf(ctx, tx, r.records, r.engine.RepositoryRenames(), r.engine.GatedSteps(), r.root)
				return err
			})
			return record.SuperviseRequest{Entry: 1, Kept: &kept, Task: workflow.NarrowRootTask(start, 1, decided)}
		}, []string{heldTaskRoot, "design"}},
		{designChange, func(r *commandArchitect) record.SuperviseRequest {
			r.changeTheDesign()
			return record.SuperviseRequest{News: true}
		}, []string{"Retry limits"}},
	} {
		for _, ready := range []bool{false, true} {
			if tc.name == designChange && !ready {
				continue
			}
			t.Run(tc.name+map[bool]string{false: "/queued claim", true: "/running claim"}[ready], func(t *testing.T) {
				t.Parallel()
				r := newCommandArchitect(t)
				r.takeTheImplementersTask()
				if ready {
					r.startTheImplementersProcess()
				}
				payload := tc.start(r)
				var id int64
				if payload == (record.SuperviseRequest{}) {
					if err := r.pool.QueryRow(r.ctx, "select max(id) from outbox where kind = 'supervise'").Scan(&id); err != nil {
						t.Fatal(err)
					}
				} else {
					id = r.architectStart(payload)
				}
				r.run(id)
				if !ready {
					if len(r.sent) != 0 || r.architect().Claim().State == supervise.StateQueued {
						t.Fatalf("before its process answered, the claim is %s and was sent %+v; want it launched and nothing sent", r.architect().Claim().State, r.sent)
					}
					r.answerAs("ses-implementer")
				}
				r.run(id)
				told := oneMessage(t, r.sent, "ses-implementer", tc.says...)
				if stored, _ := r.saysTheApproval(); stored != 0 {
					t.Fatalf("the message also says the kept approval, which the catch-up says: %q", told.Text)
				}
				wantRowDone(t, r.pool, id)
				if pending := r.architect().Claim().Pending; pending != nil || len(r.conn.Prompts()) != 0 {
					t.Fatalf("the words are also typed: %+v, %d prompts", pending, len(r.conn.Prompts()))
				}
				if payload.Entry != 0 && r.architect().Claim().GivenEntryOf(claim.RoleArchitect) != payload.Entry {
					t.Fatalf("the claim was given entry %d, want %d, else the sweep says the start again", r.architect().Claim().GivenEntryOf(claim.RoleArchitect), payload.Entry)
				}
				if payload.News {
					again := r.architectStart(payload)
					r.run(again)
					r.run(again)
					oneMessage(t, r.sent, "ses-implementer")
					wantRowDone(t, r.pool, again)
				}
			})
		}
	}
}

func TestACommandArchitectReceivesTheWithdrawalOfTheGateApprovalItsStartSaid(t *testing.T) {
	t.Parallel()
	t.Run("confirmed delivery", func(t *testing.T) {
		commandArchitectGateApprovalWithdrawal(t, false)
	})
	t.Run("lost response and a new session", func(t *testing.T) {
		commandArchitectGateApprovalWithdrawal(t, true)
	})
	t.Run("refused before the withdrawal", func(t *testing.T) {
		r, id, given, restored := queuedGateApprovalWords(t)
		r.refuse = notify.ErrNoHolder
		r.run(id)
		if len(r.tries) != 1 || len(r.sent) != 0 {
			t.Fatalf("the first attempt made %d requests and sent %+v, want one refusal and no message", len(r.tries), r.sent)
		}
		r.refuse = nil
		takeBackCarriedApproval(t, r.pool, r.records, r.root.Key, r.engine, given, restored)
		r.run(id)
		r.run(id)
		told := oneMessage(t, r.sent, "ses-implementer", workflow.ArchitectGateOpenLabel)
		if strings.Contains(told.Text, "a person has approved") {
			t.Errorf("the refreshed words repeat the withdrawn approval: %q", told.Text)
		}
		wantRowDone(t, r.pool, id)
	})
}

func queuedGateApprovalWords(t *testing.T) (*commandArchitect, int64, record.EventMark, record.EventMark) {
	t.Helper()
	r := newCommandArchitect(t)
	r.takeTheImplementersTask()
	r.startTheImplementersProcess()
	r.owe(1)
	r.decide(r.root.Key)
	given, restored := carryApprovalToRestoredVersion(t, r.pool, r.records, r.root.Key, r.engine)
	var payload record.SuperviseRequest
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		credited := raisedTo(map[record.DesignStep]int{record.DesignStepSpec: 3})
		for _, to := range []struct {
			issue    string
			audience record.DesignAudience
		}{{r.root.Key, record.AudienceArchitect}, {r.child.Key, record.AudienceHolder}} {
			if err := r.records.RaiseTold(ctx, tx, to.issue, to.audience, "", credited, time.Now()); err != nil {
				return err
			}
			if err := r.records.SettleOpening(ctx, tx, to.issue, to.audience, "", false); err != nil {
				return err
			}
		}
		decided, kept, err := r.engine.ParkedDecisionTask(ctx, tx, r.root)
		if err != nil {
			return err
		}
		if kept == nil || kept.Approved != 0 || len(kept.Decisions) != 1 {
			return fmt.Errorf("the start keeps %+v, want one decision and no parked approval", kept)
		}
		start, err := workflow.ArchitectStartOf(ctx, tx, r.records, r.engine.RepositoryRenames(), r.engine.GatedSteps(), r.root)
		if err != nil {
			return err
		}
		payload = record.SuperviseRequest{Entry: 1, Kept: kept, Task: workflow.NarrowRootTask(start, 1, decided)}
		return nil
	})

	id := r.architectStart(payload)
	r.run(id)
	return r, id, given, restored
}

func commandArchitectGateApprovalWithdrawal(t *testing.T, lostResponse bool) {
	t.Helper()
	r, id, given, restored := queuedGateApprovalWords(t)
	if lostResponse {
		r.loses = 1
	}
	r.run(id)
	told := oneMessage(t, r.sent, "ses-implementer", workflow.ArchitectGateOpenLabel,
		"registered at version 3 and a person has approved that version")
	if lostResponse {
		m := r.architect()
		if err := m.EndIncompatibleTaskSession(r.ctx, m.Claim(), supervise.EndsWithIssue, claim.RoleImplementer, "the next task needs a new session"); err != nil {
			t.Fatal(err)
		}
		testwait.Returns(t, "the architect's ended session to settle", m.Wait)
		r.sup.deps.Conns.(*fake.Conns).Register(r.token, r.conn)
		if err := m.StartTaskProcess(r.ctx, "", false, supervise.EndsWithIssue, nil); err != nil {
			t.Fatal(err)
		}
		r.answerAs("ses-next")
	} else {
		wantRowDone(t, r.pool, id)
	}

	takeBackCarriedApproval(t, r.pool, r.records, r.root.Key, r.engine, given, restored)
	if lostResponse {
		var repeats []notify.Message
		r.runner.reportSender = func(ctx context.Context, message notify.Message) error {
			if message.IdempotencyKey == told.IdempotencyKey {
				repeats = append(repeats, message)
				return nil
			}
			return r.send(ctx, message)
		}
		r.run(id)
		if len(repeats) != 1 || repeats[0].Target != told.Target || repeats[0].Text != told.Text || !repeats[0].ConnectedOnly {
			t.Fatalf("retry sent %+v, want the original words under their key to %s, with no new copy if that session stopped", repeats, told.Target)
		}
		wantRowDone(t, r.pool, id)
	}
	if err := r.runner.RunOnce(r.ctx); err != nil {
		t.Fatalf("run the rows the take-back queued: %v", err)
	}
	var corrections []notify.Message
	for _, sent := range r.sent[1:] {
		if strings.Contains(sent.Text, "no longer stands") {
			corrections = append(corrections, sent)
		}
	}
	if len(corrections) != 1 || corrections[0].Target != told.Target || !strings.Contains(corrections[0].Text, "approved version 3") {
		t.Fatalf("after the withdrawal, the daemon sent corrections %+v, want one about version 3 to %s", corrections, told.Target)
	}
}

func TestAnOpeningOfTheGateAfterItsNewsWasReadStaysOwed(t *testing.T) {
	t.Parallel()
	r := newCommandArchitect(t)
	r.takeTheImplementersTask()
	r.startTheImplementersProcess()
	r.changeTheDesign()
	moves := func(ways ...bool) {
		r.inTx(func(ctx context.Context, tx pgx.Tx) (err error) {
			for _, opens := range ways {
				err = errors.Join(err, r.records.SettleOpening(ctx, tx, r.root.Key, record.AudienceArchitect, "", opens))
			}
			return err
		})
	}
	owed := func() (owed bool) {
		if err := r.pool.QueryRow(r.ctx, "select opening_owed from design_news_told where issue = $1 and audience = $2",
			r.root.Key, string(record.AudienceArchitect)).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		return owed
	}
	moves(true)
	first := r.architectStart(record.SuperviseRequest{News: true})
	r.run(first)
	r.runner.failFinish = func(record.OutboxRow) error {
		r.runner.failFinish = nil
		moves(false, true)
		return nil
	}
	r.run(first)
	if len(r.sent) != 1 || !owed() {
		t.Fatalf("the gate opened again after the words of the start read its news, and %d messages leave the architect owed that opening=%t, want one and owed",
			len(r.sent), owed())
	}
	second := r.architectStart(record.SuperviseRequest{News: true})
	r.run(second)
	r.run(second)
	if owed() {
		t.Fatal("the next start said the opening, and it is still owed")
	}
}

func TestTheTextOfAStartAndTheEndOfItsRowWaitForAPassBeforeTheirFirstRow(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		start   func(*commandArchitect) record.SuperviseRequest
		message bool
		passes  []string
	}{
		"a message that tells of the design": {func(*commandArchitect) record.SuperviseRequest {
			return record.SuperviseRequest{News: true}
		}, true, []string{"under the tree lock", aFactOfTheTree}},
		"a start that names a kept approval": {func(r *commandArchitect) record.SuperviseRequest {
			r.owe(1)
			r.keepTheApproval()
			return record.SuperviseRequest{Entry: 1, Task: "Start the tree.", Kept: &record.KeptDecisions{KeptApproval: record.KeptApproval{Step: r.step,
				Artifact: "artifact-" + string(r.step), Approved: keptApprovedVersion, Latest: keptLatestVersion}}}
		}, false, slices.Collect(maps.Keys(longPasses))},
	} {
		for _, held := range tc.passes {
			t.Run(name+", during a pass "+held, func(t *testing.T) {
				t.Parallel()
				r := newCommandArchitect(t)
				r.takeTheImplementersTask()
				r.startTheImplementersProcess()
				r.changeTheDesign()
				id := r.architectStart(tc.start(r))
				if tc.message {
					r.run(id)
				}
				row := claimedRow(t, r.runner, id)
				var ended error
				writes := func() error { ended = r.runner.execute(r.ctx, row); return ended }
				if !tc.message {
					var finished *finishedWith
					if err := writes(); !errors.As(err, &finished) || !record.NamesKept(row) {
						t.Fatalf("UNKNOWN: the row %s ended with %v and names kept decisions: %t", row.Kind, err, record.NamesKept(row))
					}
					testwait.Returns(t, "the architect's machine's decisions in flight to end", r.architect().Wait)
					writes = func() error { r.runner.settle(r.ctx, row, ended); return nil }
				}
				pass := longPasses[held]
				if held == aFactOfTheTree {
					pass = func(ctx context.Context, pool store.TxPool, write func(context.Context, pgx.Tx) error) error {
						return store.TransactScoped(ctx, pool, held, treelock.ForTrees(r.root.Tree), write)
					}
				}
				if err := duringAPass(t, r.pool, pass, writes); err != nil {
					t.Fatalf("write the text or the end of the row: %v", err)
				}
				if told := r.toldVersion(); (told == 5) != tc.message {
					t.Fatalf("the row was written, and the architect counts as told of version %d", told)
				}
			})
		}
	}
}

func TestAStartEndsOnlyWhenItsWordsAreStored(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, refused string
		runs          int
		kind          record.OutboxKind
	}{
		{"the message", "before insert on outbox for each row when (new.kind = 'agent_message')", 1, record.OutboxKindSupervise},
		{"that the design change is told of", "before insert or update on design_news_told for each row", 2, record.OutboxKindAgentMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCommandArchitect(t)
			r.takeTheImplementersTask()
			r.startTheImplementersProcess()
			r.changeTheDesign()
			id := r.architectStart(record.SuperviseRequest{News: true})
			exec := func(statement string) {
				t.Helper()
				if _, err := r.pool.Exec(r.ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			exec("create function refuse_words() returns trigger language plpgsql as $$ begin raise exception 'the disk is full'; end $$")
			exec("create trigger refuse_words " + tc.refused + " execute function refuse_words()")
			for range tc.runs {
				r.run(id)
			}
			row, _, held := rowUnder(t, r.pool, id)
			if !held || row.Kind != tc.kind {
				t.Fatalf("the store refused %s, and the row is held=%t as %s, want it kept as %s", tc.name, held, row.Kind, tc.kind)
			}
			if told := r.toldVersion(); told != 4 {
				t.Fatalf("the store refused %s, and the architect counts as told of version %d, want 4", tc.name, told)
			}
			exec("drop function refuse_words cascade")
			r.run(id)
			r.run(id)
			wantRowDone(t, r.pool, id)
			oneMessage(t, r.sent, "ses-implementer", "Retry limits")
			if told := r.toldVersion(); told != 5 {
				t.Fatalf("the message was sent, and the architect counts as told of version %d, want 5", told)
			}
		})
	}
}

func TestWhatOnlyAStartRowSaysReachesAWorkerByCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		root  func() record.Issue
		role  claim.Role
		start func(*retroOutboxRig, record.Issue, claim.Token) record.SuperviseRequest
		says  string
	}{
		{"the retro of a closed issue", checkRoot, claim.RoleImplementer, func(r *retroOutboxRig, root record.Issue, token claim.Token) record.SuperviseRequest {
			return record.SuperviseRequest{RetroRun: r.openRetroAfterClose(root, token), Task: retroTaskLine(root)}
		}, "Phase: retro."},
		{"the wake of a closed tree's architect", checkRoot, claim.RoleArchitect, func(r *retroOutboxRig, root record.Issue, _ claim.Token) record.SuperviseRequest {
			r.openRetroAfterClose(root, mustClaimToken(r.t, root.Key, claim.RoleImplementer))
			return record.SuperviseRequest{WakeKind: pods.WakeRoleMessage, RetroWake: true, Task: retroWakeTask}
		}, retroWakeTask},
		{"the time of a wait it declared", func() record.Issue {
			root := checkRoot()
			root.Phase, root.Status, root.LingerUntil = phase.Implementing, "in_progress", nil
			return root
		}, claim.RoleImplementer, func(r *retroOutboxRig, root record.Issue, token claim.Token) record.SuperviseRequest {
			at := time.Now().UTC().Add(-time.Hour)
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				run, found, err := r.records.RunOfClaim(ctx, tx, root.Key, root.Generation, token)
				if err != nil || !found {
					return fmt.Errorf("the implementer's run: found=%t, %w", found, err)
				}
				if err := r.records.PutRunWait(ctx, tx, run.Ref, token, record.RunWait{ID: "wait-9", WaitingOn: "the remote check",
					Session: retroAgentSession, DeclaredAt: at, WakeAt: at.Add(time.Minute), TakenEntry: run.Entry.Entry}); err != nil {
					return err
				}
				_, err = r.records.EndRunWait(ctx, tx, run.Ref, "wait-9", record.WaitTimeCame, "wait-due:wait-9", at.Add(time.Minute))
				return err
			}); err != nil {
				r.t.Fatal(err)
			}
			return record.SuperviseRequest{WaitID: "wait-9", Task: "The time of your wait wait-9 came.\nYou waited on this: the remote check"}
		}, "You waited on this: the remote check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := tc.root()
			r := newRetroOutboxRig(t, []record.Issue{root})
			wireTheChecks(r)
			told := &storedMessages{}
			r.sup.deps.TaskByCommand = func(c supervise.Claim) bool { return supervise.TaskByCommand(c, true, true) }
			r.runner.reportSender = told.send
			machine, token := r.claimOf(root, tc.role, supervise.StateQueued)
			payload := tc.start(r, root, token)
			payload.Op, payload.Tree, payload.Role, payload.Generation = "start", root.Tree, tc.role, root.GenerationOf("start", tc.role)
			id := enqueueID(t, r.pool, r.records, mustOutboxRow(t, root.Key, payload, time.Now()))
			runLeased(t, r.runner, id)
			if state := machine.Claim().State; state == supervise.StateQueued || len(told.sent) != 0 {
				t.Fatalf("the claim is %s and was sent %+v; want it launched and nothing sent before it answers", state, told.sent)
			}
			readyUp(r.ctx, t, machine, token)
			r.runner.now = func() time.Time { return time.Now().Add(10 * time.Minute) }
			runLeased(t, r.runner, id)
			oneMessage(t, told.sent, retroAgentSession, tc.says)
			wantRowDone(t, r.pool, id)
			if pending := machine.Claim().Pending; pending != nil || len(r.promptsOf(token)) != 0 {
				t.Fatalf("the words are also typed: %+v, %d prompts", pending, len(r.promptsOf(token)))
			}
		})
	}
}

func TestAWorkersStepSaysNothingBesideItsTask(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		t.Run(map[bool]string{false: "no launch of a task", true: "a launch of a task"}[held], func(t *testing.T) {
			t.Parallel()
			root := checkRoot()
			root.Phase, root.Status, root.LingerUntil = phase.Implementing, "in_progress", nil
			r := newRetroOutboxRig(t, []record.Issue{root})
			wireTheChecks(r)
			told := &storedMessages{}
			r.sup.deps.TaskByCommand = func(c supervise.Claim) bool { return supervise.TaskByCommand(c, true, true) }
			r.runner.reportSender = told.send
			machine, token := r.claimOf(root, claim.RoleImplementer, supervise.StateQueued)
			var entry int64
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				run, _, err := r.records.RunOfClaim(ctx, tx, root.Key, root.Generation, token)
				entry = run.Entry.Entry
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if held {
				holdWorkerLaunches(t, r.ctx, r.pool, nil)
			}
			id := enqueueID(t, r.pool, r.records, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree,
				Role: claim.RoleImplementer, Generation: root.Generation, Phase: phase.Implementing, Entry: max(entry, 1), Task: "Implement " + root.Key + "."}, time.Now()))
			runLeased(t, r.runner, id)
			readyUp(r.ctx, t, machine, token)
			r.runner.now = func() time.Time { return time.Now().Add(10 * time.Minute) }
			runLeased(t, r.runner, id)
			wantRowDone(t, r.pool, id)
			if held {
				if len(told.sent) != 0 {
					t.Fatalf("the agent reads its step from its task, and was sent %+v beside it", told.sent)
				}
				return
			}
			oneMessage(t, told.sent, retroAgentSession, "Implement "+root.Key)
		})
	}
}

const waitWords = "Your wait wait-1"

func (r *commandArchitect) personAnswered() int64 {
	r.t.Helper()
	r.runner.dispatch = answeredWaitBoard{snapshot: answeredWait(r.root.Key)}
	waits := personWaits(answeredWait(r.root.Key), time.Now())
	if len(waits) != 1 {
		r.t.Fatalf("the board shows %d ended waits, want one", len(waits))
	}
	return r.architectStart(record.SuperviseRequest{WaitID: waits[0].deliveryID(), Task: waitWords + " ended by answer."})
}

func TestTheWordsOfAStartOutliveADaemonThatDies(t *testing.T) {
	t.Parallel()
	r := newCommandArchitect(t)
	r.takeTheImplementersTask()
	id := r.personAnswered()

	r.runner.failFinish = func(record.OutboxRow) error { return errors.New("the daemon died before it saved the row") }
	r.run(id)
	launched := r.architect().Claim()
	if row, _, held := rowUnder(t, r.pool, id); !held || row.Kind != record.OutboxKindSupervise || len(r.sent) != 0 {
		t.Fatalf("after the daemon died the row is held=%t kind=%s with %d messages, want the start row and none", held, row.Kind, len(r.sent))
	}
	r.runner.failFinish = nil
	r.run(id)
	row, _, held := rowUnder(t, r.pool, id)
	if !held || row.Kind != record.OutboxKindAgentMessage {
		t.Fatalf("after its second run the row is held=%t kind=%s, want the words queued under it", held, row.Kind)
	}
	if again := r.architect().Claim(); again.Generation != launched.Generation {
		t.Fatalf("the row launched generation %d after %d, want one launch", again.Generation, launched.Generation)
	}
	r.answerAs("ses-implementer")

	r.refuse = errors.New("envoy does not answer")
	r.run(id)
	if _, _, held := rowUnder(t, r.pool, id); !held || len(r.tries) != 1 {
		t.Fatalf("after a send that failed the row is held=%t with %d tries, want it kept after one", held, len(r.tries))
	}
	r.refuse = nil
	r.runner.failFinish = func(record.OutboxRow) error { return errors.New("the daemon died after the send") }
	r.run(id)
	r.runner.failFinish = nil
	r.run(id)
	wantRowDone(t, r.pool, id)
	if len(r.tries) != 3 || r.tries[0] != r.tries[1] || r.tries[1] != r.tries[2] {
		t.Fatalf("the sends carry the keys %v, want three times one key, of which the message store keeps one", r.tries)
	}
	oneMessage(t, r.sent[:1], "ses-implementer", waitWords)
}

func TestTheWordsOfAStartGoToTheSessionThatRuns(t *testing.T) {
	t.Parallel()
	r := newCommandArchitect(t)
	r.takeTheImplementersTask()
	r.startTheImplementersProcess()
	id := r.personAnswered()
	r.refuse = errors.New("envoy does not answer")
	r.run(id)
	r.run(id)
	r.refuse = nil

	m := r.architect()
	if err := m.EndIncompatibleTaskSession(r.ctx, m.Claim(), supervise.EndsWithIssue, claim.RoleImplementer, "the next task needs a new session"); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	launch := m.Claim().Generation
	r.run(id)
	if len(r.sent) != 0 || m.Claim().Generation != launch {
		t.Fatalf("while no process runs, the words were sent as %+v and the claim is at launch %d after %d; want them to wait and launch nothing", r.sent, m.Claim().Generation, launch)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(r.token, r.conn)
	if err := m.StartTaskProcess(r.ctx, "", false, supervise.EndsWithIssue, nil); err != nil {
		t.Fatal(err)
	}
	r.answerAs("ses-second")
	r.run(id)
	oneMessage(t, r.sent, "ses-second", waitWords)
	wantRowDone(t, r.pool, id)
}

func TestTheWordsOfAStartEndWithTheirClaim(t *testing.T) {
	t.Parallel()
	r := newCommandArchitect(t)
	id := enqueueID(t, r.pool, r.records, mustOutboxRow(t, r.child.Key, record.AgentMessage{Role: claim.RoleImplementer, Start: true, Text: "Words for nobody."}, time.Now()))
	r.run(id)
	wantRowDone(t, r.pool, id)
	if len(r.tries) != 0 {
		t.Fatalf("words for a claim that does not exist were sent: %v", r.tries)
	}
}
