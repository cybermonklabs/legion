package record

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// planIndexes is every index any statement meter measured reads, in either plan form, and fails t
// for a sequential scan of claims or of claim_sessions in any of them.
func planIndexes(t *testing.T, meter *pgplan.Meter) []string {
	t.Helper()
	var indexes []string
	for _, statement := range meter.Statements() {
		if len(statement.Measured) != 2 {
			t.Fatalf("the meter measured %d plan forms of\n%s\nwant two", len(statement.Measured), statement.SQL)
		}
		for _, measured := range statement.Measured {
			for _, relation := range []string{"claims", "claim_sessions"} {
				if scans := pgplan.SeqScans(t, measured.Plan, relation); len(scans) > 0 {
					t.Errorf("the %s plan of\n%s\nscans %s whole:\n%s", measured.Form, statement.SQL, relation, pgplan.Outline(t, measured.Plan))
				}
			}
			for _, node := range pgplan.Nodes(t, measured.Plan) {
				if node.Index != "" && !slices.Contains(indexes, node.Index) {
					indexes = append(indexes, node.Index)
				}
			}
		}
	}
	return indexes
}

// SessionClaimsTree is read for each status change a session writes on a recorded issue
// (sessionStatusWrite) and on the ask events of a recorded root (the ask mirror's
// dispatchAskOpened, closer and replyToAsk), all under the one fact lock. Its statement finds the
// claims recording one session by the index on md5(claims.session) (claims_session), and the tree
// among them: over a claims table of 10,000 rows, 100 trees of 100 claims each, each plan form of
// the statement the method sends, with the arguments it sends (pgplan), reads that index and scans
// no table whole. Without an index on the session the plan read the claims of the tree, or the
// whole table, which one deployment's daemon made 27,862 times in fifteen minutes at 6.4 ms each.
func TestSessionClaimsTreeReadsTheClaimsOfATreeByTheirIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			select 'claim-' || n, 'LEGION', 'LEGION-' || (n / 100), 'LEGION-' || (n / 100), 'architect', 0, 'ses-' || n, '',
				'working', 0, 0, 0, 0
			from generate_series(0, 9999) as n`)
		must(t, err)
	})
	if _, err := st.Pool().Exec(ctx, "analyze claims"); err != nil {
		t.Fatalf("analyze claims: %v", err)
	}
	meter := pgplan.New(t, "claims")
	inTx(t, st, func(tx pgx.Tx) {
		inTree, err := NewStore().SessionClaimsTree(ctx, meter.Tx(tx), "LEGION-42", "ses-4217")
		must(t, err)
		if !inTree {
			t.Fatal("SessionClaimsTree(LEGION-42, ses-4217) = false, want the claim the table holds")
		}
	})
	if indexes := planIndexes(t, meter); !slices.Contains(indexes, "claims_session") {
		t.Fatalf("the plans of SessionClaimsTree's statement read %v, want the index claims_session", indexes)
	}
}

// SessionOfTree and SessionClaim are read for each claim release the outbox runs (its
// releaseClaim), and SessionOfTree on every admission pass for each root waiting on a person whose
// Dispatch claim a session holds (workflow.Unresumable), under the one fact lock, as
// SessionClaimsTree is. claim_sessions holds every name each claim of the project recorded, so
// neither read may scan either table whole: SessionOfTree finds a claim recording the session now
// by claims_session, and a name one claim of the tree left behind by claims_tree and
// claim_sessions' primary key, in one statement; SessionClaim finds the name by that key and its
// claim by claims' own. Over 10,000 claims in 100 trees, each holding its current session, a
// session it left behind and its file's name, each plan form of every statement each read sends,
// with the arguments it sends, reads those indexes and scans no table whole.
func TestSessionOfTreeReadsTheClaimsAndTheirSessionsByTheirIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			select 'claim-' || n, 'LEGION', 'LEGION-' || (n / 100), 'LEGION-' || (n / 100), 'architect', 0, 'ses-' || n, '',
				'working', 0, 0, 0, 0
			from generate_series(0, 9999) as n`)
		must(t, err)
		_, err = tx.Exec(ctx, `insert into claim_sessions (project, kind, name, claim)
			select 'LEGION', 'session', 'ses-' || n, 'claim-' || n from generate_series(0, 9999) as n
			union all select 'LEGION', 'session', 'left-' || n, 'claim-' || n from generate_series(0, 9999) as n
			union all select 'LEGION', 'file-name', 'ses-' || n || '.jsonl', 'claim-' || n from generate_series(0, 9999) as n`)
		must(t, err)
	})
	if _, err := st.Pool().Exec(ctx, "analyze claims, claim_sessions"); err != nil {
		t.Fatalf("analyze claims and claim_sessions: %v", err)
	}

	ofTree := pgplan.New(t, "claims")
	inTx(t, st, func(tx pgx.Tx) {
		found, err := NewStore().SessionOfTree(ctx, ofTree.Tx(tx), "LEGION-42", "left-4217")
		must(t, err)
		if !found {
			t.Fatal("SessionOfTree(LEGION-42, left-4217) = false, want true: claim-4217 of that tree left the session behind")
		}
	})
	if statements := ofTree.Statements(); len(statements) != 1 {
		t.Fatalf("SessionOfTree sent %d statements, want one that answers both halves", len(statements))
	}
	indexes := planIndexes(t, ofTree)
	for _, want := range []string{"claims_session", "claim_sessions_pkey"} {
		if !slices.Contains(indexes, want) {
			t.Errorf("the plans of SessionOfTree's statement read %v, want %s among them", indexes, want)
		}
	}
	// The left arm reaches the tree's claim by claims_tree or by the token claim_sessions names.
	if !slices.Contains(indexes, "claims_tree") && !slices.Contains(indexes, "claims_pkey") {
		t.Errorf("the plans of SessionOfTree's statement read %v, want the left arm's claim by claims_tree or claims_pkey", indexes)
	}

	ofClaim := pgplan.New(t, "claims")
	inTx(t, st, func(tx pgx.Tx) {
		got, found, err := NewStore().SessionClaim(ctx, ofClaim.Tx(tx), "LEGION", "left-4217")
		must(t, err)
		want := SessionClaim{Token: "claim-4217", Tree: "LEGION-42", Issue: "LEGION-42", Role: claim.RoleArchitect, Session: "ses-4217"}
		if !found || got != want {
			t.Fatalf("SessionClaim(LEGION, left-4217) = %+v, %t, want %+v, the claim that left the session behind", got, found, want)
		}
	})
	indexes = planIndexes(t, ofClaim)
	for _, want := range []string{"claim_sessions_pkey", "claims_pkey"} {
		if !slices.Contains(indexes, want) {
			t.Errorf("the plans of SessionClaim's statements read %v, want %s among them", indexes, want)
		}
	}
}
