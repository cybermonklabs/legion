package record

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// gateChangesOf is the designGate changes of key that the state rows of project that q sees name,
// one entry for each row that names any, in sequence order, each read back through the outbox's own
// decoder (DecodeOutboxPayload) and written as `step old→new`. A row that names a designGate change
// beside a change of another field is an error: a gate write moves no other field.
func gateChangesOf(t *testing.T, q stateQuerier, project, key string) []string {
	t.Helper()
	var rows []string
	for _, row := range stateRowsOf(t, q, project) {
		payload, unreadable := DecodeOutboxPayload(row)
		if unreadable != nil {
			t.Fatalf("decode state row %d: %v", row.ID, unreadable)
		}
		change, ok := payload.(StateChange)
		if !ok || change.Issue != key {
			continue
		}
		var gates, others []string
		for _, moved := range change.Changes {
			if moved.Field != StateFieldDesignGate {
				others = append(others, string(moved.Field))
				continue
			}
			gates = append(gates, fmt.Sprintf("%s %s→%s", moved.Step, moved.Old, moved.New))
		}
		if len(gates) == 0 {
			continue
		}
		if len(others) > 0 {
			t.Fatalf("state row %d of %s names designGate changes %q beside %q, want a gate write's row to name designGate alone",
				row.ID, key, gates, others)
		}
		rows = append(rows, fmt.Sprint(gates))
	}
	return rows
}

// Each write of a design gate that moves one step's answer (GateOpen) queues one state change in its
// own transaction, naming that step's designGate from the answer before the write to the one after
// it: null to closed at the step's registration, closed to open at a person's approval of its latest
// version, open to closed at a newer version. A write that leaves the answer as it was queues none:
// a changes request told on a closed step, and an approval written again. A second step's
// registration is a change of its own step. In hash mode the answer is the verdict's, not the
// standing told: a newer version that owes its digest closes the step though the told standing
// stays open. The clear of the tree's generation deletes both rows and the `decisions` row an
// earlier release left on a child of the tree, answers both issues as emptied, as the events-off
// clear does, and queues one change naming each step of the root from its answer to null, in step
// order, and none for the child, whose row no reader of this release is handed. Each queued row
// calls the publication's queued once (PublishState). A store whose state events are off, as every
// test seed's is, queues none, and a write that rolls back leaves none.
func TestAGateWriteQueuesTheDesignGateChangeOfEachStepWhoseAnswerItMoves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	issue := issueFixture("LEGION-301")
	at := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	child := issueFixture("LEGION-303")
	child.Tree, child.Parent = issue.Key, &issue.Key
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, issue.Phase)
		seedAt(t, tx, child, child.Phase)
		if _, err := tx.Exec(ctx, `insert into design_gates (issue, step, artifact_id, latest_version, approved_version)
			values ($1, 'decisions', 'artifact-303-decisions', 2, 2)`, child.Key); err != nil {
			t.Fatalf("store the decisions row of %s as an earlier release wrote it: %v", child.Key, err)
		}
	})
	records := NewStore()
	queued := 0
	var emptied []string
	records.PublishState(stateRun, func(context.Context) { queued++ })
	spec := DesignGate{Issue: issue.Key, Step: DesignStepSpec, ArtifactID: "artifact-301-spec", LatestVersion: 1}
	criteria := DesignGate{Issue: issue.Key, Step: DesignStepCriteria, ArtifactID: "artifact-301-criteria", LatestVersion: 1,
		ApprovedVersion: new(1), ApprovedMark: EventMark{Seq: 4, At: at}}
	told := spec
	told.ToldChangesVersion, told.ToldChangesReason, told.ToldChangesMark = new(1), "name the rollback path", EventMark{Seq: 5, At: at}
	approved := spec
	approved.ApprovedVersion, approved.ApprovedMark = new(1), EventMark{Seq: 6, At: at}
	newer := approved
	newer.LatestVersion = 2
	verdict := newer
	verdict.Verdict, verdict.ToldOpen = &GateVerdict{Version: 2, Current: true, Digest: "digest-2", Mark: EventMark{Seq: 7, At: at}}, new(true)
	owed := verdict
	owed.LatestVersion = 3
	put := func(gate DesignGate) func(tx pgx.Tx) error {
		return func(tx pgx.Tx) error { return records.PutGate(ctx, tx, gate) }
	}
	for _, step := range []struct {
		name  string
		write func(tx pgx.Tx) error
		want  []string
	}{
		{"the spec step is registered", put(spec), []string{`[spec null→"closed"]`}},
		{"a changes request is told on the closed step", put(told), nil},
		{"a person approves the latest version", put(approved), []string{`[spec "closed"→"open"]`}},
		{"the approval is written again", put(approved), nil},
		{"a newer version is registered", put(newer), []string{`[spec "open"→"closed"]`}},
		{"the criteria step is registered on an approval of its version", put(criteria), []string{`[criteria null→"open"]`}},
		{"Dispatch's verdict says the approval stands for the newer version", put(verdict), []string{`[spec "closed"→"open"]`}},
		{"a version owes its digest while the told standing stays open", put(owed), []string{`[spec "open"→"closed"]`}},
		{"the tree's generation is cleared", func(tx pgx.Tx) error {
			var err error
			emptied, err = records.ClearTreeGeneration(ctx, tx, issue.Tree, issue.Generation, forgetNothing)
			return err
		}, []string{`[criteria "open"→null spec "closed"→null]`}},
	} {
		before, calls := gateChangesOf(t, st.Pool(), issue.Project, issue.Key), queued
		inTx(t, st, func(tx pgx.Tx) { must(t, step.write(tx)) })
		after := gateChangesOf(t, st.Pool(), issue.Project, issue.Key)
		if got := after[len(before):]; fmt.Sprint(got) != fmt.Sprint(step.want) {
			t.Errorf("%s queued the designGate changes %q, want %q", step.name, got, step.want)
		}
		if got := queued - calls; got != len(step.want) {
			t.Errorf("%s called the publication's queued %d times, want once for each row it queued: %d", step.name, got, len(step.want))
		}
	}
	if want := []string{issue.Key, child.Key}; !slices.Equal(emptied, want) {
		t.Errorf("the tree's clear answered %q as emptied, want %q: each issue it deleted a row of, the decisions row's included", emptied, want)
	}
	if got := gateChangesOf(t, st.Pool(), child.Project, child.Key); len(got) != 0 {
		t.Errorf("the tree's clear queued %q for %s, whose only row is a decisions row, want none", got, child.Key)
	}

	quiet, other := NewStore(), issueFixture("LEGION-302")
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, other, other.Phase)
		must(t, quiet.PutGate(ctx, tx, DesignGate{Issue: other.Key, Step: DesignStepSpec, ArtifactID: "artifact-302", LatestVersion: 1}))
	})
	if got := gateChangesOf(t, st.Pool(), other.Project, other.Key); len(got) != 0 {
		t.Errorf("a gate write through a store whose state events are off queued %q, want none", got)
	}
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	// A failure below ends the test with the transaction open, and the store's pool waits for its
	// connection when the test's cleanup closes it: the rollback is the cleanup's, before that close.
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	must(t, records.PutGate(ctx, tx, DesignGate{Issue: other.Key, Step: DesignStepSpec, ArtifactID: "artifact-302", LatestVersion: 1,
		ApprovedVersion: new(1), ApprovedMark: EventMark{Seq: 8, At: at}}))
	if got := gateChangesOf(t, tx, other.Project, other.Key); len(got) != 1 {
		t.Fatalf("an approval inside its transaction queued %q there, want its one change, or the rollback below shows nothing", got)
	}
	must(t, tx.Rollback(ctx))
	if got := gateChangesOf(t, st.Pool(), other.Project, other.Key); len(got) != 0 {
		t.Errorf("an approval whose transaction rolled back left %q, want none", got)
	}
}

// A step's answer as a designGate change carries it is the JSON of one of the contract's two values
// (legionStateFieldValues.designGate in packages/contracts/src/legion-api.ts), open where the row's
// approval stands and closed where it does not, or null where the issue holds no row of the step;
// and a `decisions` row an earlier release wrote moves nothing on the lane.
func TestAGateAnswerIsOpenClosedOrNull(t *testing.T) {
	t.Parallel()
	open := DesignGate{Issue: "LEGION-301", Step: DesignStepSpec, LatestVersion: 2, ApprovedVersion: new(2)}
	closed := DesignGate{Issue: "LEGION-301", Step: DesignStepSpec, LatestVersion: 2, ApprovedVersion: new(1)}
	for _, tc := range []struct {
		gate *DesignGate
		want string
	}{{&open, `"open"`}, {&closed, `"closed"`}, {nil, `null`}} {
		got := gateAnswer(tc.gate)
		if string(got) != tc.want || !json.Valid(got) {
			t.Errorf("gateAnswer(%+v) = %s, want %s", tc.gate, got, tc.want)
		}
	}
	if got := gateChange(DesignStep("decisions"), nil, &open); got != nil {
		t.Errorf("a decisions row's write changes %+v on the lane, want nothing: no reader of this release is handed its row", got)
	}
}

// The boot's reset after an earlier release's boot puts each gate row in version mode, which moves
// a step's answer where Dispatch's verdict and the version rule disagree: open on a verdict for the
// latest version of an approval one version before reads closed, and closed on a latest version
// that owes its digest though a person approved it reads open. The reset answers each such move as
// the designGate change of its issue (GateReset.Moved), in issue order, and none for a step both
// rules read alike, so the boot can queue them after its boot event.
func TestTheBootResetAnswersEachStepWhoseAnswerItMoves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	at := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	quiet := NewStore()
	gate := func(key string, latest, approved, verdict int) DesignGate {
		return DesignGate{Issue: key, Step: DesignStepSpec, ArtifactID: "artifact-" + key, LatestVersion: latest,
			ApprovedVersion: new(approved), ApprovedMark: EventMark{Seq: 3, At: at},
			Verdict:  &GateVerdict{Version: verdict, Current: true, Digest: fmt.Sprintf("digest-%d", verdict), Mark: EventMark{Seq: 4, At: at}},
			ToldOpen: new(true)}
	}
	gates := []DesignGate{gate("LEGION-311", 2, 1, 2), gate("LEGION-312", 2, 2, 1), gate("LEGION-313", 2, 2, 2)}
	inTx(t, st, func(tx pgx.Tx) {
		for _, written := range gates {
			fixture := issueFixture(written.Issue)
			seedAt(t, tx, fixture, fixture.Phase)
			must(t, quiet.PutGate(ctx, tx, written))
		}
		if _, err := tx.Exec(ctx, `insert into daemon_boot (project, started_at) values ('LEGION', $1)`, at); err != nil {
			t.Fatalf("record an earlier release's boot, which writes no marker: %v", err)
		}
	})
	var reset GateReset
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		reset, err = ResetGatesAfterEarlierRelease(ctx, tx, quiet, "LEGION", []DesignStep{DesignStepSpec}, at)
		must(t, err)
	})
	if reset.EarlierBoot == 0 {
		t.Fatalf("the reset found no earlier boot without its marker, so it reset nothing: %+v", reset)
	}
	var got []string
	for _, moved := range reset.Moved {
		for _, change := range moved.Changes {
			got = append(got, fmt.Sprintf("%s %s %s %s→%s", moved.Issue, change.Field, change.Step, change.Old, change.New))
		}
	}
	want := []string{`LEGION-311 designGate spec "open"→"closed"`, `LEGION-312 designGate spec "closed"→"open"`}
	if !slices.Equal(got, want) {
		t.Errorf("the reset answered the moves %q, want %q", got, want)
	}
}
