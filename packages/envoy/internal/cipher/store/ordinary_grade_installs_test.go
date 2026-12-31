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
		ProtectedWorkflowRef: "refs/tags/grade", EventType: "push",
	}
}

func TestOrdinaryGradeInstallClaimsRaceAcrossPools(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		alter     func(*ordinarygrade.InstallClaim)
		successes int
	}{
		{"exact replay", func(*ordinarygrade.InstallClaim) {}, 2},
		{"different actor session", func(c *ordinarygrade.InstallClaim) { c.Actor.SessionID = "another-session" }, 1},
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
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	older := ordinaryInstallClaim()
	newer := older
	newer.Install.OperationID = "another-operation"
	newer.Install.Push.Before = older.Install.Push.After
	newer.Install.Push.After = strings.Repeat("9", 40)
	newer.Install.Push.Timestamp = "2025-01-16T03:00:00Z"
	newer.Install.Push.EventID++
	historical, err := st.ClaimOrdinaryGradeInstall(ctx, older)
	if err != nil {
		t.Fatal(err)
	}
	latest, err := st.ClaimOrdinaryGradeInstall(ctx, newer)
	if err != nil || latest.AdmissionID == historical.AdmissionID {
		t.Fatalf("newer authorized operation = %+v, %v", latest, err)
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
	if replay, err := st.ClaimOrdinaryGradeInstall(ctx, older); err != nil || replay != historical {
		t.Fatalf("exact replay of the superseded operation = %+v, %v; want its original admission", replay, err)
	}
}

// A second operation with the same push time as the run's stored admission is refused, so the
// stored admission stays current.
func TestOrdinaryGradeInstallEqualPushTimesCannotAuthorizeForward(t *testing.T) {
	t.Parallel()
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
	if b, err := st.ClaimOrdinaryGradeInstall(ctx, second); !errors.Is(err, ordinarygrade.ErrInstallUnverified) {
		t.Fatalf("an operation with an equal push time = %+v, %v; want ErrInstallUnverified", b, err)
	}
	if current, found, err := st.GetOrdinaryGradeInstall(ctx, a.AdmissionID); err != nil || !found || current != a {
		t.Fatalf("forward lookup of the stored admission = %+v, %v, %v", current, found, err)
	}
	if listed, err := st.ListOrdinaryGradeInstalls(ctx, "", 10); err != nil || len(listed) != 1 || listed[0] != a {
		t.Fatalf("discovery after an equal push time = %+v, %v", listed, err)
	}
}

// A claim waits for an uncommitted competitor of its run on the run's binding row. Once the
// competitor commits with the same push time, the waiting claim is refused. Without the row lock
// the waiting claim misses the uncommitted competitor and both are admitted.
// This is the test that guards the FOR UPDATE lock in the claim; it fails when the lock is removed.
func TestOrdinaryGradeInstallClaimWaitsForAnUncommittedCompetitor(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := testwait.Context(t)
	peer, err := store.Open(ctx, st.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(peer.Close)
	prior := ordinaryInstallClaim()
	if _, err := st.ClaimOrdinaryGradeInstall(ctx, prior); err != nil {
		t.Fatal(err)
	}
	competitor, waiting := prior, prior
	competitor.Install.OperationID, waiting.Install.OperationID = "competitor-operation", "waiting-operation"
	competitor.Install.Push.Before, waiting.Install.Push.Before = prior.Install.Push.After, prior.Install.Push.After
	competitor.Install.Push.After, waiting.Install.Push.After = strings.Repeat("a", 40), strings.Repeat("b", 40)
	competitor.Install.Push.EventID, waiting.Install.Push.EventID = prior.Install.Push.EventID+1, prior.Install.Push.EventID+2
	competitor.Install.Push.Timestamp, waiting.Install.Push.Timestamp = "2025-01-16T03:00:00Z", "2025-01-16T03:00:00Z"
	holder, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	install := competitor.Install
	if _, err := holder.Exec(ctx, `select from ordinary_grade_install_bindings where run_uuid = $1 for update`, install.RunUUID); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `insert into ordinary_grade_installs
		(run_uuid, operation_id, mode, repository_id, event_id, pushed_at, actor, install,
		installation_id, protected_workflow, protected_workflow_ref, event_type)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		install.RunUUID, install.OperationID, string(install.Mode), install.RepositoryID, install.Push.EventID,
		install.Push.At(), competitor.Actor, install, competitor.InstallationID, competitor.ProtectedWorkflow,
		competitor.ProtectedWorkflowRef, competitor.EventType); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := peer.ClaimOrdinaryGradeInstall(ctx, waiting)
		result <- err
	}()
	storetest.AwaitLockWaiters(t, st.Pool, holder, 1)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, ordinarygrade.ErrInstallUnverified) {
			t.Fatalf("a claim with the same push time as an uncommitted competitor = %v; want ErrInstallUnverified", err)
		}
	case <-ctx.Done():
		t.Fatalf("wait for the claim: %v", ctx.Err())
	}
	var admissions int
	if err := st.Pool.QueryRow(ctx, `select count(*) from ordinary_grade_installs`).Scan(&admissions); err != nil || admissions != 2 {
		t.Fatalf("stored admissions = %d, %v; want the prior one and the competitor", admissions, err)
	}
	listed, err := st.ListOrdinaryGradeInstalls(ctx, "", 10)
	if err != nil || len(listed) != 1 || listed[0].Install.OperationID != competitor.Install.OperationID {
		t.Fatalf("listed after the competitor = %+v, %v; want the competitor", listed, err)
	}
}

// Retiring a stored admission is idempotent and ends it being current. A newer admission of the
// same run is current again. An unknown admission is refused every time.
func TestOrdinaryGradeInstallRetirement(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	first := ordinaryInstallClaim()
	admitted, err := st.ClaimOrdinaryGradeInstall(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := st.RetireOrdinaryGradeInstall(ctx, admitted.AdmissionID); err != nil {
			t.Fatalf("retire a stored admission = %v; want nil", err)
		}
		if err := st.RetireOrdinaryGradeInstall(ctx, "00000000-0000-4000-8000-000000000000"); !errors.Is(err, ordinarygrade.ErrInstallUnverified) {
			t.Fatalf("retire an unknown admission = %v; want ErrInstallUnverified", err)
		}
	}
	if _, found, err := st.GetOrdinaryGradeInstall(ctx, admitted.AdmissionID); err != nil || found {
		t.Fatalf("a retired admission is current: found %v, %v", found, err)
	}
	if listed, err := st.ListOrdinaryGradeInstalls(ctx, "", 10); err != nil || len(listed) != 0 {
		t.Fatalf("listed after retirement = %+v, %v; want none", listed, err)
	}
	if replay, err := st.ClaimOrdinaryGradeInstall(ctx, first); err != nil || replay != admitted {
		t.Fatalf("exact replay of a retired operation = %+v, %v; want its admission", replay, err)
	}
	if _, found, err := st.GetOrdinaryGradeInstall(ctx, admitted.AdmissionID); err != nil || found {
		t.Fatalf("a replay made the retired admission current: found %v, %v", found, err)
	}
	newer := first
	newer.Install.OperationID = "another-operation"
	newer.Install.Push.Before = first.Install.Push.After
	newer.Install.Push.After = strings.Repeat("9", 40)
	newer.Install.Push.Timestamp = "2025-01-16T03:00:00Z"
	newer.Install.Push.EventID++
	next, err := st.ClaimOrdinaryGradeInstall(ctx, newer)
	if err != nil {
		t.Fatal(err)
	}
	if listed, err := st.ListOrdinaryGradeInstalls(ctx, "", 10); err != nil || len(listed) != 1 || listed[0] != next {
		t.Fatalf("listed after a newer admission = %+v, %v; want the newer admission", listed, err)
	}
}
