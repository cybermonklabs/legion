package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// backgroundSinceVersion is the migration that adds claims.activity_background_since.
const backgroundSinceVersion = 20261220044941

// A session reports at the end of every turn and on each change of what it reads, so the newest
// report of a job that runs for hours is minutes old. The store keeps, beside the report, when the
// stretch of reports that each said background work runs began (activity_background_since), and
// every reader of the claim gets it: the claim read the sweep and a restored machine take
// (claimSelect), the rules' role-claim read (record's readRoleClaims), and the launch's report
// read the adoption hold takes (ClaimActivity). A report that says work runs keeps the start the
// stored report carries; a report that says nothing runs clears it, and the next report of
// running work starts a new stretch; a report older than the stored one is dropped, but one that
// says nothing runs from inside the stored stretch ends it, the newer report's moment its new
// start; and a launch clears it with the rest of the report, so the new process's first report of
// running work starts its own stretch, even one dated before the dead process's.
func TestAStretchOfRunningReportsKeepsTheMomentItBegan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-213-implementer")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("put claim: %v", err)
	}
	report := func(minute int, running bool) {
		t.Helper()
		activity := claim.SessionActivity{At: at(minute)}
		if running {
			activity.BackgroundWork = claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}
		}
		if known, err := st.PutClaimActivity(ctx, c.Token, c.Generation, activity); err != nil || !known {
			t.Fatalf("PutClaimActivity at minute %d, running %t = %t, %v", minute, running, known, err)
		}
	}
	// stretch holds every reader to one answer: whether background work runs and since when, the
	// zero time for no stretch.
	stretch := func(when string, background bool, since time.Time) {
		t.Helper()
		claims, err := everyStoredClaim(ctx, st)
		if err != nil || len(claims) != 1 {
			t.Fatalf("read the claims %s: %+v, %v", when, claims, err)
		}
		if got := claims[0]; got.ActivityBackground != background || !got.ActivityBackgroundSince.Equal(since) {
			t.Errorf("the claim read %s says background %t since %s, want %t since %s",
				when, got.ActivityBackground, got.ActivityBackgroundSince, background, since)
		}
		var held *record.RoleClaim
		if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
			claims, err := record.NewStore().RoleClaims(ctx, tx, []claim.Token{c.Token})
			held = claims[c.Token]
			return err
		}); err != nil || held == nil {
			t.Fatalf("read the role claim %s: %+v, %v", when, held, err)
		}
		if held.ActivityBackground != background || !held.ActivityBackgroundSince.Equal(since) {
			t.Errorf("the role-claim read %s says background %t since %s, want %t since %s",
				when, held.ActivityBackground, held.ActivityBackgroundSince, background, since)
		}
		got, reported, err := st.ClaimActivity(ctx, c.Token, c.Generation)
		if err != nil {
			t.Fatalf("ClaimActivity %s: %v", when, err)
		}
		if reported && (got.Background != background || !got.BackgroundSince.Equal(since)) {
			t.Errorf("ClaimActivity %s says background %t since %s, want %t since %s",
				when, got.Background, got.BackgroundSince, background, since)
		}
	}

	report(10, true)
	stretch("after the first report of running work", true, at(10))
	report(20, true)
	report(30, true)
	stretch("after two more reports of the same work", true, at(10))
	// Readings taken before the last one, which arrive last. One from before the stretch began
	// says nothing runs, and one from inside it says work runs: both are dropped, and the stretch
	// stands.
	report(5, false)
	report(25, true)
	stretch("after stale reports from before the stretch and of running work", true, at(10))
	// One from inside the stretch says nothing runs. It is dropped, but it ends the stretch it
	// falls inside: the work the newest report names began after it, and the store holds no
	// running report between the two but the newest, so the stretch starts there. The report
	// itself stands as it was.
	report(27, false)
	stretch("after a stale report that nothing runs", true, at(30))
	if gotAt, background, kinds, _ := storedActivity(t, st, c.Token); !gotAt.Equal(at(30)) || !background || kinds != "async-job" {
		t.Fatalf("after the stale report the row reads %s, background %t, kinds %q; want the newest report, of async-job at %s, kept",
			gotAt, background, kinds, at(30))
	}
	report(40, false)
	stretch("after a report that nothing runs", false, time.Time{})
	report(50, true)
	stretch("after work began again", true, at(50))
	// The same reading sent twice is written again and keeps its stretch.
	report(50, true)
	stretch("after the same report again", true, at(50))

	c.Generation++
	c.State = supervise.StateLaunching
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("record the launch that replaced the process: %v", err)
	}
	stretch("after the launch that replaced the process", false, time.Time{})
	report(45, true)
	stretch("after the new process's first report of running work", true, at(45))
}

func TestAnEndedProcessClearsActivityAndCannotReportAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(*supervise.Claim)
	}{
		{"suspended without changing generation", func(c *supervise.Claim) {
			c.State, c.Locator = supervise.StateSuspended, nil
		}},
		{"replacement parked without a process", func(c *supervise.Claim) {
			c.State, c.Locator = supervise.StateLaunching, nil
		}},
		{"found gone before replacement", func(c *supervise.Claim) {
			c.ProcessEnded = supervise.EndedProcess{At: at(20), Generation: c.Generation, Incarnation: c.Locator.Incarnation}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			c := tmuxClaim("legion-LEGION-213-implementer")
			if err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			next := at(30)
			report := claim.SessionActivity{At: at(10), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}},
				Phase: claim.PhaseActivity{NextReminderAt: &next}}
			if known, err := st.PutClaimActivity(ctx, c.Token, c.Generation, report); err != nil || !known {
				t.Fatalf("live launch's report = %v, %v, want it recorded", known, err)
			}
			if got, ok, err := st.ClaimActivity(ctx, c.Token, c.Generation); err != nil || !ok || !got.Background {
				t.Fatalf("live launch's report = %+v, %v, %v, want running work", got, ok, err)
			}
			tc.end(&c)
			if err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			assertCleared := func() {
				t.Helper()
				if when, bg, kinds, reminder := storedActivity(t, st, c.Token); !when.IsZero() || bg || kinds != "" || !reminder.IsZero() {
					t.Errorf("after the process ended the row holds %s, background %v, kinds %q, reminder %s; want no report",
						when, bg, kinds, reminder)
				}
				if got, ok, err := st.ClaimActivity(ctx, c.Token, c.Generation); err != nil || ok {
					t.Errorf("after the process ended ClaimActivity = %+v, %v, %v; want no report", got, ok, err)
				}
			}
			assertCleared()
			report.At = at(21)
			if known, err := st.PutClaimActivity(ctx, c.Token, c.Generation, report); err != nil || known {
				t.Errorf("late report from the ended process = %v, %v, want unknown launch", known, err)
			}
			assertCleared()
			if c.ProcessEndedAt().IsZero() {
				return
			}
			original, known, err := st.EndingClaimActivity(ctx, c.Token, c.Generation)
			if err != nil || !known || !original.Background || !original.At.Equal(at(10)) || !original.BackgroundSince.Equal(at(10)) || !slices.Equal(original.Kinds, []string{"async-job"}) {
				t.Fatalf("the teardown read lost the ending process's report: %+v, %v, %v", original, known, err)
			}
			// A later probe found this very process running. The agent need not send the same report again.
			c.ProcessEnded = supervise.EndedProcess{}
			if err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			got, known, err := st.ClaimActivity(ctx, c.Token, c.Generation)
			if err != nil || !known || !got.At.Equal(original.At) || got.Background != original.Background ||
				!got.BackgroundSince.Equal(original.BackgroundSince) || !slices.Equal(got.Kinds, original.Kinds) {
				t.Fatalf("after overturning the end the live report = %+v, %v, %v; want %+v", got, known, err, original)
			}
			if _, _, _, reminder := storedActivity(t, st, c.Token); !reminder.Equal(next) {
				t.Fatalf("restored phase reminder = %s, want %s", reminder, next)
			}
		})
	}
}

func TestAnUpgradeSetsAsideOnlyActivityOfProcessesAlreadyEnded(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	const snapshotVersion = 20261221060845
	const cutoffVersion = 20261221070147
	migrateThrough(t, st, snapshotVersion-1)
	ctx := t.Context()
	if _, err := st.Pool().Exec(ctx, `insert into claims
		(token, project, tree, issue, role, generation, session, session_file, state, locator,
		 launch_failures, prompt_failures, prompt_retires, uncertain_streak, activity_at, activity_background,
		 activity_background_since, activity_kinds, activity_next_reminder_at, process_ended_at,
		 process_ended_generation, process_ended_incarnation)
		values
		('legion-legion-legion-209-implementer', 'legion', 'LEGION-209', 'LEGION-209', 'implementer', 1, '', '', 'idle',
		 '{"runtime":"tmux","claim":"legion-legion-legion-209-implementer","incarnation":"process-1","tmux":{"window":"@1","pane":"%1"}}',
		 0, 0, 0, 0, $2, true, $1, 'async-job', $4, $3, 1, 'process-1'),
		('legion-legion-legion-209-tester', 'legion', 'LEGION-209', 'LEGION-209', 'tester', 1, '', '', 'idle',
		 '{"runtime":"tmux","claim":"legion-legion-legion-209-tester","incarnation":"process-2","tmux":{"window":"@1","pane":"%2"}}',
		 0, 0, 0, 0, $2, true, $1, 'async-job', $4, null, 0, ''),
		('legion-legion-legion-209-reviewer', 'legion', 'LEGION-209', 'LEGION-209', 'reviewer', 1, '', '', 'suspended',
		 null, 0, 0, 0, 0, $2, true, $1, 'async-job', $4, null, 0, '')`, at(10), at(15), at(20), at(30)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
		token := claim.Token("legion-legion-legion-209-" + string(role))
		if when, busy, kinds, reminder := storedActivity(t, st, token); !when.IsZero() || busy || kinds != "" || !reminder.IsZero() {
			t.Errorf("upgrade left live activity for the ended %s: %s, %v, %q, %s", role, when, busy, kinds, reminder)
		}
	}
	ended, known, err := st.EndingClaimActivity(ctx, "legion-legion-legion-209-implementer", 1)
	if err != nil || !known || !ended.Background || !ended.At.Equal(at(15)) || !ended.BackgroundSince.Equal(at(10)) ||
		!slices.Equal(ended.Kinds, []string{"async-job"}) {
		t.Fatalf("upgrade lost the reversible end's report: %+v, %v, %v", ended, known, err)
	}
	if _, known, err := st.EndingClaimActivity(ctx, "legion-legion-legion-209-reviewer", 1); known || err != nil {
		t.Fatalf("upgrade kept activity for the former reviewer process: %v, %v", known, err)
	}
	if when, busy, kinds, reminder := storedActivity(t, st, "legion-legion-legion-209-tester"); !when.Equal(at(15)) || !busy || kinds != "async-job" || !reminder.Equal(at(30)) {
		t.Fatalf("upgrade changed the live tester's report: %s, %v, %q, %s", when, busy, kinds, reminder)
	}
	execAll(t, st, wayBackOf(t, cutoffVersion, "the upgrade that clears ended reports"))
	execAll(t, st, wayBackOf(t, snapshotVersion, "the upgrade that adds the ending report snapshot"))
	if when, busy, kinds, reminder := storedActivity(t, st, "legion-legion-legion-209-implementer"); !when.Equal(at(15)) || !busy || kinds != "async-job" || !reminder.Equal(at(30)) {
		t.Fatalf("way back lost the recorded process's report: %s, %v, %q, %s", when, busy, kinds, reminder)
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != 2 {
		t.Fatalf("reapply the snapshot and clear migrations: applied %d, %v", applied, err)
	}
	if when, busy, kinds, reminder := storedActivity(t, st, "legion-legion-legion-209-implementer"); !when.IsZero() || busy || kinds != "" || !reminder.IsZero() {
		t.Fatalf("reapplying the upgrade left activity for the ended process: %s, %v, %q, %s", when, busy, kinds, reminder)
	}
	// During a staggered upgrade an earlier daemon can relaunch a process after these
	// migrations, clearing the fields it knows and leaving the saved report untouched.
	const implementer = claim.Token("legion-legion-legion-209-implementer")
	if _, err := st.Pool().Exec(ctx, `update claims set generation = 2,
		locator = jsonb_set(locator, '{incarnation}', '"process-2"'),
		process_ended_at = null, process_ended_generation = 0, process_ended_incarnation = '' where token = $1`, string(implementer)); err != nil {
		t.Fatal(err)
	}
	if got, known, err := st.EndingClaimActivity(ctx, implementer, 2); err != nil || known {
		t.Errorf("the replacement's teardown read inherited the old process's report: %+v, %v, %v", got, known, err)
	}
	current, known, err := st.ReadClaim(ctx, implementer)
	if err != nil || !known || current.Generation != 2 || current.Locator == nil || current.Locator.Incarnation != "process-2" {
		t.Fatalf("read the replacement process: %+v, %v, %v", current, known, err)
	}
	if err := st.PutClaim(ctx, current); err != nil {
		t.Fatal(err)
	}
	if got, known, err := st.ClaimActivity(ctx, implementer, 2); err != nil || known {
		t.Errorf("the replacement's first claim write restored activity from the old process: %+v, %v, %v", got, known, err)
	}
}

func TestAReplacementWithOnlyOneMatchingProcessKeyCannotRecoverActivity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		advance     uint64
		incarnation string
	}{
		{name: "only the incarnation matches", advance: 1, incarnation: "first-process"},
		{name: "only the generation matches", incarnation: "replacement-process"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := t.Context()
			attemptWrite := tmuxClaim("legion-legion-legion-209-implementer")
			attemptRollback := tmuxClaim("legion-legion-legion-209-tester")
			attemptRollback.Role, attemptRollback.Session = claim.RoleTester, "ses_tester"
			for _, c := range []supervise.Claim{attemptWrite, attemptRollback} {
				c.Locator.Incarnation = "first-process"
				if err := st.PutClaim(ctx, c); err != nil {
					t.Fatal(err)
				}
				next := at(30)
				report := claim.SessionActivity{At: at(10), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}},
					Phase: claim.PhaseActivity{NextReminderAt: &next}}
				if known, err := st.PutClaimActivity(ctx, c.Token, c.Generation, report); err != nil || !known {
					t.Fatalf("record the original process's report: %v, %v", known, err)
				}
				c.ProcessEnded = supervise.EndedProcess{At: at(20), Generation: c.Generation, Incarnation: c.Locator.Incarnation}
				if err := st.PutClaim(ctx, c); err != nil {
					t.Fatal(err)
				}
				if got, known, err := st.EndingClaimActivity(ctx, c.Token, c.Generation); err != nil || !known || !got.Background {
					t.Fatalf("the original process's teardown lost its report: %+v, %v, %v", got, known, err)
				}
				if _, err := st.Pool().Exec(ctx, `update claims set generation = $2,
					locator = jsonb_set(locator, '{incarnation}', to_jsonb($3::text)),
					process_ended_at = null, process_ended_generation = 0, process_ended_incarnation = ''
					where token = $1`, string(c.Token), int64(c.Generation+tc.advance), tc.incarnation); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := st.RestoreClaimsOfProject(ctx, "legion"); err != nil {
				t.Fatal(err)
			}
			for _, token := range []claim.Token{attemptWrite.Token, attemptRollback.Token} {
				if when, busy, kinds, reminder := storedActivity(t, st, token); !when.IsZero() || busy || kinds != "" || !reminder.IsZero() {
					t.Errorf("startup restored a replaced process's activity for %s: %s, %v, %q, %s", token, when, busy, kinds, reminder)
				}
			}
			gen := attemptWrite.Generation + tc.advance
			if got, known, err := st.EndingClaimActivity(ctx, attemptWrite.Token, gen); err != nil || known {
				t.Errorf("the replacement's teardown inherited activity: %+v, %v, %v", got, known, err)
			}
			current, known, err := st.ReadClaim(ctx, attemptWrite.Token)
			if err != nil || !known || current.Generation != gen || current.Locator == nil || current.Locator.Incarnation != tc.incarnation {
				t.Fatalf("read the replacement: %+v, %v, %v", current, known, err)
			}
			if err := st.PutClaim(ctx, current); err != nil {
				t.Fatal(err)
			}
			if got, known, err := st.ClaimActivity(ctx, attemptWrite.Token, gen); err != nil || known {
				t.Errorf("the replacement's first write restored activity: %+v, %v, %v", got, known, err)
			}
			if when, busy, kinds, reminder := storedActivity(t, st, attemptWrite.Token); !when.IsZero() || busy || kinds != "" || !reminder.IsZero() {
				t.Errorf("the replacement's first write left live fields: %s, %v, %q, %s", when, busy, kinds, reminder)
			}
			execAll(t, st, wayBackOf(t, 20261221070147, "the upgrade that clears ended reports"))
			if when, busy, kinds, reminder := storedActivity(t, st, attemptRollback.Token); !when.IsZero() || busy || kinds != "" || !reminder.IsZero() {
				t.Errorf("the way back restored activity for a replacement: %s, %v, %q, %s", when, busy, kinds, reminder)
			}
		})
	}
}

// The migration that adds activity_background_since gives each row whose stored report says work
// runs that report's own moment, the earliest moment of its stretch the store still holds, and
// leaves a row whose report says nothing runs, and one that has reported nothing, with none. Its
// way back (migrations.WayBack), which an operator runs with every daemon of the database stopped
// before the release before starts, goes up, back and up again over those rows: the schema, the
// versions recorded, the triggers and every row stand after the way back as they stood before the
// migration, and after the second application as after the first, the column filled again.
//
// The control is the way back without its drop of the column, which the comparison must report.
func TestTheBackgroundSinceMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	t.Run("up, back and up again", func(t *testing.T) {
		t.Parallel()
		st := emptyStore(t)
		migrateThrough(t, st, backgroundSinceVersion-1)
		running := at(30)
		execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, activity_at, activity_background, activity_kinds)
			values
			('legion-legion-legion-209-implementer', 'legion', 'LEGION-209', 'LEGION-209', 'implementer', 1, '', '', 'idle',
				0, 0, 0, 0, '`+running.Format(time.RFC3339Nano)+`', true, 'async-job'),
			('legion-legion-legion-209-tester', 'legion', 'LEGION-209', 'LEGION-209', 'tester', 1, '', '', 'idle',
				0, 0, 0, 0, '`+at(31).Format(time.RFC3339Nano)+`', false, ''),
			('legion-legion-legion-209-reviewer', 'legion', 'LEGION-209', 'LEGION-209', 'reviewer', 1, '', '', 'idle',
				0, 0, 0, 0, null, false, '')`)
		block, err := migrations.WayBack(backgroundSinceVersion)
		if err != nil {
			t.Fatal(err)
		}
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, backgroundSinceVersion, block)
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back of %d the database holds %q it did not before, and lacks %q",
				backgroundSinceVersion, backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after %d up again the database holds %q it did not after the first, and lacks %q",
				backgroundSinceVersion, againExtra, againMissing)
		}
		rows, err := st.Pool().Query(t.Context(), `select role, activity_background_since from claims order by role`)
		if err != nil {
			t.Fatal(err)
		}
		since := map[string]*time.Time{}
		for rows.Next() {
			var role string
			var began *time.Time
			if err := rows.Scan(&role, &began); err != nil {
				t.Fatal(err)
			}
			since[role] = began
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if len(since) != 3 {
			t.Fatalf("the claims after the round trip are %v, want the three seeded", since)
		}
		if got := since["implementer"]; got == nil || !got.Equal(running) {
			t.Errorf("the implementer's stretch began at %v, want its running report's %s", got, running)
		}
		for _, role := range []string{"tester", "reviewer"} {
			if got := since[role]; got != nil {
				t.Errorf("the %s's stretch began at %s, want none: its report says nothing runs, or it has reported nothing", role, got)
			}
		}
	})
	t.Run("control: a way back that leaves the column standing", func(t *testing.T) {
		t.Parallel()
		extra, _ := brokenWayBack(t, backgroundSinceVersion, "the release that dates a stretch of background work",
			"alter table claims drop column if exists activity_background_since;")
		if !slices.ContainsFunc(extra, func(line string) bool { return strings.HasPrefix(line, "column claims.activity_background_since ") }) {
			t.Fatalf("the broken way back left %q beside the database before it, want the activity_background_since column reported", extra)
		}
	})
}
