package store

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// claimsReadsVersion is the version of 20261205105245_claims_reads.up.sql, the migration that adds
// claims.retired and the indexes of the daemon's reads of claims (dispatch://INFRA-7786).
const claimsReadsVersion = 20261205105245

// beforeClaimsReads is a database migrated up to the migration before claims_reads, and a store on
// it: the database a daemon of the release before this one leaves.
func beforeClaimsReads(t *testing.T) (string, *Store) {
	t.Helper()
	dsn := emptyDatabase(t)
	st, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	migrateThrough(t, st, claimsReadsVersion-1)
	return dsn, st
}

// tokensOf is the tokens of claims, in their order.
func tokensOf(claims []supervise.Claim) []claim.Token {
	tokens := make([]claim.Token, 0, len(claims))
	for _, c := range claims {
		tokens = append(tokens, c.Token)
	}
	return tokens
}

// projectTokens is every token of project in the database st reaches, in the order order names.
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

// The read of every claim of one project is one statement through claims_project, reading no
// claim of another project, in each plan form, on the project fixture, whose other projects'
// claims outnumber the project's twelve to one; it answers every claim of the project in token
// order, main's whole read filtered to the project. On a database holding one claim of another
// project beside the project's, it is one statement that reads at most the project's claims and
// that one claim, whichever path PostgreSQL takes. An empty project reads one statement and no row.
func TestEveryClaimOfAProjectIsOneStatementThroughItsIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPlanFixture(t, pgplan.ProjectFixture)
	want := projectTokens(t, f.st, "legion", "token")
	reads := map[string]func(project string) ([]supervise.Claim, error){
		"EveryClaimOfProject": func(project string) ([]supervise.Claim, error) { return f.st.EveryClaimOfProject(ctx, project) },
		"EveryClaimOfProjectTx": func(project string) (claims []supervise.Claim, err error) {
			err = f.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				claims, err = f.st.EveryClaimOfProjectTx(ctx, tx, project)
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
		"EveryClaimOfProject": func() ([]supervise.Claim, error) { return one.st.EveryClaimOfProject(ctx, "legion") },
		"EveryClaimOfProjectTx": func() (claims []supervise.Claim, err error) {
			err = one.inTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				claims, err = one.st.EveryClaimOfProjectTx(ctx, tx, "legion")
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

// The operator's page of claims is one statement through claims_project, with the project and the
// page's token range in its condition, reading no claim of another project and none at or before
// the page's cursor (the first page reads limit+1 rows in order; a page near the project's end may
// read the rest of it and sort, which PostgreSQL finds cheaper on 2,500 claims), and says whether
// more follow; its pages put end to end are every claim of the project in Go's byte order, which
// the operator's list answers in, where the database's own collation could order them otherwise.
func TestTheOperatorsPageSaysWhetherMoreFollow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPlanFixture(t, pgplan.ProjectFixture)
	var all []claim.Token
	after, pages := claim.Token(""), 0
	for {
		f.meter.Reset()
		page, more, err := f.st.ClaimsPage(ctx, "legion", after, ClaimsPageLimit)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		statements := f.meter.Statements()
		if len(statements) != 1 {
			t.Fatalf("page %d sent %d statements, want one", pages, len(statements))
		}
		pgplan.Require(t, "a page", statements[0], "claims",
			scans(pgplan.Scan{Index: "claims_project", Key: []string{"project"}, Range: "token", Rows: int64(pgplan.ProjectLegion - len(all))}))
		for _, measured := range statements[0].Measured {
			for _, scan := range pgplan.IndexScans(t, measured.Plan, "claims") {
				if !strings.Contains(scan.IndexCond, "token") {
					t.Errorf("page %d, %s plan: the scan's condition %q holds no token range", pages, measured.Form, scan.IndexCond)
				}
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
		if _, _, err := f.st.ClaimsPage(ctx, "legion", "", limit); err == nil {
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
			page, more, err := exact.st.ClaimsPage(ctx, "legion", after, ClaimsPageLimit)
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
	every, err := order.st.EveryClaimOfProject(ctx, "legion")
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := tokensOf(every)
	slices.Sort(wantOrder)
	var paged []claim.Token
	after = ""
	for {
		page, more, err := order.st.ClaimsPage(ctx, "legion", after, 1)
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

// legacySeed writes 2,500 claims of project legion and 3,000 of project other, one legion claim
// with a per-claim Sandbox locator that lacks its pod's uid, as a release before the pod layout
// wrote it.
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

// Of the boot's two reads of the whole database, the store's is one statement a call and keeps
// main's answers: HasLegacySandboxClaims, on a database of the release before this one and on one
// migrated through it, finds the legacy locator of a legion claim, and none among other's claims.
// The other, internal/record's RecentClaimIssues, is held there
// (TestRecentClaimIssuesKeepsMainsAnswerInOneStatement).
func TestTheBootsDatabaseReadsAreOneStatementEach(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before, _ := beforeClaimsReads(t)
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

// retiredDisagreements is how many claims hold a retired that is not state = 'retired'.
func retiredDisagreements(t *testing.T, st *Store) int {
	t.Helper()
	var wrong int
	if err := st.pool.QueryRow(context.Background(), "select count(*) from claims where retired is distinct from (state = 'retired')").Scan(&wrong); err != nil {
		t.Fatal(err)
	}
	return wrong
}

// claims.retired is state = 'retired' on every row: after the migration's backfill of a populated
// table, after a retirement and after a retry (rule 4 of the data rules in the spec's Design).
func TestRetiredIsTheStateRetired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, st := beforeClaimsReads(t)
	if _, err := st.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select format('legion-legion-legion-%s-implementer', n), 'legion', 'LEGION-' || n, 'LEGION-' || n, 'implementer', 0, '', '',
			(array['idle', 'working', 'suspended', 'failed', 'retired'])[n % 5 + 1], 0, 0, 0, 0 from generate_series(1, 100) as n`); err != nil {
		t.Fatal(err)
	}
	migrateThrough(t, st, claimsReadsVersion)
	if wrong := retiredDisagreements(t, st); wrong != 0 {
		t.Fatalf("after the backfill %d claims hold a retired that is not their state's", wrong)
	}
	c := tmuxClaim("legion-legion-legion-500-implementer")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.State = supervise.StateRetired
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if wrong := retiredDisagreements(t, st); wrong != 0 {
		t.Fatalf("after a retirement %d claims hold a retired that is not their state's", wrong)
	}
	c.State = supervise.StateIdle
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var retired bool
	if err := st.pool.QueryRow(ctx, "select retired from claims where token = $1", string(c.Token)).Scan(&retired); err != nil || retired {
		t.Fatalf("after a retry the claim's retired = %t (%v), want false", retired, err)
	}
	if wrong := retiredDisagreements(t, st); wrong != 0 {
		t.Fatalf("after a retry %d claims hold a retired that is not their state's", wrong)
	}
}

// A grant whose tree or issue holds a NUL, or bytes UTF-8 cannot read, names no key a stored claim
// can hold: GrantClaim answers no claim and no error, and sends no statement.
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

// The widest token a Dispatch key makes fits claims_project's entry beside its project: on a
// database of the release before this one, a claim whose token has a 10-character project, a
// 10-character issue project, a 19-digit number and the longest agent name the role grammar
// admits, written incompressible, then this change's migration builds claims_project, and the
// claim reads back through it.
func TestTheMigrationIndexesTheWidestTokenADispatchKeyMakes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn, st := beforeClaimsReads(t)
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
	migrateThrough(t, st, claimsReadsVersion)
	meter := pgplan.New(t, "claims")
	read := meteredStore(t, dsn, meter)
	claims, err := read.EveryClaimOfProject(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 1 || claims[0].Token != token {
		t.Fatalf("the read through claims_project answered %v, want %s", tokensOf(claims), token)
	}
}
