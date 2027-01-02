package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const takenBackSentence = "A person approved version 3 of the primary document"

var takenBackAt = time.Date(2026, 12, 30, 9, 0, 0, 123456000, time.UTC)

type takeBackRig struct {
	t       *testing.T
	pool    *pgxpool.Pool
	engine  *Engine
	records record.Store
	root    record.Issue
	pair    record.KeptApproval
	apply   func(id string, fact intake.Fact) intake.Result
}

func newTakeBackRig(t *testing.T) *takeBackRig {
	t.Helper()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	return &takeBackRig{t: t, pool: pool, engine: engine, records: record.NewStore(), root: seedAdmittedTree(t, pool, 2),
		pair:  record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-1", Approved: 3, Latest: 4},
		apply: applyFacts(t, pool, engine)}
}

func (r *takeBackRig) approvedGate(version int, at time.Time) record.DesignGate {
	return record.DesignGate{Issue: r.root.Key, Step: record.DesignStepSpec, ArtifactID: r.pair.Artifact, LatestVersion: version + 1,
		ApprovedVersion: new(version), ApprovedMark: record.EventMark{Seq: 7, At: at}}
}

func (r *takeBackRig) readmitOver(gate record.DesignGate, pair record.KeptApproval) {
	r.t.Helper()
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		ctx := r.t.Context()
		if err := r.records.PutGate(ctx, tx, gate); err != nil {
			return err
		}
		if err := r.records.KeepReadmittedApproval(ctx, tx, r.root.Key, pair); err != nil {
			return err
		}
		return r.engine.ClearTreeGeneration(ctx, tx, r.root.Tree, r.root.Generation-1, r.engine.now())
	})
}

func (r *takeBackRig) owed() (approved, latest int) {
	r.t.Helper()
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		approved, latest, err = r.records.ReadmittedApproval(r.t.Context(), tx, r.root.Key)
		return err
	})
	return approved, latest
}

func (r *takeBackRig) task() string {
	r.t.Helper()
	var task string
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		task, _, err = r.engine.ParkedDecisionTask(r.t.Context(), tx, r.root)
		return err
	})
	return task
}

func (r *takeBackRig) takeBack(id, ask, kind, artifact string, at time.Time, seq int64) {
	r.t.Helper()
	answerAt := at
	if result := r.apply(id, intake.DispatchAskOpened{Key: r.root.Key, Ask: ask, Kind: kind, Artifact: artifact,
		Mark: record.EventMark{Seq: seq, At: takenBackAt.Add(time.Hour)}, WithdrawnAnswerAt: &answerAt}); result.Refusal != nil {
		r.t.Fatalf("%s refused: %#v", id, result.Refusal)
	}
}

func TestATakeBackForgetsTheKeptApprovalItsAnswerGave(t *testing.T) {
	t.Parallel()
	r := newTakeBackRig(t)
	r.readmitOver(r.approvedGate(3, takenBackAt), r.pair)
	if task := r.task(); !strings.Contains(task, takenBackSentence) {
		t.Fatalf("the start composed before any take-back says %q, want %q: the rig keeps no approval to take back", task, takenBackSentence)
	}

	for _, control := range []struct {
		name, ask, kind, artifact string
		at                        time.Time
	}{
		{"another document's approval at the same moment", "ask-other", record.AskApproval, "artifact-other", takenBackAt},
		{"an answer on the same document at another moment", "ask-later", record.AskApproval, r.pair.Artifact, takenBackAt.Add(time.Microsecond)},
		{"a question's answer at the same moment", "ask-question", record.AskQuestion, "", takenBackAt},
	} {
		r.takeBack("take back "+control.name, control.ask, control.kind, control.artifact, control.at, 20)
		if approved, latest := r.owed(); approved != 3 || latest != 4 {
			t.Fatalf("after the take-back of %s the kept approval is %d/%d, want 3/4 still owed: that answer did not give it",
				control.name, approved, latest)
		}
		if task := r.task(); !strings.Contains(task, takenBackSentence) {
			t.Fatalf("after the take-back of %s the start says %q, want %q", control.name, task, takenBackSentence)
		}
	}

	r.takeBack("take back the approval", "ask-spec", record.AskApproval, r.pair.Artifact, takenBackAt.In(time.FixedZone("UTC+2", 2*60*60)), 30)
	if approved, latest := r.owed(); approved != 0 || latest != 0 {
		t.Errorf("after the person took back the answer that approved version 3, the kept approval is %d/%d, want none owed", approved, latest)
	}
	if task := r.task(); strings.Contains(task, takenBackSentence) {
		t.Errorf("after the person took back the answer that approved version 3, the start says %q, want no %q", task, takenBackSentence)
	}
}

func TestAnApprovalTakenBackIsNeitherOwedAgainNorKeptAgain(t *testing.T) {
	t.Parallel()
	r := newTakeBackRig(t)
	r.readmitOver(r.approvedGate(3, takenBackAt), r.pair)
	told := record.KeptDecisions{KeptApproval: r.pair}
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		_, err := r.records.ForgetKeptDecisions(t.Context(), tx, r.root.Key, told, 0)
		return err
	})
	if approved, _ := r.owed(); approved != 0 {
		t.Fatalf("after the catch-up told the approval it is still owed at %d, want the rig to have told it", approved)
	}
	r.takeBack("take back the approval", "ask-spec", record.AskApproval, r.pair.Artifact, takenBackAt, 30)

	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		return r.engine.ReturnUnreadKept(context.Background(), tx, r.root.Key, told, told, false, r.engine.now())
	})
	if approved, latest := r.owed(); approved != 0 || latest != 0 {
		t.Errorf("the unread catch-up owes the approval again as %d/%d, want none: the person took back the answer that gave it", approved, latest)
	}

	r.readmitOver(r.approvedGate(3, takenBackAt), r.pair)
	if approved, latest := r.owed(); approved != 0 || latest != 0 {
		t.Errorf("a later re-admission keeps the approval taken back as %d/%d, want none", approved, latest)
	}
	if task := r.task(); strings.Contains(task, takenBackSentence) {
		t.Errorf("the start after the re-admission says %q, want no %q", task, takenBackSentence)
	}

	later := takenBackAt.Add(24 * time.Hour)
	r.readmitOver(r.approvedGate(3, later), r.pair)
	if approved, latest := r.owed(); approved != 3 || latest != 4 {
		t.Errorf("a re-admission over the person's later approval of version 3 keeps %d/%d, want 3/4: nobody took that one back", approved, latest)
	}
}
