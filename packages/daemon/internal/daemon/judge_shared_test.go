package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// These tests compile at the base and at the head: they show what differs between the two daemons.

type judgeBoard struct{ dispatch.Client }

func (judgeBoard) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 4, nil, nil
}

func (judgeBoard) ArtifactChanges(_ context.Context, artifact string, from, to int) (dispatch.ArtifactChanges, error) {
	return dispatch.ArtifactChanges{ArtifactID: artifact, From: from, To: to,
		Sections: []dispatch.SectionChange{{Heading: "READ-FROM-DISPATCH", Change: "changed"}}}, nil
}

func judgeNoPanic(t *testing.T) {
	if p := recover(); p != nil {
		t.Errorf("the test panicked: %v", p)
	}
}

func judgeReplaceDesign(r *commandArchitect) {
	r.t.Helper()
	judgeApproveDesign(r, 6, "JUDGE-SIX")
}

func judgeApproveDesign(r *commandArchitect, version int, says string) {
	r.t.Helper()
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: r.root.Key, Step: record.DesignStepSpec, ArtifactID: "artifact-spec",
			LatestVersion: version, ApprovedVersion: &version, ApprovedMark: record.EventMark{Seq: int64(34 + version)}, EverOpened: true}); err != nil {
			return err
		}
		for from := 4; from < version; from++ {
			if err := r.records.PutDesignChanges(ctx, tx, record.DesignChanges{VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: from, To: version},
				State: record.DesignChangesRead, ReadAt: time.Now().UTC(),
				Sections: []record.SectionChange{{Heading: says, Change: "changed"}}}); err != nil {
				return err
			}
		}
		return nil
	})
}

func judgeRows(r *commandArchitect, kinds ...record.OutboxKind) (ids []int64) {
	r.t.Helper()
	for _, kind := range kinds {
		rows, err := r.pool.Query(r.ctx, "select id from outbox where kind = $1 order by id", string(kind))
		if err != nil {
			r.t.Fatal(err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			r.t.Fatal(err)
		}
		ids = append(ids, found...)
	}
	return ids
}

func judgeSaying(r *commandArchitect, word string) (count int, keys map[string]bool) {
	keys = map[string]bool{}
	for _, sent := range r.sent {
		if strings.Contains(sent.Text, word) {
			count++
			keys[sent.IdempotencyKey] = true
		}
	}
	return count, keys
}

// A tree start that carries news waits for its launching architect while the design is replaced. Each try of the
// start's words is followed by what the daemon then runs by itself. How many messages wait for one architect?
func TestJudgeSharedMessagesThatPileUpWhileAStartWaits(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	r := newCommandArchitect(t)
	r.runner.dispatch = judgeBoard{}
	r.takeTheImplementersTask()
	r.owe(1)
	r.changeTheDesign()
	first := r.architectStart(record.SuperviseRequest{Entry: 1, Task: "Start the tree. TREE-START"})
	r.run(first)
	judgeReplaceDesign(r)
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		return record.QueueDesignNews(ctx, r.records, tx, r.root.Key, time.Now().UTC())
	})
	var waiting []int
	for range 5 {
		r.run(first)
		for _, id := range judgeRows(r, record.OutboxKindDesignChanges) {
			r.run(id)
		}
		for _, id := range judgeRows(r, record.OutboxKindSupervise) {
			r.run(id)
		}
		waiting = append(waiting, len(judgeRows(r, record.OutboxKindAgentMessage)))
	}
	t.Logf("OBSERVED pile-up: messages that wait after each of 5 tries of the start's words: %v; the architect is %s", waiting, r.architect().Claim().State)
	r.answerAs("ses-implementer")
	for range 3 {
		for _, kind := range []record.OutboxKind{record.OutboxKindAgentMessage, record.OutboxKindDesignChanges, record.OutboxKindSupervise} {
			for _, id := range judgeRows(r, kind) {
				r.run(id)
			}
		}
	}
	starts, _ := judgeSaying(r, "TREE-START")
	news, _ := judgeSaying(r, "JUDGE-SIX")
	t.Logf("OBSERVED pile-up: the agent then has %d messages, %d with the start and %d with the news; %d still wait; told of version %d",
		len(r.sent), starts, news, len(judgeRows(r, record.OutboxKindAgentMessage)), r.toldVersion())
	if starts != 1 || news != 1 {
		t.Errorf("the agent has the start %d times and the newest news %d times, want each once", starts, news)
	}
}

// A tree start with news is sent, and the daemon ends before it records that. The next daemon first tells the
// owed news, then runs the start's message again.
func TestJudgeSharedAStartSentTwiceBecauseItsNewsWasToldMeanwhile(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	r := newCommandArchitect(t)
	r.runner.dispatch = judgeBoard{}
	r.takeTheImplementersTask()
	r.startTheImplementersProcess()
	r.owe(1)
	r.changeTheDesign()
	first := r.architectStart(record.SuperviseRequest{Entry: 1, Task: "Start the tree. TREE-START"})
	r.run(first)
	r.runner.failFinish = func(record.OutboxRow) error {
		r.runner.failFinish = nil
		return fmt.Errorf("the daemon ended after the send")
	}
	r.run(first)
	if len(r.sent) != 1 {
		t.Fatalf("before the daemon ended it sent %+v, want the start once", r.sent)
	}
	r.inTx(func(ctx context.Context, tx pgx.Tx) error {
		return record.QueueDesignNews(ctx, r.records, tx, r.root.Key, time.Now().UTC())
	})
	for range 2 {
		for _, id := range judgeRows(r, record.OutboxKindDesignChanges, record.OutboxKindSupervise) {
			r.run(id)
		}
	}
	for _, id := range judgeRows(r, record.OutboxKindAgentMessage) {
		if id != first {
			r.run(id)
		}
	}
	r.run(first)
	wantRowDone(t, r.pool, first)
	starts, keys := judgeSaying(r, "TREE-START")
	news, newsKeys := judgeSaying(r, "Retry limits")
	t.Logf("OBSERVED repeat: %d sends; the start under %d keys (%d sends), its news under %d keys (%d sends); told of version %d",
		len(r.sent), len(keys), starts, len(newsKeys), news, r.toldVersion())
}

// The daemon runs what it queued by itself: the news passes and the starts they write.
func judgeRunsItsNews(r *commandArchitect) (starts int) {
	r.t.Helper()
	for range 2 {
		for _, id := range judgeRows(r, record.OutboxKindDesignChanges) {
			r.run(id)
		}
		for _, id := range judgeRows(r, record.OutboxKindSupervise) {
			r.run(id)
			starts++
		}
	}
	return starts
}

func judgeBoots(r *commandArchitect) {
	r.t.Helper()
	next := &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, dispatchProject: heldTaskProject, gatedSteps: r.engine.GatedSteps(), log: quietLogger()}
	if err := next.queueOwedDesignNews(r.ctx); err != nil {
		r.t.Fatalf("the news pass of the next daemon's boot: %v", err)
	}
}

// Every message that waits is tried once in a round, and the design is replaced twice.
func TestJudgeSharedHowFastMessagesPileUp(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	r := newCommandArchitect(t)
	r.runner.dispatch = judgeBoard{}
	r.takeTheImplementersTask()
	r.owe(1)
	r.changeTheDesign()
	r.run(r.architectStart(record.SuperviseRequest{Entry: 1, Task: "Start the tree. TREE-START"}))
	var waiting []int
	for round := range 9 {
		switch round {
		case 3:
			judgeApproveDesign(r, 6, "JUDGE-SIX")
		case 6:
			judgeApproveDesign(r, 7, "JUDGE-SEVEN")
		}
		for _, id := range judgeRows(r, record.OutboxKindAgentMessage) {
			r.run(id)
			judgeRunsItsNews(r)
		}
		waiting = append(waiting, len(judgeRows(r, record.OutboxKindAgentMessage)))
	}
	t.Logf("OBSERVED pile-up in rounds: messages that wait after each round: %v; the design was replaced before the fourth and the seventh", waiting)
	r.answerAs("ses-implementer")
	for _, id := range judgeRows(r, record.OutboxKindAgentMessage) {
		r.run(id)
	}
	t.Logf("OBSERVED pile-up in rounds: the agent then has %d messages; %d still wait; told of version %d", len(r.sent),
		len(judgeRows(r, record.OutboxKindAgentMessage)), r.toldVersion())
}

// A person stops an architect whose start's news was not sent yet, and the daemon ends and starts again. Nothing
// new was approved, and nobody asked for the architect.
func TestJudgeSharedAPersonsStopOfAnArchitectOverABoot(t *testing.T) {
	t.Parallel()
	for _, byCommand := range []bool{true, false} {
		t.Run(fmt.Sprintf("by command %t", byCommand), func(t *testing.T) {
			t.Parallel()
			defer judgeNoPanic(t)
			r := newCommandArchitect(t)
			r.runner.dispatch = judgeBoard{}
			if byCommand {
				r.takeTheImplementersTask()
			}
			r.owe(1)
			r.changeTheDesign()
			first := r.architectStart(record.SuperviseRequest{Entry: 1, Task: "Start the tree. TREE-START"})
			r.run(first)
			before := r.architect().Claim()
			if err := r.architect().Handle(r.ctx, supervise.RequestStop{Claim: r.token, By: supervise.AskedByOperator, Asked: true}); err != nil {
				t.Fatalf("a person's stop: %v", err)
			}
			r.architect().Wait()
			stopped := r.architect().Claim()
			if stopped.State != supervise.StateQueued || !stopped.StopHolds() {
				t.Fatalf("after a person's stop the architect is %s with the stop held=%t, want it queued and stopped", stopped.State, stopped.StopHolds())
			}
			// The daemon's own number for a stop, so that no start written before it could lift it.
			stopRow, err := outboxStopRow(r.trees)(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for range 3 {
				r.run(first)
			}
			if tried := r.architect().Claim(); tried.State != supervise.StateQueued || !tried.StopHolds() {
				t.Fatalf("three tries of the waiting message started the stopped architect: it is %s", tried.State)
			}
			judgeBoots(r)
			passes := judgeRows(r, record.OutboxKindDesignChanges)
			for _, id := range passes {
				r.run(id)
			}
			starts := judgeRows(r, record.OutboxKindSupervise)
			for _, id := range starts {
				r.run(id)
			}
			after := r.architect().Claim()
			t.Logf("OBSERVED stop over a boot, by command %t: before the stop %s (task held=%t), after it %s (task held=%t, told of version %d); the stop took number %d; the boot queued %d pass and it the starts %v; the architect is then %s, its stop holds=%t",
				byCommand, before.State, supervise.HoldsTask(before.Pending), stopped.State, supervise.HoldsTask(stopped.Pending), r.toldVersion(), stopRow, len(passes), starts, after.State, after.StopHolds())
			if after.State != supervise.StateQueued || !after.StopHolds() {
				t.Errorf("the boot of the next daemon started the architect that a person had stopped: it is %s", after.State)
			}
		})
	}
}

// An older daemon meets a row with the new field beside one without it.
func TestJudgeSharedADaemonMeetsRowsOfBothForms(t *testing.T) {
	t.Parallel()
	defer judgeNoPanic(t)
	r := newRetroOutboxRig(t, []record.Issue{checkRoot()})
	told := &storedMessages{}
	r.sup.deps.TaskByCommand = func(c supervise.Claim) bool { return supervise.TaskByCommand(c, true, true) }
	r.runner.reportSender = told.send
	root := checkRoot()
	machine, token := r.claimOf(root, claim.RoleImplementer, supervise.StateQueued)
	run := r.openRetroAfterClose(root, token)
	if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatal(err)
	}
	readyUp(r.ctx, t, machine, token)
	plain := mustOutboxRow(t, root.Key, record.AgentMessage{Role: claim.RoleImplementer, Start: true, Text: "PLAIN-WORDS"}, time.Now())
	held := mustOutboxRow(t, root.Key, record.AgentMessage{Role: claim.RoleImplementer, Start: true, Text: "HELD-WORDS"}, time.Now())
	held.Payload = fmt.Appendf(nil, `{"role":"implementer","session":"","start":true,"text":"HELD-WORDS","holds":{"generation":%d,"retroRun":%d}}`, root.Generation, run)
	plainID, heldID := enqueueID(t, r.pool, r.records, plain), enqueueID(t, r.pool, r.records, held)
	before, _, _ := rowUnder(t, r.pool, heldID)
	runLeased(t, r.runner, heldID)
	runLeased(t, r.runner, plainID)
	after, why, kept := rowUnder(t, r.pool, heldID)
	_, _, plainKept := rowUnder(t, r.pool, plainID)
	var texts []string
	for _, sent := range told.sent {
		texts = append(texts, strings.SplitN(sent.Text, "\n", 2)[0])
	}
	t.Logf("OBSERVED both forms: sent %q; the row without the field is kept=%t; the row with it is kept=%t (%q), payload unchanged=%t, next try in %s",
		texts, plainKept, kept, why, string(before.Payload) == string(after.Payload), time.Until(after.NextAt).Round(time.Second))
	if plainKept {
		t.Errorf("the row without the new field is kept, want it sent")
	}
	if kept == strings.Contains(strings.Join(texts, " "), "HELD-WORDS") {
		t.Errorf("the row with the new field is kept=%t and the sent texts are %q, want it either kept or sent", kept, texts)
	}
}
