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
	"github.com/sjawhar/legion/daemon/internal/record"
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
		Role: role, TreeEpoch: 1, Generation: 1, Session: "ses-" + string(token), State: state}); err != nil {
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

func TestStartProjectReleaseFinishesTheQueuedCloseChecksAndAnswersItsStopSet(t *testing.T) {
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
		want[token] = ProjectReleaseClaim{Token: token, Tree: tree, Issue: c.issue, Role: c.role, Session: "ses-" + string(token), State: c.state}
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
		got, earlier := outboxIDs(t, st), []int64{notice, start, closeRow, otherClose}
		if len(got) != len(earlier)+1 || !slices.Equal(got[:len(earlier)], earlier) {
			t.Fatalf("outbox rows after the start = %v, want all earlier rows %v and one disposition", got, earlier)
		}
		var state, project string
		var episode int64
		if err := st.Pool().QueryRow(ctx, `select payload->>'state', payload->>'project', (payload->>'episode')::bigint
			from outbox where id = $1 and kind = 'release_disposition'`, got[len(earlier)]).Scan(&state, &project, &episode); err != nil ||
			state != "active" || project != "legion" || episode != release.ID {
			t.Fatalf("outbox disposition = %q %q %d (%v), want LEGION's active episode %d", state, project, episode, err, release.ID)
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
		Session: "ses-" + string(token), State: supervise.StateWorking}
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
	if err := st.FinishProjectRelease(ctx, earlier.ID, json.RawMessage(`{}`), releaseStart.Add(-time.Minute)); err != nil {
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

	growing := json.RawMessage(`{"sandboxes":[{"name":"legion-legion-208","outcome":"deleted"}]}`)
	if err := st.RecordProjectRelease(ctx, release.ID, growing); err != nil {
		t.Fatalf("RecordProjectRelease: %v", err)
	}
	read, found, err := st.ReadProjectRelease(ctx, "legion")
	if err != nil || !found || read.ID != release.ID || !sameJSON(t, read.Result, growing) || !read.FinishedAt.IsZero() {
		t.Fatalf("the newest release after a record = %+v, %t, %v; want release %d running with the result recorded", read, found, err, release.ID)
	}

	finishedAt := releaseStart.Add(12 * time.Minute)
	last := json.RawMessage(`{"sandboxes":[{"name":"legion-legion-208","outcome":"deleted"}],"claims":[]}`)
	if err := st.FinishProjectRelease(ctx, release.ID, last, finishedAt); err != nil {
		t.Fatalf("FinishProjectRelease: %v", err)
	}
	read, _, err = st.ReadProjectRelease(ctx, "legion")
	if err != nil || !read.FinishedAt.Equal(finishedAt) || !sameJSON(t, read.Result, last) || read.Runs() || read.State != "completed" {
		t.Fatalf("the release after its finish = %+v, %v; want it completed at %s with its last result", read, err, finishedAt)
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
	interrupted, _, err := st.StartProjectRelease(ctx, "LEGION", func() time.Time { return finishedAt.Add(time.Minute) }, releaseLength)
	if err != nil {
		t.Fatal(err)
	}
	ended, err := st.EndProjectReleasesAtBoot(ctx, "legion", bootAt)
	if err != nil || ended != 1 {
		t.Fatalf("boot ended %d releases, %v; want only the interrupted episode of legion", ended, err)
	}
	read, _, err = st.ReadProjectRelease(ctx, "legion")
	if err != nil || read.ID != interrupted.ID || read.Owner != "operator" || read.State != "suspended" || !read.EndedAt.Equal(bootAt) || read.EndedBy != ProjectReleaseEndedByBoot {
		t.Fatalf("the release after the boot = %+v, %v; want the interrupted episode suspended at %s", read, err, bootAt)
	}
	if ended, err := st.EndProjectReleasesAtBoot(ctx, "legion", bootAt.Add(time.Hour)); err != nil || ended != 0 {
		t.Fatalf("a second boot ended %d, %v; want none", ended, err)
	}
	theOther, _, err := st.ReadProjectRelease(ctx, "other")
	if err != nil || theOther.ID != other.ID || !theOther.Runs() {
		t.Fatalf("OTHER's release after LEGION's boot = %+v, %v; want it still active", theOther, err)
	}
}

func TestAProjectReleaseLeavesTheOpenProjectPauseInPlace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	seedPauseClaims(t, st)
	paused, _ := pauseLegion(t, st, pausedAt)
	release, _, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
	if err != nil || !release.Runs() {
		t.Fatalf("start under a pause = %+v, %v; want an active release", release, err)
	}
	if err := st.FinishProjectRelease(ctx, release.ID, json.RawMessage(`{}`), releaseStart.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, found, err := st.OpenPause(ctx, "LEGION"); err != nil || !found || got.ID != paused.ID {
		t.Fatalf("pause after release: %+v, found=%t, error=%v; want pause %d still open", got, found, err, paused.ID)
	}
}

func TestAPauseIsRefusedWhileAProjectReleaseRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, end := range []struct {
		state string
		end   func(st *Store, id int64) error
	}{
		{"completed", func(st *Store, id int64) error {
			return st.FinishProjectRelease(ctx, id, json.RawMessage(`{"sandboxes":[],"claims":[]}`), releaseStart.Add(time.Minute))
		}},
		{"failed", func(st *Store, id int64) error {
			return st.FinishProjectRelease(ctx, id, json.RawMessage(`{"failure":"could not list the project's pods"}`), releaseStart.Add(time.Minute))
		}},
		{"needs_operator", func(st *Store, id int64) error {
			return st.FinishProjectRelease(ctx, id, json.RawMessage(`{"sandboxes":[{"name":"issue-sandbox","outcome":"left"}]}`), releaseStart.Add(time.Minute))
		}},
		{"suspended", func(st *Store, _ int64) error {
			_, err := st.EndProjectReleasesAtBoot(ctx, "legion", releaseStart.Add(time.Minute))
			return err
		}},
	} {
		t.Run(end.state, func(t *testing.T) {
			st := migratedStore(t)
			seedPauseClaims(t, st)
			release, _, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
			if err != nil {
				t.Fatalf("record the release: %v", err)
			}
			_, _, err = st.Pause(ctx, PauseRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator},
				Reason: "the model provider is down", At: pausedAt, StopRow: pauseStopRow, Notice: pauseNoticeRow(record.ProjectPausedNotice)})
			var releasing *ProjectReleasingError
			if !errors.As(err, &releasing) || releasing.Release.ID != release.ID || !strings.Contains(err.Error(), "runs") {
				t.Fatalf("a pause while release %d runs = %v, want a *ProjectReleasingError naming it", release.ID, err)
			}
			for _, table := range []string{"project_pauses", "project_pause_stops", "outbox where kind <> 'release_disposition'"} {
				if n := pauseCount(t, st, `select count(*) from `+table); n != 0 {
					t.Fatalf("the refused pause left %d rows of %s, want none", n, table)
				}
			}

			if err := end.end(st, release.ID); err != nil {
				t.Fatalf("end the release: %v", err)
			}
			current, found, err := st.ReadProjectRelease(ctx, "legion")
			if err != nil || !found || current.State != end.state || current.Runs() {
				t.Fatalf("the terminal episode = %+v found=%t error=%v, want %q and not running", current, found, err, end.state)
			}
			pause, stops := pauseLegion(t, st, pausedAt.Add(time.Hour))
			if pause.ID == 0 || len(stops) != 3 {
				t.Fatalf("the pause once the release is %s = %+v asking %d stops, want it taken and the two live roles and the controller asked", end.state, pause, len(stops))
			}
		})
	}
}
