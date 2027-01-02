package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

var (
	releaseStart  = time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC)
	releaseBound  = releaseStart.Add(releaseLength)
	releaseLength = 30 * time.Minute
)

func atReleaseStart() time.Time { return releaseStart }

func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("decode %s: %v", a, err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return reflect.DeepEqual(x, y)
}

func seedProjectClaim(t *testing.T, st *Store, project, issue string, role claim.Role, state supervise.ClaimState) claim.Token {
	t.Helper()
	token := claim.ControllerToken(project)
	tree := ""
	if role != claim.RoleController {
		var err error
		if token, err = claim.NewToken(project, issue, role); err != nil {
			t.Fatal(err)
		}
		tree = "LEGION-208"
	}
	if _, err := st.PutClaim(context.Background(), supervise.Claim{Token: token, Project: project, Tree: tree, Issue: issue,
		Role: role, Generation: 1, Session: "ses-" + string(token), State: state}); err != nil {
		t.Fatalf("seed the claim %s: %v", token, err)
	}
	return token
}

func queueReleaseRow(t *testing.T, st *Store, issue, kind, payload string) int64 {
	t.Helper()
	var id int64
	if err := st.Pool().QueryRow(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3, 0, now(), '') returning id`, kind, issue, payload).Scan(&id); err != nil {
		t.Fatalf("queue the %s row of %s: %v", kind, issue, err)
	}
	return id
}

func outboxIDs(t *testing.T, st *Store) []int64 {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(), `select id from outbox order by id`)
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("read the outbox: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	return ids
}

func faultedStore(t *testing.T, st *Store) (*Store, *testdb.CommitFault) {
	t.Helper()
	dsn, fault := testdb.CommitFaults(t, st.Pool().Config().ConnString())
	faulted, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store through the fault proxy: %v", err)
	}
	faulted.Pool().UseProject(testProject)
	t.Cleanup(faulted.Close)
	return faulted, fault
}

func TestStartProjectReleaseKeepsTheQueuedRowsAndAnswersItsStopSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)

	running := []struct {
		issue string
		role  claim.Role
		state supervise.ClaimState
	}{
		{"LEGION-208", claim.RoleArchitect, supervise.StateIdle},
		{"LEGION-208", claim.RoleImplementer, supervise.StateWorking},
		{"LEGION-209", claim.RoleTester, supervise.StateLaunching},
		{"LEGION-209", claim.RoleArchitect, supervise.StateShimConnected},
		{"LEGION-210", claim.RolePlanner, supervise.StateRegistered},
		{"LEGION-211", claim.RoleImplementer, supervise.StateReady},
		{"", claim.RoleController, supervise.StateReady},
		{"OTHER-1", claim.RoleTester, supervise.StateWorking},
	}
	want := map[claim.Token]ProjectReleaseClaim{}
	for _, c := range running {
		token := seedProjectClaim(t, st, "legion", c.issue, c.role, c.state)
		tree := "LEGION-208"
		if c.role == claim.RoleController {
			tree = ""
		}
		want[token] = ProjectReleaseClaim{Token: token, Tree: tree, Issue: c.issue, Role: c.role, Session: "ses-" + string(token), State: c.state, Generation: 1}
	}
	seedProjectClaim(t, st, "legion", "LEGION-209", claim.RoleReviewer, supervise.StateQueued)
	seedProjectClaim(t, st, "legion", "LEGION-210", claim.RoleMerger, supervise.StateFailed)
	seedProjectClaim(t, st, "legion", "LEGION-210", claim.RoleTester, supervise.StateQueued)
	seedProjectClaim(t, st, "legion", "LEGION-211", claim.RoleReviewer, supervise.StateQueued)
	seedProjectClaim(t, st, "other", "OTHER-1", claim.RoleImplementer, supervise.StateWorking)

	notice := queueReleaseRow(t, st, "LEGION-209", "notice", `{}`)
	start := queueReleaseRow(t, st, "LEGION-209", "supervise", `{"op":"start","tree":"LEGION-208","role":"tester","generation":3}`)
	closeRow := queueReleaseRow(t, st, "LEGION-211", "issue_suspend",
		`{"tree":"LEGION-208","generation":2,"treeGeneration":1}`)
	otherClose := queueReleaseRow(t, st, "OTHER-1", "issue_suspend",
		`{"tree":"OTHER-1","generation":1,"treeGeneration":1}`)

	release, stop, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
	if err != nil {
		t.Fatalf("StartProjectRelease: %v", err)
	}

	t.Run("the record", func(t *testing.T) {
		if release.ID <= 0 || release.Project != "legion" || !release.StartedAt.Equal(releaseStart) || !release.BoundAt.Equal(releaseBound) {
			t.Fatalf("the record = %+v, want the project's release started at %s and bound at %s", release, releaseStart, releaseBound)
		}
		if !release.FinishedAt.IsZero() || !release.EndedAt.IsZero() || release.EndedBy != "" || string(release.Result) != "{}" {
			t.Fatalf("the record = %+v, want it unfinished, unended and with the empty result", release)
		}
		read, found, err := st.ReadProjectRelease(ctx, "legion")
		if err != nil || !found || read.ID != release.ID {
			t.Fatalf("ReadProjectRelease = %+v, %t, %v; want the release just recorded", read, found, err)
		}
	})

	t.Run("the queued rows", func(t *testing.T) {
		if got, wantIDs := outboxIDs(t, st), []int64{notice, start, closeRow, otherClose}; !slices.Equal(got, wantIDs) {
			t.Fatalf("outbox rows after the start = %v, want %v: the start of a release deletes no queued row", got, wantIDs)
		}
	})

	t.Run("the stop set", func(t *testing.T) {
		if len(stop) != len(want) {
			t.Fatalf("stop set = %+v, want the %d running or starting claims of the project", stop, len(want))
		}
		if !slices.IsSortedFunc(stop, func(a, b ProjectReleaseClaim) int { return strings.Compare(string(a.Token), string(b.Token)) }) {
			t.Fatalf("stop set = %+v, want it in token order", stop)
		}
		for _, got := range stop {
			if got != want[got.Token] {
				t.Fatalf("stop set member %+v, want %+v", got, want[got.Token])
			}
		}
	})
}

func TestStartProjectReleaseRefusesAReleaseItCouldNotCarryOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	if _, _, err := st.StartProjectRelease(ctx, "", atReleaseStart, releaseLength); err == nil {
		t.Fatal("a release with no Dispatch key was recorded")
	}
	if err := st.PauseRefusesProjectReleaseFrom(ctx, "", 1); err == nil {
		t.Fatal("the pause's read of a release with no Dispatch key answered no refusal")
	}
	if _, _, err := st.StartProjectReleaseFromPause(ctx, "", 1, atReleaseStart, releaseLength); err == nil {
		t.Fatal("a release from a pause with no Dispatch key was recorded")
	}
	if _, _, err := st.StartProjectRelease(ctx, "LEGION", nil, releaseLength); err == nil {
		t.Fatal("a release with no clock was recorded")
	}
	if _, _, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, -time.Second); err == nil {
		t.Fatal("a release bound before its start was recorded")
	}
	if _, found, err := st.ReadProjectRelease(ctx, "legion"); err != nil || found {
		t.Fatalf("ReadProjectRelease after the refusals = %t, %v; want no release", found, err)
	}
}

func TestAProjectReleaseStartWhoseCommitReplyIsLostAnswersTheRunThatCommitted(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	token := seedProjectClaim(t, st, "legion", "LEGION-208", claim.RoleImplementer, supervise.StateWorking)
	faulted, fault := faultedStore(t, st)

	fired := fault.Cut("insert into project_releases", testdb.CutAfterCommitRefusing)
	fault.PassAgainAfter(fired)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	release, stop, err := faulted.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
	testdb.Met(t, fired)
	if err != nil {
		t.Fatalf("the start whose commit landed and whose reply was lost = %v, want nil", err)
	}
	read, found, err := st.ReadProjectRelease(context.Background(), "legion")
	if err != nil || !found || read.ID != release.ID || !read.Runs() {
		t.Fatalf("the project's newest release = %+v, %t, %v; want the running release %d the start answered", read, found, err, release.ID)
	}
	var records int
	if err := st.Pool().QueryRow(context.Background(), `select count(*) from project_releases where project = 'legion'`).Scan(&records); err != nil || records != 1 {
		t.Fatalf("the project holds %d release records (%v), want the one of the run that committed", records, err)
	}
	want := ProjectReleaseClaim{Token: token, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
		Session: "ses-" + string(token), State: supervise.StateWorking, Generation: 1}
	if len(stop) != 1 || stop[0] != want {
		t.Fatalf("stop set = %+v, want %+v alone", stop, want)
	}
}

func TestAProjectReleaseStartRunAgainCountsItsBoundFromTheRunThatCommitted(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	faulted, fault := faultedStore(t, st)

	var reads []time.Time
	clock := func() time.Time {
		at := releaseStart.Add(time.Duration(len(reads)) * time.Minute)
		reads = append(reads, at)
		return at
	}
	fired := fault.Cut("insert into project_releases", testdb.CutBeforeCommit)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	release, _, err := faulted.StartProjectRelease(ctx, "LEGION", clock, releaseLength)
	testdb.Met(t, fired)
	if err != nil {
		t.Fatalf("the start whose first run's commit never reached the server = %v, want nil", err)
	}
	read, found, err := st.ReadProjectRelease(context.Background(), "legion")
	if err != nil || !found || read.ID != release.ID {
		t.Fatalf("the project's newest release = %+v, %t, %v; want the release %d the start answered", read, found, err, release.ID)
	}
	committed := releaseStart.Add(time.Minute)
	for _, got := range []struct {
		name    string
		release ProjectRelease
	}{{"the start's answer", release}, {"the record", read}} {
		if !got.release.StartedAt.Equal(committed) {
			t.Fatalf("%s started at %s, want %s, the start the run that committed read (the clock read %v)",
				got.name, got.release.StartedAt, committed, reads)
		}
		if bound := got.release.BoundAt.Sub(got.release.StartedAt); bound != releaseLength {
			t.Fatalf("%s is bound %s after its start, want the whole bound of %s", got.name, bound, releaseLength)
		}
	}
	var records int
	if err := st.Pool().QueryRow(context.Background(), `select count(*) from project_releases where project = 'legion'`).Scan(&records); err != nil || records != 1 {
		t.Fatalf("the project holds %d release records (%v), want the one of the run that committed", records, err)
	}
}

func TestAProjectReleasesRecordGrowsFinishesAndEndsAtTheBoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	if _, found, err := st.ReadProjectRelease(ctx, "legion"); err != nil || found {
		t.Fatalf("ReadProjectRelease of a project that never released = %t, %v; want none", found, err)
	}
	earlier, _, err := st.StartProjectRelease(ctx, "LEGION", func() time.Time { return releaseStart.Add(-time.Hour) }, releaseLength)
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := st.StartProjectRelease(ctx, "OTHER", atReleaseStart, releaseLength)
	if err != nil {
		t.Fatal(err)
	}
	release, _, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
	if err != nil {
		t.Fatal(err)
	}

	growing := json.RawMessage(`{"sandboxes":[{"name":"legion-legion-208","outcome":"deleted_clean"}]}`)
	if err := st.RecordProjectRelease(ctx, release.ID, growing); err != nil {
		t.Fatalf("RecordProjectRelease: %v", err)
	}
	read, found, err := st.ReadProjectRelease(ctx, "legion")
	if err != nil || !found || read.ID != release.ID || !sameJSON(t, read.Result, growing) || !read.FinishedAt.IsZero() {
		t.Fatalf("the newest release after a record = %+v, %t, %v; want release %d running with the result recorded", read, found, err, release.ID)
	}

	finishedAt := releaseStart.Add(12 * time.Minute)
	last := json.RawMessage(`{"sandboxes":[{"name":"legion-legion-208","outcome":"deleted_clean"}],"claims":[]}`)
	if err := st.FinishProjectRelease(ctx, release.ID, last, finishedAt); err != nil {
		t.Fatalf("FinishProjectRelease: %v", err)
	}
	read, _, err = st.ReadProjectRelease(ctx, "legion")
	if err != nil || !read.FinishedAt.Equal(finishedAt) || !sameJSON(t, read.Result, last) || !read.EndedAt.IsZero() {
		t.Fatalf("the release after its finish = %+v, %v; want it finished at %s with its last result and unended", read, err, finishedAt)
	}
	if err := st.RecordProjectRelease(ctx, release.ID, growing); err == nil {
		t.Fatal("a result recorded after the finish was taken")
	}
	if err := st.FinishProjectRelease(ctx, release.ID, last, finishedAt); !errors.Is(err, ErrNoUnfinishedProjectRelease) {
		t.Fatalf("a second finish = %v, want it refused as no unfinished release", err)
	}
	if err := st.RecordProjectRelease(ctx, release.ID+100, growing); err == nil {
		t.Fatal("a result of a release no row holds was taken")
	}

	bootAt := releaseStart.Add(time.Hour)
	ended, err := st.EndProjectReleasesAtBoot(ctx, "legion", bootAt)
	if err != nil || ended != 2 {
		t.Fatalf("EndProjectReleasesAtBoot = %d, %v; want both of the project's releases ended", ended, err)
	}
	read, _, err = st.ReadProjectRelease(ctx, "legion")
	if err != nil || read.ID != release.ID || !read.EndedAt.Equal(bootAt) || read.EndedBy != ProjectReleaseEndedByBoot || !sameJSON(t, read.Result, last) {
		t.Fatalf("the release after the boot = %+v, %v; want it ended by the boot at %s with its result kept", read, err, bootAt)
	}
	var earlierEnded ProjectReleaseEnder
	if err := st.Pool().QueryRow(ctx, `select coalesce(ended_by, '') from project_releases where id = $1`, earlier.ID).Scan(&earlierEnded); err != nil || earlierEnded != ProjectReleaseEndedByBoot {
		t.Fatalf("the earlier release, which never finished, reads ended by %q (%v), want the boot", earlierEnded, err)
	}
	if ended, err := st.EndProjectReleasesAtBoot(ctx, "legion", bootAt.Add(time.Hour)); err != nil || ended != 0 {
		t.Fatalf("a second boot ended %d, %v; want none, since the first boot ended both", ended, err)
	}
	read, _, err = st.ReadProjectRelease(ctx, "legion")
	if err != nil || !read.EndedAt.Equal(bootAt) {
		t.Fatalf("the release after a second boot = %+v, %v; want the first boot's end kept", read, err)
	}
	theOther, _, err := st.ReadProjectRelease(ctx, "other")
	if err != nil || theOther.ID != other.ID || !theOther.EndedAt.IsZero() || theOther.EndedBy != "" {
		t.Fatalf("the other project's release after this project's boot = %+v, %v; want it running, unended", theOther, err)
	}
}

func pauseOf(t *testing.T, st *Store, project string, by PauseActor, at time.Time) Pause {
	t.Helper()
	pause, _, err := st.Pause(context.Background(), PauseRequest{Project: project, By: by, Reason: "the model provider is down", At: at})
	if err != nil {
		t.Fatalf("pause %s: %v", project, err)
	}
	return pause
}

func resumeProject(st *Store, project string, at time.Time) error {
	_, err := st.Resume(context.Background(), ResumeRequest{Project: project, By: PauseActor{Kind: PauseByOperator}, At: at})
	return err
}

func pauseRowOf(t *testing.T, st *Store, id int64) string {
	t.Helper()
	var row string
	if err := st.Pool().QueryRow(context.Background(), `select row_to_json(p)::text from project_pauses p where id = $1`, id).Scan(&row); err != nil {
		t.Fatalf("read the row of pause %d: %v", id, err)
	}
	return row
}

func TestAPauseAndAProjectReleaseAreTakenInEitherOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pausers := map[string]PauseActor{
		"the operator's pause":   {Kind: PauseByOperator},
		"the controller's pause": {Kind: PauseByController, Session: "ses-controller"},
	}
	for name, by := range pausers {
		for _, pausedFirst := range []bool{true, false} {
			order := name + " before the release"
			if !pausedFirst {
				order = name + " during the release"
			}
			t.Run(order, func(t *testing.T) {
				t.Parallel()
				st := migratedStore(t)
				seedPauseClaims(t, st)
				queueReleaseRow(t, st, "LEGION-210", "issue_bundle", `{"tree":"LEGION-208","generation":3,"treeGeneration":1,"role":"tester","closeRoles":["tester"]}`)
				var pause Pause
				if pausedFirst {
					pause = pauseOf(t, st, "LEGION", by, pausedAt)
				}
				release, stop, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
				if err != nil || release.ID == 0 || len(stop) != 3 {
					t.Fatalf("the release = %+v with the stop set %+v, %v; want it recorded with the two running roles and the controller", release, stop, err)
				}
				if !pausedFirst {
					pause = pauseOf(t, st, "LEGION", by, pausedAt)
				}
				if n := pauseCount(t, st, `select count(*) from project_pause_stops`); n != 0 {
					t.Fatalf("the pause asked %d stops, want none", n)
				}
				if n := pauseCount(t, st, `select count(*) from outbox`); n != 1 {
					t.Fatalf("the outbox holds %d rows after the pause and the release, want the queued close check alone", n)
				}
				before := pauseRowOf(t, st, pause.ID)

				var releasing *ProjectReleasingError
				if err := resumeProject(st, "LEGION", pausedAt.Add(time.Minute)); !errors.As(err, &releasing) || releasing.Release.ID != release.ID {
					t.Fatalf("a resume while release %d runs = %v, want a *ProjectReleasingError naming it", release.ID, err)
				}
				if err := st.FinishProjectRelease(ctx, release.ID, json.RawMessage(`{"sandboxes":[],"claims":[]}`), releaseStart.Add(time.Minute)); err != nil {
					t.Fatalf("finish the release: %v", err)
				}
				if ended, err := st.EndProjectReleasesAtBoot(ctx, "legion", releaseStart.Add(2*time.Minute)); err != nil || ended != 1 {
					t.Fatalf("the boot after the finish ended %d releases, %v; want the finished one", ended, err)
				}
				if after := pauseRowOf(t, st, pause.ID); after != before {
					t.Fatalf("the refused resume, the finish and the boot changed the pause:\nbefore %s\nafter  %s", before, after)
				}
				if err := resumeProject(st, "LEGION", pausedAt.Add(time.Hour)); err != nil {
					t.Fatalf("a resume once the release finished = %v, want it taken", err)
				}
				var notPaused *NotPausedError
				if err := resumeProject(st, "LEGION", pausedAt.Add(2*time.Hour)); !errors.As(err, &notPaused) {
					t.Fatalf("a second resume = %v, want no open pause", err)
				}
			})
		}
	}
}

func TestAResumeIsRefusedOnlyByItsOwnProjectsRunningRelease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	pauseOf(t, st, "LEGION", PauseActor{Kind: PauseByOperator}, pausedAt)
	if _, _, err := st.StartProjectRelease(ctx, "OTHER", atReleaseStart, releaseLength); err != nil {
		t.Fatal(err)
	}
	if err := resumeProject(st, "LEGION", pausedAt.Add(time.Minute)); err != nil {
		t.Fatalf("a resume of LEGION while OTHER's release runs = %v, want it taken", err)
	}
}

func TestAReleaseFromAPauseNeedsTheOperatorsOpenPause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	operator := PauseActor{Kind: PauseByOperator}
	for _, tc := range []struct {
		name    string
		pauses  func(t *testing.T, st *Store) (asked, standing int64)
		refused bool
	}{
		{name: "the operator's open pause", pauses: func(t *testing.T, st *Store) (int64, int64) {
			open := pauseOf(t, st, "LEGION", operator, pausedAt)
			return open.ID, open.ID
		}},
		{name: "a pause that ended", refused: true, pauses: func(t *testing.T, st *Store) (int64, int64) {
			ended := pauseOf(t, st, "LEGION", operator, pausedAt)
			if err := resumeProject(st, "LEGION", pausedAt.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			return ended.ID, 0
		}},
		{name: "a pause that another replaced", refused: true, pauses: func(t *testing.T, st *Store) (int64, int64) {
			ended := pauseOf(t, st, "LEGION", operator, pausedAt)
			if err := resumeProject(st, "LEGION", pausedAt.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			return ended.ID, pauseOf(t, st, "LEGION", operator, pausedAt.Add(2*time.Minute)).ID
		}},
		{name: "another project's open pause", refused: true, pauses: func(t *testing.T, st *Store) (int64, int64) {
			return pauseOf(t, st, "OTHER", operator, pausedAt).ID, 0
		}},
		{name: "the controller's open pause", refused: true, pauses: func(t *testing.T, st *Store) (int64, int64) {
			open := pauseOf(t, st, "LEGION", PauseActor{Kind: PauseByController, Session: "ses-controller"}, pausedAt)
			return open.ID, open.ID
		}},
		{name: "no pause at all", refused: true, pauses: func(*testing.T, *Store) (int64, int64) { return 41, 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			asked, standing := tc.pauses(t, st)
			read := st.PauseRefusesProjectReleaseFrom(ctx, "LEGION", asked)
			release, _, started := st.StartProjectReleaseFromPause(ctx, "LEGION", asked, atReleaseStart, releaseLength)
			if !tc.refused {
				if read != nil || started != nil || release.ID == 0 {
					t.Fatalf("the read answered %v and the release %+v, %v; want the release recorded", read, release, started)
				}
				return
			}
			for name, err := range map[string]error{"the read on the pool": read, "the release's transaction": started} {
				var mismatch *PauseMismatchError
				if !errors.As(err, &mismatch) || mismatch.Project != "legion" || mismatch.Asked != asked || mismatch.Standing.ID != standing {
					t.Errorf("%s answered %v (%+v), want a *PauseMismatchError of pause %d with pause %d standing", name, err, mismatch, asked, standing)
				}
			}
			if n := pauseCount(t, st, `select count(*) from project_releases`); n != 0 {
				t.Errorf("the refused release left %d records, want none", n)
			}
		})
	}
}

func TestABootEndsNoReleaseThatStillRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	release, _, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
	if err != nil {
		t.Fatal(err)
	}
	progress := json.RawMessage(`{"sandboxes":[{"name":"legion-legion-208","outcome":"deleted"}]}`)
	if err := st.RecordProjectRelease(ctx, release.ID, progress); err != nil {
		t.Fatal(err)
	}
	for boot := 1; boot <= 2; boot++ {
		ended, err := st.EndProjectReleasesAtBoot(ctx, "legion", releaseBound.Add(time.Duration(boot)*time.Hour))
		if err != nil || ended != 0 {
			t.Fatalf("boot %d ended %d releases, %v; want none while release %d runs", boot, ended, err, release.ID)
		}
		read, found, err := st.ReadProjectRelease(ctx, "legion")
		if err != nil || !found || read.ID != release.ID || !read.Runs() || !sameJSON(t, read.Result, progress) {
			t.Fatalf("the release after boot %d = %+v, %t, %v; want release %d running with the result it had", boot, read, found, err, release.ID)
		}
	}
	if err := st.FinishProjectRelease(ctx, release.ID, progress, releaseBound); err != nil {
		t.Fatalf("finish the release after two boots: %v", err)
	}
	if ended, err := st.EndProjectReleasesAtBoot(ctx, "legion", releaseBound.Add(3*time.Hour)); err != nil || ended != 1 {
		t.Fatalf("the boot after the finish ended %d releases, %v; want the finished one", ended, err)
	}
}
