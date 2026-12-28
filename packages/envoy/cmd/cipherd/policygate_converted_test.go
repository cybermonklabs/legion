package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/policygate"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// gateReport is the full report of one gate run, read from the file the run writes.
func gateReport(t *testing.T, f gateFixture, want int, args ...string) (policygate.Report, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "report.json")
	line := f.run(t, want, append([]string{"--report", path}, args...)...)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var report policygate.Report
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatalf("read the full report: %v: %s", err, data)
	}
	return report, line
}

// convertFixture commits the github-apps conversion, as the load that raises the profiles
// generation does, so the gate meets a database whose conversion has already run.
func convertFixture(t *testing.T, f gateFixture) int64 {
	t.Helper()
	candidate := policyrev.Candidate{
		SnapshotDigest: "converted-fixture", ProfileGeneration: 1, DescriptorVersion: 3, Full: true,
		Snapshot: json.RawMessage(`{"sources":{}}`),
		Conversion: &policyrev.PolicyChange{Name: "github-apps", Author: "broker:conversion", Via: "conversion",
			Put: policyrev.Rows{Credentials: []policyrev.CredentialRow{{Name: "WIDGETS_APP", StoreID: "secrets/widgets-app"}}}},
		Persisted: func(int64, policyrev.Rows) error { return nil },
	}
	commitRevisions(t, f.db, candidate)
	head, err := f.db.PolicyHead(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return head.Revision
}

// TestPolicyGateAfterConversionPasses requires a run against an already converted database to exit
// 0 and to say that it compared nothing: the conversion is a migration that has run, so there is
// no legacy side left to compare.
//
// That it reads no group and no person is counted at the directory, not read out of the report:
// the converted branch answers a literal report, whose empty members would be empty however many
// groups the run had read. The same fixture before the conversion reads the group it is given, so
// the zero below is a run that read nothing rather than a counter that counts nothing.
func TestPolicyGateAfterConversionPasses(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	var reads atomic.Int32
	f.directory(t, func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		fmt.Fprint(w, `{"members":[{"email":"ada@example.com","type":"USER","status":"ACTIVE","role":"MEMBER"}]}`)
	})
	gateReport(t, f, 0)
	compared := reads.Load()
	if compared == 0 {
		t.Fatal("the fixture read no group before the conversion, so a zero after it would prove nothing")
	}

	revision := convertFixture(t, f)
	report, line := gateReport(t, f, 0)
	if read := reads.Load() - compared; read != 0 {
		t.Fatalf("the run against a converted database read the directory %d times; want none", read)
	}
	want := "the database converted at revision " + strconv.FormatInt(revision, 10) + "; this run compared no case"
	if report.ComparedNothing != want {
		t.Fatalf("compared_nothing = %q; want %q", report.ComparedNothing, want)
	}
	if report.Revision != strconv.FormatInt(revision, 10) {
		t.Errorf("revision = %q; want the conversion's %d", report.Revision, revision)
	}
	if len(report.Sources) != 0 {
		t.Errorf("the run that compared nothing counted %v; want no count beside compared_nothing", report.Sources)
	}
	if len(report.Owners) != 0 {
		t.Errorf("the run read owners %v; want none, since it reads no group and no person", report.Owners)
	}
	if len(report.Differences) != 0 || len(report.Controls) != 0 || len(report.Unknown) != 0 {
		t.Errorf("the run reported %d differences, %d controls and %v unknown; want none of each",
			len(report.Differences), len(report.Controls), report.Unknown)
	}
	if !json.Valid([]byte(line)) || !strings.Contains(line, want) {
		t.Errorf("the summary line does not say what it compared: %s", line)
	}
}

// TestPolicyGateOnDatabaseBeforeCedarMigrationDecides requires a comparison on a database that the
// cedar migration has not reached: the comparison runs on a database before migration 0074, and a
// gate that failed on the missing table would refuse the one run that matters. The control is in
// the same test: the query the guard replaces answers SQLSTATE 42P01 on this database, so the
// comparison above is the guard's doing and not a table that happened to exist.
func TestPolicyGateOnDatabaseBeforeCedarMigrationDecides(t *testing.T) {
	t.Parallel()
	f := policyGateFixture(t)
	if _, err := f.db.Pool.Exec(t.Context(), `drop table policy_conversions`); err != nil {
		t.Fatalf("take the database back to the migration before the cedar one: %v", err)
	}

	var pgErr *pgconn.PgError
	err := f.db.Pool.QueryRow(t.Context(), `select 1 from policy_conversions where name='github-apps'`).Scan(new(int))
	if !errors.As(err, &pgErr) || pgErr.Code != "42P01" {
		t.Fatalf("the unguarded query answered %v; want SQLSTATE 42P01, so that the run below proves the guard reads the table's absence", err)
	}

	report, line := gateReport(t, f, 0)
	if report.ComparedNothing != "" {
		t.Fatalf("a database before the cedar migration reported compared_nothing %q; want a comparison", report.ComparedNothing)
	}
	if report.Sources["principals"] == 0 || report.Sources["authority cases"] == 0 {
		t.Fatalf("the run compared %v; want it to enumerate principals and authority cases", report.Sources)
	}
	if report.Sources[administerBreadthCases] == 0 {
		t.Errorf("the run read no permit for broker-wide administration: %v", report.Sources)
	}
	if !json.Valid([]byte(line)) {
		t.Errorf("the summary line is not JSON: %s", line)
	}
}

// administerBreadthCases is the source the breadth check counts under, named here so this test
// reads the same key the gate writes.
const administerBreadthCases = "administer breadth cases"
