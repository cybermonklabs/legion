package admit

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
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

func TestAReadmissionKeepsBothStepsApprovals(t *testing.T) {
	t.Parallel()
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
			parkedRoot(t, pool)
			register(gate(criteria, 2), gate(spec, 2))
			readmitRoot(t, pool, admission)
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
			register(tc.registered...)
			apply(t, pool, admission, "readmitted-again", intake.DispatchIssue{Key: "LEGION-ROOT", ResolvedRepo: "acme/widgets", Seq: 9,
				Type: "issue.updated", Status: "todo", Title: "root", Rank: "A", HandedOver: true}, admission.engine)
			if got := owedApprovals(t, pool); !slices.Equal(got, tc.want) {
				t.Fatalf("approvals owed after the second re-admission = %+v, want %+v", got, tc.want)
			}
		})
	}
}
