package hooks

import (
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"

	_ "modernc.org/sqlite"
)

type codexScenario struct {
	Stdout      string        `json:"stdout,omitempty"`
	SQLite      []string      `json:"sqlite,omitempty"`
	SQLiteSetup []sqliteSetup `json:"sqliteSetup,omitempty"`
	FakeBun     bool          `json:"fakeBun,omitempty"`
}

type sqliteSetup struct {
	Path string `json:"path"`
	SQL  string `json:"sql"`
}

func (s *sandbox) codexStdout(t testing.TB, sc *scenarioFile) *os.File {
	s.codexSetup(t, sc)
	s.placeFakeBun(t, sc)
	if sc.Codex == nil || sc.Codex.Stdout == "" {
		return nil
	}
	file, err := os.OpenFile(s.expand(sc.Codex.Stdout), os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("%s: stdout %s: %v", sc.Name, sc.Codex.Stdout, err)
	}
	return file
}

func (s *sandbox) codexSetup(t testing.TB, sc *scenarioFile) {
	if sc.Codex == nil {
		return
	}
	for _, setup := range sc.Codex.SQLiteSetup {
		path := filepath.Join(s.root, filepath.FromSlash(setup.Path))
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatalf("%s: open %s: %v", sc.Name, setup.Path, err)
		}
		_, err = db.Exec(s.expand(setup.SQL))
		db.Close()
		if err != nil {
			t.Fatalf("%s: set up %s: %v", sc.Name, setup.Path, err)
		}
	}
}

func (s *sandbox) codexAfterRun(t testing.TB, sc *scenarioFile) {
	if sc.Codex == nil {
		return
	}
	for _, journal := range sc.Codex.SQLite {
		path := filepath.Join(s.root, filepath.FromSlash(journal))
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		dump, err := dumpSQLite(path)
		if err != nil {
			t.Fatalf("%s: dump %s: %v", sc.Name, journal, err)
		}
		if err := os.WriteFile(path+".rows", dump, info.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path+".rows", info.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
	}
}

type sqliteTable struct {
	Name string           `json:"name"`
	SQL  string           `json:"sql"`
	Rows []map[string]any `json:"rows"`
}

func dumpSQLite(path string) ([]byte, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT type, name, COALESCE(sql, '') FROM sqlite_master ORDER BY type, name`)
	if err != nil {
		return nil, err
	}
	var tables []sqliteTable
	var kinds []string
	for rows.Next() {
		var kind string
		var table sqliteTable
		if err := rows.Scan(&kind, &table.Name, &table.SQL); err != nil {
			rows.Close()
			return nil, err
		}
		kinds = append(kinds, kind)
		tables = append(tables, table)
	}
	rows.Close()
	for i := range tables {
		if kinds[i] != "table" {
			continue
		}
		content, err := tableRows(db, tables[i].Name)
		if err != nil {
			return nil, err
		}
		tables[i].Rows = content
	}
	sort.SliceStable(tables, func(i, j int) bool { return tables[i].Name < tables[j].Name })
	out, err := json.MarshalIndent(tables, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func tableRows(db *sql.DB, name string) ([]map[string]any, error) {
	rows, err := db.Query(`SELECT * FROM "` + name + `" ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(columns))
		targets := make([]any, len(columns))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		row := map[string]any{}
		for i, column := range columns {
			if raw, ok := values[i].([]byte); ok {
				row[column] = "x'" + hex.EncodeToString(raw) + "'"
				continue
			}
			row[column] = values[i]
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
