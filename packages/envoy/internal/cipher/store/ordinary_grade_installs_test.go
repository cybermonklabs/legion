package store_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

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

// An installer that lost the answer may retry from another session: a retry whose actor acts for
// the same operator returns the stored admission, with its first actor. A retry from another
// operator, or with another fact, is refused; an actor that acts for no operator retries only from
// its own session (TestOrdinaryGradeInstallClaimsRaceAcrossPools).
func TestOrdinaryGradeInstallRetryFromAnotherSessionOfTheOperator(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	claim := ordinaryInstallClaim()
	claim.Actor.Operator = "operator@example.com"
	admitted, err := st.ClaimOrdinaryGradeInstall(ctx, claim)
	if err != nil {
		t.Fatal(err)
	}
	retry := claim
	retry.Actor = ordinarygrade.InstallActor{Kind: "session", Issuer: "issuer.example", SessionID: "a-fresh-session", Operator: "operator@example.com"}
	if again, err := st.ClaimOrdinaryGradeInstall(ctx, retry); err != nil || again != admitted || again.Actor != claim.Actor {
		t.Errorf("retry from another session of the operator = %+v, %v; want the stored admission %+v", again, err, admitted)
	}
	other := claim
	other.Actor.Operator = "another@example.com"
	if got, err := st.ClaimOrdinaryGradeInstall(ctx, other); !errors.Is(err, ordinarygrade.ErrInstallUnverified) {
		t.Errorf("retry by another operator = %+v, %v; want ErrInstallUnverified", got, err)
	}
	changed := retry
	changed.Install.WorkflowID++
	if got, err := st.ClaimOrdinaryGradeInstall(ctx, changed); !errors.Is(err, ordinarygrade.ErrInstallUnverified) {
		t.Errorf("retry from another session with another fact = %+v, %v; want ErrInstallUnverified", got, err)
	}
	if stored, found, err := st.GetOrdinaryGradeInstall(ctx, admitted.AdmissionID); err != nil || !found || stored.Actor != claim.Actor {
		t.Errorf("stored admission after the retries = %+v, %v, %v; want the first actor %+v", stored, found, err, claim.Actor)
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

// A retire request on an admission that a later push of its run superseded, and that holds no
// request, is ErrOrdinaryGradeInstallSuperseded and stores nothing: no roster lists that
// admission. A request stored before a later push superseded its admission is answered unchanged
// on a repeat, whoever asks. An admission the writer retired that is still its run's latest takes
// a request.
func TestOrdinaryGradeRetireRequestOnASupersededAdmission(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	const (
		operator = "operator@example.com"
		another  = "another@example.com"
	)
	requestedPush := func(admissionID string) *string {
		t.Helper()
		var push *string
		if err := st.Pool.QueryRow(ctx, `select retire_requested_push from ordinary_grade_installs where admission_id = $1`, admissionID).Scan(&push); err != nil {
			t.Fatal(err)
		}
		return push
	}

	// Run aaaa…: a request stored on the first admission, then a later push supersedes it.
	first := ordinaryInstallClaim()
	requested, err := st.ClaimOrdinaryGradeInstall(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := st.RequestOrdinaryGradeRetirement(ctx, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", strings.Repeat("8", 40), operator)
	if err != nil || stored.AdmissionID != requested.AdmissionID || stored.Push != strings.Repeat("8", 40) || stored.Operator != operator {
		t.Fatalf("retire request on the run's latest admission = %+v, %v; want admission %s, push %s and %s", stored, err, requested.AdmissionID, strings.Repeat("8", 40), operator)
	}
	successor := first
	successor.Install.OperationID = "another-operation"
	successor.Install.Push.Before = strings.Repeat("8", 40)
	successor.Install.Push.After = strings.Repeat("9", 40)
	successor.Install.Push.Timestamp = "2025-01-16T03:00:00Z"
	successor.Install.Push.EventID = 101
	if _, err := st.ClaimOrdinaryGradeInstall(ctx, successor); err != nil {
		t.Fatal(err)
	}
	again, err := st.RequestOrdinaryGradeRetirement(ctx, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", strings.Repeat("8", 40), another)
	if err != nil || again.AdmissionID != stored.AdmissionID || again.Push != stored.Push || again.Operator != operator || !again.RequestedAt.Equal(stored.RequestedAt) {
		t.Errorf("repeated retire request after a later push = %+v, %v; want the stored request %+v unchanged", again, err, stored)
	}

	// Run bbbb…: a later push supersedes the first admission before any request.
	older := ordinaryInstallClaim()
	older.Install.RunUUID, older.Install.Ref, older.Install.Push.EventID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "refs/heads/second", 102
	olderAdmission, err := st.ClaimOrdinaryGradeInstall(ctx, older)
	if err != nil {
		t.Fatal(err)
	}
	newer := older
	newer.Install.OperationID = "another-operation"
	newer.Install.Push.Before = strings.Repeat("8", 40)
	newer.Install.Push.After = strings.Repeat("9", 40)
	newer.Install.Push.Timestamp = "2025-01-16T03:00:00Z"
	newer.Install.Push.EventID = 103
	newerAdmission, err := st.ClaimOrdinaryGradeInstall(ctx, newer)
	if err != nil {
		t.Fatal(err)
	}
	if refused, err := st.RequestOrdinaryGradeRetirement(ctx, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", strings.Repeat("8", 40), operator); !errors.Is(err, store.ErrOrdinaryGradeInstallSuperseded) {
		t.Errorf("retire request on a superseded admission = %+v, %v; want ErrOrdinaryGradeInstallSuperseded", refused, err)
	}
	if push := requestedPush(olderAdmission.AdmissionID); push != nil {
		t.Errorf("the superseded admission records a retire request for push %s; want none", *push)
	}
	if push := requestedPush(newerAdmission.AdmissionID); push != nil {
		t.Errorf("the latest admission records a retire request for push %s; want none", *push)
	}
	if err := st.RetireOrdinaryGradeInstall(ctx, newerAdmission.AdmissionID); err != nil {
		t.Fatal(err)
	}
	retired, err := st.RequestOrdinaryGradeRetirement(ctx, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", strings.Repeat("9", 40), operator)
	if err != nil || retired.AdmissionID != newerAdmission.AdmissionID || retired.Push != strings.Repeat("9", 40) || retired.Operator != operator {
		t.Errorf("retire request on a retired admission that is still its run's latest = %+v, %v; want admission %s, push %s and %s",
			retired, err, newerAdmission.AdmissionID, strings.Repeat("9", 40), operator)
	}
}

// ordinarySharedLaunchClaim is a shared launch's claim: the creation of the experiment's progress
// branch at the run's start, by the launcher's account, with the caller's run of that push.
func ordinarySharedLaunchClaim() ordinarygrade.InstallClaim {
	claim := ordinaryInstallClaim()
	claim.Install.RunUUID = "cccccccccccccccccccccccccccccccc"
	claim.Install.Mode, claim.Install.OperationID = ordinarygrade.InstallSharedLaunch, ""
	claim.Install.Ref = "refs/heads/runs/example-run/progress"
	claim.Install.Push.Before = strings.Repeat("0", 40)
	claim.Install.Start = claim.Install.Push.After
	claim.Install.CreationRunID, claim.Install.CreationRunAttempt = 96, 1
	claim.Install.LauncherActorID = 97
	claim.EventType = "branch_creation"
	return claim
}

// A shared launch is stored as the creation of its branch: its operation is its activity ID, an
// exact retry returns the stored admission, and the same branch creation with another run attempt
// is refused. The admission reads back with its launcher account and its run. Its retire request
// names its creation commit; the all-zero commit before the branch names no admission.
func TestOrdinaryGradeSharedLaunchClaimAndRetireRequest(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	claim := ordinarySharedLaunchClaim()
	if !claim.Valid() {
		t.Fatalf("fixture shared launch claim is not valid: %+v", claim)
	}
	admitted, err := st.ClaimOrdinaryGradeInstall(ctx, claim)
	if err != nil {
		t.Fatal(err)
	}
	var operation, mode, eventType string
	if err := st.Pool.QueryRow(ctx, `select operation_id, mode, event_type from ordinary_grade_installs where admission_id = $1`,
		admitted.AdmissionID).Scan(&operation, &mode, &eventType); err != nil ||
		operation != "shared_launch:93" || mode != "shared_launch" || eventType != "branch_creation" {
		t.Fatalf("stored shared launch = %q %q %q, %v; want shared_launch:93, shared_launch and branch_creation", operation, mode, eventType, err)
	}
	if again, err := st.ClaimOrdinaryGradeInstall(ctx, claim); err != nil || again.AdmissionID != admitted.AdmissionID {
		t.Errorf("exact retry of the shared launch = %+v, %v; want admission %s", again, err, admitted.AdmissionID)
	}
	rerun := claim
	rerun.Install.CreationRunAttempt = 2
	if other, err := st.ClaimOrdinaryGradeInstall(ctx, rerun); !errors.Is(err, ordinarygrade.ErrInstallUnverified) {
		t.Errorf("the same branch creation with another run attempt = %+v, %v; want ErrInstallUnverified", other, err)
	}
	read, found, err := st.GetOrdinaryGradeInstall(ctx, admitted.AdmissionID)
	if err != nil || !found || read.InstallClaim != claim {
		t.Fatalf("read shared admission = %+v, %v, %v; want the claim %+v", read, found, err, claim)
	}
	const operator = "operator@example.com"
	if refused, err := st.RequestOrdinaryGradeRetirement(ctx, claim.Install.RunUUID, strings.Repeat("0", 40), operator); !errors.Is(err, store.ErrOrdinaryGradeInstallUnknown) {
		t.Errorf("retire request naming the all-zero commit before the branch = %+v, %v; want ErrOrdinaryGradeInstallUnknown", refused, err)
	}
	requested, err := st.RequestOrdinaryGradeRetirement(ctx, claim.Install.RunUUID, claim.Install.Start, operator)
	if err != nil || requested.AdmissionID != admitted.AdmissionID || requested.Push != claim.Install.Start {
		t.Errorf("retire request naming the creation commit = %+v, %v; want admission %s", requested, err, admitted.AdmissionID)
	}
}

// The table binds each mode to its activity type: a launch, dedicated or shared, is a branch
// creation and a migration is a push. Each row here is stored straight into the table, past the
// claim's own check, and the allowed pairs are the control that shows the row is otherwise whole.
func TestOrdinaryGradeInstallModeBindsItsEventType(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	claim := ordinarySharedLaunchClaim()
	if _, err := st.ClaimOrdinaryGradeInstall(ctx, claim); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		mode, eventType string
		allowed         bool
	}{
		{"shared_launch", "branch_creation", true},
		{"dedicated_launch", "branch_creation", true},
		{"pod_migration", "push", true},
		{"owner_migration", "push", true},
		{"shared_launch", "push", false},
		{"dedicated_launch", "push", false},
		{"pod_migration", "branch_creation", false},
		{"owner_migration", "branch_creation", false},
		{"another_launch", "branch_creation", false},
	} {
		_, err := st.Pool.Exec(ctx, `insert into ordinary_grade_installs
				(run_uuid, operation_id, mode, repository_id, event_id, pushed_at, actor, install,
				installation_id, protected_workflow, protected_workflow_ref, event_type)
			values ($1, $2, $3, 92, $4, now(), '{}', '{}', 95, 'example/project/.github/workflows/protected.yaml', 'refs/tags/grade', $5)`,
			claim.Install.RunUUID, fmt.Sprintf("direct-%d", i), tc.mode, 1000+i, tc.eventType)
		var refused *pgconn.PgError
		switch {
		case tc.allowed && err != nil:
			t.Errorf("control: a %s row of a %s stored straight = %v; want it stored", tc.mode, tc.eventType, err)
		case !tc.allowed && (!errors.As(err, &refused) || refused.Code != "23514" || refused.ConstraintName != "ordinary_grade_installs_mode_event"):
			t.Errorf("a %s row of a %s stored straight = %v; want the check ordinary_grade_installs_mode_event (23514) to refuse it", tc.mode, tc.eventType, err)
		}
	}
}
