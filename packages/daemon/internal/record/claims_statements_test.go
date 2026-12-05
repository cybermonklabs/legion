package record

import (
	"bufio"
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// recordSeed is the rows the record's plan rows read beside pgplan.ClaimsFixture: the slot of
// LEGION-7 and a queued start of its merger, which no claim holds (the slot holders); and a name
// LEGION-7's architect left behind, which claim_sessions holds (the left arm of SessionOfTree).
const recordSeed = `insert into slots (issue, index, admitted_at) values ('LEGION-7', 0, now());
insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
	('supervise', 'LEGION-7', '{"op": "start", "role": "merger"}', 0, now(), '');
insert into claim_sessions (project, kind, name, claim) values
	('legion', 'session', 'left-30', 'legion-legion-legion-7-architect');
analyze`

// recordFixture is a store over a sealed database of pgplan.ClaimsFixture and recordSeed.
func recordFixture(t *testing.T) *store.Store {
	t.Helper()
	st := migratedStore(t)
	for _, seed := range []string{pgplan.ClaimsFixture, recordSeed} {
		if _, err := st.Pool().Exec(context.Background(), seed); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	pgplan.Seal(t, st.Pool(), "claims")
	return st
}

// recordRow is one row of the record's plan rows: the inventory lines its call holds, in the order
// it sends their statements, and the bound of each.
type recordRow struct {
	keys   []string
	call   func(ctx context.Context, tx pgx.Tx) error
	bounds []pgplan.Bound
}

func recordOne(key string, bound pgplan.Bound, call func(ctx context.Context, tx pgx.Tx) error) recordRow {
	return recordRow{keys: []string{key}, call: call, bounds: []pgplan.Bound{bound}}
}

func scansOf(s ...pgplan.Scan) pgplan.Bound { return pgplan.Bound{Scans: s} }

var (
	tokenScan   = pgplan.Scan{Index: "claims_pkey", Key: []string{"token"}, Rows: 1}
	sessionScan = func(rows int64) pgplan.Scan {
		return pgplan.Scan{Index: "claims_session", Key: []string{"md5(session)"}, Rows: rows}
	}
	issueScan = func(rows int64) pgplan.Scan {
		return pgplan.Scan{Index: "claims_issue", Key: []string{"issue", "project"}, Rows: rows}
	}
	issueAloneScan = func(rows int64) pgplan.Scan {
		return pgplan.Scan{Index: "claims_issue", Key: []string{"issue"}, Rows: rows}
	}
	treeScan = func(rows int64) pgplan.Scan {
		return pgplan.Scan{Index: "claims_tree", Key: []string{"tree"}, Rows: rows}
	}
)

// recordInventory is the internal/record lines of claims-statements.txt.
func recordInventory(t *testing.T) []string {
	t.Helper()
	file, err := os.Open("../store/testdata/claims-statements.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var keys []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		if fields := strings.Fields(scanner.Text()); len(fields) == 5 && fields[0] == "internal/record" {
			keys = append(keys, strings.Join(fields[:3], " "))
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return keys
}

const (
	recordToken = claim.Token("legion-legion-legion-7-implementer")
	// recordTreeClaims is the claims of the tree LEGION-5: its four issues' twenty live ones.
	recordTreeClaims = 20
)

// Each statement of internal/record that reads claims (each internal/record line of
// claims-statements.txt) reads it through its kind's index, with an equality on the index's key in
// each scan, no sequential scan of claims but RecentClaimIssues' one statement over the table once
// a boot, and no more rows of claims than its keys hold, in its generic and its custom plan, on the
// fixture of 10,000 retired claims of other issues and trees (R1 of dispatch://INFRA-7786,
// cd-record). The rows' lines equal the inventory's.
func TestEveryRecordStatementThatReadsClaimsUsesItsIndex(t *testing.T) {
	st := recordFixture(t)
	s := NewStore()
	since := time.Now().Add(-time.Hour)
	rows := []recordRow{
		// A read that names the tree beside the session may read through claims_tree, which holds
		// the tree's claims and no more, where PostgreSQL finds it as cheap as claims_session.
		recordOne("internal/record Postgres.SessionClaimsTree 1", scansOf(sessionScan(1), treeScan(recordTreeClaims)), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.SessionClaimsTree(ctx, tx, "LEGION-5", "ses-30")
			return err
		}),
		recordOne("internal/record Postgres.ArchitectIssueOfSession 1", scansOf(sessionScan(2), treeScan(1)), func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := s.ArchitectIssueOfSession(ctx, tx, "LEGION-42", "ses-shared")
			return err
		}),
		recordOne("internal/record Postgres.SessionOfTree 1",
			scansOf(sessionScan(0), treeScan(recordTreeClaims), tokenScan,
				pgplan.Scan{Index: "claim_sessions_pkey", Key: []string{"project"}, Rows: 1}),
			func(ctx context.Context, tx pgx.Tx) error {
				_, err := s.SessionOfTree(ctx, tx, "LEGION-5", "left-30")
				return err
			}),
		recordOne("internal/record Postgres.SessionClaim 1", scansOf(tokenScan), func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := s.SessionClaim(ctx, tx, "legion", "left-30")
			return err
		}),
		recordOne("internal/record Postgres.ClaimSession 1", scansOf(tokenScan), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.ClaimSession(ctx, tx, recordToken)
			return err
		}),
		recordOne("internal/record Postgres.StepAgentClaims 1", scansOf(issueAloneScan(5), treeScan(recordTreeClaims)),
			func(ctx context.Context, tx pgx.Tx) error {
				_, err := s.StepAgentClaims(ctx, tx, "LEGION-7")
				return err
			}),
		recordOne("internal/record Postgres.ArchitectLaunches 1", scansOf(issueAloneScan(10)), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.ArchitectLaunches(ctx, tx, "legion", []string{"LEGION-1", "LEGION-5"})
			return err
		}),
		recordOne("internal/record Postgres.ArchitectServed 1", scansOf(issueAloneScan(5), treeScan(recordTreeClaims)), func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := s.ArchitectServed(ctx, tx, "legion", "LEGION-5")
			return err
		}),
		// The claim of the decisions refuses when it claims none, before the claim of the approval,
		// so each statement is sent by a call of its own: the decisions alone, the approval alone.
		recordOne("internal/record Postgres.ClaimKeptDecisions 1", scansOf(tokenScan), func(ctx context.Context, tx pgx.Tx) error {
			_ = s.ClaimKeptDecisions(ctx, tx, "LEGION-5", KeptDecisions{Decisions: []DecisionMark{{Ref: "r-1", At: since}}}, 1)
			return nil
		}),
		recordOne("internal/record Postgres.ClaimKeptDecisions 2", scansOf(tokenScan), func(ctx context.Context, tx pgx.Tx) error {
			_ = s.ClaimKeptDecisions(ctx, tx, "LEGION-5", KeptDecisions{KeptApproval: KeptApproval{Approved: 1, Latest: 2}}, 1)
			return nil
		}),
		{
			keys:   []string{"internal/record parkedDecisions 1", "internal/record Postgres.UnclaimedKept 1"},
			bounds: []pgplan.Bound{scansOf(tokenScan), scansOf(tokenScan)},
			call: func(ctx context.Context, tx pgx.Tx) error {
				_, _, err := s.UnclaimedKept(ctx, tx, "LEGION-5")
				return err
			},
		},
		recordOne("internal/record Postgres.HolderClaims 1", scansOf(issueScan(5)), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.HolderClaims(ctx, tx, "legion")
			return err
		}),
		recordOne("internal/record Postgres.HolderClaimsOfIssue 1", scansOf(issueScan(5)), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.HolderClaimsOfIssue(ctx, tx, "legion", "LEGION-7")
			return err
		}),
		recordOne("internal/record Postgres.IssueClaims 1", scansOf(issueScan(5)), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.IssueClaims(ctx, tx, "legion", "LEGION-7")
			return err
		}),
		recordOne("internal/record Postgres.ProjectClaims 1", scansOf(issueScan(10)), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.ProjectClaims(ctx, tx, "legion", []string{"LEGION-7", "LEGION-8"})
			return err
		}),
		recordOne("internal/record Postgres.RecentClaimIssues 1",
			pgplan.Bound{SeqRows: pgplan.FixtureLegion + pgplan.FixtureOther}, func(ctx context.Context, tx pgx.Tx) error {
				_, err := s.RecentClaimIssues(ctx, tx, "LEGION", since)
				return err
			}),
		recordOne("internal/record Postgres.RoleHolders 1", scansOf(issueAloneScan(5)), func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.RoleHolders(ctx, tx, "LEGION-7")
			return err
		}),
		recordOne("internal/record agentNow 1", scansOf(tokenScan), func(ctx context.Context, tx pgx.Tx) error {
			_, err := agentNow(ctx, tx, recordToken)
			return err
		}),
		recordOne("internal/record readRoleClaims 1",
			scansOf(pgplan.Scan{Index: "claims_pkey", Key: []string{"token"}, Rows: 2}), func(ctx context.Context, tx pgx.Tx) error {
				return readRoleClaims(ctx, tx, []string{string(recordToken), "legion-legion-legion-8-implementer"},
					func(claim.Token, *RoleClaim) {})
			}),
	}
	var keys []string
	for _, row := range rows {
		keys = append(keys, row.keys...)
		t.Run(strings.Join(row.keys, ", "), func(t *testing.T) {
			ctx := context.Background()
			meter := pgplan.New(t, "claims")
			inTx(t, st, func(tx pgx.Tx) {
				if err := row.call(ctx, meter.Tx(tx)); err != nil {
					t.Fatalf("the record call: %v", err)
				}
			})
			statements := meter.Statements()
			if len(statements) != len(row.bounds) {
				var sent []string
				for _, statement := range statements {
					sent = append(sent, statement.SQL)
				}
				t.Fatalf("the call sent %d statements that read claims, want %d:\n%s", len(statements), len(row.bounds), strings.Join(sent, "\n---\n"))
			}
			for i, statement := range statements {
				pgplan.Require(t, row.keys[min(i, len(row.keys)-1)], statement, "claims", row.bounds[i])
			}
		})
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	if want := recordInventory(t); !slices.Equal(keys, want) {
		t.Errorf("the plan rows hold the lines\n%v\nwant the inventory's internal/record lines\n%v", keys, want)
	}
}

// RecentClaimIssues sends one statement over the table, once a boot, and answers main's issues
// across two claim projects: an issue of this project whose only qualifying claim was made under
// another project's token (an operator's spawn) is among them.
func TestRecentClaimIssuesKeepsMainsAnswerInOneStatement(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	if _, err := st.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, updated_at)
		select format('legion-legion-legion-%s-implementer', n), 'legion', 'LEGION-' || n, 'LEGION-' || n, 'implementer', 0, '', '',
			'retired', 0, 0, 0, 0, now() - interval '2 days' from generate_series(1, 2500) as n;
		insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, updated_at)
		select format('legion-other-other-%s-implementer', n), 'other', 'OTHER-' || n, 'OTHER-' || n, 'implementer', 0, '', '',
			'idle', 0, 0, 0, 0, now() from generate_series(1, 3000) as n;
		insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, updated_at) values
		('legion-other-legion-9000-implementer', 'other', 'LEGION-9000', 'LEGION-9000', 'implementer', 0, '', '', 'idle', 0, 0, 0, 0, now());
		analyze claims`); err != nil {
		t.Fatal(err)
	}
	meter := pgplan.New(t, "claims")
	var issues []string
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		issues, err = NewStore().RecentClaimIssues(ctx, meter.Tx(tx), "LEGION", time.Now().Add(-time.Hour))
		must(t, err)
	})
	if statements := meter.Statements(); len(statements) != 1 {
		t.Fatalf("RecentClaimIssues sent %d statements that read claims, want one", len(statements))
	}
	if !slices.Contains(issues, "LEGION-9000") || slices.Contains(issues, "LEGION-1") {
		t.Errorf("RecentClaimIssues answered %v, want LEGION-9000, whose one recent claim is under the other token, and no issue whose claims are old and retired", issues)
	}
}

// The record's reads of claims keep main's answers where a read names a rule of its own: the
// root's architect answers for a session two architects of one tree record, the reading daemon's
// own claim project's root architect answers ArchitectLaunches and ArchitectServed, and the lowest
// token in "C" order where no claim is of its own project; StepAgentClaims answers the live
// architect alone, and an architect an operator spawned under another claim project.
func TestTheRecordsClaimReadsKeepTheirAnswers(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	insert := func(tx pgx.Tx, token, project, tree, issue, session, state string, generation int64, served int64) {
		t.Helper()
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry)
			values ($1, $2, $3, $4, 'architect', $5, $6, '', $7, 0, 0, 0, 0, $5, $8)`,
			token, project, tree, issue, generation, session, state, served)
		must(t, err)
	}
	s := NewStore()
	t.Run("the root's architect answers for a session two architects of its tree record", func(t *testing.T) {
		inTx(t, st, func(tx pgx.Tx) {
			insert(tx, "legion-legion-legion-501-architect", "legion", "LEGION-500", "LEGION-501", "ses-a", "idle", 1, 0)
			insert(tx, "legion-legion-legion-500-zarchitect", "legion", "LEGION-500", "LEGION-500", "ses-a", "idle", 1, 0)
			got, found, err := s.ArchitectIssueOfSession(ctx, tx, "LEGION-500", "ses-a")
			must(t, err)
			if !found || got != "LEGION-500" {
				t.Errorf("ArchitectIssueOfSession = %q, %t; want the root LEGION-500, whose claim was written second and whose token sorts last", got, found)
			}
			insert(tx, "legion-legion-legion-513-architect", "legion", "LEGION-510", "LEGION-513", "ses-b", "idle", 1, 0)
			insert(tx, "legion-legion-legion-512-architect", "legion", "LEGION-510", "LEGION-512", "ses-b", "idle", 1, 0)
			got, found, err = s.ArchitectIssueOfSession(ctx, tx, "LEGION-510", "ses-b")
			must(t, err)
			if !found || got != "LEGION-512" {
				t.Errorf("ArchitectIssueOfSession = %q, %t; want LEGION-512, the lower token's, of two child architects", got, found)
			}
		})
	})
	t.Run("the reading daemon's own claim project's root architect answers", func(t *testing.T) {
		inTx(t, st, func(tx pgx.Tx) {
			insert(tx, "legion-acme-legion-600-architect", "acme", "LEGION-600", "LEGION-600", "", "idle", 7, 70)
			insert(tx, "legion-legion-legion-600-architect", "legion", "LEGION-600", "LEGION-600", "", "idle", 3, 30)
			launches, err := s.ArchitectLaunches(ctx, tx, "legion", []string{"LEGION-600"})
			must(t, err)
			generation, served, err := s.ArchitectServed(ctx, tx, "legion", "LEGION-600")
			must(t, err)
			if launches["LEGION-600"] != 3 || generation != 3 || served != 30 {
				t.Errorf("ArchitectLaunches = %d and ArchitectServed = %d, %d; want the legion claim's 3, 3, 30", launches["LEGION-600"], generation, served)
			}
			insert(tx, "legion-zeta-legion-610-architect", "zeta", "LEGION-610", "LEGION-610", "", "idle", 9, 90)
			insert(tx, "legion-beta-legion-610-architect", "beta", "LEGION-610", "LEGION-610", "", "idle", 4, 40)
			launches, err = s.ArchitectLaunches(ctx, tx, "legion", []string{"LEGION-610"})
			must(t, err)
			generation, served, err = s.ArchitectServed(ctx, tx, "legion", "LEGION-610")
			must(t, err)
			if launches["LEGION-610"] != 4 || generation != 4 || served != 40 {
				t.Errorf("ArchitectLaunches = %d and ArchitectServed = %d, %d; want the lower token's (beta) 4, 4, 40", launches["LEGION-610"], generation, served)
			}
		})
	})
	t.Run("StepAgentClaims answers the live architect and a spawned one of another claim project", func(t *testing.T) {
		inTx(t, st, func(tx pgx.Tx) {
			_, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
				('LEGION-700', 'LEGION-700', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'a', 0),
				('LEGION-701', 'LEGION-700', 'LEGION', 'child', 'implementing', 1, 'in_progress', 'b', 0)`)
			must(t, err)
			insert(tx, "legion-legion-legion-700-architect", "legion", "LEGION-700", "LEGION-700", "", "retired", 1, 0)
			insert(tx, "legion-acme-legion-700-architect", "acme", "LEGION-700", "LEGION-700", "", "idle", 2, 0)
			tokens, err := s.StepAgentClaims(ctx, tx, "LEGION-701")
			must(t, err)
			if !slices.Equal(tokens, []claim.Token{"legion-acme-legion-700-architect"}) {
				t.Errorf("StepAgentClaims(LEGION-701) = %v, want the live architect the operator spawned under acme alone", tokens)
			}
		})
	})
}
