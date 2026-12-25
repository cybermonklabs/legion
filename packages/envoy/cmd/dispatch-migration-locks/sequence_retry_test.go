package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The retry proof holds the actual sequence, including one owned by a table another role owns,
// while the safety rules retain their owner-table normalization. An owner-preserving ALTER takes
// ACCESS EXCLUSIVE without advancing the sequence or changing its ownership.
// A catalog snapshot whose owner changed before the holder ran must fail closed with PostgreSQL's
// error and the effective holder role.
func TestRetryProofHoldsTheActualSequence(t *testing.T) {
	t.Parallel()
	const (
		sequence = "retry_read_sequence"
		linked   = "retry_linked"
		bound    = 200 * time.Millisecond
	)
	for _, row := range []struct {
		name, file, sql          string
		refused, owned, advances bool
	}{
		{
			name:    "plain_read",
			file:    "20261208100000_sequence_read.up.sql",
			sql:     "set local lock_timeout = '200ms';\nselect last_value from " + sequence + ";\n",
			refused: true,
		},
		{
			name: "create_table_default",
			file: "20261208110000_sequence_default.up.sql",
			sql:  "set local lock_timeout = '200ms';\ncreate table retry_default_owner (id bigint default nextval('" + sequence + "'));\n",
		},
		{
			name:  "owned_read",
			file:  "20261208120000_owned_sequence_read.up.sql",
			sql:   "set local lock_timeout = '200ms';\nselect last_value from " + sequence + ";\n",
			owned: true,
		},
		{
			name:     "owned_nextval",
			file:     "20261208130000_owned_sequence_nextval.up.sql",
			sql:      "set local lock_timeout = '200ms';\nselect nextval('" + sequence + "');\n",
			owned:    true,
			advances: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := judgingContext(t)
			setup := "create sequence " + sequence + ";\n"
			if row.refused {
				setup += "create table " + linked + " (id bigserial);\n"
			}
			if row.owned {
				setup += "create table retry_sequence_owner (id bigint);\nalter sequence " + sequence + " owned by retry_sequence_owner.id;\nalter table retry_sequence_owner owner to pg_read_all_data;\n"
			}
			result, c, applied, added := judgeAdded(t, row.file, row.sql, setup)
			if !result.Report.passed() {
				t.Fatalf("the migration on sequence %s does not pass", sequence)
			}
			proof := provenRetry(t, result, wantProof{relation: sequence, kind: "S", holders: []string{holdAccessExclusive}, phase: phaseSQL, bound: bound, logged: milliseconds(pgmigrate.LockTimeout)})
			mode := "AccessShareLock"
			if row.advances {
				mode = "RowExclusiveLock"
			}
			if waited := waitedFor(proof, sequence, mode); waited < proof.Retry.Attempts {
				t.Errorf("%d transactions waited for %s on %s, want one per distinct attempt (%d): %+v", waited, modeName(mode), sequence, proof.Retry.Attempts, proof.Transactions)
			}

			conn, err := c.server.connect(ctx, applied)
			if err != nil {
				t.Fatal(err)
			}
			recorded := added.RecordedIdentity()
			var complete int
			var last int64
			var called bool
			var role string
			err = conn.QueryRow(ctx, `select (select count(*) from `+versionTable+` where version = $1 and name = $2 and checksum = $3
				and applied_checksum = $4 and applied_at is not null), last_value, is_called, current_user::text from `+sequence,
				added.Version, recorded.Name, recorded.Checksum, added.Checksum).Scan(&complete, &last, &called, &role)
			var cat catalog
			if err == nil {
				cat, err = readCatalog(ctx, conn)
			}
			if err == nil && row.refused {
				_, err = conn.Exec(ctx, "alter table "+linked+" owner to pg_read_all_data")
			}
			conn.Close(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if complete != 1 || last != 1 || called != row.advances {
				t.Errorf("complete versions=%d, sequence last_value=%d is_called=%t; want one version, value 1, is_called=%t", complete, last, called, row.advances)
			}
			if row.owned {
				if len(result.Selection.Kept) != 1 || result.Selection.Kept[0].Name != "retry_sequence_owner" {
					t.Errorf("safety normalization changed: touched %+v", result.Selection.Kept)
				}
				if cat.byName[sequence].OwnerRole != "pg_read_all_data" {
					t.Errorf("sequence ownership changed: %+v", cat.byName[sequence])
				}
			}
			if !row.refused {
				return
			}
			owned, table := cat.byName[linked+"_id_seq"], cat.byName[linked]
			if owned.Kind != "S" || table.OID == 0 || owned.Parent != table.OID {
				t.Fatalf("the catalog holds %+v, want a sequence linked to %s (%+v)", owned, linked, table)
			}
			refused := c.run(ctx, &target{Migration: added, Template: applied, Catalog: cat},
				runOptions{Kind: "retry proof", Relation: owned, Holders: []string{holdAccessExclusive}, ExpectRetries: true})
			if refused.Retried || len(refused.Children) != 0 || len(refused.Failures) != 1 {
				t.Fatalf("the refused holder's run retried %t, ran %d children and failed %v; want one failure and no child", refused.Retried, len(refused.Children), refused.Failures)
			}
			for _, want := range []string{owned.Name, "role " + role, "SQLSTATE 0A000"} {
				if !strings.Contains(refused.Failures[0], want) {
					t.Errorf("the refused holder's failure %q does not name %q", refused.Failures[0], want)
				}
			}
		})
	}
}

// A new table whose column default computes its sequence's name gets no lock on the sequence from
// CREATE TABLE, which runs none of the default: the check reads no effect on the sequence and no
// fallback, so the migration touches no existing relation, takes no retry proof, passes and
// applies, and the sequence stays unadvanced.
func TestACreateTableWhoseDefaultComputesItsSequenceNeedsNoRetryProof(t *testing.T) {
	ctx := judgingContext(t)
	const sequence = "retry_computed_sequence"
	result, c, applied, added := judgeAdded(t, "20261208120000_computed_sequence_default.up.sql", "set local lock_timeout = '200ms';\ncreate table retry_computed_owner (id bigint default nextval(format('%s', '"+sequence+"')::regclass));\n",
		"create sequence "+sequence+";\n")
	if !result.Report.passed() {
		t.Fatal("the migration did not pass and apply")
	}
	if len(result.Selection.Kept) != 0 {
		t.Errorf("the migration touches %+v, want no existing relation", result.Selection.Kept)
	}
	if slices.ContainsFunc(result.Runs, func(r runResult) bool { return r.Options.ExpectRetries }) {
		t.Errorf("the check took a retry proof of a migration that touches no existing relation")
	}
	conn, err := c.server.connect(ctx, applied)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	recorded := added.RecordedIdentity()
	var complete int
	var last int64
	var called bool
	if err := conn.QueryRow(ctx, `select (select count(*) from `+versionTable+` where version = $1 and name = $2 and checksum = $3
		and applied_checksum = $4 and applied_at is not null), last_value, is_called from `+sequence,
		added.Version, recorded.Name, recorded.Checksum, added.Checksum).Scan(&complete, &last, &called); err != nil {
		t.Fatal(err)
	}
	if complete != 1 || last != 1 || called {
		t.Errorf("the progressing schema holds %d complete version rows and %s at last_value %d, is_called %t; want one row and the sequence unadvanced: 1, false", complete, sequence, last, called)
	}
}

func TestSettingAComputedSequenceDefaultDoesNotExecuteIt(t *testing.T) {
	judging := startAdded(t, "20261208160000_change_sequence_default.up.sql", "set local lock_timeout = '200ms';\nalter table things alter column id set default nextval(format('%s','alternate_default_seq')::regclass);\n",
		"create sequence alternate_default_seq;\n")
	judging.awaitProof(t, "things")
	t.Parallel()
	ctx := judgingContext(t)
	result, c, applied, added := judging.finish(t)
	if !result.Report.passed() {
		t.Fatal("a stored default was treated as executed")
	}
	if len(result.Selection.Kept) != 1 || result.Selection.Kept[0].Name != "things" {
		t.Errorf("the definition touches %+v, want only things", result.Selection.Kept)
	}
	conn, err := c.server.connect(ctx, applied)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var called bool
	var versions int
	if err := conn.QueryRow(ctx, "select is_called, (select count(*) from "+versionTable+" where version=$1 and applied_at is not null) from alternate_default_seq", added.Version).Scan(&called, &versions); err != nil {
		t.Fatal(err)
	}
	if called || versions != 1 {
		t.Errorf("default definition advanced sequence=%t, complete versions=%d; want false, 1", called, versions)
	}
}
