package auditpartitiontest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/store"
)

// MigrationSession gives fixture maintenance its dedicated LOGIN with the
// canonical owner selected at startup. Source writes still use serving.
func MigrationSession(t *testing.T, migrationURL string) *pgx.Conn {
	t.Helper()
	config, err := pgxpool.ParseConfig(migrationURL)
	if err != nil {
		t.Fatal("the fixture migration URL does not parse")
	}
	policy, err := store.DatabaseRightsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["role"] = policy.MigrationRole
	conn, err := pgx.ConnectConfig(t.Context(), config.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

// Snapshot retains the original relation, physical tuples, full column/default/check forms,
// semantic index definitions, ACLs and sequence state. Both test surfaces use captureAudit.
type Snapshot struct{ before auditBefore }

// Capture reads the complete pre-conversion oracle, not an expected shape invented by the driver.
func Capture(t *testing.T, ctx context.Context, q auditQuerier) Snapshot {
	t.Helper()
	return Snapshot{captureAudit(t, ctx, q)}
}

// Apply runs the supplied fixture as its migration LOGIN selecting cipher_migrate,
// with ON_ERROR_STOP and a non-UTC session. The fixture may come from a control tree.
func Apply(t *testing.T, databaseURL, path, historyBefore string) {
	t.Helper()
	if _, err := exec.LookPath("psql"); err != nil {
		t.Fatal("psql is required for the partition runtime proof")
	}
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var vars []string
	if historyBefore != "" {
		vars = append(vars, "history_before="+historyBefore)
	}
	if code, out := applyConversionURL(t, databaseURL, string(text), true, vars...); code != 0 {
		t.Fatalf("the runtime conversion exited %d, want 0:\n%s", code, out)
	}
}

// SeedFixture writes, once, a scratch copy of the fixture at path with seed's statement
// (SeededSQL), and answers the copy's path. The source file is never changed.
func SeedFixture(t *testing.T, path, seed string) string {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	seeded := filepath.Join(t.TempDir(), seed+".sql")
	if err := os.WriteFile(seeded, []byte(SeededSQL(t, string(text), seed)), 0o600); err != nil {
		t.Fatal(err)
	}
	return seeded
}

// SeedFaultObserved reads, from the converted database's catalogs, whether seed's alteration ran:
// the conversion completed (a partitioned parent with history, months and a default attached)
// and the parent lacks exactly what the seed removed. It answers the safe observations it read.
func SeedFaultObserved(t *testing.T, ctx context.Context, q auditQuerier, seed string) (bool, map[string]any) {
	t.Helper()
	var relkind string
	var partitions, defaults, parentKeys, parentRequest, newRequest int
	if err := q.QueryRow(ctx, `select c.relkind::text,
			(select count(*) from pg_inherits where inhparent = c.oid),
			(select count(*) from pg_partitioned_table where partrelid = c.oid and partdefid <> 0),
			(select count(*) from pg_constraint where conrelid = c.oid and contype = 'p'),
			(select count(*) from pg_index where indrelid = c.oid and indnatts = 1 and pg_get_indexdef(indexrelid, 1, true) = 'request_id'),
			(select count(*) from pg_inherits p join pg_index i on i.indrelid = p.inhrelid
				where p.inhparent = c.oid and p.inhrelid <> to_regclass('audit_history')
				and i.indnatts = 1 and pg_get_indexdef(i.indexrelid, 1, true) = 'request_id')
		from pg_class c where c.oid = 'audit'::regclass`).Scan(&relkind, &partitions, &defaults, &parentKeys, &parentRequest, &newRequest); err != nil {
		t.Fatalf("read the seeded conversion's catalogs: %v", err)
	}
	observed := map[string]any{"seed": seed, "parent_relkind": relkind, "partitions": partitions, "default_partitions": defaults,
		"parent_primary_keys": parentKeys, "parent_request_indexes": parentRequest, "new_partition_request_indexes": newRequest}
	completed := relkind == "p" && partitions >= 5 && defaults == 1
	switch seed {
	case SeedMissingParentKey:
		return completed && parentKeys == 0, observed
	case SeedMissingSecondaryIndex:
		return completed && parentKeys == 1 && parentRequest == 0 && newRequest == 0, observed
	}
	t.Fatalf("no partition fixture seed is named %q", seed)
	return false, nil
}

// Converted captures sequence state before the first post-conversion write.
type Converted struct {
	source   Snapshot
	sequence idSequence
	parent   uint32
}

// Inspect checks every data/catalog invariant through the original store-test oracles.
// Problems are returned so the process driver can finish its causal evidence after a failure.
// Missing SQL observations remain fatal setup failures.
func (s Snapshot) Inspect(t *testing.T, ctx context.Context, q auditQuerier) (Converted, map[string][]string) {
	t.Helper()
	return Converted{s, readIDSequence(t, ctx, q), partitionedParent(t, ctx, q)}, map[string][]string{
		"partition-keeps-rows":      keptProblems(t, ctx, q, s.before),
		"partition-parent-key":      parentKeyProblems(t, ctx, q),
		"partition-secondary-index": secondaryIndexProblems(t, ctx, q, s.before.secondaries),
		"partition-privileges":      privilegeProblems(t, ctx, q, s.before.access, nil),
	}
}

// SequenceProblems checks object identity, nextval text, state, ownership and the next actual id.
func (c Converted) SequenceProblems(firstWrite int64) []string {
	return sequenceProblems(c.source.before, c.sequence, c.parent, firstWrite)
}

// CatalogProblems repeats the complete key/index/ACL checks after later maintenance.
func (s Snapshot) CatalogProblems(t *testing.T, ctx context.Context, q auditQuerier) map[string][]string {
	t.Helper()
	return map[string][]string{
		"partition-parent-key":      parentKeyProblems(t, ctx, q),
		"partition-secondary-index": secondaryIndexProblems(t, ctx, q, s.before.secondaries),
		"partition-privileges":      privilegeProblems(t, ctx, q, s.before.access, nil),
	}
}

// Partition names and UTC bounds come directly from pg_inherits and pg_get_expr.
type Partition struct {
	OID      uint32
	Name     string
	Default  bool
	From, To *time.Time
}

// Partitions includes history, every precreated month, the default and every later partition.
func Partitions(t *testing.T, ctx context.Context, q auditQuerier) []Partition {
	t.Helper()
	parts := readAuditPartitions(t, ctx, q)
	result := make([]Partition, len(parts))
	for i, p := range parts {
		result[i] = Partition{p.oid, p.name, p.isDefault, p.from, p.to}
	}
	return result
}

// Coverage holds the runtime conversion to the store test's exact UTC-boundary oracle.
func (s Snapshot) Coverage(t *testing.T, ctx context.Context, q auditQuerier, bounds, ends []time.Time) {
	t.Helper()
	requireCoverage(t, readAuditPartitions(t, ctx, q), s.before.relation, bounds, ends)
}

// Tuples includes every source identity and its physical position, xmin and complete row bytes.
type Tuples struct{ rows map[int64]auditTuple }

func ReadTuples(t *testing.T, ctx context.Context, q auditQuerier) Tuples {
	t.Helper()
	return Tuples{readAuditTuples(t, ctx, q)}
}

func (s Tuples) Equal(other Tuples) bool { return maps.Equal(s.rows, other.rows) }

// TupleIdentity retains every source identity and physical coordinate without caller text.
type TupleIdentity struct {
	Generation string `json:"source_generation"`
	ID         int64  `json:"audit_id"`
	Relation   uint32 `json:"relation"`
	CTID       string `json:"ctid"`
	Xmin       string `json:"xmin"`
	RowSHA256  string `json:"row_sha256"`
}

func (s Snapshot) Identities(t *testing.T) []TupleIdentity {
	t.Helper()
	return tupleIdentities(t, s.before.tuples)
}

func (s Tuples) Identities(t *testing.T) []TupleIdentity {
	t.Helper()
	return tupleIdentities(t, s.rows)
}

func tupleIdentities(t *testing.T, rows map[int64]auditTuple) []TupleIdentity {
	t.Helper()
	result := make([]TupleIdentity, 0, len(rows))
	for _, id := range slices.Sorted(maps.Keys(rows)) {
		tuple := rows[id]
		var header struct {
			Generation string `json:"source_generation"`
		}
		if err := json.Unmarshal([]byte(tuple.row), &header); err != nil {
			t.Fatal("decode a captured audit identity")
		}
		result = append(result, TupleIdentity{header.Generation, id, tuple.relation, tuple.ctid, tuple.xmin,
			fmt.Sprintf("%x", sha256.Sum256([]byte(tuple.row)))})
	}
	return result
}

// GrantLogIDs is the existing reader oracle, including future ranges that HTTP correctly
// refuses until their one-hour settle period ends. It changes no reader or API rule.
func GrantLogIDs(t *testing.T, ctx context.Context, st *store.Store, since, until time.Time, after int64, limit int) []int64 {
	t.Helper()
	return grantLogIDs(t, ctx, st, since, until, after, limit)
}

// RefusalProblems executes the original six mutations as the table's owner under rolled-back
// savepoints on every relation, then reads every trigger and tuple through the administrator.
// It never changes retained history for a probe.
func RefusalProblems(t *testing.T, ctx context.Context, db auditSession) []string {
	t.Helper()
	before := readAuditTuples(t, ctx, db)
	problems := triggerProblems(t, ctx, db)
	for _, miss := range unrefusedMutations(t, ctx, db) {
		code := "success"
		if miss.err != nil {
			code = fmt.Sprintf("%T", miss.err)
		}
		problems = append(problems, miss.statement+" answered "+code+", want SQLSTATE 23514")
	}
	if !maps.Equal(before, readAuditTuples(t, ctx, db)) {
		problems = append(problems, "a retained tuple changed during the rolled-back mutation probes")
	}
	return problems
}

// Describe is a safe catalog observation with no row content.
func Describe(t *testing.T, ctx context.Context, q auditQuerier) []string {
	t.Helper()
	return describePartitions(readAuditPartitions(t, ctx, q))
}

// AddShape exercises a CHECK the expansion does not itself declare. Converter
// tests separately plant PUBLIC rights; runtime databases remain canonical.
func AddShape(t *testing.T, ctx context.Context, q auditQuerier) {
	t.Helper()
	execAll(t, ctx, q, shapeTheExpansionLacks[0])
}

func tablesSchema(t *testing.T, st *store.Store) string {
	t.Helper()
	var schema string
	if err := st.Pool.QueryRow(context.Background(), `select current_schema()`).Scan(&schema); err != nil {
		t.Fatalf("read the current schema: %v", err)
	}
	return schema
}
