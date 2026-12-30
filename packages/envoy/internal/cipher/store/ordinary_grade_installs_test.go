package store_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func ordinaryInstallClaim() ordinarygrade.InstallClaim {
	return ordinarygrade.InstallClaim{
		Install: ordinarygrade.AdmittedInstall{
			InstallRequest: ordinarygrade.InstallRequest{
				InstallIdentity: ordinarygrade.InstallIdentity{ExperimentID: "example-run", MLflowExperimentID: 91,
					RunUUID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", RepositoryID: 92, Repository: "example/experiment",
					Ref: "refs/heads/main", Start: strings.Repeat("1", 40)},
				InstallPins: ordinarygrade.InstallPins{Release: "example-release", ReleaseWrapper: strings.Repeat("2", 40),
					ReleaseCommit: strings.Repeat("3", 40), GradingImage: "registry.example/example/grade@sha256:" + strings.Repeat("4", 64),
					WorkflowSHA: strings.Repeat("5", 40), CallerPath: ".github/workflows/example.yaml", CallerBlob: strings.Repeat("6", 40)},
				Mode: ordinarygrade.InstallPodMigration, OperationID: "approved-operation",
				Push: ordinarygrade.InstallPush{Before: strings.Repeat("7", 40), After: strings.Repeat("8", 40), EventID: 93,
					Timestamp: "2025-01-15T02:00:00.123456Z"},
			},
			WorkflowID: 94,
		},
		Actor:          ordinarygrade.InstallActor{Kind: "session", Issuer: "issuer.example", Subject: "installer", SessionID: "example-session"},
		InstallationID: 95, ProtectedWorkflow: "example/project/.github/workflows/protected.yaml",
		ProtectedWorkflowRef: "refs/tags/grade", EventType: "push", ClearanceGeneration: 96,
	}
}

func TestOrdinaryGradeInstallClaimsRaceAcrossPools(t *testing.T) {
	for _, tc := range []struct {
		name      string
		alter     func(*ordinarygrade.InstallClaim)
		successes int
	}{
		{"exact replay", func(*ordinarygrade.InstallClaim) {}, 2},
		{"different generation", func(c *ordinarygrade.InstallClaim) { c.ClearanceGeneration++ }, 1},
		{"same operation different push", func(c *ordinarygrade.InstallClaim) {
			c.Install.Push.EventID++
			c.Install.Push.After = strings.Repeat("9", 40)
		}, 1},
		{"same ref different run", func(c *ordinarygrade.InstallClaim) { c.Install.RunUUID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" }, 1},
		{"same run different ref", func(c *ordinarygrade.InstallClaim) { c.Install.Ref = "refs/heads/sibling" }, 1},
		{"same event different binding", func(c *ordinarygrade.InstallClaim) {
			c.Install.RunUUID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			c.Install.Ref = "refs/heads/sibling"
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := storetest.Open(t)
			ctx := testwait.Context(t)
			peer, err := store.Open(ctx, st.Pool.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(peer.Close)
			holder, err := st.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if _, err := holder.Exec(ctx, `lock table ordinary_grade_install_bindings in share mode`); err != nil {
				t.Fatal(err)
			}

			first, second := ordinaryInstallClaim(), ordinaryInstallClaim()
			tc.alter(&second)
			type result struct {
				admission ordinarygrade.InstallAdmission
				err       error
			}
			results := make(chan result, 2)
			start := make(chan struct{})
			for i, client := range []*store.Store{st, peer} {
				go func() {
					<-start
					claim := [2]ordinarygrade.InstallClaim{first, second}[i]
					admission, err := client.ClaimOrdinaryGradeInstall(ctx, claim)
					results <- result{admission, err}
				}()
			}
			close(start)
			storetest.AwaitLockWaiters(t, peer.Pool, holder, 2)
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var got ordinarygrade.InstallAdmission
			var successes int
			for range 2 {
				select {
				case r := <-results:
					if r.err != nil {
						if !errors.Is(r.err, ordinarygrade.ErrInstallUnverified) {
							t.Fatal(r.err)
						}
						continue
					}
					if successes > 0 && got != r.admission {
						t.Fatalf("independent replay changed the claim: %+v != %+v", got, r.admission)
					}
					got = r.admission
					successes++
				case <-ctx.Done():
					t.Fatalf("wait for claims: %v", ctx.Err())
				}
			}
			if successes != tc.successes || got.AdmissionID == "" || (got.InstallClaim != first && got.InstallClaim != second) {
				t.Fatalf("claims succeeded %d times, want %d, with a recorded winner: %+v", successes, tc.successes, got)
			}
			byID, found, err := peer.GetOrdinaryGradeInstall(ctx, got.AdmissionID)
			if err != nil || !found || byID != got {
				t.Fatalf("lookup admission = %+v, %v, %v", byID, found, err)
			}
			byOperation, found, err := st.FindOrdinaryGradeInstallOperation(ctx, got.Install.RunUUID, "approved-operation")
			if err != nil || !found || byOperation != got {
				t.Fatalf("lookup operation = %+v, %v, %v", byOperation, found, err)
			}
			listed, err := peer.ListOrdinaryGradeInstalls(ctx, "", 10)
			if err != nil || len(listed) != 1 || listed[0] != got {
				t.Fatalf("list installs = %+v, %v", listed, err)
			}
			var bindings, admissions int
			err = st.Pool.QueryRow(ctx, `select (select count(*) from ordinary_grade_install_bindings),
				(select count(*) from ordinary_grade_installs)`).Scan(&bindings, &admissions)
			if err != nil || bindings != 1 || admissions != 1 {
				t.Fatalf("persisted bindings = %d, admissions = %d, %v", bindings, admissions, err)
			}
		})
	}
}

func TestOrdinaryGradeInstallListAndForwardUseLatestPush(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	older := ordinaryInstallClaim()
	newer := older
	newer.Install.OperationID = "another-operation"
	newer.Install.Push.Before = older.Install.Push.After
	newer.Install.Push.After = strings.Repeat("9", 40)
	newer.Install.Push.Timestamp = "2025-01-16T03:00:00Z"
	newer.Install.Push.EventID++
	latest, err := st.ClaimOrdinaryGradeInstall(ctx, newer)
	if err != nil {
		t.Fatal(err)
	}
	historical, err := st.ClaimOrdinaryGradeInstall(ctx, older)
	if err != nil || historical.AdmissionID == latest.AdmissionID {
		t.Fatalf("older authorized operation = %+v, %v", historical, err)
	}
	listed, err := st.ListOrdinaryGradeInstalls(ctx, "", 10)
	if err != nil || len(listed) != 1 || listed[0] != latest {
		t.Fatalf("listed latest = %+v, %v", listed, err)
	}
	listed, err = st.ListOrdinaryGradeInstalls(ctx, older.Install.RunUUID, 10)
	if err != nil || len(listed) != 0 {
		t.Fatalf("list after cursor = %+v, %v", listed, err)
	}
	if _, ok, err := st.GetOrdinaryGradeInstall(ctx, historical.AdmissionID); err != nil || ok {
		t.Fatalf("forward lookup of superseded admission: found %v, error %v", ok, err)
	}
	found, ok, err := st.FindOrdinaryGradeInstallOperation(ctx, older.Install.RunUUID, older.Install.OperationID)
	if err != nil || !ok || found != historical {
		t.Fatalf("replay lookup of historical operation = %+v, %v, %v", found, ok, err)
	}
}

func TestOrdinaryGradeInstallEqualPushTimesCannotAuthorizeForward(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	first := ordinaryInstallClaim()
	second := first
	second.Install.OperationID = "another-operation"
	second.Install.Push.Before = strings.Repeat("9", 40)
	second.Install.Push.After = strings.Repeat("a", 40)
	second.Install.Push.EventID++
	a, err := st.ClaimOrdinaryGradeInstall(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.ClaimOrdinaryGradeInstall(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a.AdmissionID, b.AdmissionID} {
		if _, found, err := st.GetOrdinaryGradeInstall(ctx, id); err != nil || found {
			t.Fatalf("forward lookup for equal push time = %v, %v", found, err)
		}
	}
	if listed, err := st.ListOrdinaryGradeInstalls(ctx, "", 10); err != nil || len(listed) != 0 {
		t.Fatalf("discovery of equal push times = %+v, %v", listed, err)
	}
}
