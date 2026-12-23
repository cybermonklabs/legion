package going

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The eight steps of a chain.
const (
	TransformFilter = "filter"
	TransformGroup  = "group"
	TransformCount  = "count"
	TransformSum    = "sum"
	TransformMean   = "mean"
	TransformMin    = "min"
	TransformMax    = "max"
	TransformSort   = "sort"
)

// Transforms is every step of a chain, in the order the model is told them.
var Transforms = []string{TransformFilter, TransformGroup, TransformCount, TransformSum, TransformMean, TransformMin, TransformMax, TransformSort}

// The periods a group buckets a time by: its day, its week (from the Monday it falls in, in UTC),
// its month and its year, each written as the date or the part of one it names.
const (
	PerDay   = "day"
	PerWeek  = "week"
	PerMonth = "month"
	PerYear  = "year"
)

// Periods is every period a group buckets a time by, in the order the model is told them.
var Periods = []string{PerDay, PerWeek, PerMonth, PerYear}

// GroupNone is the group of a row whose field is null, missing, or an empty list.
const GroupNone = "none"

// Transform is one step of a chain as a block spec writes it: Op names the step, and only the
// fields that step takes are set. A filter's value may be a number (Operand): it picks the rows
// the chain reads and is never drawn. Every other value a step is given is text, and an As that
// writes a number on its own is refused (ParseRunBlock), so a spec carries no number a block
// shows (RunBlock).
//
//   - filter keeps the rows whose Field meets exactly one condition: Is (its value, as text, is
//     this), IsNot (it is not), In (it is one of these), Has (it is a list holding this), Since
//     (it is a time at or after this one), Before (it is a time before this one), or Present (it
//     holds a value, null, missing and an empty list holding none, or it does not). Once the
//     chain has grouped, a filter reads the columns of the groups.
//   - group makes one row of each value of Field, Per bucketing a time by its period, a list
//     putting its row in the group of each value it holds; the row's column is the value, named
//     As, else Per, else Field. A group after a group splits each group by its own Field, and each
//     row keeps the earlier group's columns beside its own: one row of each combination of their
//     values. Every group comes before the chain's count, sum, mean, min and max.
//   - count, sum, mean, min and max write, in each group, how many rows it holds, and the sum,
//     the mean, the least and the greatest of their Field's numbers, a row whose Field is null
//     or missing counted in count alone; the column is named As, else the step. Before any group
//     they read every row as one group, and after a group each group's members, but one that
//     Chain.readsRows marks reads the rows the chain holds, one a group with the columns the
//     groups and the aggregates wrote, as the members of one group, as an outer sum reads the
//     rows of a group by. It answers one row, whose members are those rows: the aggregates after
//     it read them as that row's members and write their columns beside its own, until another
//     that Chain.readsRows marks reads the rows again.
//   - sort orders the rows by Field, asc by default or desc (Order), a row with no value last.
//
// Every step reads an issue's priority as the one the issue works at (chainValue).
type Transform struct {
	Op      string    `json:"op"`
	Field   string    `json:"field,omitempty"`
	Is      *Operand  `json:"is,omitempty"`
	IsNot   *Operand  `json:"is_not,omitempty"`
	In      []Operand `json:"in,omitempty"`
	Has     *Operand  `json:"has,omitempty"`
	Since   string    `json:"since,omitempty"`
	Before  string    `json:"before,omitempty"`
	Present *bool     `json:"present,omitempty"`
	Per     string    `json:"per,omitempty"`
	As      string    `json:"as,omitempty"`
	Order   string    `json:"order,omitempty"`
}

// Operand is a filter's value, compared with a row's value as text (valueText). A spec writes it
// as text, a number or true or false, each kept as JSON writes it, so a filter of priority in
// [0, 1] keeps the rows whose priority is 0 or 1.
type Operand string

// UnmarshalJSON reads an operand written as text, a number, or true or false.
func (o *Operand) UnmarshalJSON(data []byte) error {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	text, isText := valueText(value)
	if !isText {
		return fmt.Errorf("a filter's value is text, a number, or true or false, not %s", valueShown(value))
	}
	*o = Operand(text)
	return nil
}

// Chain is the steps a block runs over its rows, in order.
type Chain []Transform

func (c Chain) columns() (groups, aggregates []string, made bool) {
	reads := c.readsRows()
	for index, step := range c {
		switch step.Op {
		case TransformGroup:
			groups, made = append(groups, cmp.Or(step.As, step.Per, step.Field)), true
		case TransformCount, TransformSum, TransformMean, TransformMin, TransformMax:
			if reads[index] {
				groups, aggregates = nil, nil
			}
			if column := cmp.Or(step.As, step.Op); !slices.Contains(aggregates, column) {
				aggregates = append(aggregates, column)
			}
			made = true
		}
	}
	return groups, aggregates, made
}

func (c Chain) readsRows() []bool {
	reads := make([]bool, len(c))
	aggregated, moved := false, false
	var written []string
	for index, step := range c {
		switch step.Op {
		case TransformFilter, TransformSort:
			moved = aggregated
		case TransformCount, TransformSum, TransformMean, TransformMin, TransformMax:
			if aggregated && (moved || slices.Contains(written, step.Field)) {
				reads[index], written = true, nil
			}
			aggregated, moved, written = true, false, append(written, cmp.Or(step.As, step.Op))
		}
	}
	return reads
}

func (t Transform) check() error {
	conditions := 0
	for _, set := range []bool{t.Is != nil, t.IsNot != nil, len(t.In) > 0, t.Has != nil, t.Since != "", t.Before != "", t.Present != nil} {
		if set {
			conditions++
		}
	}
	switch {
	case !slices.Contains(Transforms, t.Op):
		return fmt.Errorf("%q is none of the steps %s", t.Op, strings.Join(Transforms, ", "))
	case t.Op == TransformFilter && conditions != 1:
		return fmt.Errorf("a filter takes exactly one of is, is_not, in, has, since, before and present, and this one takes %d", conditions)
	case t.Op != TransformFilter && conditions > 0:
		return fmt.Errorf("a %s takes no condition: only a filter does", t.Op)
	case t.Op == TransformCount && t.Field != "":
		return fmt.Errorf("a count takes no field: it counts the rows of each group")
	case t.Op != TransformCount && strings.TrimSpace(t.Field) == "":
		return fmt.Errorf("a %s takes a field", t.Op)
	case t.Per != "" && t.Op != TransformGroup:
		return fmt.Errorf("a %s takes no per: only a group does", t.Op)
	case t.Per != "" && !slices.Contains(Periods, t.Per):
		return fmt.Errorf("a group's per is day, week, month or year, not %q: to group by a second field, write a second group after this one", t.Per)
	case t.As != "" && slices.Contains([]string{TransformFilter, TransformSort}, t.Op):
		return fmt.Errorf("a %s takes no as: it writes no column", t.Op)
	case t.Order != "" && t.Op != TransformSort:
		return fmt.Errorf("a %s takes no order: only a sort does", t.Op)
	case t.Order != "" && t.Order != "asc" && t.Order != "desc":
		return fmt.Errorf("a sort's order is asc or desc, not %q", t.Order)
	}
	for _, at := range []string{t.Since, t.Before} {
		if at == "" {
			continue
		}
		if _, ok := parseTime(at); !ok {
			return fmt.Errorf("%q is no time: write one as 2026-11-16 or 2026-11-16T09:00:00Z", at)
		}
	}
	return nil
}

func (c Chain) check() error {
	for index, step := range c {
		if err := step.check(); err != nil {
			return fmt.Errorf("going: step %d of the chain: %w", index+1, err)
		}
	}
	return nil
}

type chainRow struct {
	columns map[string]any
	members []map[string]any
}

func oneGroup(table []chainRow) []chainRow {
	members := make([]map[string]any, 0, len(table))
	for _, row := range table {
		members = append(members, row.columns)
	}
	return []chainRow{{columns: map[string]any{}, members: members}}
}

// Run runs the chain over rows, each value as JSON reads it back with numbers as json.Number,
// and answers the rows its last step leaves, each its columns. Every number in them is a value
// of rows or one a step made. A count, sum, mean, min or max before any group reads every row as
// one group, and one after a group reads each group's members, but one that Chain.readsRows
// marks reads the rows of the groups, each with the columns the groups and the aggregates wrote,
// as one group, and answers one row.
func (c Chain) Run(rows []map[string]any) ([]map[string]any, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	table := make([]chainRow, 0, len(rows))
	for _, row := range rows {
		table = append(table, chainRow{columns: row})
	}
	grouped, aggregated, reads := "", "", c.readsRows()
	for index, step := range c {
		var err error
		switch step.Op {
		case TransformFilter:
			bound, _ := parseTime(cmp.Or(step.Since, step.Before))
			table = slices.DeleteFunc(table, func(row chainRow) bool { return !step.keeps(row.columns, bound) })
		case TransformGroup:
			switch {
			case grouped != "" && grouped != TransformGroup:
				err = fmt.Errorf("the %s before it read every row as one group: put the group before the %s, so it writes one row of each group", grouped, grouped)
			case aggregated != "":
				err = fmt.Errorf("the %s before it has written each group's number already: put every group before the %s", aggregated, aggregated)
			default:
				if grouped == "" {
					table = oneGroup(table)
				}
				table, err = step.group(table)
				grouped = step.Op
			}
		case TransformCount, TransformSum, TransformMean, TransformMin, TransformMax:
			switch {
			case grouped == "":
				table, grouped = oneGroup(table), step.Op
			case reads[index]:
				table = oneGroup(table)
			}
			aggregated = cmp.Or(aggregated, step.Op)
			for at := range table {
				if table[at].columns[cmp.Or(step.As, step.Op)], err = step.aggregate(table[at].members); err != nil {
					break
				}
			}
		case TransformSort:
			step.sort(table)
		}
		if err != nil {
			return nil, fmt.Errorf("going: step %d of the chain (%s): %w", index+1, step.Op, err)
		}
	}
	answer := make([]map[string]any, 0, len(table))
	for _, row := range table {
		answer = append(answer, row.columns)
	}
	return answer, nil
}

func (t Transform) keeps(row map[string]any, bound time.Time) bool {
	value, _ := chainValue(row, t.Field)
	text, isText := valueText(value)
	operand := Operand(text)
	switch {
	case t.Present != nil:
		list, isList := value.([]any)
		return (value != nil && (!isList || len(list) > 0)) == *t.Present
	case t.Is != nil:
		return isText && operand == *t.Is
	case t.IsNot != nil:
		return !isText || operand != *t.IsNot
	case len(t.In) > 0:
		return isText && slices.Contains(t.In, operand)
	case t.Has != nil:
		list, isList := value.([]any)
		return isList && slices.ContainsFunc(list, func(element any) bool {
			text, isText := valueText(element)
			return isText && Operand(text) == *t.Has
		})
	case t.Since != "":
		at, isTime := valueTime(value)
		return isTime && !at.Before(bound)
	case t.Before != "":
		at, isTime := valueTime(value)
		return isTime && at.Before(bound)
	}
	return false
}

func (t Transform) group(table []chainRow) ([]chainRow, error) {
	column := cmp.Or(t.As, t.Per, t.Field)
	if len(table) > 0 {
		if _, written := table[0].columns[column]; written {
			return nil, fmt.Errorf("the group before it writes the column %s already: name this group's column with as", column)
		}
	}
	if !groupsHold(table, t.Field) && slices.ContainsFunc(table, func(group chainRow) bool { return len(group.members) > 0 }) {
		return nil, t.unheldField(table)
	}
	var groups []chainRow
	at := map[string]int{}
	var joined []int
	for _, group := range table {
		clear(at)
		for index, row := range group.members {
			keys, err := t.groupKeys(row)
			if err != nil && len(group.columns) == 0 {
				err = fmt.Errorf("row %d: %w", index+1, err)
			}
			if err != nil {
				return nil, err
			}
			joined = joined[:0]
			for _, key := range keys {
				text, _ := valueText(key)
				place, held := at[text]
				if !held {
					place = len(groups)
					at[text] = place
					columns := make(map[string]any, len(group.columns)+1)
					maps.Copy(columns, group.columns)
					columns[column] = key
					groups = append(groups, chainRow{columns: columns})
				}
				if slices.Contains(joined, place) {
					continue
				}
				joined = append(joined, place)
				groups[place].members = append(groups[place].members, row)
			}
		}
	}
	return groups, nil
}

func groupsHold(table []chainRow, field string) bool {
	return slices.ContainsFunc(table, func(group chainRow) bool {
		return slices.ContainsFunc(group.members, func(row map[string]any) bool { _, held := chainValue(row, field); return held })
	})
}

func (t Transform) unheldField(table []chainRow) error {
	refusal := fmt.Sprintf("no row holds %s, so every row would be in the group none: group by a field the rows hold", t.Field)
	if value, isWords := strings.CutSuffix(t.Field, "_shown"); isWords && groupsHold(table, value) {
		refusal += fmt.Sprintf(", such as %s: a saved result holds each value as the server answered it, without the words given beside it", value)
	}
	return errors.New(refusal)
}

func (t Transform) groupKeys(row map[string]any) ([]any, error) {
	value, _ := chainValue(row, t.Field)
	values := []any{value}
	if list, isList := value.([]any); isList {
		if len(list) == 0 {
			return []any{GroupNone}, nil
		}
		values = list
	}
	keys := make([]any, 0, len(values))
	for _, value := range values {
		if t.Per != "" {
			at, isTime := valueTime(value)
			if !isTime {
				return nil, fmt.Errorf("%s holds %s, which is no time to group by %s: filter on present first to keep only the rows that hold one", t.Field, valueShown(value), t.Per)
			}
			keys = append(keys, period(at, t.Per))
			continue
		}
		switch value.(type) {
		case nil:
			keys = append(keys, GroupNone)
		case string, json.Number:
			keys = append(keys, value)
		case bool:
			text, _ := valueText(value)
			keys = append(keys, text)
		default:
			return nil, fmt.Errorf("%s holds %s, which no group is made of: group by one field of it, as %s.<field>", t.Field, valueShown(value), t.Field)
		}
	}
	return keys, nil
}

func period(at time.Time, per string) string {
	at = at.UTC()
	switch per {
	case PerWeek:
		monday := at.AddDate(0, 0, -((int(at.Weekday()) + 6) % 7))
		return monday.Format(time.DateOnly)
	case PerMonth:
		return at.Format("2006-01")
	case PerYear:
		return at.Format("2006")
	}
	return at.Format(time.DateOnly)
}

func (t Transform) aggregate(members []map[string]any) (any, error) {
	if t.Op == TransformCount {
		return json.Number(strconv.Itoa(len(members))), nil
	}
	var numbers []json.Number
	for _, member := range members {
		value, _ := chainValue(member, t.Field)
		switch number := value.(type) {
		case nil:
		case json.Number:
			numbers = append(numbers, number)
		default:
			return nil, fmt.Errorf("%s holds %s, which is no number to take the %s of", t.Field, valueShown(value), t.Op)
		}
	}
	if t.Op == TransformSum {
		return sum(numbers)
	}
	if len(numbers) == 0 {
		return nil, nil
	}
	best, bestValue := numbers[0], 0.0
	total := 0.0
	for index, number := range numbers {
		value, err := number.Float64()
		if err != nil {
			return nil, fmt.Errorf("%s holds %s, past what a number holds", t.Field, number)
		}
		total += value
		if index == 0 || (t.Op == TransformMin && value < bestValue) || (t.Op == TransformMax && value > bestValue) {
			best, bestValue = number, value
		}
	}
	if t.Op == TransformMean {
		return formatNumber(total / float64(len(numbers)))
	}
	return best, nil
}

func sum(numbers []json.Number) (json.Number, error) {
	var whole int64
	exact := true
	for _, number := range numbers {
		value, err := number.Int64()
		next := whole + value
		if err != nil || (value > 0 && next < whole) || (value < 0 && next > whole) {
			exact = false
			break
		}
		whole = next
	}
	if exact {
		return json.Number(strconv.FormatInt(whole, 10)), nil
	}
	total := 0.0
	for _, number := range numbers {
		value, err := number.Float64()
		if err != nil {
			return "", fmt.Errorf("%s is past what a number holds", number)
		}
		total += value
	}
	return formatNumber(total)
}

func formatNumber(value float64) (json.Number, error) {
	if math.IsInf(value, 0) || math.IsNaN(value) {
		return "", fmt.Errorf("the answer is past what a number holds")
	}
	return json.Number(strconv.FormatFloat(value, 'f', -1, 64)), nil
}

func (t Transform) sort(table []chainRow) {
	type placed struct {
		row   chainRow
		order orderKey
	}
	rows := make([]placed, len(table))
	for index, row := range table {
		value, _ := chainValue(row.columns, t.Field)
		rows[index] = placed{row: row, order: orderOf(value)}
	}
	slices.SortStableFunc(rows, func(a, b placed) int {
		switch {
		case !a.order.held && !b.order.held:
			return 0
		case !a.order.held:
			return 1
		case !b.order.held:
			return -1
		}
		order := a.order.compare(b.order)
		if t.Order == "desc" {
			order = -order
		}
		return order
	})
	for index, row := range rows {
		table[index] = row.row
	}
}

type orderKey struct {
	held   bool
	rank   int
	number float64
	text   string
}

func orderOf(value any) orderKey {
	switch value := value.(type) {
	case nil:
		return orderKey{}
	case json.Number:
		number, _ := value.Float64()
		return orderKey{held: true, rank: 0, number: number}
	case string:
		return orderKey{held: true, rank: 1, text: value}
	}
	return orderKey{held: true, rank: 2, text: valueShown(value)}
}

func (k orderKey) compare(other orderKey) int {
	if byRank := cmp.Compare(k.rank, other.rank); byRank != 0 {
		return byRank
	}
	if k.rank == 0 {
		return cmp.Compare(k.number, other.number)
	}
	return strings.Compare(k.text, other.text)
}

func fieldValue(row map[string]any, path string) (any, bool) {
	if value, held := row[path]; held {
		return value, true
	}
	var value any = row
	for part := range strings.SplitSeq(path, ".") {
		object, isObject := value.(map[string]any)
		if !isObject {
			return nil, false
		}
		if value, isObject = object[part]; !isObject {
			return nil, false
		}
	}
	return value, true
}

func chainValue(row map[string]any, field string) (any, bool) {
	value, held := fieldValue(row, field)
	if field != FieldPriority || value != nil {
		return value, held
	}
	if resolved := row[FieldResolvedPriority]; resolved != nil {
		return resolved, true
	}
	return value, held
}

func valueText(value any) (string, bool) {
	switch value := value.(type) {
	case string:
		return value, true
	case json.Number:
		return value.String(), true
	case bool:
		return strconv.FormatBool(value), true
	}
	return "", false
}

func valueTime(value any) (time.Time, bool) {
	text, isText := value.(string)
	if !isText {
		return time.Time{}, false
	}
	return parseTime(text)
}

func parseTime(text string) (time.Time, bool) {
	if at, err := time.Parse(time.RFC3339Nano, text); err == nil {
		return at, true
	}
	if at, err := time.Parse(time.DateOnly, text); err == nil {
		return at, true
	}
	return time.Time{}, false
}

func valueShown(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	if len(encoded) > 80 {
		cut := 80
		for cut > 0 && !utf8.RuneStart(encoded[cut]) {
			cut--
		}
		return string(encoded[:cut]) + "…"
	}
	return string(encoded)
}

// Result is one tool result of a run as its saved step holds it, which a block's chain reads: the
// step and the call that made it, the tool it called and the arguments it called it with, and the
// status and body it answered: the whole body the server answered where the step keeps it, even
// where the model was given only its first bytes. NotWhole is why the body is not the call's whole
// answer - the server cut it at 1 MiB, or the step keeps only the first bytes the model was given
// - and Unread why the step holds no answer a chain reads at all, a refusal or a tool's own words;
// each is "" where it does not apply.
type Result struct {
	Step, Call int
	Tool       string
	Arguments  json.RawMessage
	Status     int
	Body       []byte
	NotWhole   string
	Unread     string
}

type resultPage struct {
	ref           StepRef
	result        Result
	rows          []map[string]any
	paged         bool
	offset, total int
	next          string
	more          bool
}

func readPage(ref StepRef, result Result) (resultPage, error) {
	switch {
	case result.Unread != "":
		return resultPage{}, fmt.Errorf("going: step %d holds no answer a chain reads: %s", ref.Step, result.Unread)
	case result.Status/100 != 2:
		return resultPage{}, fmt.Errorf("going: step %d's call answered status %d, which holds no rows", ref.Step, result.Status)
	case result.NotWhole != "":
		return resultPage{}, fmt.Errorf("going: the data was not whole: step %d's result %s. Read the rest - in pages, or with a narrower read - and ask for the block again naming each step", ref.Step, result.NotWhole)
	}
	decoder := json.NewDecoder(bytes.NewReader(result.Body))
	decoder.UseNumber()
	var body any
	if err := decoder.Decode(&body); err != nil {
		return resultPage{}, fmt.Errorf("going: step %d's result is no JSON, so it holds no rows a chain reads", ref.Step)
	}
	page := resultPage{ref: ref, result: result}
	list, err := rowsOf(body, ref)
	if err != nil {
		return resultPage{}, err
	}
	page.rows = make([]map[string]any, 0, len(list))
	for index, element := range list {
		row, isObject := element.(map[string]any)
		if !isObject {
			return resultPage{}, fmt.Errorf("going: row %d of step %d's rows is %s, no object of fields", index+1, ref.Step, valueShown(element))
		}
		page.rows = append(page.rows, row)
	}
	if object, isObject := body.(map[string]any); isObject {
		total, hasTotal := nonnegativeJSONInt(object["total"])
		offset, hasOffset := nonnegativeJSONInt(object["offset"])
		page.paged, page.total, page.offset = hasTotal && hasOffset, total, offset
		page.next, _ = object["next_cursor"].(string)
		page.more, _ = object["has_more"].(bool)
	}
	return page, nil
}

func rowsOf(body any, ref StepRef) ([]any, error) {
	if ref.Rows != "" {
		if _, isList := body.([]any); isList {
			return nil, fmt.Errorf("going: step %d's result is the list itself, so it has no field %q. Leave rows out to read the list", ref.Step, ref.Rows)
		}
		object, _ := body.(map[string]any)
		value, held := fieldValue(object, ref.Rows)
		list, isList := value.([]any)
		if !held || !isList {
			return nil, fmt.Errorf("going: step %d's result holds no list at %q", ref.Step, ref.Rows)
		}
		return list, nil
	}
	if list, isList := body.([]any); isList {
		return list, nil
	}
	object, isObject := body.(map[string]any)
	if !isObject {
		return nil, fmt.Errorf("going: step %d's result is %s, which holds no rows", ref.Step, valueShown(body))
	}
	var lists []string
	for _, name := range slices.Sorted(maps.Keys(object)) {
		if list, isList := object[name].([]any); isList && (len(list) == 0 || isObjectValue(list[0])) {
			lists = append(lists, name)
		}
	}
	if len(lists) != 1 {
		return nil, fmt.Errorf("going: name the rows of step %d (its rows): the field of its result that holds them, one of: %s", ref.Step, strings.Join(lists, ", "))
	}
	return object[lists[0]].([]any), nil
}

func isObjectValue(value any) bool {
	_, isObject := value.(map[string]any)
	return isObject
}

func nonnegativeJSONInt(value any) (int, bool) {
	number, isNumber := value.(json.Number)
	if !isNumber {
		return 0, false
	}
	whole, err := strconv.Atoi(number.String())
	return whole, err == nil && whole >= 0
}

func wholeRows(pages []resultPage) ([]map[string]any, error) {
	for _, page := range pages {
		switch {
		case page.next != "" && !slices.ContainsFunc(pages, func(other resultPage) bool { return readWithCursor(other.result.Arguments, page.next) }):
			return nil, fmt.Errorf("going: the data was not whole: step %d read a page of %s whose rows go on past it, and no step this block names read its next page (cursor %q). Read it, name it among the steps, and ask for the block again",
				page.ref.Step, page.result.Tool, page.next)
		case page.next == "" && page.more:
			return nil, fmt.Errorf("going: the data was not whole: step %d read a page of %s that says more rows follow it. Read the rest, name each step, and ask for the block again", page.ref.Step, page.result.Tool)
		}
	}
	reads := map[string][]int{}
	for index, page := range pages {
		if page.paged {
			key := page.result.Tool + " " + argumentsBesidePaging(page.result.Arguments)
			reads[key] = append(reads[key], index)
		}
	}
	kept := make([][]map[string]any, len(pages))
	for index, page := range pages {
		kept[index] = page.rows
	}
	for _, read := range slices.Sorted(maps.Keys(reads)) {
		indexes := reads[read]
		slices.SortStableFunc(indexes, func(a, b int) int { return cmp.Compare(pages[a].offset, pages[b].offset) })
		covered, total := 0, pages[indexes[0]].total
		for _, index := range indexes {
			page := pages[index]
			if page.offset > covered {
				return nil, fmt.Errorf("going: the data was not whole: of the %d rows %s lists, rows %d to %d were read by no step this block names. Read them, name each step, and ask for the block again",
					page.total, page.result.Tool, covered+1, page.offset)
			}
			kept[index] = page.rows[min(covered-page.offset, len(page.rows)):]
			covered = max(covered, page.offset+len(page.rows))
			total = max(total, page.total)
		}
		if covered < total {
			last := pages[indexes[len(indexes)-1]]
			return nil, fmt.Errorf("going: the data was not whole: step %d read up to row %d of the %d rows %s lists, and no step this block names read its last page. Read the rest, name each step, and ask for the block again",
				last.ref.Step, covered, total, last.result.Tool)
		}
	}
	var rows []map[string]any
	for _, page := range kept {
		rows = append(rows, page...)
	}
	return rows, nil
}

func readWithCursor(arguments json.RawMessage, cursor string) bool {
	var fields map[string]any
	if json.Unmarshal(arguments, &fields) != nil {
		return false
	}
	for _, value := range fields {
		if value == cursor {
			return true
		}
	}
	return false
}

func argumentsBesidePaging(arguments json.RawMessage) string {
	var fields map[string]any
	if json.Unmarshal(arguments, &fields) != nil {
		return string(arguments)
	}
	delete(fields, "offset")
	delete(fields, "limit")
	delete(fields, "all")
	delete(fields, "json")
	encoded, _ := json.Marshal(fields)
	return string(encoded)
}
