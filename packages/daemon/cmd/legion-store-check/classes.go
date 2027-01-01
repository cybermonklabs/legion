package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

type class struct {
	Name    word            `json:"name"`
	Table   string          `json:"table"`
	Where   string          `json:"where"`
	Source  word            `json:"source"`
	Control json.RawMessage `json:"control"`
}

const classGroup word = "class"

var protectedClasses = []word{"live sessions", "attempts", "workspaces", "pauses", "queued starts", "wait deadlines", "valid evidence"}

type classCount struct {
	Stage    word  `json:"stage"`
	Class    word  `json:"class"`
	Table    word  `json:"table"`
	Before   int64 `json:"before"`
	After    int64 `json:"after"`
	Verified bool  `json:"verified"`
}

func (m *manifest) groupsOf(t *table) []discriminator {
	groups := m.Tables[t.label()].Groups
	var named []string
	for _, one := range m.Classes {
		if one.Table == t.label() {
			named = append(named, "case when "+one.Where+" then '"+string(one.Name)+"' end")
		}
	}
	if len(named) == 0 {
		return groups
	}
	return append(slices.Clone(groups), discriminator{Name: classGroup, Column: t.columns[0].Name, Expr: "concat_ws(', ', " + strings.Join(named, ", ") + ")"})
}

func (m *manifest) protects(table string) bool {
	return slices.ContainsFunc(m.Classes, func(one class) bool { return one.Table == table })
}

func (t *judgedTable) protects(values []string) bool {
	last := len(t.names) - 1
	return last >= 0 && t.names[last].Name == classGroup && values[last] != ""
}

func (c *comparison) countClasses(ctx context.Context) error {
	c.classes = []classCount{}
	for _, one := range c.manifest.Classes {
		counted, read := classCount{Stage: c.stage, Class: one.Name, Table: word(one.Table), Verified: true}, false
		for _, side := range []struct {
			conn *pgx.Conn
			rows *int64
		}{{c.was, &counted.Before}, {c.is, &counted.After}} {
			var stands bool
			if err := side.conn.QueryRow(ctx, "select to_regclass($1) is not null", one.Table).Scan(&stands); err != nil {
				return err
			}
			if !stands {
				continue
			}
			var control int64
			if err := side.conn.QueryRow(ctx, fmt.Sprintf(`select count(*) filter (where not legion_control), count(*) filter (where legion_control)
				from (select *, false as legion_control from %[1]s union all select *, true from jsonb_populate_record(null::%[1]s, $1)) %[1]s where %[2]s`,
				quote(one.Table), one.Where), string(one.Control)).Scan(side.rows, &control); err != nil {
				return err
			}
			read, counted.Verified = true, counted.Verified && control == 1
		}
		if read {
			c.classes = append(c.classes, counted)
		}
	}
	return nil
}

func (one classCount) control() word {
	switch {
	case !one.Verified:
		return "NOT FOUND, so the rows are not counted"
	case one.Before+one.After == 0:
		return "found: empty, verified"
	}
	return "found"
}

func (c *check) reportClasses(stage word, counts []classCount) {
	if counts == nil {
		return
	}
	c.report.Classes = append(c.report.Classes, counts...)
	lines, read := make([]word, 0, len(counts)), map[word]bool{}
	for _, one := range counts {
		lines, read[one.Class] = append(lines, say("%s in %s %d->%d", one.Class, one.Table, one.Before, one.After)), true
		if !one.Verified {
			c.report.findUnmeasured(nil, "the class %s in %s is not counted: its condition does not find its control row", one.Class, one.Table)
		}
	}
	for _, name := range protectedClasses {
		if !read[name] {
			c.report.findUnmeasured(nil, "the class %s is not counted: the store has no table of it", name)
		}
	}
	c.report.note("protected classes, %s: %s", stage, joined(lines, "; "))
}
