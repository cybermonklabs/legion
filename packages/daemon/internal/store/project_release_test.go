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

// sameJSON is whether a and b encode the same JSON value: the store holds a record as jsonb, which
// keeps the value and not its spacing.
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

// markPodRelease marks a release of issue's pod, which no claim owns, whose rows are first to last.
func markPodRelease(t *testing.T, st *Store, project, issue string, first, last int64) {
	t.Helper()
	if _, err := st.Pool().Exec(context.Background(), `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, kind, marked_at)
		values ($1, $2, 3, $3, $3, $4, 0, '', $5, now())`, project, issue, first, last, releaseKindUnowned); err != nil {
		t.Fatalf("mark the release of %s: %v", issue, err)
	}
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

// A project release's record is written in one transaction with the two things the release reads
// from that same moment, and this case reads all three answers.
//
// The record: the release's id, its project, its start and its bound, unfinished and unended,
// with the empty result.
//
// The take-over of every release of a pod no claim owns that the project has in flight: each mark
// goes, and the rows of that release still queued — an older mark's workspace check and the
// teardown — are finished without acting, while a notice the issue holds inside the mark's range
// and a start queued after it stand. The answer names each release by its issue. The queued
// workspace check of a left pod's close, which writes no mark, is finished too. Another project's
// release and close check are none of this release's, though a claim of this project names that
// project's issue (the operator's spawn of it): only that project's daemon runs the issue's rows
// (claim.KeyOfProject). A release of this project on another project's issue, marked before
// insertOutboxRow refused a row keyed so, is taken over whole, its workspace check with it, though
// that check's key is not the project's.
//
// The stop set: every claim of the project stored in a state whose process is up or coming up,
// launching through idle, the controller's and the one on another project's issue among them, with
// its tree, issue, role, session and state, in token order — and none that is queued or failed, and
// none of another project.
func TestStartProjectReleaseTakesOverThePodReleasesAndAnswersItsStopSet(t *testing.T) {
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
		// The operator's spawn of another project's issue, made under this project's token: a claim
		// of the project, so the release stops it, whatever issue it names.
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

	// A release of LEGION-209's pod marked before this release, whose workspace check is still
	// queued: the check, a notice another transaction numbered inside its range, and the teardown.
	// A start of LEGION-209 queued after it is none of its rows.
	check := queueReleaseRow(t, st, "LEGION-209", "issue_bundle", `{"tree":"LEGION-208","generation":3,"treeGeneration":1,"role":"tester"}`)
	notice := queueReleaseRow(t, st, "LEGION-209", "notice", `{}`)
	teardown := queueReleaseRow(t, st, "LEGION-209", "issue_release", `{"tree":"LEGION-208","generation":3,"treeGeneration":1}`)
	markPodRelease(t, st, "legion", "LEGION-209", check, teardown)
	start := queueReleaseRow(t, st, "LEGION-209", "supervise", `{"op":"start","tree":"LEGION-208","role":"tester","generation":3}`)
	// The release of LEGION-210's pod: its teardown alone.
	unowned := queueReleaseRow(t, st, "LEGION-210", "issue_release", `{"tree":"LEGION-208","generation":3,"treeGeneration":1}`)
	markPodRelease(t, st, "legion", "LEGION-210", unowned, unowned)
	// A release of OTHER-2 under this project's token (the operator's spawn of another project's
	// issue), written before insertOutboxRow refused a row keyed by another project's issue: its
	// workspace check and its teardown. The check's key is not the project's, so only the delete
	// of the mark's own rows finishes it.
	otherCheck := queueReleaseRow(t, st, "OTHER-2", "issue_bundle", `{"tree":"OTHER-2","generation":3,"treeGeneration":1,"role":"architect"}`)
	otherTeardown := queueReleaseRow(t, st, "OTHER-2", "issue_release", `{"tree":"OTHER-2","generation":3,"treeGeneration":1}`)
	markPodRelease(t, st, "legion", "OTHER-2", otherCheck, otherTeardown)
	// Another project's release.
	otherRow := queueReleaseRow(t, st, "OTHER-1", "issue_release", `{"tree":"OTHER-1","generation":1,"treeGeneration":1}`)
	markPodRelease(t, st, "other", "OTHER-1", otherRow, otherRow)
	// The workspace check of the close of LEGION-211's pod, whose issue left the workflow, and one
	// of another project's: a close writes no mark (the daemon's leftPodCloseRows).
	closeCheck := queueReleaseRow(t, st, "LEGION-211", "issue_bundle",
		`{"tree":"LEGION-208","generation":2,"treeGeneration":1,"role":"implementer","closeRoles":["implementer"]}`)
	otherClose := queueReleaseRow(t, st, "OTHER-1", "issue_bundle",
		`{"tree":"OTHER-1","generation":1,"treeGeneration":1,"role":"implementer","closeRoles":["implementer"]}`)

	release, takenOver, stop, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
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

	t.Run("the take-over of the pod releases in flight", func(t *testing.T) {
		if wantTaken := []TakenOverIdleRelease{{Issue: "LEGION-209"}, {Issue: "LEGION-210"}, {Issue: "OTHER-2"}}; !slices.Equal(takenOver, wantTaken) {
			t.Fatalf("taken over %+v, want %+v", takenOver, wantTaken)
		}
		var marks []string
		rows, err := st.Pool().Query(ctx, `select project || '/' || issue from issue_releases order by project, issue`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var mark string
			if err := rows.Scan(&mark); err != nil {
				t.Fatal(err)
			}
			marks = append(marks, mark)
		}
		rows.Close()
		if !slices.Equal(marks, []string{"other/OTHER-1"}) {
			t.Fatalf("marks after the take-over = %v, want the other project's alone", marks)
		}
		if got, wantIDs := outboxIDs(t, st), []int64{notice, start, otherRow, otherClose}; !slices.Equal(got, wantIDs) {
			t.Fatalf("outbox rows after the take-over = %v, want the notice %d, the later start %d and the other project's rows %d and %d (the releases' rows %d, %d and %d, OTHER-2's check %d and teardown %d and the close check %d gone)",
				got, notice, start, otherRow, otherClose, check, teardown, unowned, otherCheck, otherTeardown, closeCheck)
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

// A release's start refuses a release with no Dispatch key, which spells no claim token
// (claim.ProjectToken), one with no clock to read its start from and one bound before it starts,
// and writes nothing for any of them; the pause's read refuses a release with no Dispatch key too.
func TestStartProjectReleaseRefusesAReleaseItCouldNotCarryOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	if _, _, _, err := st.StartProjectRelease(ctx, "", atReleaseStart, releaseLength); err == nil {
		t.Fatal("a release with no Dispatch key was recorded")
	}
	if err := st.PauseRefusesProjectRelease(ctx, ""); err == nil {
		t.Fatal("the pause's read of a release with no Dispatch key answered no refusal")
	}
	if _, _, _, err := st.StartProjectRelease(ctx, "LEGION", nil, releaseLength); err == nil {
		t.Fatal("a release with no clock was recorded")
	}
	if _, _, _, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, -time.Second); err == nil {
		t.Fatal("a release bound before its start was recorded")
	}
	if _, found, err := st.ReadProjectRelease(ctx, "legion"); err != nil || found {
		t.Fatalf("ReadProjectRelease after the refusals = %t, %v; want no release", found, err)
	}
}

// A release's start runs until one run commits (pg.UntilCommitted). A run whose commit landed
// while its reply was lost, and whose outcome the store could not say until it answered again,
// answers nil once the store says it committed, with that run's record, take-over and stop set,
// and its record is the project's one. The negative control is plain Transact: the start answers
// pg.ErrCommitOutcomeUnknown.
func TestAProjectReleaseStartWhoseCommitReplyIsLostAnswersTheRunThatCommitted(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	token := seedProjectClaim(t, st, "legion", "LEGION-208", claim.RoleImplementer, supervise.StateWorking)
	teardown := queueReleaseRow(t, st, "LEGION-210", "issue_release", `{"tree":"LEGION-208","generation":3,"treeGeneration":1}`)
	markPodRelease(t, st, "legion", "LEGION-210", teardown, teardown)
	faulted, fault := faultedStore(t, st)

	// The proxy refuses every connection once the reply is lost, so the commit's own read of the
	// outcome fails, and passes them again two seconds later, while the start still waits.
	fired := fault.Cut("insert into project_releases", testdb.CutAfterCommitRefusing)
	fault.PassAgainAfter(fired)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	release, takenOver, stop, err := faulted.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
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
	if !slices.Equal(takenOver, []TakenOverIdleRelease{{Issue: "LEGION-210"}}) {
		t.Fatalf("taken over %+v, want the release of LEGION-210's pod", takenOver)
	}
	want := ProjectReleaseClaim{Token: token, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
		Session: "ses-" + string(token), State: supervise.StateWorking}
	if len(stop) != 1 || stop[0] != want {
		t.Fatalf("stop set = %+v, want %+v alone", stop, want)
	}
}

// A release's start whose first run did not commit runs again (pg.UntilCommitted), and each
// run reads its start from the clock again: the record holds the start the run that committed
// read, and the whole bound counted from it, so a run that did not commit takes nothing of the time
// the asked roles have to push their work. Here the first run's commit never reaches the server,
// which rolls it back, and the clock has moved on a minute when the second run reads it. The
// negative control is a start read once before the first run: the record then holds the first
// run's start, a minute before the run that committed.
func TestAProjectReleaseStartRunAgainCountsItsBoundFromTheRunThatCommitted(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	faulted, fault := faultedStore(t, st)

	// The clock moves on a minute at each read, so the start a run reads tells which run it was.
	var reads []time.Time
	clock := func() time.Time {
		at := releaseStart.Add(time.Duration(len(reads)) * time.Minute)
		reads = append(reads, at)
		return at
	}
	fired := fault.Cut("insert into project_releases", testdb.CutBeforeCommit)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	release, _, _, err := faulted.StartProjectRelease(ctx, "LEGION", clock, releaseLength)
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

// A release's record grows as it acts, finishes once with its last result, and is ended by the
// next boot of its project's daemon and by nothing else: the newest release of the project is
// what a read answers, a write after the finish is refused, and a boot ends every release of its
// project that no boot ended and none of another project's.
func TestAProjectReleasesRecordGrowsFinishesAndEndsAtTheBoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	if _, found, err := st.ReadProjectRelease(ctx, "legion"); err != nil || found {
		t.Fatalf("ReadProjectRelease of a project that never released = %t, %v; want none", found, err)
	}
	earlier, _, _, err := st.StartProjectRelease(ctx, "LEGION", func() time.Time { return releaseStart.Add(-time.Hour) }, releaseLength)
	if err != nil {
		t.Fatal(err)
	}
	other, _, _, err := st.StartProjectRelease(ctx, "OTHER", atReleaseStart, releaseLength)
	if err != nil {
		t.Fatal(err)
	}
	release, _, _, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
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

// A pause of the project refuses a project release before it records anything, naming the pause
// that stands. The refusal reads alike on the pool, where the release asks it before it sets its
// mark, and in the release's own transaction, which then records nothing: no release, and no
// take-over of the release in flight. Once the resume has ended the pause, the release is
// recorded.
func TestAProjectReleaseIsRefusedWhileItsProjectIsPaused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	seedPauseClaims(t, st)
	paused, _ := pauseLegion(t, st, pausedAt)
	markPodRelease(t, st, "legion", "LEGION-210", 1, 1)

	for name, refused := range releaseRefusedBy(t, st, "LEGION") {
		if refused.Project != "legion" || refused.Pause.ID != paused.ID {
			t.Fatalf("%s refused %+v, want legion's pause %d", name, refused, paused.ID)
		}
	}
	if n := pauseCount(t, st, `select count(*) from project_releases`); n != 0 {
		t.Fatalf("the refused release left %d records, want none", n)
	}
	if n := pauseCount(t, st, `select count(*) from issue_releases where issue = 'LEGION-210'`); n != 1 {
		t.Fatalf("the refused release took over the release in flight (%d marks left), want it untouched", n)
	}

	if _, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator}, At: pausedAt.Add(time.Minute)}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if err := st.PauseRefusesProjectRelease(ctx, "LEGION"); err != nil {
		t.Fatalf("the read once the resume ended the pause = %v, want no refusal", err)
	}
	release, _, _, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
	if err != nil || release.ID == 0 {
		t.Fatalf("the release once the resume ended the pause = %+v, %v; want it recorded", release, err)
	}
}

// releaseRefusedBy is the refusal of a project release of dispatchProject, the project's Dispatch
// key, by the name of each read that answers it: the read on the pool, which the release asks
// before it sets its mark, and the release's own transaction. A read that answers anything but a
// *ProjectPausedError fails the test.
func releaseRefusedBy(t *testing.T, st *Store, dispatchProject string) map[string]*ProjectPausedError {
	t.Helper()
	ctx := context.Background()
	refusals := map[string]*ProjectPausedError{}
	for name, read := range map[string]func() error{
		"the read on the pool": func() error { return st.PauseRefusesProjectRelease(ctx, dispatchProject) },
		"the release's transaction": func() error {
			_, _, _, err := st.StartProjectRelease(ctx, dispatchProject, atReleaseStart, releaseLength)
			return err
		},
	} {
		var refused *ProjectPausedError
		if err := read(); !errors.As(err, &refused) {
			t.Fatalf("%s of a release of %s = %v, want a *ProjectPausedError", name, dispatchProject, err)
		}
		refusals[name] = refused
	}
	return refusals
}

// While a project release runs — recorded, not finished and not ended
// by a boot — a pause is refused with a *ProjectReleasingError naming the release, and writes
// nothing: no pause, no stop and no `pause_stop` row of the live roles. A pause is taken once the
// release has finished, and once a boot ended a release that had not.
func TestAPauseIsRefusedWhileAProjectReleaseRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, end := range []struct {
		name string
		end  func(st *Store, id int64) error
	}{
		{"finished", func(st *Store, id int64) error {
			return st.FinishProjectRelease(ctx, id, json.RawMessage(`{"sandboxes":[],"claims":[]}`), releaseStart.Add(time.Minute))
		}},
		{"ended by a boot", func(st *Store, _ int64) error {
			_, err := st.EndProjectReleasesAtBoot(ctx, "legion", releaseStart.Add(time.Minute))
			return err
		}},
	} {
		t.Run(end.name, func(t *testing.T) {
			st := migratedStore(t)
			seedPauseClaims(t, st)
			release, _, _, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
			if err != nil {
				t.Fatalf("record the release: %v", err)
			}
			_, _, err = st.Pause(ctx, PauseRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator},
				Reason: "the model provider is down", At: pausedAt, StopRow: pauseStopRow, Notice: pauseNoticeRow(record.ProjectPausedNotice)})
			var releasing *ProjectReleasingError
			if !errors.As(err, &releasing) || releasing.Release.ID != release.ID || !strings.Contains(err.Error(), "runs") {
				t.Fatalf("a pause while release %d runs = %v, want a *ProjectReleasingError naming it", release.ID, err)
			}
			for _, table := range []string{"project_pauses", "project_pause_stops", "outbox"} {
				if n := pauseCount(t, st, `select count(*) from `+table); n != 0 {
					t.Fatalf("the refused pause left %d rows of %s, want none", n, table)
				}
			}

			if err := end.end(st, release.ID); err != nil {
				t.Fatalf("end the release: %v", err)
			}
			pause, stops := pauseLegion(t, st, pausedAt.Add(time.Hour))
			if pause.ID == 0 || len(stops) != 3 {
				t.Fatalf("the pause once the release %s = %+v asking %d stops, want it taken and the two live roles and the controller asked", end.name, pause, len(stops))
			}
		})
	}
}
