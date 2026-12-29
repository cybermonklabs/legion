package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

type comparison struct {
	stage    string
	manifest *manifest
	mapped   bool
	words    *wordList
	from, to func(context.Context) (*pgx.Conn, error)
	groups   map[string]*group
}

type side struct {
	table  *table
	exprs  []string
	key    string
	groups []string
	issue  string
}

type comparedTable struct {
	label         string
	columns       []column
	before, after side
	names         []discriminator
	known         []bool
}

var issueColumns = []string{"issue", "issue_key", "dependent"}

func (c *comparison) run(ctx context.Context) ([]*group, error) {
	c.groups = map[string]*group{}
	before, err := c.from(ctx)
	if err != nil {
		return nil, err
	}
	defer hangUp(ctx, before)
	after, err := c.to(ctx)
	if err != nil {
		return nil, err
	}
	defer hangUp(ctx, after)
	for _, conn := range []*pgx.Conn{before, after} {
		if _, err := conn.Exec(ctx, "set work_mem = '64MB'; set jit = off; set default_transaction_read_only = on"); err != nil {
			return nil, err
		}
	}
	old, err := tablesOf(ctx, before)
	if err != nil {
		return nil, err
	}
	current, err := tablesOf(ctx, after)
	if err != nil {
		return nil, err
	}
	now := map[string]*table{}
	for _, t := range current {
		now[t.label()] = t
	}
	taken := map[string]bool{}
	for _, t := range old {
		into := now[t.label()]
		if into == nil && c.mapped {
			into = now[c.manifest.Maps.Tables[t.label()]]
		}
		if into == nil {
			if err := c.countLost(ctx, before, t, tableDropped, "", "true"); err != nil {
				return nil, fmt.Errorf("%s: %w", t.label(), err)
			}
			continue
		}
		taken[into.label()] = true
		if err := c.table(ctx, before, after, t, into); err != nil {
			return nil, fmt.Errorf("%s: %w", t.label(), err)
		}
	}
	for _, t := range current {
		if taken[t.label()] {
			continue
		}
		var count int64
		if err := after.QueryRow(ctx, "select count(*) from "+t.from()).Scan(&count); err != nil {
			return nil, err
		}
		if count > 0 {
			c.add(t.label(), rowsAdded, nil, nil, nil, nil, nil, count)
		}
	}
	groups := slices.Collect(maps.Values(c.groups))
	for _, g := range groups {
		g.Issues = g.seen.sorted()
	}
	slices.SortFunc(groups, func(a, b *group) int {
		return cmp.Or(cmp.Compare(a.Table, b.Table), cmp.Compare(a.Difference, b.Difference), cmp.Compare(a.String(), b.String()))
	})
	return groups, nil
}

func (c *comparison) issueOf(t *table) string {
	if rule := c.manifest.Tables[t.label()].Issue; rule != "" {
		return "(" + rule + ")::text"
	}
	for _, name := range issueColumns {
		if t.column(name) != nil {
			return quote(name) + "::text"
		}
	}
	return "''::text"
}

func (d discriminator) sql() string {
	if d.Expr != "" {
		return "(" + d.Expr + ")::text"
	}
	return quote(d.Column) + "::text"
}

func (d discriminator) place(table string) place {
	return place{table, d.Column, cmp.Or(d.Expr, d.Column)}
}

func (c *comparison) groupsOf(t *table) (names []discriminator, exprs []string) {
	for _, d := range c.manifest.Tables[t.label()].Groups {
		if t.column(d.Column) != nil {
			names, exprs = append(names, d), append(exprs, "coalesce("+d.sql()+", '')")
		}
	}
	return names, exprs
}

func (c *comparison) countLost(ctx context.Context, conn *pgx.Conn, t *table, d difference, dropped, holds string) error {
	names, exprs := c.groupsOf(t)
	rows, err := conn.Query(ctx, fmt.Sprintf(`select array[%s]::text[], coalesce(%s, ''), count(*) from %s where %s group by 1, 2`,
		strings.Join(exprs, ", "), c.issueOf(t), t.from(), holds))
	if err != nil {
		return err
	}
	var values []string
	var issue string
	var count int64
	_, err = pgx.ForEachRow(rows, []any{&values, &issue, &count}, func() error {
		var columns []string
		if dropped != "" {
			columns = []string{dropped}
		}
		c.add(t.label(), d, columns, names, values, nil, []string{issue}, count)
		return nil
	})
	return err
}

func (c *comparison) add(table string, d difference, columns []string, names []discriminator, values []string, now map[string]string, keys []string, count int64) {
	g := &group{Stage: c.stage, Table: table, Difference: d, Columns: columns, Now: now, seen: issues{}}
	if len(names) > 0 {
		g.Values = map[string]string{}
	}
	for i, name := range names {
		g.order = append(g.order, name.Name)
		g.Values[name.Name] = c.words.name(name.place(table), c.stage, values[i], count)
	}
	stands, ok := c.groups[g.String()]
	if !ok {
		stands = g
		c.groups[g.String()] = g
	}
	stands.Count += count
	for _, key := range keys {
		stands.seen.add(key)
	}
}

func (c *comparison) table(ctx context.Context, before, after *pgx.Conn, old, now *table) error {
	compared := &comparedTable{label: old.label(), before: side{table: old, issue: c.issueOf(old)}, after: side{table: now}}
	afterExpr := map[string]string{}
	for _, col := range old.columns {
		if col.Generated {
			continue
		}
		expr := ""
		if now.column(col.Name) != nil {
			expr = quote(col.Name)
		} else if c.mapped {
			expr = c.manifest.Maps.Columns[old.label()+"."+col.Name]
		}
		if expr == "" {
			holds := quote(col.Name) + " is not null"
			if col.Default != nil && constantDefault(*col.Default) {
				holds += " and " + quote(col.Name) + " is distinct from (" + *col.Default + ")"
			}
			if err := c.countLost(ctx, before, old, columnDropped, col.Name, holds); err != nil {
				return err
			}
			continue
		}
		afterExpr[col.Name] = expr
		compared.columns = append(compared.columns, col)
		compared.before.exprs = append(compared.before.exprs, quote(col.Name))
		compared.after.exprs = append(compared.after.exprs, expr)
	}
	compared.before.key, compared.after.key = rowText(compared.before.exprs), rowText(compared.after.exprs)
	if len(old.key) > 0 && !slices.ContainsFunc(old.key, func(name string) bool { return afterExpr[name] == "" }) {
		var beforeKey, afterKey []string
		for _, name := range old.key {
			beforeKey, afterKey = append(beforeKey, quote(name)+"::text"), append(afterKey, "("+afterExpr[name]+")::text")
		}
		compared.before.key = "array[" + strings.Join(beforeKey, ", ") + "]::text"
		compared.after.key = "array[" + strings.Join(afterKey, ", ") + "]::text"
	}
	compared.after.issue = c.issueOf(now)
	compared.names, compared.before.groups = c.groupsOf(old)
	for _, d := range compared.names {
		known := now.column(d.Column) != nil
		compared.known = append(compared.known, known)
		expr := "''"
		if known {
			expr = "coalesce(" + d.sql() + ", '')"
		}
		compared.after.groups = append(compared.after.groups, expr)
	}
	return c.rows(ctx, before, after, compared)
}

func rowText(exprs []string) string { return "row(" + strings.Join(exprs, ", ") + ")::text" }

type keyed struct {
	rows pgx.Rows
	key  string
	hash int64
	more bool
}

func (s side) stream(ctx context.Context, conn *pgx.Conn) (*keyed, error) {
	rows, err := conn.Query(ctx, fmt.Sprintf(`select stored.key, stored.hash from (select %s as key, hashtextextended(%s, 0) as hash from %s) stored order by stored.key collate "C"`,
		s.key, rowText(s.exprs), s.table.from()))
	if err != nil {
		return nil, err
	}
	k := &keyed{rows: rows}
	return k, k.next()
}

func (k *keyed) next() error {
	if k.more = k.rows.Next(); !k.more {
		return k.rows.Err()
	}
	return k.rows.Scan(&k.key, &k.hash)
}

const detailBatch = 20000

func (c *comparison) rows(ctx context.Context, before, after *pgx.Conn, t *comparedTable) error {
	was, err := t.before.stream(ctx, before)
	if err != nil {
		return err
	}
	defer was.rows.Close()
	is, err := t.after.stream(ctx, after)
	if err != nil {
		return err
	}
	defer is.rows.Close()
	batch := &differingRows{comparison: c, table: t}
	defer batch.close(ctx)
	for was.more || is.more {
		var err error
		switch {
		case !is.more || was.more && was.key < is.key:
			batch.deleted = append(batch.deleted, was.key)
			err = was.next()
		case !was.more || is.key < was.key:
			batch.added = append(batch.added, is.key)
			err = is.next()
		default:
			if was.hash != is.hash {
				batch.changed = append(batch.changed, was.key)
			}
			if err = was.next(); err == nil {
				err = is.next()
			}
		}
		if err != nil {
			return err
		}
		if len(batch.deleted)+len(batch.changed)+len(batch.added) >= detailBatch {
			if err := batch.settle(ctx); err != nil {
				return err
			}
		}
	}
	return batch.settle(ctx)
}

type differingRows struct {
	comparison              *comparison
	table                   *comparedTable
	before, after           *pgx.Conn
	deleted, changed, added []string
}

type detail struct {
	issue  string
	groups []string
	hashes []int64
	fields []string
}

func (b *differingRows) close(ctx context.Context) {
	for _, conn := range []*pgx.Conn{b.before, b.after} {
		if conn != nil {
			hangUp(ctx, conn)
		}
	}
}

func (b *differingRows) settle(ctx context.Context) error {
	if len(b.deleted)+len(b.changed)+len(b.added) == 0 {
		return nil
	}
	if b.before == nil {
		var err error
		if b.before, err = b.comparison.from(ctx); err != nil {
			return err
		}
		if b.after, err = b.comparison.to(ctx); err != nil {
			return err
		}
	}
	was, err := b.table.details(ctx, b.before, b.table.before, slices.Concat(b.deleted, b.changed))
	if err != nil {
		return err
	}
	is, err := b.table.details(ctx, b.after, b.table.after, slices.Concat(b.added, b.changed))
	if err != nil {
		return err
	}
	c, t := b.comparison, b.table
	for _, key := range b.deleted {
		c.add(t.label, rowsDeleted, nil, t.names, was[key].groups, nil, []string{was[key].issue}, 1)
	}
	for _, key := range b.added {
		c.add(t.label, rowsAdded, nil, t.names, is[key].groups, nil, []string{is[key].issue}, 1)
	}
	for _, key := range b.changed {
		before, after := was[key], is[key]
		var now map[string]string
		for i, d := range t.names {
			if t.known[i] && before.groups[i] != after.groups[i] {
				if now == nil {
					now = map[string]string{}
				}
				now[d.Name] = c.words.name(d.place(t.label), c.stage, after.groups[i], 1)
			}
		}
		c.add(t.label, rowsChanged, t.changedColumns(before, after), t.names, before.groups, now, []string{before.issue}, 1)
	}
	b.deleted, b.changed, b.added = b.deleted[:0], b.changed[:0], b.added[:0]
	return nil
}

func (t *comparedTable) details(ctx context.Context, conn *pgx.Conn, s side, keys []string) (map[string]detail, error) {
	hashes, fields := make([]string, len(t.columns)), make([]string, len(t.columns))
	for i, col := range t.columns {
		hashes[i] = fmt.Sprintf("coalesce(hashtextextended((%s)::text, 0), 0)", s.exprs[i])
		fields[i] = "''"
		if col.JSON {
			fields[i] = fmt.Sprintf(`(select coalesce(jsonb_object_agg(e.key, hashtextextended(e.value::text, 0)::text), '{}')::text
				from jsonb_each(case when jsonb_typeof(%s) = 'object' then %s end) e)`, s.exprs[i], s.exprs[i])
		}
	}
	rows, err := conn.Query(ctx, fmt.Sprintf(`select wanted.legion_wanted, coalesce(%s, ''), array[%s]::text[], array[%s]::bigint[], array[%s]::text[]
		from %s join unnest($1::text[]) as wanted(legion_wanted) on wanted.legion_wanted = %s`,
		s.issue, strings.Join(s.groups, ", "), strings.Join(hashes, ", "), strings.Join(fields, ", "), s.table.from(), s.key), keys)
	if err != nil {
		return nil, err
	}
	details := make(map[string]detail, len(keys))
	var key string
	var d detail
	_, err = pgx.ForEachRow(rows, []any{&key, &d.issue, &d.groups, &d.hashes, &d.fields}, func() error {
		details[key] = detail{issue: d.issue, groups: slices.Clone(d.groups), hashes: slices.Clone(d.hashes), fields: slices.Clone(d.fields)}
		return nil
	})
	return details, err
}

func (t *comparedTable) changedColumns(before, after detail) []string {
	var changed []string
	for i, col := range t.columns {
		if before.hashes[i] == after.hashes[i] {
			continue
		}
		keys := changedFields(before.fields[i], after.fields[i])
		if len(keys) == 0 {
			changed = append(changed, col.Name)
		}
		for _, key := range keys {
			changed = append(changed, col.Name+"."+field(key))
		}
	}
	slices.Sort(changed)
	return slices.Compact(changed)
}

func changedFields(before, after string) []string {
	if before == "" || after == "" {
		return nil
	}
	var was, is map[string]string
	if json.Unmarshal([]byte(before), &was) != nil || json.Unmarshal([]byte(after), &is) != nil {
		return nil
	}
	var changed []string
	for key, hash := range was {
		if now, stands := is[key]; !stands || now != hash {
			changed = append(changed, key)
		}
	}
	for key := range is {
		if _, stood := was[key]; !stood {
			changed = append(changed, key)
		}
	}
	return changed
}
