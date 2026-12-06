package store

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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
// profile on conn, which a rollback past it runs before the way back of
// 20261204000500_stacked_merge_snapshots and every way back below it, since the ways back of a
// rollback run newest first.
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
	c.LaunchProfile = "rebuilt"
	if err := store.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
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
