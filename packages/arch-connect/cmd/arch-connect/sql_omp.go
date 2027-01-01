package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

//go:embed sql_omp_schema.ts
var sqlOmpResolver []byte

const (
	sqlOmpOwner   = "Oh My Pi's session store"
	sqlOmpStorage = "packages/coding-agent/src/session/sql-session-storage.ts"
)

type sqlOmpSchema struct {
	pin    string
	tag    string
	commit string
	tables map[string]int
}

func sqlOmpFromFlags(checkout, commit string, archive bool, repo, tsDependencies string) (*sqlOmpSchema, error) {
	if repo == "" {
		return nil, nil
	}
	var pin string
	if archive {
		data, err := os.ReadFile(filepath.Join(checkout, ".omp-pin"))
		if err != nil {
			return nil, fmt.Errorf("read Legion's .omp-pin: %w", err)
		}
		pin = string(data)
	} else {
		got, err := git(checkout, "show", commit+":.omp-pin")
		if err != nil {
			return nil, fmt.Errorf("read Legion's .omp-pin: %w", err)
		}
		pin = got
	}
	return sqlReadOmpSchema(pin, repo, tsDependencies)
}

func sqlReadOmpSchema(pin, repo, tsDependencies string) (*sqlOmpSchema, error) {
	pin = strings.TrimSpace(pin)
	_, version, ok := strings.Cut(pin, "@")
	if !ok || version == "" {
		return nil, fmt.Errorf(".omp-pin %q names no release after @", pin)
	}
	s := &sqlOmpSchema{pin: pin, tag: "v" + version, tables: map[string]int{}}
	commit, err := git(repo, "rev-parse", "--verify", "--end-of-options", "refs/tags/"+s.tag+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("the Oh My Pi clone %s has no tag %s, the release .omp-pin names (%q): %w", repo, s.tag, pin, err)
	}
	s.commit = commit
	source, err := exec.Command("git", "-C", repo, "show", s.commit+":"+sqlOmpStorage).Output()
	if err != nil {
		return nil, fmt.Errorf("read %s at Oh My Pi %s: %w", sqlOmpStorage, s.tag, err)
	}
	dir, err := os.MkdirTemp("", "arch-connect-omp-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	script := filepath.Join(dir, "sql_omp_schema.ts")
	if err := os.WriteFile(script, sqlOmpResolver, 0o600); err != nil {
		return nil, err
	}
	compiler := filepath.Join(tsDependencies, "typescript", "lib", "typescript.js")
	cmd := exec.Command("bun", script, compiler, sqlOmpStorage)
	cmd.Stdin = bytes.NewReader(source)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("resolve the strings of %s at Oh My Pi %s with %s: %w: %s", sqlOmpStorage, s.tag, compiler, err, stderr.String())
	}
	var texts []struct {
		Line int    `json:"line"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(out, &texts); err != nil {
		return nil, fmt.Errorf("read the resolver's output: %w", err)
	}
	s.addCreates(texts)
	if len(s.tables) == 0 {
		return nil, fmt.Errorf("the TypeScript compiler resolved %d strings of %s at Oh My Pi %s, and none is a CREATE TABLE PostgreSQL parses", len(texts), sqlOmpStorage, s.tag)
	}
	return s, nil
}

func (s *sqlOmpSchema) addCreates(texts []struct {
	Line int    `json:"line"`
	Text string `json:"text"`
}) {
	for _, t := range texts {
		parsed, err := sqlUses(t.Text)
		if err != nil || !slices.Contains(parsed.kinds, "CreateStmt") {
			continue
		}
		for _, u := range parsed.uses {
			if _, seen := s.tables[u.name]; u.role == "create" && !u.catalog && !seen {
				s.tables[u.name] = t.Line
			}
		}
	}
}

func (s *sqlOmpSchema) describe() string {
	if s == nil {
		return "Oh My Pi's schema was not read (no --omp-repo and --ts-dependencies), so no via names Oh My Pi as a table's owner."
	}
	return fmt.Sprintf("Oh My Pi's schema: the TypeScript compiler resolves the strings of %s at Oh My Pi %s (commit %s, the release Legion's .omp-pin names), and the PostgreSQL parser finds %d tables created among them; a via to one of them in the store whose socket the code hands Oh My Pi has owner %q.",
		sqlOmpStorage, s.tag, s.commit, len(s.tables), sqlOmpOwner)
}

func sqlOwners(rows []row, handed map[string]string, omp *sqlOmpSchema) []row {
	if omp == nil || len(handed) == 0 {
		return rows
	}
	for i := range rows {
		var vias []via
		for j, v := range rows[i].Via {
			at, inStore := handed[v.Store]
			line, created := omp.tables[v.Name]
			if v.Medium != "postgres" || !inStore || !created {
				continue
			}
			if vias == nil {
				vias = slices.Clone(rows[i].Via)
			}
			note := fmt.Sprintf("owner: Oh My Pi creates %s at %s:%d (cybermonklabs/oh-my-pi %s, commit %s, the release Legion's .omp-pin names) in the session database whose socket's agent URL the code hands Oh My Pi at %s; read for the PostgreSQL adapter (Legion hands Oh My Pi a postgres:// URL) with no SqlSessionStorage option set",
				v.Name, sqlOmpStorage, line, omp.tag, omp.commit, at)
			if v.Role == "create" {
				note += "; this CREATE in the checkout is a second creation of Oh My Pi's table"
			}
			vias[j].Owner = sqlOmpOwner
			vias[j].How = joinNonEmpty("; ", v.How, note)
		}
		if vias != nil {
			rows[i].Via = vias
		}
	}
	return rows
}
