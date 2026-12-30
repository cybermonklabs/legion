package admit

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrationtest"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type owedApproval struct {
	Step, Artifact   string
	Approved, Latest int
}

func owedApprovals(t *testing.T, pool *pgxpool.Pool) []owedApproval {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select step, artifact, approved_version, latest_version
		from readmitted_approvals where issue = 'LEGION-ROOT' order by step`)
	if err != nil {
		t.Fatalf("read the approvals owed: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[owedApproval])
	if err != nil {
		t.Fatalf("read the approvals owed: %v", err)
	}
	return owed
}

func owedByRuns(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select event_id from processed_events where source = 'kept-approval-owed' order by event_id")
	if err != nil {
		t.Fatalf("read the records of what each run owed: %v", err)
	}
	marks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the records of what each run owed: %v", err)
	}
	return marks
}

func told(t *testing.T, pool *pgxpool.Pool, owed []owedApproval) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		for _, approval := range owed {
			var row int64
			if err := tx.QueryRow(context.Background(), "select coalesce(claimed_by, 0) from readmitted_approvals where issue = 'LEGION-ROOT' and step = $1", approval.Step).
				Scan(&row); err != nil {
				t.Fatalf("read which message names the approval of the %s: %v", approval.Step, err)
			}
			if _, err := record.NewStore().ForgetKeptDecisions(context.Background(), tx, "LEGION-ROOT", record.KeptDecisions{KeptApproval: record.KeptApproval{
				Step: record.DesignStep(approval.Step), Artifact: approval.Artifact, Approved: approval.Approved, Latest: approval.Latest}}, row); err != nil {
				t.Fatalf("tell the approval of the %s: %v", approval.Step, err)
			}
		}
	})
	if left := owedApprovals(t, pool); len(left) != 0 {
		t.Fatalf("approvals owed once each was told = %+v, want none", left)
	}
}

func aReadmittedOrphanRecordsWhatItIsOwed(t *testing.T) {
	pool := migratedPool(t)
	handover := orphanOfLingeringTree(t, pool, func(*record.Issue) {})
	handover.StatusChanged = true
	inTx(t, pool, func(tx pgx.Tx) {
		for _, step := range []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec} {
			if err := record.NewStore().KeepReadmittedApproval(context.Background(), tx, pathsChild,
				record.KeptApproval{Step: step, Artifact: "artifact-" + string(step), Approved: 2, Latest: 3}); err != nil {
				t.Fatalf("keep the approval of the %s: %v", step, err)
			}
		}
	})
	admission := quiet(t, 1)
	apply(t, pool, admission, "handover", handover, admission.engine)
	if got := issue(t, pool, pathsChild); got.Tree != pathsChild || got.Generation != 2 {
		t.Fatalf("%s = %#v, want it re-admitted as a tree of its own at generation 2", pathsChild, got)
	}
	if got, want := owedByRuns(t, pool), []string{pathsChild + " criteria 2", pathsChild + " spec 2"}; !slices.Equal(got, want) {
		t.Fatalf("approvals recorded as owed by a run once the orphan was re-admitted = %q, want its new run's: %q", got, want)
	}
}

func TestAReadmissionKeepsBothStepsApprovals(t *testing.T) {
	t.Parallel()
	t.Run("a re-admitted orphan records what it is owed", aReadmittedOrphanRecordsWhatItIsOwed)
	criteria := owedApproval{Step: "criteria", Artifact: "artifact-criteria", Approved: 2, Latest: 3}
	spec := owedApproval{Step: "spec", Artifact: "artifact-spec", Approved: 2, Latest: 3}
	otherCriteria := owedApproval{Step: "criteria", Artifact: "artifact-criteria-2", Approved: 2, Latest: 3}
	gate := func(owed owedApproval, approved int) record.DesignGate {
		return record.DesignGate{Issue: "LEGION-ROOT", Step: record.DesignStep(owed.Step), ArtifactID: owed.Artifact,
			LatestVersion: owed.Latest, ApprovedVersion: new(approved)}
	}
	for _, tc := range []struct {
		name       string
		registered []record.DesignGate
		want       []owedApproval
	}{
		{"neither step registered again", nil, []owedApproval{criteria, spec}},
		{"the criteria approved at their latest version, and no gate of the spec", []record.DesignGate{gate(criteria, 3)}, []owedApproval{spec}},
		{"the spec approved at its latest version, and no gate of the criteria", []record.DesignGate{gate(spec, 3)}, []owedApproval{criteria}},
		{"another document of the criteria, approved at the same older version", []record.DesignGate{gate(otherCriteria, 2)}, []owedApproval{otherCriteria, spec}},
		{"both approved at their latest version", []record.DesignGate{gate(criteria, 3), gate(spec, 3)}, []owedApproval{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := migratedPool(t)
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Clock: func() time.Time { return fixedNow }, Steps: config.DesignGateRootIssues.Steps()}, nil, workflowtest.Core)
			admission := New(record.NewStore(), engine, 1, testProject, nil)
			admission.now = func() time.Time { return fixedNow }
			register := func(gates ...record.DesignGate) {
				inTx(t, pool, func(tx pgx.Tx) {
					for _, gate := range gates {
						if err := record.NewStore().PutGate(ctx, tx, gate); err != nil {
							t.Fatalf("put the gate of the %s: %v", gate.Step, err)
						}
					}
				})
			}
			readmitted := func(id string, seq int64) {
				apply(t, pool, admission, id, intake.DispatchIssue{Key: "LEGION-ROOT", ResolvedRepo: "acme/widgets", Seq: seq,
					Type: "issue.updated", Status: "todo", StatusChanged: true, Title: "root", Rank: "A", HandedOver: true}, admission.engine)
			}
			parkedRoot(t, pool)
			register(gate(criteria, 2), gate(spec, 2))
			readmitted("readmitted", 5)
			if got, want := owedApprovals(t, pool), []owedApproval{criteria, spec}; !slices.Equal(got, want) {
				t.Fatalf("approvals owed after the re-admission = %+v, want one for each step: %+v", got, want)
			}

			if _, err := pool.Exec(ctx, "delete from outbox"); err != nil {
				t.Fatalf("finish the first start without delivering: %v", err)
			}
			if _, err := pool.Exec(ctx, "delete from slots"); err != nil {
				t.Fatalf("free the slot: %v", err)
			}
			parkedRoot(t, pool)
			if _, err := pool.Exec(ctx, "update issues set generation = 2 where key = 'LEGION-ROOT'"); err != nil {
				t.Fatalf("park the root's second run: %v", err)
			}
			register(tc.registered...)
			readmitted("readmitted-again", 9)
			if got := owedApprovals(t, pool); !slices.Equal(got, tc.want) {
				t.Fatalf("approvals owed after the second re-admission = %+v, want %+v", got, tc.want)
			}
			recorded := []string{"LEGION-ROOT criteria 2", "LEGION-ROOT spec 2"}
			for _, owed := range tc.want {
				recorded = append(recorded, "LEGION-ROOT "+owed.Step+" 3")
			}
			slices.Sort(recorded)
			if got := owedByRuns(t, pool); !slices.Equal(got, recorded) {
				t.Fatalf("approvals recorded as owed by a run = %q, want those of each run: %q", got, recorded)
			}

			told(t, pool, tc.want)
			_, err := pool.Exec(ctx, migrationtest.WaysBackAsOne(t, 20261229163244, 20261229143831))
			if len(tc.want) < 2 {
				if err != nil {
					t.Fatalf("both ways back after a run that owed the approval of one step at most = %v, want them to run", err)
				}
				return
			}
			var refusal *pgconn.PgError
			if !errors.As(err, &refusal) || refusal.Code != "P0001" || !strings.Contains(refusal.Message, "criteria and spec of LEGION-ROOT") {
				t.Fatalf("both ways back after a run that owed the approvals of both steps = %v, want a refusal that names both and the root", err)
			}
		})
	}
}
