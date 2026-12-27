package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// change is one row a statement wrote, as the change log of side_by_side holds it: the table, the
// operation (INSERT, UPDATE, DELETE or TRUNCATE) and the row before and after it.
type change struct {
	Table string         `json:"table"`
	Op    string         `json:"op"`
	Old   map[string]any `json:"old,omitempty"`
	New   map[string]any `json:"new,omitempty"`
}

// tableShape is what the catalog says of a table: its primary key, and each column that holds a
// sequence's number, its own or the one a foreign key names, by the sequence's column.
type tableShape struct {
	Key    []string          `json:"key,omitempty"`
	Serial map[string]string `json:"serial,omitempty"`
}

// worldShapes names each sequence of shapes after world too: each world has a database of its own,
// so one number names other rows in two worlds.
func worldShapes(world string, shapes map[string]tableShape) map[string]tableShape {
	named := make(map[string]tableShape, len(shapes))
	for table, shape := range shapes {
		serial := make(map[string]string, len(shape.Serial))
		for column, domain := range shape.Serial {
			serial[column] = world + ": " + domain
		}
		named[table] = tableShape{Key: shape.Key, Serial: serial}
	}
	return named
}

// leftOutTables are the tables whose rows the run does not compare, each with its reason.
var leftOutTables = map[string]string{
	"duty_holds":  "a background duty's lease, which each server's own process takes and renews on its own clock",
	"duty_passes": "when each background duty last ran, on each server's own clock",
}

const eventsTable = "events"

var opWords = map[string]string{"INSERT": "inserted", "UPDATE": "updated", "DELETE": "deleted", "TRUNCATE": "truncated"}

// rows compares the rows each side wrote while it served request at, the work its settle waited for
// included. A row pairs with a row of the other side that the same operation wrote to the same table
// under the same key, ids made in the run matched, and that differs in the fewest columns; a row
// that pairs with none is named by its table and key, an event by its type, number and owner.
func (c *comparer) rows(at int, shapes map[string]tableShape, left, right []change) []difference {
	lefts, rights := byTable(left), byTable(right)
	tables := map[string]bool{}
	for table := range lefts {
		tables[table] = true
	}
	for table := range rights {
		tables[table] = true
	}
	var found []difference
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		if _, out := leftOutTables[table]; out {
			continue
		}
		found = append(found, c.table(at, table, shapes[table], lefts[table], rights[table])...)
	}
	return found
}

func byTable(changes []change) map[string][]change {
	grouped := map[string][]change{}
	for _, written := range changes {
		grouped[written.Table] = append(grouped[written.Table], written)
	}
	return grouped
}

func (c *comparer) table(at int, table string, shape tableShape, left, right []change) []difference {
	var found []difference
	paired := make([]bool, len(right))
	identity := rowIdentity(table, shape)
	exact := map[string][]int{}
	if len(identity) > 0 {
		for k, r := range right {
			key := r.Op + "\x00" + identityOf(identity, image(r))
			exact[key] = append(exact[key], k)
		}
	}
	for _, l := range left {
		best, bestScore := -1, 0
		if len(identity) > 0 {
			for _, k := range exact[l.Op+"\x00"+identityOf(identity, image(l))] {
				if !paired[k] {
					best = k
					break
				}
			}
		}
		for k, r := range right {
			if best >= 0 && bestScore == 0 {
				break
			}
			if paired[k] || r.Op != l.Op || !c.sameRow(identity, shape, l, r) {
				continue
			}
			if score := c.score(shape, l, r); best < 0 || score < bestScore {
				best, bestScore = k, score
			}
		}
		if best < 0 {
			found = append(found, c.unpaired(at, table, shape, l, base))
			continue
		}
		paired[best] = true
		found = append(found, c.columns(at, table, shape, l, right[best])...)
	}
	for k, r := range right {
		if !paired[k] {
			found = append(found, c.unpaired(at, table, shape, r, head))
		}
	}
	return found
}

func image(written change) map[string]any {
	if written.Op == "DELETE" {
		return written.Old
	}
	return written.New
}

// rowIdentity is what names a row of table: its key, or for an event its owner and number.
func rowIdentity(table string, shape tableShape) []string {
	if table == eventsTable {
		return []string{"issue_key", "artifact_id", "project_key", "seq"}
	}
	return shape.Key
}

func identityOf(columns []string, values map[string]any) string {
	parts := make([]string, len(columns))
	for k, column := range columns {
		parts[k] = render(values[column])
	}
	return strings.Join(parts, "\x00")
}

// sameRow holds two changes to name one row, the ids of the run matched without being learned.
func (c *comparer) sameRow(identity []string, shape tableShape, l, r change) bool {
	c.probing = true
	defer func() { c.probing = false }()
	li, ri := image(l), image(r)
	for _, column := range identity {
		if !c.sameColumn(shape, column, li[column], ri[column]) {
			return false
		}
	}
	return true
}

func (c *comparer) score(shape tableShape, l, r change) int {
	c.probing = true
	defer func() { c.probing = false }()
	score := 0
	li, ri := image(l), image(r)
	for _, column := range comparedColumns(l, r) {
		if !c.sameColumn(shape, column, li[column], ri[column]) {
			score++
		}
	}
	return score
}

// comparedColumns are the columns two paired changes are held to: every column of a row inserted or
// deleted, and of a row updated, each column either side's update changed, since the rest is what
// the row held before, compared when it was written.
func comparedColumns(l, r change) []string {
	columns := map[string]bool{}
	for _, written := range []change{l, r} {
		for column, value := range image(written) {
			if written.Op != "UPDATE" || render(written.Old[column]) != render(value) {
				columns[column] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(columns))
}

func (c *comparer) columns(at int, table string, shape tableShape, l, r change) []difference {
	var found []difference
	li, ri := image(l), image(r)
	for _, column := range comparedColumns(l, r) {
		if c.sameColumn(shape, column, li[column], ri[column]) {
			continue
		}
		where, key := "table "+table+" column "+column, rowKey(shape, li)
		if table == eventsTable {
			where, key = "event "+eventName(li)+" column "+column, ""
		}
		found = append(found, difference{Request: at, Where: where, Row: key, Base: renderColumn(li, column), Head: renderColumn(ri, column)})
	}
	return found
}

func renderColumn(values map[string]any, column string) string {
	value, ok := values[column]
	if !ok {
		return absent
	}
	return render(value)
}

func (c *comparer) unpaired(at int, table string, shape tableShape, written change, on side) difference {
	values := image(written)
	where, key, word := "table "+table, rowKey(shape, values), opWords[written.Op]
	if table == eventsTable {
		where, key, word = "event "+eventName(values), "", "written"
	}
	found := difference{Request: at, Where: where, Row: key, Base: word, Head: absent}
	if on == head {
		found.Base, found.Head = absent, word
	}
	return found
}

func (c *comparer) sameColumn(shape tableShape, column string, l, r any) bool {
	if domain, serial := shape.Serial[column]; serial && l != nil && r != nil {
		return c.match(domain+"#"+render(l), domain+"#"+render(r))
	}
	return c.sameAny(l, r)
}

// sameAny holds two decoded values to be the same once the ids and times in them are matched.
func (c *comparer) sameAny(left, right any) bool {
	switch l := left.(type) {
	case map[string]any:
		r, ok := right.(map[string]any)
		if !ok || len(l) != len(r) {
			return false
		}
		for _, key := range slices.Sorted(maps.Keys(l)) {
			if _, out := leftOutMembers[key]; out {
				continue
			}
			value, ok := r[key]
			if !ok || !c.sameAny(l[key], value) {
				return false
			}
		}
		return true
	case []any:
		r, ok := right.([]any)
		if !ok || len(l) != len(r) {
			return false
		}
		for k := range l {
			if !c.sameAny(l[k], r[k]) {
				return false
			}
		}
		return true
	case string:
		r, ok := right.(string)
		return ok && c.sameString(l, r)
	}
	return c.sameScalar(left, right)
}

func plain(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return render(value)
}

func rowKey(shape tableShape, values map[string]any) string {
	var parts []string
	for _, column := range shape.Key {
		parts = append(parts, column+"="+plain(values[column]))
	}
	return strings.Join(parts, " ")
}

func eventName(values map[string]any) string {
	name := fmt.Sprintf("%s #%s", plain(values["type"]), plain(values["seq"]))
	for _, owner := range []struct{ column, word string }{{"issue_key", "issue"}, {"artifact_id", "document"}, {"project_key", "project"}} {
		if key, ok := values[owner.column]; ok && key != nil {
			return name + " of " + owner.word + " " + plain(key)
		}
	}
	return name
}
