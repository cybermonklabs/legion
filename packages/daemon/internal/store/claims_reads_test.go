package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

const claimsReadsVersion = 20261205105245
const shownClaimsVersion = 20261211045931

const claimsWithoutDeduplicationVersion = 20261212194018

func beforeClaimsReadIndexes(t *testing.T) (string, *Store) {
	t.Helper()
	ctx := context.Background()
	dsn := emptyDatabase(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, version := range []int{claimsReadsVersion, shownClaimsVersion, claimsWithoutDeduplicationVersion} {
		if !slices.ContainsFunc(all, func(migration migrations.Migration) bool { return migration.Version == version }) {
			t.Fatalf("no embedded migration has the version %d", version)
		}
	}
	baseline := slices.DeleteFunc(all, func(migration migrations.Migration) bool {
		return migration.Version == claimsReadsVersion || migration.Version == shownClaimsVersion ||
			migration.Version == claimsWithoutDeduplicationVersion || migration.Version >= claimsOverVersion
	})
	if _, err := st.migrate(ctx, baseline); err != nil {
		t.Fatalf("migrate the baseline without the claims-read migrations: %v", err)
	}
	return dsn, st
}

func migrateClaimsAtHead(t *testing.T, st *Store) {
	t.Helper()
	migrateThrough(t, st, shownClaimsVersion)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if _, err := st.apply(context.Background(), migration); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
	if err := st.BuildClaimIndexes(context.Background()); err != nil {
		t.Fatalf("build the indexes of claims: %v", err)
	}
}

func tokensOf(claims []supervise.Claim) []claim.Token {
	tokens := make([]claim.Token, 0, len(claims))
	for _, c := range claims {
		tokens = append(tokens, c.Token)
	}
	return tokens
}

func projectTokens(t *testing.T, st *Store, project, order string) []claim.Token {
	t.Helper()
	rows, err := st.pool.Query(context.Background(), "select token from claims where project = $1 order by "+order, project)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := pgx.CollectRows(rows, pgx.RowTo[claim.Token])
	if err != nil {
		t.Fatal(err)
	}
	return tokens
}

func TestEveryClaimOfAProjectIsOneStatementThroughItsIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPlanFixture(t, pgplan.ProjectFixture)
	want := projectTokens(t, f.st, "legion", "token")
	reads := map[string]func(project string) ([]supervise.Claim, error){
		"projectClaimsForTest": func(project string) ([]supervise.Claim, error) { return f.st.projectClaimsForTest(ctx, project) },
		"projectClaimsTxForTest": func(project string) (claims []supervise.Claim, err error) {
			err = f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				claims, err = projectClaimsTxForTest(ctx, tx, project)
				return err
			})
			return claims, err
		},
	}
	for name, read := range reads {
		f.meter.Reset()
		claims, err := read("legion")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := tokensOf(claims); !slices.Equal(got, want) {
			t.Errorf("%s answered %d claims, want the project's %d in token order", name, len(got), len(want))
		}
		statements := f.meter.Statements()
		if len(statements) != 1 {
			t.Fatalf("%s sent %d statements that read claims, want one", name, len(statements))
		}
		pgplan.Require(t, name, statements[0], "claims", byProject(pgplan.ProjectLegion))
		for _, measured := range statements[0].Measured {
			if measured.RowsRead != pgplan.ProjectLegion {
				t.Errorf("%s, %s plan: read %d rows, want the project's %d", name, measured.Form, measured.RowsRead, pgplan.ProjectLegion)
			}
		}
		f.meter.Reset()
		if claims, err := read("nobody"); err != nil || len(claims) != 0 {
			t.Errorf("%s of an empty project = %d claims, %v; want none", name, len(claims), err)
		}
		if statements := f.meter.Statements(); len(statements) != 1 {
			t.Errorf("%s of an empty project sent %d statements, want one", name, len(statements))
		}
	}

	one := newPlanFixture(t, pgplan.ProjectFixture, `delete from claims where project <> 'legion' and token <> 'legion-other-other-1-implementer'`,
		"analyze claims")
	for name, read := range map[string]func() ([]supervise.Claim, error){
		"projectClaimsForTest": func() ([]supervise.Claim, error) { return one.st.projectClaimsForTest(ctx, "legion") },
		"projectClaimsTxForTest": func() (claims []supervise.Claim, err error) {
			err = one.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				claims, err = projectClaimsTxForTest(ctx, tx, "legion")
				return err
			})
			return claims, err
		},
	} {
		one.meter.Reset()
		claims, err := read()
		if err != nil {
			t.Fatal(err)
		}
		if len(claims) != pgplan.ProjectLegion || slices.Contains(tokensOf(claims), "legion-other-other-1-implementer") {
			t.Errorf("%s beside one claim of other answered %d claims, want the project's %d and not other's", name, len(claims), pgplan.ProjectLegion)
		}
		statements := one.meter.Statements()
		if len(statements) != 1 {
			t.Fatalf("%s sent %d statements, want one", name, len(statements))
		}
		for _, measured := range statements[0].Measured {
			if measured.RowsRead > pgplan.ProjectLegion+1 {
				t.Errorf("%s, %s plan: read %d rows, want at most the project's %d and the one claim of other", name, measured.Form, measured.RowsRead, pgplan.ProjectLegion+1)
			}
		}
	}
}

const operatorTreeSeed = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
	('LEGION-1', 'LEGION-1', 'LEGION', 'open root', 'implementing', 0, 'in_progress', '1', 0),
	('LEGION-40', 'LEGION-40', 'LEGION', 'done root an operator tree holds', 'done', 0, 'done', '40', 0);
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
	select 'LEGION-' || n, case when n < 40 then 'LEGION-1' else 'LEGION-40' end, 'LEGION', 'child', 'done', 0, 'done', n::text, 0
	from generate_series(2, 60) as n where n <> 40;
insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started, cleanup_confirmed_at)
	values ('legion', 'LEGION-40', 1, 'operator', false, null);
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
	select format('legion-legion-legion-%s-%s', n, role), 'legion', case when n < 40 then 'LEGION-1' else 'LEGION-40' end,
		'LEGION-' || n, role, 0, '', '', case when role = 'tester' and n % 3 = 0 then 'idle' else 'queued' end, 0, 0, 0, 0
	from generate_series(1, 60) as n, unnest(array['architect', 'implementer', 'tester']) as role;
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
	values ('legion-legion-legion-1000-merger', 'legion', 'LEGION-40', 'LEGION-1000', 'merger', 0, '', '', 'queued', 0, 0, 0, 0);
analyze claims;
analyze issues`

func TestAPageOfShownClaimsWalksTheOverClaimsFromItsCursor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPlanFixture(t, pgplan.HistoryFixture, operatorTreeSeed)
	now := time.Now().UTC()
	shown, err := f.st.ShownClaims(ctx, "legion", "LEGION", now)
	if err != nil {
		t.Fatal(err)
	}
	want := tokensOf(shown)
	if len(want) != 60*3+1 || !slices.Contains(want, "legion-legion-legion-1000-merger") {
		t.Fatalf("the whole read shows %d claims, want the two trees' %d and the moved issue's one", len(want), 60*3)
	}
	const limit = 7
	var paged []claim.Token
	after := claim.Token("")
	for {
		f.meter.Reset()
		page, more, err := f.st.ShownClaimsPage(ctx, "legion", "LEGION", now, after, limit)
		if err != nil {
			t.Fatal(err)
		}
		statements := f.meter.Statements()
		if len(statements) != 1 {
			t.Fatalf("a page sent %d statements, want one", len(statements))
		}
		pgplan.Require(t, "a page", statements[0], "claims", scans(pageScans(limit+1)...))
		for _, measured := range statements[0].Measured {
			for _, scan := range pgplan.IndexScans(t, measured.Plan, "claims") {
				if read := math.Round(scan.Loops * (scan.Rows + scan.RowsRemovedByFilter)); read > limit+1 {
					t.Errorf("the page after %q, %s: %s reads %.0f rows across %.0f loops, above page bound %d",
						after, measured.Form, scan.String(), read, scan.Loops, limit+1)
				}
			}
		}
		paged = append(paged, tokensOf(page)...)
		if !more {
			break
		}
		after = page[len(page)-1].Token
	}
	if !slices.Equal(paged, want) {
		t.Errorf("the pages put end to end are %v, want the whole read's %v", paged, want)
	}
}

func TestTheOperatorsPageSaysWhetherMoreFollow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPlanFixture(t, pgplan.ProjectFixture, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		select distinct issue, tree, 'LEGION', issue, 'implementing', 0, 'in_progress', issue, 0 from claims where project = 'legion';
		update issues set status = 'done' where key <> tree and split_part(key, '-', 2)::int % 2 = 0;
		analyze claims;
		analyze issues`)
	var all []claim.Token
	after, pages := claim.Token(""), 0
	for {
		f.meter.Reset()
		page, more, err := f.st.ShownClaimsPage(ctx, "legion", "LEGION", time.Now().UTC(), after, ClaimsPageLimit)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) > ClaimsPageLimit {
			t.Errorf("page returned %d claims, above the limit %d", len(page), ClaimsPageLimit)
		}
		pages++
		statements := f.meter.Statements()
		if len(statements) != 1 {
			t.Fatalf("page %d sent %d statements, want one", pages, len(statements))
		}
		pgplan.Require(t, "a page", statements[0], "claims", scans(pageScans(ClaimsPageLimit+1)...))
		for _, measured := range statements[0].Measured {
			for _, scan := range pgplan.IndexScans(t, measured.Plan, "claims") {
				if read := scan.Loops * (scan.Rows + scan.RowsRemovedByFilter); read > float64(ClaimsPageLimit+1) {
					t.Errorf("page %d, %s: %s reads %.0f rows across %.0f loops, above page bound %d", pages, measured.Form, scan.String(), read, scan.Loops, ClaimsPageLimit+1)
				}
			}
			var outer struct {
				NodeType string  `json:"Node Type"`
				Rows     float64 `json:"Actual Rows"`
			}
			if err := json.Unmarshal(measured.Plan, &outer); err != nil {
				t.Fatalf("page %d, %s plan: %v", pages, measured.Form, err)
			}
			if outer.NodeType != "Limit" || outer.Rows > float64(ClaimsPageLimit+1) {
				t.Errorf("page %d, %s plan: outer node %q returned %g rows, want a Limit returning at most %d",
					pages, measured.Form, outer.NodeType, outer.Rows, ClaimsPageLimit+1)
			}
		}
		all = append(all, tokensOf(page)...)
		if !more {
			break
		}
		after = page[len(page)-1].Token
	}
	if pages != 3 {
		t.Errorf("2,500 claims took %d pages of 1,000, want 3", pages)
	}
	want := projectTokens(t, f.st, "legion", `token collate "C"`)
	if !slices.Equal(all, want) {
		t.Errorf("the pages put end to end hold %d claims, want the project's %d in byte order", len(all), len(want))
	}
	for _, limit := range []int{0, ClaimsPageLimit + 1} {
		if _, _, err := f.st.ShownClaimsPage(ctx, "legion", "LEGION", time.Now().UTC(), "", limit); err == nil {
			t.Errorf("a page of %d claims was answered, want it refused", limit)
		}
	}

	for _, c := range []struct {
		claims, pages int
	}{{ClaimsPageLimit, 1}, {ClaimsPageLimit + 1, 2}} {
		exact := newPlanFixture(t, pgplan.ProjectFixture, `delete from claims where project = 'legion'`,
			`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
				launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			select format('legion-legion-legion-%s-implementer', n), 'legion', 'LEGION-' || n, 'LEGION-' || n, 'implementer', 0, '', '',
				'idle', 0, 0, 0, 0 from generate_series(1, `+strconv.Itoa(c.claims)+`) as n`, "analyze claims")
		got, after := 0, claim.Token("")
		for {
			page, more, err := exact.st.ShownClaimsPage(ctx, "legion", "LEGION", time.Now().UTC(), after, ClaimsPageLimit)
			if err != nil {
				t.Fatal(err)
			}
			got++
			if !more {
				break
			}
			after = page[len(page)-1].Token
		}
		if got != c.pages {
			t.Errorf("%d claims took %d pages, want %d", c.claims, got, c.pages)
		}
	}

	order := newPlanFixture(t, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
		('legion-legion-legion-9-a-c', 'legion', 'LEGION-9', 'LEGION-9', 'implementer', 0, '', '', 'idle', 0, 0, 0, 0),
		('legion-legion-legion-9-ab', 'legion', 'LEGION-9', 'LEGION-9', 'implementer', 0, '', '', 'idle', 0, 0, 0, 0)`, "analyze claims")
	every, err := order.st.ShownClaims(ctx, "legion", "LEGION", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := tokensOf(every)
	slices.Sort(wantOrder)
	var paged []claim.Token
	after = ""
	for {
		page, more, err := order.st.ShownClaimsPage(ctx, "legion", "LEGION", time.Now().UTC(), after, 1)
		if err != nil {
			t.Fatal(err)
		}
		paged = append(paged, tokensOf(page)...)
		if !more {
			break
		}
		after = page[len(page)-1].Token
	}
	if !slices.Equal(paged, wantOrder) {
		t.Errorf("the pages of one claim put end to end are %v, want %v, Go's byte order", paged, wantOrder)
	}
}

const legacySeed = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select format('legion-legion-legion-%s-implementer', n), 'legion', 'LEGION-' || n, 'LEGION-' || n, 'implementer', 0, '', '',
	'idle', 0, 0, 0, 0 from generate_series(1, 2500) as n;
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select format('legion-other-other-%s-implementer', n), 'other', 'OTHER-' || n, 'OTHER-' || n, 'implementer', 0, '', '',
	'idle', 0, 0, 0, 0 from generate_series(1, 3000) as n;
update claims set locator = '{"runtime": "sandbox", "claim": "legion-legion-legion-7-implementer", "sandbox": {"name": "legion-legion-legion-7"}}'
	where token = 'legion-legion-legion-7-implementer';
analyze claims`

func TestTheBootsDatabaseReadsAreOneStatementEach(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before, _ := beforeClaimsReadIndexes(t)
	seedDatabase(t, before, legacySeed)
	migrated := migratedStoreTemplate.Clone(t, "legion_store_legacy")
	seedDatabase(t, migrated, legacySeed)
	for name, dsn := range map[string]string{"before the migration": before, "after it": migrated} {
		meter := pgplan.New(t, "claims")
		st := meteredStore(t, dsn, meter)
		legion, err := st.HasLegacySandboxClaims(ctx, "legion")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		other, err := st.HasLegacySandboxClaims(ctx, "other")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !legion || other {
			t.Errorf("%s: legion holds a legacy locator = %t and other = %t, want true and false", name, legion, other)
		}
		if statements := meter.Statements(); len(statements) != 2 {
			t.Errorf("%s: the two reads sent %d statements that read claims, want one each", name, len(statements))
		}
	}
}

func TestLegacySandboxCensusIgnoresOverClaims(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		status string
		over   bool
	}{{"done", true}, {"triage", true}, {"icebox", true}, {"backlog", false}} {
		t.Run(tc.status, func(t *testing.T) {
			t.Parallel()
			dsn := migratedStoreTemplate.Clone(t, "legion_store_over_legacy_"+tc.status)
			seedDatabase(t, dsn, legacySeed)
			st := meteredStore(t, dsn, pgplan.New(t, "claims"))
			legacy, err := st.HasLegacySandboxClaims(ctx, "legion")
			if err != nil || !legacy {
				t.Fatalf("live legacy locator: found=%t err=%v, want true", legacy, err)
			}
			seedDatabase(t, dsn, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
				values ('LEGION-7', 'LEGION-7', 'LEGION', 'issue 7', 'done', 1, '`+tc.status+`', 'r7', 1);
				update claims set state = 'queued' where token = 'legion-legion-legion-7-implementer'`)
			legacy, err = st.HasLegacySandboxClaims(ctx, "legion")
			if err != nil || legacy == tc.over {
				t.Fatalf("queued legacy locator of an issue in %s: found=%t err=%v, want %t", tc.status, legacy, err, !tc.over)
			}
		})
	}
}

func overDisagreements(t *testing.T, st *Store) int {
	t.Helper()
	var wrong int
	if err := st.pool.QueryRow(context.Background(), `select count(*) from claims c where c.over is distinct from
		(c.state = 'queued' and exists (select 1 from issues i where i.key = c.issue and i.status in ('done', 'triage', 'icebox')))`).Scan(&wrong); err != nil {
		t.Fatal(err)
	}
	return wrong
}

func TestOverIsAQueuedClaimOfAnIssueThatLeftTheWorkflow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, st := beforeClaimsReadIndexes(t)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		select 'LEGION-' || n, 'LEGION-' || n, 'LEGION', 'issue ' || n, 'done', 1,
			(array['done', 'in_progress', 'triage', 'backlog', 'icebox'])[n % 5 + 1], 'r' || n, 1 from generate_series(1, 100) as n`)
	if _, err := st.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select format('legion-legion-legion-%s-implementer', n), 'legion', 'LEGION-' || n, 'LEGION-' || n, 'implementer', 0, '', '',
			(array['idle', 'working', 'queued', 'failed', 'retired'])[(n / 5) % 5 + 1], 0, 0, 0, 0 from generate_series(1, 100) as n`); err != nil {
		t.Fatal(err)
	}
	migrateClaimsAtHead(t, st)
	if wrong := overDisagreements(t, st); wrong != 0 {
		t.Fatalf("after the backfill %d claims hold an over that is not their state's and issue's", wrong)
	}
	over := func(token claim.Token) bool {
		t.Helper()
		var o bool
		if err := st.pool.QueryRow(ctx, "select over from claims where token = $1", string(token)).Scan(&o); err != nil {
			t.Fatal(err)
		}
		return o
	}
	live := func(token claim.Token) bool {
		t.Helper()
		claims, err := st.LiveClaims(ctx, "legion")
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(claims, func(c supervise.Claim) bool { return c.Token == token })
	}
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-500', 'LEGION-500', 'LEGION', 'a root', 'implementing', 1, 'in_progress', 'z', 1)`)
	c := tmuxClaim("legion-legion-legion-500-implementer")
	c.Issue, c.Tree = "LEGION-500", "LEGION-500"
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	execAll(t, st, `update issues set status = 'done', phase = 'done' where key = 'LEGION-500'`)
	if over(c.Token) || !live(c.Token) {
		t.Fatal("a running claim of a done issue is over, want it live until its session ends")
	}
	c.State, c.Locator = supervise.StateQueued, nil
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if !over(c.Token) || live(c.Token) {
		t.Fatal("after the end of its session the claim of a done issue is live, want it over and out of the live read")
	}
	execAll(t, st, `update issues set status = 'todo', phase = 'admitted', generation = 2 where key = 'LEGION-500'`)
	if over(c.Token) || !live(c.Token) {
		t.Fatal("after the re-admission of its issue the queued claim is over, want it live")
	}
	c.State, c.Generation = supervise.StateLaunching, 2
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if over(c.Token) {
		t.Fatal("after its next start the claim is over, want it live")
	}
	if wrong := overDisagreements(t, st); wrong != 0 {
		t.Fatalf("at the end %d claims hold an over that is not their state's and issue's", wrong)
	}
}

func TestTheClaimsOfNamedIssuesAreThoseIssuesClaims(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPlanFixture(t, pgplan.ClaimsFixture, planSeed)
	want := projectTokens(t, f.st, "legion", "token")
	want = slices.DeleteFunc(want, func(token claim.Token) bool {
		return !strings.HasPrefix(string(token), "legion-legion-legion-7-") &&
			!strings.HasPrefix(string(token), "legion-legion-legion-44-")
	})
	if len(want) != 7 {
		t.Fatalf("the fixture holds %d claims of LEGION-7 and LEGION-44, want 7", len(want))
	}
	claims, err := f.st.IssuesClaims(ctx, "legion", []string{planIssue, "LEGION-44"})
	if err != nil {
		t.Fatal(err)
	}
	if got := tokensOf(claims); !slices.Equal(got, want) {
		t.Errorf("IssuesClaims answered %v, want the two issues' claims in token order %v", got, want)
	}
	if err := f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		inTx, err := f.st.IssuesClaimsTx(ctx, tx, "legion", []string{planIssue, "LEGION-44"})
		if err != nil {
			return err
		}
		if got := tokensOf(inTx); !slices.Equal(got, want) {
			t.Errorf("IssuesClaimsTx answered %v, want %v", got, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if other, err := f.st.IssuesClaims(ctx, "other", []string{planIssue, "LEGION-44"}); err != nil || len(other) != 0 {
		t.Errorf("IssuesClaims of project other answered %d claims, %v; want none", len(other), err)
	}
	f.meter.Reset()
	if none, err := f.st.IssuesClaims(ctx, "legion", nil); err != nil || len(none) != 0 {
		t.Errorf("IssuesClaims of no issue answered %d claims, %v; want none", len(none), err)
	}
	if statements := f.meter.Statements(); len(statements) != 0 {
		t.Errorf("IssuesClaims of no issue sent %d statements, want none", len(statements))
	}
}

func TestTheGrantClaimOfAnUnstorableKeyIsNoClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPlanFixture(t, pgplan.ClaimsFixture)
	for _, c := range []struct{ issue, tree string }{
		{"LEGION-7", "LEGION-5\x00"},
		{"LEGION-7\x00", "LEGION-5"},
		{"LEGION-7", "LEGION-\xff"},
		{"LEGION-\xfe7", "LEGION-5"},
	} {
		f.meter.Reset()
		got, found, err := f.st.GrantClaim(ctx, "legion", c.issue, c.tree, "ses-32")
		if err != nil || found {
			t.Errorf("GrantClaim(%q, %q) = %s, %t, %v; want no claim and no error", c.issue, c.tree, got.Token, found, err)
		}
		if statements := f.meter.Statements(); len(statements) != 0 {
			t.Errorf("GrantClaim(%q, %q) sent %d statements, want none", c.issue, c.tree, len(statements))
		}
	}
}

func TestTheMigrationIndexesTheWidestTokenADispatchKeyMakes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn, st := beforeClaimsReadIndexes(t)
	letters := strings.ToLower(strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' {
			return r
		}
		return 'q'
	}, incompressible(64)))
	project := letters[:10]
	agent := claim.Agent("z" + letters[10:41])
	issue := strings.ToUpper(letters[41:51]) + "-1234567890123456789"
	token, err := claim.AgentToken(project, issue, agent)
	if err != nil {
		t.Fatalf("the widest token: %v", err)
	}
	if _, err := st.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $3, 'implementer', 0, '', '', 'idle', 0, 0, 0, 0)`, string(token), project, issue); err != nil {
		t.Fatal(err)
	}
	migrateClaimsAtHead(t, st)
	meter := pgplan.New(t, "claims")
	read := meteredStore(t, dsn, meter)
	claims, err := read.projectClaimsForTest(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 1 || claims[0].Token != token {
		t.Fatalf("the read through claims_project answered %v, want %s", tokensOf(claims), token)
	}
}

func TestTheLiveReadsKeepTheirPlannerSettingInsideTheRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := migratedStoreTemplate.Clone(t, "legion_store_live_setting")
	seedDatabase(t, dsn, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
	('legion-legion-legion-1-implementer', 'legion', 'LEGION-1', 'LEGION-1', 'implementer', 1, 'ses-1', '', 'working', 0, 0, 0, 0),
	('legion-legion-legion-2-implementer', 'legion', 'LEGION-1', 'LEGION-2', 'implementer', 1, 'ses-2', '', 'queued', 0, 0, 0, 0);
	insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
	('LEGION-1', 'LEGION-1', 'legion', 'root', 'implementing', 1, 'in_progress', '1', 0),
	('LEGION-2', 'LEGION-1', 'legion', 'child', 'done', 1, 'done', '2', 0)`)
	const live, retired = claim.Token("legion-legion-legion-1-implementer"), claim.Token("legion-legion-legion-2-implementer")
	sent := &sentStatements{}
	st := meteredStore(t, dsn, sent)

	readsClaims := func(sql string) bool { return strings.Contains(sql, "from claims") }
	onlyThePageCost := func(statements []string) error {
		savepoint := slices.Index(statements, "savepoint claims_live_read")
		read := slices.IndexFunc(statements, readsClaims)
		if savepoint < 0 || read < savepoint {
			return fmt.Errorf("the savepoint claims_live_read at %d and the read of claims at %d of %d statements, want the savepoint first",
				savepoint, read, len(statements))
		}
		var sets []string
		for _, sql := range statements[savepoint+1 : read] {
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(sql)), "set ") {
				sets = append(sets, sql)
			}
		}
		if want := []string{"set local random_page_cost = 1.1"}; !slices.Equal(sets, want) {
			return fmt.Errorf("between the savepoint claims_live_read and the read of claims it sent the set statements %q, want %q alone", sets, want)
		}
		return nil
	}
	setFirst := func(what string, mark int) {
		t.Helper()
		setting := "set local random_page_cost = " + storetext.LiveReadPageCost
		statements := sent.statements()[mark:]
		set := slices.Index(statements, setting)
		read := slices.IndexFunc(statements, readsClaims)
		if set < 0 || read < set {
			t.Errorf("%s sent %q at %d and its read of claims at %d of its %d statements, want the setting first",
				what, setting, set, read, len(statements))
		}
		if err := onlyThePageCost(statements); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	pageCost := func(ctx context.Context, tx pgx.Tx) (string, error) {
		var value string
		err := tx.QueryRow(ctx, "select current_setting('random_page_cost')").Scan(&value)
		return value, err
	}
	nextTransaction := func() string {
		t.Helper()
		value, err := ReadOnly(ctx, st.pool, "read random_page_cost", pageCost)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}

	connection := nextTransaction()
	if connection == storetext.LiveReadPageCost {
		t.Fatalf("the server plans with random_page_cost %s, the live reads' own, so no read here can tell the read's setting from it", connection)
	}
	mark := len(sent.statements())
	claims, err := st.LiveClaims(ctx, "legion")
	if err != nil {
		t.Fatalf("LiveClaims: %v", err)
	}
	if got := tokensOf(claims); !slices.Equal(got, []claim.Token{live}) {
		t.Errorf("LiveClaims answered %v, want %v", got, []claim.Token{live})
	}
	setFirst("LiveClaims", mark)
	if after := nextTransaction(); after != connection {
		t.Errorf("after LiveClaims the next transaction on its connection plans with random_page_cost %s, want the %s it had before", after, connection)
	}
	planted := sent.statements()[mark:]
	planted = slices.Insert(planted, slices.Index(planted, "savepoint claims_live_read")+1, "set local enable_seqscan = off")
	if onlyThePageCost(planted) == nil {
		t.Error("LiveClaims' statements with set local enable_seqscan = off added inside its savepoint pass the check, so it cannot see a live read that sets another planner setting")
	}

	const own = "7"
	probeWrite := func(ctx context.Context, tx pgx.Tx) (string, error) {
		var id string
		err := tx.QueryRow(ctx, "insert into live_read_probe values (1) returning xmin::text").Scan(&id)
		return id, err
	}
	ownTransaction := func(ctx context.Context, tx pgx.Tx) (string, error) {
		for _, statement := range []string{"set local random_page_cost = " + own, "create temp table live_read_probe (n int) on commit drop"} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return "", err
			}
		}
		return probeWrite(ctx, tx)
	}
	leftAsItWas := func(ctx context.Context, tx pgx.Tx, what, id string) error {
		value, err := pageCost(ctx, tx)
		if err != nil {
			return fmt.Errorf("after %s: %w", what, err)
		}
		if value != own {
			t.Errorf("after %s its caller's transaction plans with random_page_cost %s, want its own %s", what, value, own)
		}
		written, err := probeWrite(ctx, tx)
		if err != nil {
			return fmt.Errorf("after %s: %w", what, err)
		}
		if written != id {
			t.Errorf("after %s a row its caller's transaction writes takes transaction id %s, not the transaction's own %s: the read left the transaction inside a savepoint", what, written, id)
		}
		return nil
	}

	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		id, err := ownTransaction(ctx, tx)
		if err != nil {
			return err
		}
		for _, read := range []struct {
			name string
			read func() ([]supervise.Claim, error)
			want []claim.Token
		}{
			{"LiveClaimsTx", func() ([]supervise.Claim, error) { return st.LiveClaimsTx(ctx, tx, "legion") }, []claim.Token{live}},
			{"RecordClaimsTx", func() ([]supervise.Claim, error) {
				return st.RecordClaimsTx(ctx, tx, "legion", "legion", time.Now().UTC(), []string{"LEGION-2"})
			}, []claim.Token{live, retired}},
		} {
			mark := len(sent.statements())
			claims, err := read.read()
			if err != nil {
				return fmt.Errorf("%s: %w", read.name, err)
			}
			if got := tokensOf(claims); !slices.Equal(got, read.want) {
				t.Errorf("%s answered %v, want %v", read.name, got, read.want)
			}
			setFirst(read.name, mark)
			if err := leftAsItWas(ctx, tx, read.name, id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	holder, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(holder.Close)
	lock, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(ctx, "lock table claims in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		id, err := ownTransaction(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "set local lock_timeout = '100ms'"); err != nil {
			return err
		}
		_, readErr := st.LiveClaimsTx(ctx, tx, "legion")
		var pgErr *pgconn.PgError
		if !errors.As(readErr, &pgErr) || pgErr.Code != "55P03" {
			t.Errorf("LiveClaimsTx behind a lock of claims answered %v, want its read's lock_timeout (55P03)", readErr)
		}
		return leftAsItWas(ctx, tx, "a LiveClaimsTx that failed", id)
	}); err != nil {
		t.Fatal(err)
	}
}
