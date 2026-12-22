package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

var (
	releaseStart  = time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC)
	releaseBound  = releaseStart.Add(releaseLength)
	releaseLength = 30 * time.Minute
)

func atReleaseStart() time.Time { return releaseStart }

func seedProjectClaim(t *testing.T, st *Store, project, issue string, role claim.Role, state supervise.ClaimState, by supervise.SuspendSource) claim.Token {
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
	if err := st.PutClaim(context.Background(), supervise.Claim{Token: token, Project: project, Tree: tree, Issue: issue,
		Role: role, TreeEpoch: 1, Generation: 1, Session: "ses-" + string(token), State: state, SuspendedBy: by}); err != nil {
		t.Fatalf("seed the claim %s: %v", token, err)
	}
	return token
}

func TestProjectReleaseClaimReadsRequireExclusive(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	const project = "legion"
	live := seedProjectClaim(t, st, project, "LEGION-208", claim.RoleImplementer, supervise.StateWorking, "")
	suspended := seedProjectClaim(t, st, project, "LEGION-209", claim.RoleReviewer, supervise.StateSuspended, supervise.SuspendedByProjectRelease)
	for _, tc := range []struct {
		name string
		want claim.Token
		read func(context.Context, pgx.Tx) ([]claim.Token, error)
	}{
		{"project release stop set", live, func(ctx context.Context, tx pgx.Tx) ([]claim.Token, error) {
			claims, err := projectReleaseStopSet(ctx, tx, project)
			var tokens []claim.Token
			for _, c := range claims {
				tokens = append(tokens, c.Token)
			}
			return tokens, err
		}},
		{"suspended claims", suspended, func(ctx context.Context, tx pgx.Tx) ([]claim.Token, error) {
			claims, err := record.NewStore().SuspendedClaims(ctx, tx, project, supervise.SuspendedByProjectRelease)
			var tokens []claim.Token
			for _, c := range claims {
				tokens = append(tokens, c.Token)
			}
			return tokens, err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, scope := range []treelock.Scope{treelock.ForTrees("LEGION-208"), treelock.Exclusive()} {
				ctx := heldForTest(t, t.Context())
				tx, err := st.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if err := treelock.Take(ctx, tx, scope); err != nil {
					_ = tx.Rollback(ctx)
					t.Fatal(err)
				}
				tokens, err := tc.read(ctx, tx)
				if rollback := tx.Rollback(ctx); rollback != nil {
					t.Fatal(rollback)
				}
				if scope.Kind == treelock.KindExclusive {
					if err != nil || !slices.Equal(tokens, []claim.Token{tc.want}) {
						t.Errorf("exclusive read = %v, %v; want exactly %s", tokens, err, tc.want)
					}
				} else if !errors.Is(err, treelock.ErrNeedsExclusive) || len(tokens) != 0 {
					t.Errorf("shared read = %v, %v; want no claims and ErrNeedsExclusive", tokens, err)
				}
			}
		})
	}
}

func queueReleaseRow(t *testing.T, st *Store, issue, kind, payload string) int64 {
	t.Helper()
	var id int64
	if err := st.Pool().QueryRow(context.Background(), `insert into outbox (kind, lane, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3, $4, 0, now(), '') returning id`, kind, record.LaneOf(record.OutboxKind(kind)), issue, payload).Scan(&id); err != nil {
		t.Fatalf("queue the %s row of %s: %v", kind, issue, err)
	}
	return id
}

func markIdleRelease(t *testing.T, st *Store, project, issue, kind string, first, last int64, suspended ...string) {
	t.Helper()
	role := "architect"
	if kind == releaseKindUnowned {
		role = ""
	}
	if suspended == nil {
		suspended = []string{}
	}
	if _, err := st.Pool().Exec(context.Background(), `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, suspended, kind, marked_at)
		values ($1, $2, 3, $3, $3, $4, 0, $5, $6, $7, now())`, project, issue, first, last, role, suspended, kind); err != nil {
		t.Fatalf("mark the %s release of %s: %v", kind, issue, err)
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
// The take-over of every idle release of the project in flight: each mark goes, and the rows of
// that release still queued — the workspace check, the role stops and the teardown — are finished
// without acting, while a delivery the issue holds inside the mark's range and a start queued after
// it stand, and a claim the idle release had already suspended stays `released`. The answer names
// each release with its issue, its generation, its kind (a quiet pod's, or one no role can use) and
// the roles it had stopped. The queued workspace check of a left pod's close, which writes no mark,
// is finished too. Another project's idle release and close check are none of this release's,
// though a claim of this project names that project's issue (the operator's spawn of it): only that
// project's daemon runs the issue's rows (claim.KeyOfProject). A release of this project on another
// project's issue, marked before insertOutboxRow refused a row keyed so, is taken over whole, its
// workspace check with it, though that check's key is not the project's.
//
// The stop set: every claim of the project stored in a state whose process is up or coming up,
// launching through idle, the controller's and the one on another project's issue among them, with
// its tree, issue, role, session and state, in token order — and none that is queued, suspended,
// failed or retired, and none of another project.
func TestStartProjectReleaseTakesOverTheIdleReleasesAndAnswersItsStopSet(t *testing.T) {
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
		token := seedProjectClaim(t, st, "legion", c.issue, c.role, c.state, "")
		tree := "LEGION-208"
		if c.role == claim.RoleController {
			tree = ""
		}
		want[token] = ProjectReleaseClaim{Token: token, Tree: tree, Issue: c.issue, Role: c.role, Session: "ses-" + string(token), State: c.state}
	}
	released := seedProjectClaim(t, st, "legion", "LEGION-209", claim.RoleReviewer, supervise.StateSuspended, supervise.SuspendedByReleased)
	seedProjectClaim(t, st, "legion", "LEGION-210", claim.RoleMerger, supervise.StateFailed, "")
	seedProjectClaim(t, st, "legion", "LEGION-210", claim.RoleTester, supervise.StateQueued, "")
	seedProjectClaim(t, st, "legion", "LEGION-211", claim.RoleReviewer, supervise.StateRetired, "")
	seedProjectClaim(t, st, "legion", "LEGION-211", claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByOperator)
	seedProjectClaim(t, st, "other", "OTHER-1", claim.RoleImplementer, supervise.StateWorking, "")

	// An idle release of LEGION-209 whose stop of the reviewer has run: its workspace check, the
	// reviewer's stop, a notice another transaction numbered inside its range, the tester's stop
	// and the teardown. A start of LEGION-209 queued after it is none of its rows.
	check := queueReleaseRow(t, st, "LEGION-209", "issue_bundle", `{"tree":"LEGION-208","generation":3,"treeGeneration":1,"role":"tester"}`)
	stopReviewer := queueReleaseRow(t, st, "LEGION-209", "supervise", `{"op":"release","tree":"LEGION-208","role":"reviewer","generation":3}`)
	notice := queueReleaseRow(t, st, "LEGION-209", "notice", `{}`)
	stopTester := queueReleaseRow(t, st, "LEGION-209", "supervise", `{"op":"release","tree":"LEGION-208","role":"tester","generation":3}`)
	teardown := queueReleaseRow(t, st, "LEGION-209", "issue_release", `{"tree":"LEGION-208","generation":3,"treeGeneration":1}`)
	markIdleRelease(t, st, "legion", "LEGION-209", releaseKindIdle, check, teardown, string(released))
	start := queueReleaseRow(t, st, "LEGION-209", "supervise", `{"op":"start","tree":"LEGION-208","role":"tester","generation":3}`)
	// The release of LEGION-210's pod, which no role can use: its teardown alone.
	unowned := queueReleaseRow(t, st, "LEGION-210", "issue_release", `{"tree":"LEGION-208","generation":3,"treeGeneration":1}`)
	markIdleRelease(t, st, "legion", "LEGION-210", releaseKindUnowned, unowned, unowned)
	// An idle release of OTHER-2 under this project's token (the operator's spawn of another
	// project's issue), written before insertOutboxRow refused a row keyed by another project's
	// issue: its workspace check and its teardown. The check's key is not the project's, so only
	// the delete of the mark's own rows finishes it.
	otherCheck := queueReleaseRow(t, st, "OTHER-2", "issue_bundle", `{"tree":"OTHER-2","generation":3,"treeGeneration":1,"role":"architect"}`)
	otherTeardown := queueReleaseRow(t, st, "OTHER-2", "issue_release", `{"tree":"OTHER-2","generation":3,"treeGeneration":1}`)
	markIdleRelease(t, st, "legion", "OTHER-2", releaseKindIdle, otherCheck, otherTeardown)
	// Another project's idle release.
	otherRow := queueReleaseRow(t, st, "OTHER-1", "issue_release", `{"tree":"OTHER-1","generation":1,"treeGeneration":1}`)
	markIdleRelease(t, st, "other", "OTHER-1", releaseKindUnowned, otherRow, otherRow)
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

	t.Run("the take-over of the idle releases in flight", func(t *testing.T) {
		// The release of the pod no role can use (LEGION-210) suspended no role, and OTHER-2's,
		// whose check is still queued, has stopped none yet, so neither names one.
		wantTaken := []TakenOverIdleRelease{
			{Issue: "LEGION-209", Suspended: []claim.Role{claim.RoleReviewer}},
			{Issue: "LEGION-210"},
			{Issue: "OTHER-2"},
		}
		if len(takenOver) != len(wantTaken) {
			t.Fatalf("taken over %+v, want %+v", takenOver, wantTaken)
		}
		for i := range wantTaken {
			if got, want := takenOver[i], wantTaken[i]; got.Issue != want.Issue || !slices.Equal(got.Suspended, want.Suspended) {
				t.Fatalf("taken over %+v, want %+v", takenOver, wantTaken)
			}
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
			t.Fatalf("outbox rows after the take-over = %v, want the notice %d, the later start %d and the other project's rows %d and %d (the release's rows %d, %d, %d, %d and %d, OTHER-2's check %d and teardown %d and the close check %d gone)",
				got, notice, start, otherRow, otherClose, check, stopReviewer, stopTester, teardown, unowned, otherCheck, otherTeardown, closeCheck)
		}
		var by string
		if err := st.Pool().QueryRow(ctx, `select suspended_by from claims where token = $1`, string(released)).Scan(&by); err != nil || by != "released" {
			t.Fatalf("the reviewer the idle release stopped reads suspended by %q (%v), want it left released", by, err)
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

func TestProjectReleaseTakesOverOnlyReadableOutboxRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, issue, kind, payload, opaque string
		marked                             bool
	}{
		{"marked release", "LEGION-209", "issue_release", `{"tree":"LEGION-208","generation":3,"treeGeneration":1}`,
			`{"tree":"LEGION-208","generation":3,"treeGeneration":1,"crit":["future"]}`, true},
		{"unmarked close", "LEGION-211", "issue_bundle",
			`{"tree":"LEGION-208","generation":2,"treeGeneration":1,"role":"implementer","closeRoles":["implementer"]}`,
			`{"tree":"LEGION-208","generation":2,"treeGeneration":1,"role":"implementer","closeRoles":["implementer"],"crit":["future"]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := migratedStore(t)
			readable := queueReleaseRow(t, st, tc.issue, tc.kind, tc.payload)
			opaque := queueReleaseRow(t, st, tc.issue, tc.kind, tc.opaque)
			alias := queueReleaseRow(t, st, tc.issue, tc.kind, strings.TrimSuffix(tc.payload, "}")+`,"TREE":"OTHER-99"}`)
			snapshot := func(id int64) (string, error) {
				var row string
				err := st.Pool().QueryRow(ctx, `select to_jsonb(outbox)::text from outbox where id = $1`, id).Scan(&row)
				return row, err
			}
			before := make(map[int64]string, 2)
			for _, id := range []int64{opaque, alias} {
				row, err := snapshot(id)
				if err != nil {
					t.Fatal(err)
				}
				before[id] = row
			}
			if tc.marked {
				markIdleRelease(t, st, "legion", tc.issue, releaseKindUnowned, readable, alias)
			}
			_, taken, _, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
			if err != nil {
				t.Fatal(err)
			}
			if tc.marked && (len(taken) != 1 || taken[0].Issue != tc.issue) {
				t.Errorf("take-over = %+v, want the mark of %s", taken, tc.issue)
			}
			if _, err := snapshot(readable); !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("readable row %d after take-over: got %v, want no row", readable, err)
			}
			for _, id := range []int64{opaque, alias} {
				if after, err := snapshot(id); err != nil || after != before[id] {
					t.Errorf("take-over did not leave unreadable row %d unchanged: %q, %v", id, after, err)
				}
			}
		})
	}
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
	token := seedProjectClaim(t, st, "legion", "LEGION-208", claim.RoleImplementer, supervise.StateWorking, "")
	teardown := queueReleaseRow(t, st, "LEGION-210", "issue_release", `{"tree":"LEGION-208","generation":3,"treeGeneration":1}`)
	markIdleRelease(t, st, "legion", "LEGION-210", releaseKindUnowned, teardown, teardown)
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
	if len(takenOver) != 1 || takenOver[0].Issue != "LEGION-210" || len(takenOver[0].Suspended) != 0 {
		t.Fatalf("taken over %+v, want the release of LEGION-210's pod, which stopped no role", takenOver)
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

// A pause that holds the project refuses a project release before it
// records anything. While the project is paused, the refusal names the pause that stands and each
// pod a pause holds, with the claims of the pod stored suspended by `released` in token order. Once
// the resume has ended the pause, a pod whose hold still stands — no role of it has run again —
// still refuses the release, naming that pod and no pause. A queued tester of the pod, a claim that
// may run, keeps the pod needed, so no release of an unused held pod ends that hold here. Once that
// hold has ended at a role's ready, the release is recorded. The refusal reads alike on the pool,
// where the release asks it before it sets its mark, and in the release's own transaction, which
// then records nothing: no release, and no take-over of the idle release in flight.
func TestAProjectReleaseIsRefusedWhileAPauseHoldsItsProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	seedPauseClaims(t, st)
	paused, _ := pauseLegion(t, st, pausedAt)
	// The pause's stop of LEGION-208's implementer, as its stop transaction leaves it: the claim
	// stored suspended by `released` beside the architect an idle release left so, and its pod
	// held.
	implementer := claim.Token("legion-legion-legion-208-implementer")
	if err := st.PutClaim(ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleImplementer, Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased}); err != nil {
		t.Fatal(err)
	}
	heldAt := pausedAt.Add(time.Second)
	if opened, err := holdPod(st, paused, "LEGION-208", heldAt); err != nil || !opened {
		t.Fatalf("hold the pod of LEGION-208 = %t, %v; want it held", opened, err)
	}
	markIdleRelease(t, st, "legion", "LEGION-210", releaseKindIdle, 1, 1)
	held := HeldPausePod{Issue: "LEGION-208", Pause: paused.ID, HeldAt: heldAt,
		Claims: []claim.Token{"legion-legion-legion-208-architect", implementer}}

	refuses := func(when string, wantPaused bool) {
		t.Helper()
		for name, refused := range releaseRefusedBy(t, st, "LEGION") {
			if refused.Paused != wantPaused || wantPaused && refused.Pause.ID != paused.ID || !sameHeldPods(refused.Held, []HeldPausePod{held}) {
				t.Fatalf("%s %s refused %+v, want paused %t (pause %d) and LEGION-208's hold %+v", when, name, refused, wantPaused, paused.ID, held)
			}
		}
		if n := pauseCount(t, st, `select count(*) from project_releases`); n != 0 {
			t.Fatalf("%s the refused release left %d records, want none", when, n)
		}
		if n := pauseCount(t, st, `select count(*) from issue_releases where issue = 'LEGION-210'`); n != 1 {
			t.Fatalf("%s the refused release took over the idle release in flight (%d marks left), want it untouched", when, n)
		}
	}
	refuses("while the project is paused,", true)

	if _, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator}, At: pausedAt.Add(time.Minute)}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	seedProjectClaim(t, st, "legion", "LEGION-208", claim.RoleTester, supervise.StateQueued, "")
	if hold, stands, err := st.PausePodHoldOf(ctx, "LEGION", "LEGION-208"); err != nil || !stands || !hold.UnusedSince.IsZero() {
		t.Fatalf("LEGION-208's hold after the resume = %+v, %t, %v; want it standing over a pod its queued tester needs", hold, stands, err)
	}
	refuses("after the resume, with the pod still held,", false)

	if ended, err := st.EndPausePodHold(ctx, "LEGION", "LEGION-208", PausePodHoldReady, pausedAt.Add(2*time.Minute)); err != nil || !ended {
		t.Fatalf("end the hold of LEGION-208 at a role's ready = %t, %v", ended, err)
	}
	if err := st.PauseRefusesProjectRelease(ctx, "LEGION"); err != nil {
		t.Fatalf("the read once the last hold ended = %v, want no refusal", err)
	}
	release, _, _, err := st.StartProjectRelease(ctx, "LEGION", atReleaseStart, releaseLength)
	if err != nil || release.ID == 0 {
		t.Fatalf("the release once the last hold ended = %+v, %v; want it recorded", release, err)
	}
}

// A project release names only the pod holds of the pause that stand (openPausePodHolds): once a
// held pod's hold has ended as deleted (PausePodHoldDeleted), the end the delete of a pod nothing
// needs after the resume writes, a project release no longer names that pod, and a held pod that a
// claim that may run still needs keeps its hold and is still named, alone. The end is written here
// by its store call, under the Dispatch key the hold is kept by; that the outbox's delete of the
// pod writes it, under the daemon's Dispatch key (internal/daemon's outbox.podDeleted), is the
// daemon package's to show (TestTheUnownedSweepReleasesAnUnusedPodAfterItsPauseEnds).
func TestAProjectReleaseNoLongerNamesAHeldPodWhoseHoldEndedAsDeleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	paused, _ := pauseLegion(t, st, pausedAt)
	heldAt := pausedAt.Add(time.Second)
	var held []HeldPausePod
	for _, issue := range []string{"LEGION-208", "LEGION-209"} {
		// The pause's stop of the issue's implementer, as its stop transaction leaves it: the
		// claim stored suspended by `released`, and its pod held.
		stopped := seedProjectClaim(t, st, "legion", issue, claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByReleased)
		if opened, err := holdPod(st, paused, issue, heldAt); err != nil || !opened {
			t.Fatalf("hold the pod of %s = %t, %v; want it held", issue, opened, err)
		}
		held = append(held, HeldPausePod{Issue: issue, Pause: paused.ID, HeldAt: heldAt, Claims: []claim.Token{stopped}})
	}
	resumedAt := pausedAt.Add(time.Minute)
	if _, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator}, At: resumedAt}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	seedProjectClaim(t, st, "legion", "LEGION-209", claim.RoleTester, supervise.StateQueued, "")
	if hold, stands, err := st.PausePodHoldOf(ctx, "LEGION", "LEGION-208"); err != nil || !stands || !hold.UnusedSince.Equal(resumedAt) {
		t.Fatalf("LEGION-208's hold after the resume = %+v, %t, %v; want it standing over a pod nothing needs since %s", hold, stands, err, resumedAt)
	}
	if hold, stands, err := st.PausePodHoldOf(ctx, "LEGION", "LEGION-209"); err != nil || !stands || !hold.UnusedSince.IsZero() {
		t.Fatalf("LEGION-209's hold after the resume = %+v, %t, %v; want it standing over a pod its queued tester needs", hold, stands, err)
	}
	for name, refused := range releaseRefusedBy(t, st, "LEGION") {
		if refused.Paused || !sameHeldPods(refused.Held, held) {
			t.Fatalf("%s before the unused pod's release refused %+v, want both held pods %+v and no pause", name, refused, held)
		}
	}

	// The end the delete of LEGION-208's pod writes, which nothing else needs after the resume.
	if ended, err := st.EndPausePodHold(ctx, "LEGION", "LEGION-208", PausePodHoldDeleted, resumedAt.Add(time.Minute)); err != nil || !ended {
		t.Fatalf("end the hold of LEGION-208 at its pod's delete = %t, %v", ended, err)
	}
	for name, refused := range releaseRefusedBy(t, st, "LEGION") {
		if refused.Paused || !sameHeldPods(refused.Held, held[1:]) {
			t.Fatalf("%s once LEGION-208's pod was released refused %+v, want only LEGION-209's hold %+v", name, refused, held[1])
		}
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

func sameHeldPods(got, want []HeldPausePod) bool {
	return slices.EqualFunc(got, want, func(g, w HeldPausePod) bool {
		return g.Issue == w.Issue && g.Pause == w.Pause && g.HeldAt.Equal(w.HeldAt) && slices.Equal(g.Claims, w.Claims)
	})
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
			if pause.ID == 0 || len(stops) != 2 {
				t.Fatalf("the pause once the release %s = %+v asking %d stops, want it taken and the two live roles asked", end.name, pause, len(stops))
			}
		})
	}
}
