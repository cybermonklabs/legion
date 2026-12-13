package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestHistoricalReleaseRecoverySelectsOnlyItsSuspendedClaims(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		state           supervise.ClaimState
		by              supervise.SuspendSource
		recordClaims    string
		roles           string
		mark            bool
		finish          bool
		pauseStop       bool
		giveUp          bool
		mixed           bool
		unowned         bool
		readyAfterPause bool
		want            int
	}{
		{name: "no automatic release", state: supervise.StateIdle},
		{name: "completed named release", recordClaims: "legion-legion-legion-208-architect", roles: "architect", want: 1},
		{name: "legacy release without claim list", roles: "architect", want: 1},
		{name: "record give up", giveUp: true, want: 1},
		{name: "committed release awaits teardown", mark: true},
		{name: "recorded unfinished release awaits teardown", mark: true, recordClaims: "legion-legion-legion-208-architect", roles: "architect"},
		{name: "finishing committed release", mark: true, finish: true, want: 1},
		{name: "finishing recorded release", mark: true, finish: true, recordClaims: "legion-legion-legion-208-architect", roles: "architect", want: 1},
		{name: "failed since its own release", state: supervise.StateFailed, recordClaims: "legion-legion-legion-208-architect", roles: "architect"},
		{name: "retired since its own release", state: supervise.StateRetired, recordClaims: "legion-legion-legion-208-architect", roles: "architect"},
		{name: "mixed idle and failed", state: supervise.StateFailed, recordClaims: "legion-legion-legion-208-implementer", roles: "implementer", mixed: true, want: 1},
		{name: "mixed idle and retired", state: supervise.StateRetired, recordClaims: "legion-legion-legion-208-implementer", roles: "implementer", mixed: true, want: 1},
		{name: "unowned release does not retry failure", state: supervise.StateFailed, unowned: true},
		{name: "unowned release does not retry retirement", state: supervise.StateRetired, unowned: true},
		{name: "other named claim is not provenance", recordClaims: "legion-legion-legion-208-implementer", roles: "implementer"},
		{name: "operator hold", by: supervise.SuspendedByOperator, roles: "architect"},
		{name: "controller hold", by: supervise.SuspendedByController, roles: "architect"},
		{name: "pause stop with no later authority gate", pauseStop: true, roles: "architect"},
		{name: "unowned release after pause does not erase provenance", pauseStop: true, unowned: true},
		{name: "ready after old pause is an idle release", pauseStop: true, readyAfterPause: true, roles: "architect", want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			state, by := tc.state, tc.by
			if state == "" {
				state = supervise.StateSuspended
			}
			if by == "" && state == supervise.StateSuspended {
				by = supervise.SuspendedByReleased
			}
			rootClaim(t, st, claim.RoleArchitect, state, by)
			if tc.mixed {
				releasedClaim(t, st, claim.RoleImplementer)
			}
			at := time.Now().UTC()
			if tc.roles != "" || tc.recordClaims != "" || tc.unowned {
				if _, _, err := st.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue, Generation: 1,
					Roles: stringsForRecovery(tc.roles), Claims: stringsForRecovery(tc.recordClaims), At: at}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.giveUp {
				if _, err := st.Pool().Exec(ctx, `insert into pod_release_give_ups (project,issue,issue_release_id,at) values ('legion',$1,999,$2)`, rootIssue, at); err != nil {
					t.Fatal(err)
				}
			}
			if tc.mark {
				markRelease(t, st, 18, 20, 22, 0, claim.RoleArchitect)
				if _, err := st.Pool().Exec(ctx, `update issue_releases set committed = true where issue = $1`, rootIssue); err != nil {
					t.Fatal(err)
				}
			}
			if tc.pauseStop {
				var pause int64
				if err := st.Pool().QueryRow(ctx, `insert into project_pauses (project,began_at,by_kind,reason) values ('LEGION',$1,'operator','test') returning id`, at.Add(-time.Hour)).Scan(&pause); err != nil {
					t.Fatal(err)
				}
				if _, err := st.Pool().Exec(ctx, `insert into project_pause_stops (pause_id,project,claim,issue,role,asked_at,ended_at,ended_as,launch_owed)
					values ($1,'LEGION',$2,$3,'architect',$4,$4,'stopped',false)`, pause, string(rootToken(claim.RoleArchitect)), rootIssue, at.Add(-time.Minute)); err != nil {
					t.Fatal(err)
				}
				if _, err := st.Pool().Exec(ctx, `update project_pauses set ended_at = $2, ended_by_kind = 'operator', ended_by_session = '' where id = $1`, pause, at.Add(-30*time.Second)); err != nil {
					t.Fatal(err)
				}
				if tc.readyAfterPause {
					if _, err := st.Pool().Exec(ctx, `update claims set last_ready = $2 where token = $1`, string(rootToken(claim.RoleArchitect)), at); err != nil {
						t.Fatal(err)
					}
				}
			}
			queued, err := st.RecoverIssueRelease(ctx, "legion", rootIssue, tc.finish, at,
				func(ctx context.Context, tx pgx.Tx, c supervise.Claim, run IssueRun, held int64) (IdleReleaseRow, bool, error) {
					row, err := resumeRow(c.Token, c.Role, run, DroppedWake{})
					return row, true, err
				})
			if err != nil || queued != tc.want {
				t.Fatalf("recovery queued %d, %v; want %d", queued, err, tc.want)
			}
			if got := len(startRows(t, st)); got != tc.want {
				t.Fatalf("durable starts = %d, want %d", got, tc.want)
			}
		})
	}
}

func stringsForRecovery(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

func TestHistoricalReleaseRecoveryKeepsTheMarkWhenItsDebtFails(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	releasedClaim(t, st, claim.RoleArchitect)
	markRelease(t, st, 18, 20, 22, 0, claim.RoleArchitect)
	if _, err := st.Pool().Exec(ctx, `update issue_releases set committed = true where issue = $1`, rootIssue); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("the durable start could not be written")
	err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := st.RecoverIssueRelease(ctx, "legion", rootIssue, true, time.Now(),
			func(context.Context, pgx.Tx, supervise.Claim, IssueRun, int64) (IdleReleaseRow, bool, error) {
				return IdleReleaseRow{}, false, refused
			})
		if err != nil {
			return err
		}
		return st.ClearIssueRelease(ctx, "legion", rootIssue)
	})
	if !errors.Is(err, refused) || !releaseMarked(t, st) || len(startRows(t, st)) != 0 {
		t.Fatalf("failed recovery = %v, marked %t, starts %v", err, releaseMarked(t, st), startRows(t, st))
	}
}

func TestHistoricalUncommittedRecoveryIncludesAnUnlistedStop(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	rootClaim(t, st, claim.RoleArchitect, supervise.StateIdle, "")
	_, _, _ = releaseThroughTheStore(t, st, rootIssue)
	releasedClaim(t, st, claim.RoleArchitect)
	cancelled, err := st.CancelIssueRelease(ctx, "legion", rootIssue, resumeRow, record.OutOfWorkflow, ReleaseCancelPause{At: time.Now()})
	if err != nil || !slices.Equal(cancelled.Resumed, []claim.Role{claim.RoleArchitect}) || releaseMarked(t, st) {
		t.Fatalf("cancel = %+v, %v; mark = %t", cancelled, err, releaseMarked(t, st))
	}
}

func TestHistoricalReleaseRecoverySurvivesRestartBeforeItsStart(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	releasedClaim(t, st, claim.RoleArchitect)
	at := time.Now().UTC()
	if _, _, err := st.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue, Generation: 1, Roles: []string{"architect"},
		Claims: []string{string(rootToken(claim.RoleArchitect))}, At: at}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `update claims set session = 'kept-session', serving_generation = 1 where token = $1`, string(rootToken(claim.RoleArchitect))); err != nil {
		t.Fatal(err)
	}
	row := func(ctx context.Context, tx pgx.Tx, c supervise.Claim, run IssueRun, held int64) (IdleReleaseRow, bool, error) {
		r, err := resumeRow(c.Token, c.Role, run, DroppedWake{})
		return r, true, err
	}
	if count, err := st.RecoverIssueRelease(ctx, "legion", rootIssue, false, at, row); err != nil || count != 1 {
		t.Fatalf("first recovery = %d, %v", count, err)
	}
	reopened, err := Open(ctx, st.Pool().Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if count, err := reopened.RecoverIssueRelease(ctx, "legion", rootIssue, false, at, row); err != nil || count != 0 {
		t.Fatalf("restarted recovery = %d, %v", count, err)
	}
	if got := startRows(t, reopened); !slices.Equal(got, []string{"architect"}) {
		t.Fatalf("starts after restart = %v", got)
	}
	c, _, err := reopened.ClaimOfProject(ctx, "legion", rootToken(claim.RoleArchitect))
	if err != nil || c.Session != "kept-session" || !c.Released() || c.ServingGeneration != 1 {
		t.Fatalf("claim after recovery = %+v, %v", c, err)
	}
}

func TestHistoricalReleaseRecoveryRecordsAPauseHeldLaunch(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	releasedClaim(t, st, claim.RoleArchitect)
	at := time.Now().UTC()
	if _, _, err := st.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue, Generation: 1, Roles: []string{"architect"}, At: at}); err != nil {
		t.Fatal(err)
	}
	var pause int64
	if err := st.Pool().QueryRow(ctx, `insert into project_pauses (project,began_at,by_kind,reason) values ('LEGION',$1,'operator','held') returning id`, at).Scan(&pause); err != nil {
		t.Fatal(err)
	}
	count, err := st.RecoverIssueRelease(ctx, "legion", rootIssue, false, at,
		func(ctx context.Context, tx pgx.Tx, c supervise.Claim, run IssueRun, held int64) (IdleReleaseRow, bool, error) {
			if held != pause {
				t.Fatalf("held pause = %d, want %d", held, pause)
			}
			built, err := record.NewOutboxRow(rootIssue, record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: c.Role,
				Generation: run.StartOf(rootIssue, c.Role), Pause: held, WakeKind: "pause"}, at)
			return IdleReleaseRow{Kind: string(built.Kind), Payload: built.Payload}, true, err
		})
	if err != nil || count != 1 {
		t.Fatalf("held recovery = %d, %v", count, err)
	}
	var debts int
	if err := st.Pool().QueryRow(ctx, `select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and ended_as = 'stopped' and launch_owed`, pause, string(rootToken(claim.RoleArchitect))).Scan(&debts); err != nil {
		t.Fatal(err)
	}
	if debts != 1 {
		t.Fatalf("pause launch debts = %d", debts)
	}
	var heldWakes int
	if err := st.Pool().QueryRow(ctx, `select count(*) from pod_resumes where pause_id = $1 and claim = $2 and release_id = 0`, pause, string(rootToken(claim.RoleArchitect))).Scan(&heldWakes); err != nil {
		t.Fatal(err)
	}
	if heldWakes != 1 {
		t.Fatalf("held wakes = %d", heldWakes)
	}
}

func TestHistoricalReleaseRecoveryRejectsIncompleteRequests(t *testing.T) {
	t.Parallel()
	st := &Store{}
	if _, err := st.RecoverIssueRelease(context.Background(), "", rootIssue, false, time.Now(), nil); err == nil {
		t.Fatal("an incomplete recovery request reached the store")
	}
}
