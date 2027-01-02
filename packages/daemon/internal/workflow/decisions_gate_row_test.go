package workflow

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A store that an earlier release left with rows of the decisions step beside a gate of the spec. Once it is migrated,
// the tree is gated by the steps the deployment gates, and each publication to Dispatch names those alone: Dispatch
// refuses a whole list for one step it does not know.
func TestATreeWithRowsOfTheDecisionsStepPublishesItsOtherGatesOnceMigrated(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepsEngine(twoSteps(), nil)
	apply := applyFacts(t, pool, engine)
	seedGatedTree(t, pool)
	bindStep(t, pool, record.DesignStepCriteria, criteriaDoc)
	back, err := migrations.WayBack(20270102031700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), back); err != nil {
		t.Fatalf("put the store back before the migration: %v", err)
	}
	for _, seed := range []string{
		`insert into design_gates (issue, step, artifact_id, latest_version, approved_version) values ($1, 'decisions', 'artifact-decisions', 2, 1)`,
		`insert into readmitted_approvals (issue, step, approved_version, latest_version) values ($1, 'decisions', 1, 2)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('design_gates_publish', $1, jsonb_build_object(
			'issue', $1::text, 'gates', '[{"step":"decisions","artifactId":"artifact-decisions"},{"step":"spec","artifactId":"` + gateDoc + `","holds":true}]'::jsonb), 0, now(), '')`,
	} {
		if _, err := pool.Exec(t.Context(), seed, gatedRoot); err != nil {
			t.Fatalf("seed the rows of an earlier release for %s: %v", gatedRoot, err)
		}
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	if applied, err := testpg.ForProject(pool).(*store.Pool).PG().Migrate(t.Context(), all); err != nil || applied != 1 {
		t.Fatalf("migrate the store: applied %d, %v; want the one migration", applied, err)
	}

	queued := publishedGates(t, pool)
	if want := [][]record.DesignGateDocument{{{Step: record.DesignStepSpec, ArtifactID: gateDoc, Holds: new(true)}}}; !reflect.DeepEqual(queued, want) {
		t.Fatalf("the queued publication holds %+v, want the spec's gate alone %+v", queued, want)
	}

	apply("register-criteria", intake.GateRegistered{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Version: 2,
		ApprovedVersion: 2, ReviewedBy: dispatch.Actor{Kind: "user", ID: "alice"}})
	apply("register-spec", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4})
	if got := phaseOf(t, pool, gatedRoot); got != phase.Admitted {
		t.Fatalf("the root = %s with the spec step closed, want it admitted", got)
	}
	apply("approve-spec", stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 7}))
	gates := gatesOf(t, pool, gatedRoot)
	if len(gates) != 2 || !record.GateOpen(gates[record.DesignStepCriteria]) || !record.GateOpen(gates[record.DesignStepSpec]) {
		t.Fatalf("the gates read = %#v, want the criteria and spec gates alone, both open", gates)
	}
	admissionPass(t, pool, engine)
	if got := phaseOf(t, pool, gatedRoot); got != phase.Planning {
		t.Fatalf("the root = %s with both steps approved, want planning", got)
	}
	published := publishedGates(t, pool)
	want := []record.DesignGateDocument{{Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Holds: new(true)},
		{Step: record.DesignStepSpec, ArtifactID: gateDoc, Holds: new(true)}}
	if got := published[len(published)-1]; !reflect.DeepEqual(got, want) {
		t.Fatalf("the newest publication holds %+v, want %+v", got, want)
	}

	seedRecord(t, pool, func(tx pgx.Tx) error {
		task, kept, err := engine.ParkedDecisionTask(t.Context(), tx, recordedRoot(t, pool))
		if err == nil && (task != "" || kept != nil) {
			t.Errorf("the start task = %q naming %#v, want nothing: the one approval kept was of the decisions step", task, kept)
		}
		return err
	})
}

func publishedGates(t *testing.T, pool *pgxpool.Pool) [][]record.DesignGateDocument {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox where kind = 'design_gates_publish' and issue = $1 order by id`, gatedRoot)
	if err != nil {
		t.Fatal(err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
	if err != nil || len(payloads) == 0 {
		t.Fatalf("read the publications of %s: %d, %v; want at least one", gatedRoot, len(payloads), err)
	}
	var published [][]record.DesignGateDocument
	for _, payload := range payloads {
		decoded, err := record.DecodeOutboxPayload(record.OutboxRow{Kind: record.OutboxKindDesignGatesPublish, Issue: gatedRoot, Payload: payload})
		if err != nil {
			t.Fatalf("decode the publication %s: %v", payload, err)
		}
		published = append(published, decoded.(record.DesignGatesPublish).Gates)
	}
	return published
}
