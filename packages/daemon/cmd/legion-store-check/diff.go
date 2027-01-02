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
	stage    word
	manifest *manifest
	mapped   bool
	names    *names
	causes   func(string) bool
	from, to func(context.Context) (*pgx.Conn, error)

	groups    map[string]*group
	classes   []classCount
	was, is   *pgx.Conn
	wasRow    *pgx.Conn
	isRow     *pgx.Conn
	before    *agents
	after     *agents
	runnable  []string
	derived   *derivations
	everyLoss func(*judgedTable, []loss) error
}

type loss struct {
	difference    difference
	columns       []string
	old, now      string
	values, moved []string
	issue         string
}

type judgedTable struct {
	label string
	name  word
	names []discriminator
	known []bool
}

type side struct {
	table  *table
	exprs  []string
	row    string
	key    string
	groups []string
	issue  string
}

type comparedTable struct {
	judgedTable
	columns       []column
	before, after side
}

var issueColumns = []string{"issue", "issue_key", "dependent"}

func (c *comparison) run(ctx context.Context) ([]*group, error) {
	c.groups = map[string]*group{}
	if c.everyLoss == nil {
		c.everyLoss = func(t *judgedTable, losses []loss) error { return c.judge(ctx, t, losses) }
	}
	for _, open := range []struct {
		into **pgx.Conn
		from func(context.Context) (*pgx.Conn, error)
	}{{&c.was, c.from}, {&c.is, c.to}, {&c.wasRow, c.from}, {&c.isRow, c.to}} {
		conn, err := open.from(ctx)
		if err != nil {
			return nil, err
		}
		defer hangUp(ctx, conn)
		if _, err := conn.Exec(ctx, "set work_mem = '64MB'; set jit = off; set default_transaction_read_only = on"); err != nil {
			return nil, err
		}
		*open.into = conn
	}
	if !c.exact() {
		if err := c.countClasses(ctx); err != nil {
			return nil, err
		}
		var err error
		if c.before, err = readAgents(ctx, c.was); err != nil {
			return nil, err
		}
		if c.after, err = readAgents(ctx, c.is); err != nil {
			return nil, err
		}
		if c.derived, err = c.deriveStarts(ctx); err != nil {
			return nil, err
		}
		if c.runnable, err = readRunnable(ctx, c.is, c.derived.rows); err != nil {
			return nil, err
		}
	}
	old, err := tablesOf(ctx, c.was)
	if err != nil {
		return nil, err
	}
	current, err := tablesOf(ctx, c.is)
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
			if err := c.dropped(ctx, t, tableDropped, ""); err != nil {
				return nil, err
			}
			continue
		}
		taken[into.label()] = true
		if err := c.table(ctx, t, into); err != nil {
			return nil, err
		}
	}
	for _, t := range current {
		if taken[t.label()] {
			continue
		}
		if err := c.made(ctx, t); err != nil {
			return nil, err
		}
	}
	groups := slices.Collect(maps.Values(c.groups))
	for _, g := range groups {
		g.Issues = g.seen.sorted()
	}
	slices.SortFunc(groups, func(a, b *group) int {
		return cmp.Or(cmp.Compare(a.Table, b.Table), cmp.Compare(a.Difference, b.Difference), cmp.Compare(a.text(), b.text()), cmp.Compare(a.said(), b.said()))
	})
	return groups, nil
}

func (c *comparison) exact() bool { return c.causes == nil }

func (g *group) said() string {
	said := ""
	for _, review := range g.Reviews {
		said += " " + string(review.ID) + "=" + string(review.Verdict) + " " + string(joined(review.Differs, " "))
	}
	return said + "|" + string(joined(g.Unreviewed, " "))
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

func (d discriminator) stands(t *table) bool {
	return d.Name == classGroup || t.column(d.Column) != nil
}

func (d discriminator) sql() string {
	if d.Expr != "" {
		return "(" + d.Expr + ")::text"
	}
	return quote(d.Column) + "::text"
}

func (d discriminator) place(table word) place {
	return valuesOf(table, word(d.Column), word(cmp.Or(d.Expr, d.Column)))
}

func (c *comparison) groupsOf(t *table) (names []discriminator, exprs []string) {
	for _, d := range c.manifest.groupsOf(t) {
		if d.stands(t) {
			names, exprs = append(names, d), append(exprs, "coalesce("+d.sql()+", '')")
		}
	}
	return names, exprs
}

const batchRows = 2000

func (c *comparison) made(ctx context.Context, t *table) error {
	judged := &judgedTable{label: t.label(), name: c.names.relation(t.schema, t.name)}
	one := loss{difference: rowsAdded}
	if c.exact() || !c.manifest.protects(t.label()) {
		var count int64
		if err := c.is.QueryRow(ctx, "select count(*) from "+t.from()).Scan(&count); err != nil || count == 0 {
			return err
		}
		var unreviewed []string
		if c.exact() {
			unreviewed = []string{""}
		}
		c.add(judged, one, nil, unreviewed, count)
		return nil
	}
	var exprs []string
	judged.names, exprs = c.groupsOf(t)
	judged.known = make([]bool, len(judged.names))
	rows, err := c.is.Query(ctx, fmt.Sprintf("select array[%s]::text[], coalesce(%s, ''), to_jsonb(%s.*)::text from %s", strings.Join(exprs, ", "), c.issueOf(t), quote(t.name), t.from()))
	if err != nil {
		return err
	}
	return c.inBatches(judged, rows, &one, &one.now)
}

func (c *comparison) inBatches(t *judgedTable, rows pgx.Rows, one *loss, row *string) error {
	var batch []loss
	if _, err := pgx.ForEachRow(rows, []any{&one.values, &one.issue, row}, func() error {
		each := *one
		each.values = slices.Clone(one.values)
		if each.difference == rowsAdded && !t.protects(each.values) {
			c.add(t, each, nil, nil, 1)
			return nil
		}
		if batch = append(batch, each); len(batch) < batchRows {
			return nil
		}
		full := batch
		batch = nil
		return c.everyLoss(t, full)
	}); err != nil {
		return err
	}
	return c.everyLoss(t, batch)
}

func (c *comparison) dropped(ctx context.Context, t *table, d difference, column string) error {
	names, exprs := c.groupsOf(t)
	judged := &judgedTable{label: t.label(), name: c.names.relation(t.schema, t.name), names: names, known: make([]bool, len(names))}
	one := loss{difference: d}
	holds, row := "true", "''"
	if column != "" {
		one.columns, holds = []string{column}, quote(column)+" is not null"
	}
	if slices.ContainsFunc(c.manifest.Changes, func(e change) bool {
		return e.Table == t.label() && e.Difference == d && e.Before+e.After != "" && e.covers(column)
	}) {
		row = "to_jsonb(" + quote(t.name) + ".*)::text"
	}
	rows, err := c.was.Query(ctx, fmt.Sprintf(`select array[%s]::text[], coalesce(%s, ''), %s from %s where %s`, strings.Join(exprs, ", "), c.issueOf(t), row, t.from(), holds))
	if err != nil {
		return err
	}
	return c.inBatches(judged, rows, &one, &one.old)
}

func (c *comparison) table(ctx context.Context, old, now *table) error {
	compared := &comparedTable{judgedTable: judgedTable{label: old.label(), name: c.names.relation(old.schema, old.name)},
		before: side{table: old, issue: c.issueOf(old), row: "to_jsonb(" + quote(old.name) + ".*)"}, after: side{table: now, issue: c.issueOf(now)}}
	afterExpr := map[string]string{}
	var carried []string
	for _, col := range old.columns {
		expr := ""
		if now.column(col.Name) != nil {
			expr = quote(col.Name)
		} else if c.mapped {
			if expr = c.manifest.Maps.Columns[old.label()+"."+col.Name]; expr != "" {
				carried = append(carried, "'"+col.Name+"', "+expr)
			}
		}
		if expr == "" {
			if err := c.dropped(ctx, old, columnDropped, col.Name); err != nil {
				return err
			}
			continue
		}
		afterExpr[col.Name] = expr
		compared.columns = append(compared.columns, col)
		compared.before.exprs = append(compared.before.exprs, quote(col.Name))
		compared.after.exprs = append(compared.after.exprs, expr)
	}
	compared.after.row = "to_jsonb(" + quote(now.name) + ".*) || jsonb_build_object(" + strings.Join(carried, ", ") + ")"
	compared.before.key, compared.after.key = rowText(compared.before.exprs), rowText(compared.after.exprs)
	if len(old.key) > 0 && !slices.ContainsFunc(old.key, func(name string) bool { return afterExpr[name] == "" }) {
		var beforeKey, afterKey []string
		for _, name := range old.key {
			beforeKey, afterKey = append(beforeKey, quote(name)+"::text"), append(afterKey, "("+afterExpr[name]+")::text")
		}
		compared.before.key = "array[" + strings.Join(beforeKey, ", ") + "]::text"
		compared.after.key = "array[" + strings.Join(afterKey, ", ") + "]::text"
	}
	compared.names, compared.before.groups = c.groupsOf(old)
	for _, d := range compared.names {
		known := d.stands(now)
		compared.known = append(compared.known, known)
		expr := "''"
		if known {
			expr = "coalesce(" + d.sql() + ", '')"
		}
		compared.after.groups = append(compared.after.groups, expr)
	}
	return c.rows(ctx, compared)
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

type differing struct{ deleted, changed, added []string }

func (d *differing) count() int { return len(d.deleted) + len(d.changed) + len(d.added) }

func (c *comparison) rows(ctx context.Context, t *comparedTable) error {
	was, err := t.before.stream(ctx, c.was)
	if err != nil {
		return err
	}
	defer was.rows.Close()
	is, err := t.after.stream(ctx, c.is)
	if err != nil {
		return err
	}
	defer is.rows.Close()
	batch := &differing{}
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
		if batch.count() >= batchRows {
			if err := c.settle(ctx, t, batch); err != nil {
				return err
			}
			batch = &differing{}
		}
	}
	return c.settle(ctx, t, batch)
}

type detail struct {
	issue, row string
	groups     []string
	hashes     []int64
	fields     []string
}

func (c *comparison) settle(ctx context.Context, t *comparedTable, batch *differing) error {
	if batch.count() == 0 {
		return nil
	}
	was, err := t.details(ctx, c.wasRow, t.before, slices.Concat(batch.deleted, batch.changed))
	if err != nil {
		return err
	}
	is, err := t.details(ctx, c.isRow, t.after, slices.Concat(batch.added, batch.changed))
	if err != nil {
		return err
	}
	losses := make([]loss, 0, len(batch.deleted)+len(batch.changed))
	for _, key := range batch.deleted {
		losses = append(losses, loss{difference: rowsDeleted, old: was[key].row, values: was[key].groups, issue: was[key].issue})
	}
	for _, key := range batch.changed {
		before, after := was[key], is[key]
		losses = append(losses, loss{difference: rowsChanged, columns: t.changedColumns(before, after), old: before.row, now: after.row,
			values: before.groups, moved: after.groups, issue: before.issue})
	}
	for _, key := range batch.added {
		one := loss{difference: rowsAdded, now: is[key].row, values: is[key].groups, issue: is[key].issue}
		if c.exact() || t.protects(one.values) {
			losses = append(losses, one)
		} else {
			c.add(&t.judgedTable, one, nil, nil, 1)
		}
	}
	return c.everyLoss(&t.judgedTable, losses)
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
	rows, err := conn.Query(ctx, fmt.Sprintf(`select wanted.legion_wanted, coalesce(%s, ''), array[%s]::text[], array[%s]::bigint[], array[%s]::text[], (%s)::text
		from %s join unnest($1::text[]) as wanted(legion_wanted) on wanted.legion_wanted = %s`,
		s.issue, strings.Join(s.groups, ", "), strings.Join(hashes, ", "), strings.Join(fields, ", "), s.row, s.table.from(), s.key), keys)
	if err != nil {
		return nil, err
	}
	details := make(map[string]detail, len(keys))
	var key string
	var d detail
	_, err = pgx.ForEachRow(rows, []any{&key, &d.issue, &d.groups, &d.hashes, &d.fields, &d.row}, func() error {
		details[key] = detail{issue: d.issue, row: d.row, groups: slices.Clone(d.groups), hashes: slices.Clone(d.hashes), fields: slices.Clone(d.fields)}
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
			changed = append(changed, col.Name+"."+key)
		}
	}
	if len(changed) == 0 {
		for _, col := range t.columns {
			changed = append(changed, col.Name)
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

func (c *comparison) judge(ctx context.Context, t *judgedTable, losses []loss) error {
	explained, unproven := make([][]*change, len(losses)), make([][]*change, len(losses))
	for i := range c.manifest.Changes {
		entry := &c.manifest.Changes[i]
		if entry.Table != t.label || c.exact() || !slices.ContainsFunc(entry.Cause, c.causes) {
			continue
		}
		var at []int
		for n := range losses {
			if entry.matches(t.names, &losses[n]) {
				at = append(at, n)
			}
		}
		held, err := c.hold(ctx, entry, losses, at)
		if err != nil {
			return err
		}
		for _, n := range at {
			if _, proven := slices.BinarySearch(held, n); proven {
				explained[n] = append(explained[n], entry)
			} else if entry.Verdict != verdictHold {
				unproven[n] = append(unproven[n], entry)
			}
		}
	}
	for n, one := range losses {
		columns := one.columns
		if len(columns) == 0 {
			columns = []string{""}
		}
		var entries []*change
		var unreviewed []string
		for _, column := range columns {
			covering := slices.DeleteFunc(slices.Clone(explained[n]), func(e *change) bool { return !e.covers(column) })
			if holds := slices.DeleteFunc(slices.Clone(covering), func(e *change) bool { return e.Verdict != verdictHold }); len(holds) > 0 {
				covering = holds
			}
			if len(covering) > 0 {
				if !slices.Contains(entries, covering[0]) {
					entries = append(entries, covering[0])
				}
				continue
			}
			failed := slices.IndexFunc(unproven[n], func(e *change) bool { return e.covers(column) })
			if failed < 0 {
				unreviewed = append(unreviewed, column)
			} else if entry := unproven[n][failed]; !slices.ContainsFunc(entries, func(e *change) bool { return e.ID == entry.ID }) {
				entries = append(entries, entry.unproven(c.derived.differences(c.names, t.label, one.now)))
			}
		}
		c.add(t, one, entries, unreviewed, 1)
	}
	return nil
}

func (c *comparison) hold(ctx context.Context, entry *change, losses []loss, at []int) ([]int, error) {
	for _, read := range []struct {
		conn      *pgx.Conn
		condition string
	}{{c.wasRow, entry.Before}, {c.isRow, entry.After}} {
		if read.condition == "" || len(at) == 0 {
			continue
		}
		old, now := make([]string, len(at)), make([]string, len(at))
		for i, n := range at {
			old[i], now[i] = losses[n].old, losses[n].now
		}
		rows, err := read.conn.Query(ctx, "with "+agentsAs("agents_before", 3)+", "+agentsAs("agents_after", 6)+`, runnable_after as (select unnest($9::text[]) as id),
			derived_after as (select id, cause, payload::jsonb from unnest($10::text[], $11::text[], $12::text[]) as derived(id, cause, payload))
			select given.place::int from unnest($1::text[], $2::text[]) with ordinality as given(o, n, place),
			lateral (select nullif(given.o, '')::jsonb as old, nullif(given.n, '')::jsonb as new) as pair where (`+read.condition+`) order by 1`,
			slices.Concat([]any{old, now}, c.before.arguments(), c.after.arguments(), []any{c.runnable, c.derived.rows, c.derived.causes, c.derived.payloads})...)
		if err != nil {
			return nil, err
		}
		places, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			return nil, err
		}
		held := make([]int, len(places))
		for i, place := range places {
			held[i] = at[place-1]
		}
		at = held
	}
	return at, nil
}

func (c *comparison) add(t *judgedTable, one loss, entries []*change, unreviewed []string, count int64) {
	g := &group{Stage: c.stage, Table: t.name, Difference: one.difference, Columns: c.names.columns(one.columns), seen: issues{}}
	if len(one.values) > 0 {
		g.Values = map[word]word{}
	}
	for i, value := range one.values {
		d := t.names[i]
		g.order = append(g.order, d.Name)
		g.Values[d.Name] = c.valueOf(t, d, value, count)
		if one.moved != nil && t.known[i] && one.moved[i] != value {
			if g.Now == nil {
				g.Now = map[word]word{}
			}
			g.Now[d.Name] = c.valueOf(t, d, one.moved[i], count)
		}
	}
	for _, entry := range entries {
		g.Reviews = append(g.Reviews, groupReview{entry.ID, word(strings.Join(entry.Cause, ", ")), entry.Verdict, entry.Reason, entry.Basis, entry.Cites, entry.Evidence, entry.differs})
	}
	for _, column := range unreviewed {
		if column == "" {
			g.Unreviewed = append(g.Unreviewed, "it")
		} else {
			g.Unreviewed = append(g.Unreviewed, c.names.column(column))
		}
	}
	at := string(g.text()) + "|" + g.said()
	stands, ok := c.groups[at]
	if !ok {
		stands = g
		c.groups[at] = g
	}
	stands.Count += count
	stands.seen.add(one.issue)
}

func (c *comparison) valueOf(t *judgedTable, d discriminator, text string, count int64) word {
	if d.Name == classGroup {
		return word(cmp.Or(text, string(noWord)))
	}
	return c.names.value(d.place(t.name), c.stage, text, count)
}
