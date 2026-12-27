package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const historicalDir = "testdata/historical"

type incident struct {
	Parent        string `json:"parent"`
	Path          string `json:"path"`
	SHA256        string `json:"sha256"`
	Archive       string `json:"archive"`
	ArchiveSHA256 string `json:"archive_sha256"`
}

func incidentOf(t *testing.T, version string) incident {
	t.Helper()
	var sources []incident
	readManifest(t, "sources.json", &sources)
	var roleGrammar incident
	readManifest(t, "role-grammar-source.json", &roleGrammar)
	for _, source := range append(sources, roleGrammar) {
		if strings.HasPrefix(path.Base(source.Path), version+"_") {
			return source
		}
	}
	t.Fatalf("no manifest names the migration %s", version)
	return incident{}
}

func readManifest(t *testing.T, name string, into any) {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(historicalDir, name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(text, into); err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
}

func hexSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (i incident) text(t *testing.T) string {
	t.Helper()
	version, _, _ := strings.Cut(path.Base(i.Path), "_")
	files, err := filepath.Glob(filepath.Join(historicalDir, version+"_*.up.sql"))
	if err != nil || len(files) != 1 {
		t.Fatalf("%s holds %v for version %s (%v), want one file", historicalDir, files, version, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if got := hexSHA256(data); got != i.SHA256 {
		t.Fatalf("%s has sha256 %s, not its source's %s", files[0], got, i.SHA256)
	}
	return string(data)
}

func (i incident) members(t *testing.T) fstest.MapFS {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(historicalDir, i.Archive))
	if err != nil {
		t.Fatal(err)
	}
	if got := hexSHA256(data); got != i.ArchiveSHA256 {
		t.Fatalf("%s has sha256 %s, not its manifest's %s", i.Archive, got, i.ArchiveSHA256)
	}
	unzipped, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	members := fstest.MapFS{}
	for archive := tar.NewReader(unzipped); ; {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return members
		}
		if err != nil {
			t.Fatalf("read %s: %v", i.Archive, err)
		}
		if header.Typeflag == tar.TypeDir || header.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		name, below := strings.CutPrefix(header.Name, storeDir+"/")
		if !below || header.Typeflag != tar.TypeReg {
			t.Fatalf("%s holds %s, which is no file of the store's migrations", i.Archive, header.Name)
		}
		text, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}
		members[name] = &fstest.MapFile{Data: text}
	}
}

func withoutCensus(set fstest.MapFS) (fstest.MapFS, []string) {
	kept := maps.Clone(set)
	maps.DeleteFunc(kept, func(name string, _ *fstest.MapFile) bool { return strings.HasSuffix(name, ".census.sql") })
	var excluded []string
	for name := range set {
		if _, stays := kept[name]; !stays {
			excluded = append(excluded, name)
		}
	}
	slices.Sort(excluded)
	return kept, excluded
}

func TestOnlyCensusCompanionsLeaveAHistoricalSet(t *testing.T) {
	t.Parallel()
	set := migrationSet(map[string]string{
		"1_kept.up.sql":     "create table kept (id bigint);\n",
		"1_kept.down.sql":   "drop table kept;\n",
		"1_kept.census.sql": "select 1;\n",
	})
	kept, excluded := withoutCensus(set)
	if want := []string{"migrations/1_kept.census.sql"}; !slices.Equal(excluded, want) || len(kept) != 2 {
		t.Errorf("the set lost %v and kept %d files, want %v lost and 2 kept", excluded, len(kept), want)
	}
	if _, err := pgmigrate.LoadBuilt(kept, migrationsDir); err != nil {
		t.Errorf("the loader refuses the set without its census: %v", err)
	}
	set["migrations/notes.txt"] = &fstest.MapFile{Data: []byte("notes")}
	kept, _ = withoutCensus(set)
	if _, err := pgmigrate.LoadBuilt(kept, migrationsDir); err == nil || !strings.Contains(err.Error(), "notes.txt") {
		t.Errorf("a file of another kind in the set gives %v, want the loader's refusal of it", err)
	}
}

type incidentControl struct {
	checker  *checker
	incident incident
	change   change
	snapshot string
}

func newIncidentControl(t *testing.T, version string) *incidentControl {
	t.Helper()
	source := incidentOf(t, version)
	base, excluded := withoutCensus(source.members(t))
	t.Logf("%s at %s: %d census companions left out:\n%s", source.Archive, source.Parent, len(excluded), strings.Join(excluded, "\n"))
	k, _ := testChecker(t)
	c := &incidentControl{checker: k, incident: source}
	c.change = c.adding(t, base, source.text(t))
	archived := source.members(t)
	for name, file := range archived {
		if got, runs := c.change.base[name]; runs && hexSHA256(got.Data) != hexSHA256(file.Data) || !runs && !slices.Contains(excluded, name) {
			t.Errorf("the prefix does not hold the archive's %s as it is", name)
		}
	}
	if got, want := len(c.change.base), len(archived)-len(excluded); got != want {
		t.Errorf("the prefix holds %d files, want the archive's %d", got, want)
	}
	prefixes, err := k.buildPrefixes(judgingContext(t), c.change, []int{0})
	if err != nil {
		t.Fatal(err)
	}
	c.snapshot = prefixes[0]
	return c
}

func (c *incidentControl) adding(t *testing.T, base fstest.MapFS, sql string) change {
	t.Helper()
	ch := fixtureChange(t, base, map[string]string{path.Base(c.incident.Path): sql})
	if len(ch.added) != 1 || ch.added[0].Name != path.Base(c.incident.Path) {
		t.Fatalf("the incident adds %v to its parent, want itself alone", migrationNames(ch.added))
	}
	return ch
}

func (c *incidentControl) judge(t *testing.T, sql string) report {
	t.Helper()
	ch := c.adding(t, c.change.base, sql)
	set, through, err := ch.prefix(1)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.checker.judge(judgingContext(t), c.snapshot, target{migration: ch.added[0], set: set, before: ch.baseMigrations, through: through})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("report:\n%s", reportText(got))
	for _, missing := range got.Facts.Missing {
		t.Errorf("a run recorded less than the whole of its evidence: %s", missing)
	}
	return got
}

func statusOf(t *testing.T, r report, rule string) string {
	t.Helper()
	for _, v := range r.Verdicts {
		if v.Rule == rule {
			return v.status()
		}
	}
	t.Fatalf("the report has no verdict of %s", rule)
	return ""
}

func TestTheQuestionMapIncidentHoldsTenTablesAtOnce(t *testing.T) {
	c := newIncidentControl(t, "20261203165018")
	got := c.judge(t, c.incident.text(t))
	if status := statusOf(t, got, ruleOneTable); status != statusFail {
		t.Errorf("one-table = %s, want %s", status, statusFail)
	}
	if status := statusOf(t, got, ruleStatementBound); status != statusFail {
		t.Errorf("statement-bound = %s, want %s", status, statusFail)
	}
	var held []string
	if len(got.Facts.Transactions) > 0 {
		for _, lock := range got.Facts.Transactions[0].Locks {
			if lock.strong() && lock.Relation.isTable() {
				held = append(held, lock.Relation.Name)
			}
		}
	}
	slices.Sort(held)
	want := []string{"artifact_versions", "artifacts", "asks", "comments", "document_blocks", "graph_nodes", "graph_tuples", "messages", "project_access", "projects"}
	if held = slices.Compact(held); !slices.Equal(held, want) {
		t.Errorf("the migration held SHARE or stronger on %v, want %v", held, want)
	}
}

func TestTheHistoricalWriterBlockingIncidentsFailBounds(t *testing.T) {
	for _, row := range []struct{ version, table string }{
		{"20261204090404", "public.messages"},
		{"20261205112557", "public.server_processes"},
	} {
		t.Run(row.table, func(t *testing.T) {
			c := newIncidentControl(t, row.version)
			original := c.incident.text(t)
			t.Run("as_it_was_written", func(t *testing.T) {
				got := c.judge(t, original)
				for _, rule := range []string{ruleWriterBound, ruleStatementBound} {
					if status := statusOf(t, got, rule); status != statusFail {
						t.Errorf("%s = %s, want %s", rule, status, statusFail)
					}
				}
				text := reportText(got)
				if lines := linesWith(text, "rule="+ruleStatementBound, "verdict="+statusFail, "table="+row.table+" ", "mode="+accessExclusive); len(lines) != 1 {
					t.Errorf("%d statement-bound failures name ACCESS EXCLUSIVE on %s, want 1", len(lines), row.table)
				}
				if lines := linesWith(text, "rule="+ruleWriterBound, "verdict="+statusFail, "table="+row.table+" ", "lock-bound=5000ms"); len(lines) != 1 {
					t.Errorf("%d writer-bound failures name 5000ms on %s, want 1", len(lines), row.table)
				}
			})
			t.Run("under_both_bounds", func(t *testing.T) {
				got := c.judge(t, underBounds+original)
				if !got.passed() || got.summary() != passing {
					t.Errorf("corrected incident = %s (passed %t), want %s", got.summary(), got.passed(), passing)
				}
			})
		})
	}
}

func TestTheRunnersOwnBoundFailsAMigrationThatSetsNone(t *testing.T) {
	c := newIncidentControl(t, "20261202192055")
	original := c.incident.text(t)
	for _, row := range []struct{ name, sql, bound, writer, statement string }{
		{"as_it_was_written", original, "lock-bound=5000ms", statusFail, statusFail},
		{"under_its_own_500ms", under500 + original, "lock-bound=500ms", statusPass, statusFail},
		{"under_both_bounds", underBounds + original, "lock-bound=500ms", statusPass, statusPass},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := c.judge(t, row.sql)
			if status := statusOf(t, got, ruleWriterBound); status != row.writer {
				t.Errorf("writer-bound = %s, want %s", status, row.writer)
			}
			if status := statusOf(t, got, ruleStatementBound); status != row.statement {
				t.Errorf("statement-bound = %s, want %s", status, row.statement)
			}
			if lines := linesWith(reportText(got), "table=public.check_results ", row.bound+" "); len(lines) == 0 {
				t.Errorf("no line of the report names %s on check_results", row.bound)
			}
			if wantPass := row.writer == statusPass && row.statement == statusPass; got.passed() != wantPass {
				t.Errorf("passed = %t, want %t (%s)", got.passed(), wantPass, got.summary())
			}
		})
	}

	const scratch9279 = "-- Scratch proof for the migration lock job: a nullable column on an existing table outside the every-page list, under a 500 ms lock bound.\n" +
		"set local lock_timeout = '500ms';\n" +
		"alter table check_results add column scratch_note text;\n"
	t.Run("scratch_9279_unchanged_fails_statement_bound_alone", func(t *testing.T) {
		got := c.judge(t, scratch9279)
		if want := "PASS FAIL PASS PASS PASS"; got.summary() != want || got.passed() {
			t.Errorf("scratch #9279 unchanged = %s (passed %t), want %s", got.summary(), got.passed(), want)
		}
	})
	t.Run("scratch_9279_with_1s_statement_timeout_passes", func(t *testing.T) {
		got := c.judge(t, strings.Replace(scratch9279, under500, underBounds, 1))
		if got.summary() != passing || !got.passed() {
			t.Errorf("scratch #9279 corrected = %s (passed %t), want %s", got.summary(), got.passed(), passing)
		}
	})
}
