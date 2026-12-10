package store

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// launchProfileVersion is the version of the migration that adds claim_launches.role_profile and
// claim_launches.confirmed_at, and launchProfileRelease the release whose way back its header
// carries, as a failure to read that block names it.
const (
	launchProfileVersion = 20261205230000
	launchProfileRelease = "the release that records each launch's role profile"
)

// readBackClaim is the claim of token as Claims reads it back.
func readBackClaim(t *testing.T, store *Store, token claim.Token) supervise.Claim {
	t.Helper()
	claims, err := store.Claims(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(claims, func(c supervise.Claim) bool { return c.Token == token })
	if i < 0 {
		t.Fatalf("no stored claim of %s among %d", token, len(claims))
	}
	return claims[i]
}

// launchRows is each claim_launches row of token as `(generation,profile,confirmed)`, the profile
// `-` for null, in the generations' order.
func launchRows(t *testing.T, store *Store, token claim.Token) []string {
	t.Helper()
	return rowsAsText(t, store, `select row(generation, coalesce(role_profile, '-'), confirmed_at is not null)::text
		from claim_launches where claim = '`+string(token)+`' order by generation`)
}

// A launch's claim_launches row takes the profile of its own launch, in the statement that adds
// it, and keeps it: a later write of the same launch that carries another profile — the setting
// read at a later moment — changes nothing, and the claim reads its launch's profile back. The
// next launch's row takes its own. A write with no locator records no launch and no profile.
func TestALaunchRowTakesTheProfileOfItsOwnLaunch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	c.LaunchProfile = "legacy"
	launching := c
	launching.Locator, launching.Generation, launching.State = nil, c.Generation-1, supervise.StateLaunching
	if err := store.PutClaim(ctx, launching); err != nil {
		t.Fatal(err)
	}
	if got := launchRows(t, store, c.Token); len(got) != 0 {
		t.Fatalf("a write with no locator records the launches %v, want none", got)
	}
	if err := store.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	later := c
	later.LaunchProfile = "rebuilt"
	if err := store.PutClaim(ctx, later); err != nil {
		t.Fatal(err)
	}
	if got, want := launchRows(t, store, c.Token), []string{"(4,legacy,f)"}; !slices.Equal(got, want) {
		t.Fatalf("the launch rows after a later write of the same launch are %v, want %v: the row keeps its launch's profile", got, want)
	}
	if got := readBackClaim(t, store, c.Token).LaunchProfile; got != "legacy" {
		t.Fatalf("the claim reads its launch's profile as %q, want legacy", got)
	}
	if got, err := store.LaunchProfile(ctx, c.Token, c.Generation); err != nil || got != "legacy" {
		t.Fatalf("LaunchProfile of generation %d = %q, %v; want legacy", c.Generation, got, err)
	}

	next := later
	next.Generation++
	next.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "31002:900002",
		Tmux: &runtime.TmuxLocator{Window: "@3", Pane: "%42"}}
	if err := store.PutClaim(ctx, next); err != nil {
		t.Fatal(err)
	}
	if got, want := launchRows(t, store, c.Token), []string{"(4,legacy,f)", "(5,rebuilt,f)"}; !slices.Equal(got, want) {
		t.Fatalf("the launch rows after the next launch are %v, want %v", got, want)
	}
	if got := readBackClaim(t, store, c.Token).LaunchProfile; got != "rebuilt" {
		t.Fatalf("the claim reads its launch's profile as %q, want rebuilt", got)
	}
	if got, err := store.LaunchProfile(ctx, c.Token, c.Generation); err != nil || got != "legacy" {
		t.Fatalf("LaunchProfile of the earlier generation %d = %q, %v; want legacy", c.Generation, got, err)
	}
}

// A row the release before added holds no profile: the claim reads none for it, and so does
// LaunchProfile, which the controller keeper reads as legacy. No row of a launch reads as none
// too.
func TestALaunchRowOfTheReleaseBeforeNamesNoProfile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := store.Pool().Exec(ctx, `insert into claim_launches (claim, generation) values ($1, $2)`, string(c.Token), int64(c.Generation)); err != nil {
		t.Fatalf("add the launch's row as the release before adds it: %v", err)
	}
	c.LaunchProfile = "rebuilt"
	if err := store.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := readBackClaim(t, store, c.Token).LaunchProfile; got != "" {
		t.Fatalf("the claim over a row of the release before reads the profile %q, want none", got)
	}
	for _, generation := range []uint64{c.Generation, c.Generation + 1} {
		if got, err := store.LaunchProfile(ctx, c.Token, generation); err != nil || got != "" {
			t.Fatalf("LaunchProfile of generation %d = %q, %v; want none", generation, got, err)
		}
	}
}

// A claim reads the profile of its latest launch, the highest generation that holds a
// claim_launches row, whatever generation it stands at. A launch a daemon stop cut short is written
// at a generation of its own with no process, which adds no row, and the claim read back there
// carries the profile of the launch whose session it records, which a Claude Code relaunch
// compares with its own (supervise's Machine.start); LaunchProfile of that generation answers the
// same. A claim with no row at all reads none.
//
// The negative control (the pull request records the run): the claim's profile read from the row
// of its own generation alone, as the release before this change read it: the claim read back at
// the cut-short launch's generation reads none.
func TestAClaimReadsTheProfileOfItsLatestLaunch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	c.LaunchProfile = "rebuilt"
	if err := store.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	cut := c
	cut.Generation, cut.Locator, cut.State, cut.LaunchProfile = c.Generation+1, nil, supervise.StateLaunching, "legacy"
	if err := store.PutClaim(ctx, cut); err != nil {
		t.Fatal(err)
	}
	if got, want := launchRows(t, store, c.Token), []string{"(4,rebuilt,f)"}; !slices.Equal(got, want) {
		t.Fatalf("the launch rows after a launch cut short are %v, want %v: a write with no locator adds none", got, want)
	}
	if got := readBackClaim(t, store, c.Token); got.Generation != cut.Generation || got.LaunchProfile != "rebuilt" {
		t.Fatalf("the claim read back at generation %d reads the profile %q, want rebuilt, its latest launch's, at generation %d",
			got.Generation, got.LaunchProfile, cut.Generation)
	}
	if got, err := store.LaunchProfile(ctx, c.Token, cut.Generation); err != nil || got != "rebuilt" {
		t.Fatalf("LaunchProfile of generation %d = %q, %v; want rebuilt, the latest launch's at or below it", cut.Generation, got, err)
	}

	none := migratedStore(t)
	if err := none.PutClaim(ctx, cut); err != nil {
		t.Fatal(err)
	}
	if got := readBackClaim(t, none, cut.Token).LaunchProfile; got != "" {
		t.Fatalf("a claim with no launch row reads the profile %q, want none", got)
	}
	if got, err := none.LaunchProfile(ctx, cut.Token, cut.Generation); err != nil || got != "" {
		t.Fatalf("LaunchProfile of a claim with no launch row = %q, %v; want none", got, err)
	}
}

// A final from a launch the earlier daemon started still inserts its row and keeps its counts.
// Its unknown profile changes the public last-actual answer, not the profile atomically stored
// with the transcript. The latter must survive for Claude Code's next resume decision.
func TestAnUnknownLaunchKeepsItsFinalAndTheTranscriptsProfile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-LEGION-210-implementer")
	c.Session, c.SessionFile, c.LaunchProfile = "rebuilt-session", "/sessions/rebuilt-session.jsonl", "rebuilt"
	c.SessionRun.Profile = "rebuilt"
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	before := c.Generation
	c.Generation++
	c.Locator, c.State = nil, supervise.StateLaunching
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	final := record.LaunchRead{Totals: shimwire.Totals{Read: 1, SetModel: "anthropic/claude-opus-5",
		Counts: []shimwire.ModelCount{{Model: "anthropic/claude-opus-5", Calls: 2}}}, At: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().KeepFinal(ctx, tx, record.LaunchKey{Claim: c.Token, Generation: c.Generation}, final, "")
	}); err != nil {
		t.Fatal(err)
	}
	got := readBackClaim(t, st, c.Token)
	if got.LaunchProfile != "" || got.Session != c.Session || got.SessionFile != c.SessionFile || got.SessionRun.Profile != "rebuilt" {
		t.Fatalf("the unknown final reads public profile %q, transcript %q (%s) on %q; want an unknown public profile and the unchanged rebuilt transcript",
			got.LaunchProfile, got.Session, got.SessionFile, got.SessionRun.Profile)
	}
	if rows := launchRows(t, st, c.Token); len(rows) != 2 ||
		rows[0] != "("+strconv.FormatUint(before, 10)+",rebuilt,f)" ||
		rows[1] != "("+strconv.FormatUint(c.Generation, 10)+",-,f)" {
		t.Fatalf("the unknown final left launch rows %v; want both actual launches and no inferred profile", rows)
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		now, err := record.NewStore().AgentLaunchNow(ctx, tx, c.Token)
		if err != nil {
			return err
		}
		if len(now.Launches) != 1 || now.Launches[0].Profile != "" || !reflect.DeepEqual(now.Launches[0].Final, &final) {
			t.Fatalf("the unknown launch reads %+v; want its final totals kept exactly and its profile unknown", now)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A launch's claim_launches row can be added before the claim write that records the launch's
// process: the shim says hello once the try's boot token is written, so a harness that exits at
// once sends its final totals before that write commits, and a write the store did not take never
// adds the row at all. Whichever statement adds the row first writes its profile once. The final's
// insert (record.Store.KeepFinal) takes the profile the daemon started that launch on — not the
// setting at a later write, not the row of an earlier launch — and the claim write that follows
// leaves the row as it stands. A final the daemon knows no profile of adds the row with none, and a
// later write never fills it. A read inserts a row only for a launch of a release before, which a
// step keeps a read of only where the claim's row records that launch's process (record's
// KeepRead), so its row names none and a later write leaves it so.
func TestFirstLaunchInsertKeepsItsProfile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	read := record.LaunchRead{Totals: shimwire.Totals{Read: 1, SetModel: "anthropic/claude-opus-5", Counts: []shimwire.ModelCount{}}, At: at}
	type insert func(ctx context.Context, tx pgx.Tx, key record.LaunchKey) error
	keepFinal := func(profile string) insert {
		return func(ctx context.Context, tx pgx.Tx, key record.LaunchKey) error {
			return record.NewStore().KeepFinal(ctx, tx, key, read, profile)
		}
	}
	keepLaunch := func(profile string) insert {
		return func(ctx context.Context, tx pgx.Tx, key record.LaunchKey) error {
			return record.NewStore().KeepLaunch(ctx, tx, key, profile)
		}
	}
	keepRead := func(ctx context.Context, tx pgx.Tx, key record.LaunchKey) error {
		return record.NewStore().KeepRead(ctx, tx, key, read)
	}
	for _, tc := range []struct {
		name string
		// earlier is the profile of the claim's launch before, at generation 3, "" for none.
		earlier string
		// releaseBefore is a launch at generation 4 whose process the release before recorded,
		// before claim_launches: the claim's row holds its locator and no launch row stands.
		// Otherwise the try at generation 4 is written launching, with no process.
		releaseBefore bool
		// first adds the launch's row at generation 4 before any claim write of this release
		// records the launch's process.
		first insert
		// recorded is whether that claim write then lands, built on rebuilt, and a later write of
		// the same launch built on legacy, the setting read at a later moment.
		recorded bool
		refused  bool
		rows     []string
		reads    string
	}{
		{name: "the actual-start fact inserts first", earlier: "legacy", first: keepLaunch("rebuilt"), recorded: true,
			rows: []string{"(3,legacy,f)", "(4,rebuilt,f)"}, reads: "rebuilt"},
		{name: "a final before the launch's write", earlier: "legacy", first: keepFinal("rebuilt"), recorded: true,
			rows: []string{"(3,legacy,f)", "(4,rebuilt,f)"}, reads: "rebuilt"},
		{name: "a final before a refused locator write", earlier: "legacy", first: keepFinal("rebuilt"), refused: true,
			rows: []string{"(3,legacy,f)", "(4,rebuilt,f)"}, reads: "rebuilt"},
		{name: "a final the daemon knows no profile of", earlier: "legacy", first: keepFinal(""), recorded: true,
			rows: []string{"(3,legacy,f)", "(4,-,f)"}, reads: ""},
		{name: "a read of a launch the release before recorded", releaseBefore: true, first: keepRead, recorded: true,
			rows: []string{"(4,-,f)"}, reads: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := migratedStore(t)
			c := tmuxClaim("legion-LEGION-209-implementer")
			if tc.earlier != "" {
				before := c
				before.Generation, before.LaunchProfile = 3, tc.earlier
				before.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "31001:900001",
					Tmux: &runtime.TmuxLocator{Window: "@3", Pane: "%40"}}
				if err := store.PutClaim(ctx, before); err != nil {
					t.Fatal(err)
				}
			}
			// The claim as the machine holds it while the try runs: the profile of its last launch
			// that started a process, the try's own kept off it.
			c.LaunchProfile = tc.earlier
			stood := c
			if !tc.releaseBefore {
				stood.Locator, stood.State = nil, supervise.StateLaunching
			}
			if err := store.PutClaim(ctx, stood); err != nil {
				t.Fatal(err)
			}
			if tc.releaseBefore {
				if _, err := store.Pool().Exec(ctx, `delete from claim_launches where claim = $1 and generation = $2`, string(c.Token), int64(c.Generation)); err != nil {
					t.Fatalf("leave the launch with no row, as the release before left it: %v", err)
				}
			}
			if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return tc.first(ctx, tx, record.LaunchKey{Claim: c.Token, Generation: c.Generation})
			}); err != nil {
				t.Fatal(err)
			}
			if tc.refused {
				if _, err := store.Pool().Exec(ctx, `alter table claims add constraint refuse_started_locator check (locator is null)`); err != nil {
					t.Fatal(err)
				}
				c.LaunchProfile = "rebuilt"
				if err := store.PutClaim(ctx, c); err == nil || supervise.SortClaimWriteFailure(err) != supervise.WriteRefused {
					t.Fatalf("the success locator write = %v, want a refused claim write", err)
				}
			}
			if tc.recorded {
				// Neither the actual-start fact nor a later locator write may backfill the row.
				if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					return record.NewStore().KeepLaunch(ctx, tx, record.LaunchKey{Claim: c.Token, Generation: c.Generation}, "rebuilt")
				}); err != nil {
					t.Fatal(err)
				}
				for _, profile := range []string{"rebuilt", "legacy"} {
					c.LaunchProfile = profile
					if err := store.PutClaim(ctx, c); err != nil {
						t.Fatal(err)
					}
				}
			}
			if got := launchRows(t, store, c.Token); !slices.Equal(got, tc.rows) {
				t.Fatalf("the launch rows are %v, want %v", got, tc.rows)
			}
			if got := readBackClaim(t, store, c.Token).LaunchProfile; got != tc.reads {
				t.Fatalf("the claim reads the profile %q, want %q, the row of its latest launch", got, tc.reads)
			}
			if got, err := store.LaunchProfile(ctx, c.Token, c.Generation); err != nil || got != tc.reads {
				t.Fatalf("LaunchProfile of generation %d = %q, %v; want %q", c.Generation, got, err, tc.reads)
			}
		})
	}
}

// ConfirmLaunch sets confirmed_at on the row of its own claim and generation alone, once: a second
// ready of the same launch leaves the first moment, a late ready of an earlier generation writes
// that generation's own row and never the newer one, and a generation no row holds writes nothing.
func TestConfirmLaunchWritesOnlyItsOwnGenerationsRowOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	c := tmuxClaim(claim.ControllerToken("legion"))
	c.Issue, c.Tree, c.Role, c.LaunchProfile = "", "", claim.RoleController, "legacy"
	if err := store.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	next := c
	next.Generation, next.LaunchProfile = c.Generation+1, "rebuilt"
	next.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "31002:900002",
		Tmux: &runtime.TmuxLocator{Window: "@4", Pane: "%50"}}
	if err := store.PutClaim(ctx, next); err != nil {
		t.Fatal(err)
	}

	if confirmed, err := store.ConfirmLaunch(ctx, c.Token, next.Generation); err != nil || !confirmed {
		t.Fatalf("confirm generation %d = %v, %v; want its row confirmed", next.Generation, confirmed, err)
	}
	confirmedAt := `select confirmed_at::text from claim_launches where claim = $1 and generation = $2`
	first := rowsAsText(t, store, confirmedAt, string(c.Token), int64(next.Generation))
	if confirmed, err := store.ConfirmLaunch(ctx, c.Token, next.Generation); err != nil || confirmed {
		t.Fatalf("confirm generation %d again = %v, %v; want nothing written", next.Generation, confirmed, err)
	}
	if again := rowsAsText(t, store, confirmedAt, string(c.Token), int64(next.Generation)); !slices.Equal(again, first) {
		t.Fatalf("the second ready moved the confirmation from %v to %v", first, again)
	}
	if got, want := launchRows(t, store, c.Token), []string{"(4,legacy,f)", "(5,rebuilt,t)"}; !slices.Equal(got, want) {
		t.Fatalf("the launch rows after generation 5's ready are %v, want %v", got, want)
	}
	if confirmed, err := store.ConfirmLaunch(ctx, c.Token, c.Generation); err != nil || !confirmed {
		t.Fatalf("the late ready of generation %d = %v, %v; want its own row confirmed", c.Generation, confirmed, err)
	}
	if confirmed, err := store.ConfirmLaunch(ctx, c.Token, next.Generation+1); err != nil || confirmed {
		t.Fatalf("confirm generation %d, which no row holds = %v, %v; want nothing written", next.Generation+1, confirmed, err)
	}
	if got, want := launchRows(t, store, c.Token), []string{"(4,legacy,t)", "(5,rebuilt,t)"}; !slices.Equal(got, want) {
		t.Fatalf("the launch rows after the late ready are %v, want %v: each ready writes its own row", got, want)
	}
}

// runTheLaunchProfileWayBack runs the way back of the release that records each launch's role
// profile on conn, which a rollback past it runs first, before the way back of the same release's
// 20261202161332_published_controller_notices (runThePublishedControllerNoticesWayBack) and before
// the ways back of every earlier release, 20261206031656_next_change_follows_repo's, then
// 20261204192929_pull_requests_by_repository_and_number's, then the sign-off wake's, then the
// three of runTheClaimTokenWaysBack, since a rollback runs the newest release's ways back first,
// whatever their stamps.
func runTheLaunchProfileWayBack(t *testing.T, conn *wayBackConn) {
	t.Helper()
	if _, err := conn.run(t, wayBackOf(t, launchProfileVersion, launchProfileRelease), ""); err != nil {
		t.Fatalf("run the way back of %s: %v", launchProfileRelease, err)
	}
}

// The way back of the release that records each launch's role profile, run as the migration's
// header and its rollback file, docs/rollbacks/20261205230000_launch_profile.md, carry it: one
// transaction, here on a connection of its own. It takes the key `profile` off each queued
// step_record row, which the release before refuses to decode, drops the two columns, keeps the
// launch's row and deletes the version row, which leaves exactly the store the release before
// migrated, every migration below this one. The header says each statement runs again with no
// error, so the block runs a second time and must leave the store as the first run left it. The
// roll forward adds both columns again, empty, and the schema is the one this release migrated.
// The control: before the way back, the queued end holds the key.
func TestTheLaunchProfileWayBackLeavesWhatTheReleaseBeforeReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, launchProfileVersion)
	c := tmuxClaim("legion-LEGION-209-implementer")
	// Seed this migration's schema directly, without requiring the current claim writer's columns.
	execAll(t, store, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('`+string(c.Token)+`', 'legion', 'LEGION-208', 'LEGION-209', 'implementer', 4,
		'ses_implementer', '/state/sessions/implementer.jsonl', 'idle', 1, 2, 1, 3)`,
		`insert into claim_launches (claim, generation, role_profile, confirmed_at)
			values ('`+string(c.Token)+`', 4, 'rebuilt', null)`)
	if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('step_record', 'LEGION-209', $1, 0, now(), '')`, `{"id":"0b9e5c2a-7f43-5d1e-9a6b-3c4d5e6f7a8b","task":"default","step":3,`+
		`"kind":"step","role":"implementer","type":"implementation","agent":"`+string(c.Token)+`","generation":1,"profile":"rebuilt",`+
		`"ended_at":"2026-12-05T02:00:00Z","result":"passed"}`); err != nil {
		t.Fatalf("queue an end as this release writes it: %v", err)
	}
	if keys := stepRecordKeys(t, store); !slices.Contains(keys, "profile") {
		t.Fatalf("control: the queued end holds the keys %v, want profile among them, which the release before refuses", keys)
	}
	migrated := schemaShape(t, store)
	released := emptyStore(t)
	migrateThrough(t, released, launchProfileVersion-1)
	releasedShape := schemaShape(t, released)

	block := wayBackOf(t, launchProfileVersion, launchProfileRelease)
	lines := strings.Split(strings.TrimSpace(block), "\n")
	if len(lines) < 3 || lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %s is not one transaction:\n%s", launchProfileRelease, block)
	}
	conn := openWayBackConn(t, store)
	for run := 1; run <= 2; run++ {
		runTheLaunchProfileWayBack(t, conn)
		if keys := stepRecordKeys(t, store); slices.Contains(keys, "profile") {
			t.Errorf("after run %d of the way back the queued end holds the keys %v, with profile, which the release before refuses", run, keys)
		}
		if got := rowsAsText(t, store, `select generation::text from claim_launches`); !slices.Equal(got, []string{"4"}) {
			t.Fatalf("after run %d of the way back claim_launches holds %v, want the launch's row the release before reads", run, got)
		}
		if got := schemaShape(t, store); !reflect.DeepEqual(got, releasedShape) {
			extra, missing := shapeDiff(got, releasedShape)
			t.Fatalf("the store after run %d of the way back is not the store the release before migrated:\nit holds besides: %q\nit lacks: %q", run, extra, missing)
		}
	}

	migrateThrough(t, store, launchProfileVersion)
	if got := schemaShape(t, store); !reflect.DeepEqual(got, migrated) {
		extra, missing := shapeDiff(got, migrated)
		t.Fatalf("the store after the roll forward is not the store this release migrated:\nit holds besides: %q\nit lacks: %q", extra, missing)
	}
	if got, want := launchRows(t, store, c.Token), []string{"(4,-,f)"}; !slices.Equal(got, want) {
		t.Fatalf("after the roll forward the launch rows are %v, want %v: the profile went with the way back", got, want)
	}
}
