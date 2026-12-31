package going

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

const (
	BlockChart       = "chart"
	BlockProgress    = "progress"
	BlockTable       = "table"
	BlockIssueList   = "issue_list"
	BlockAgentStatus = "agent_status"
	BlockMetric      = "metric"
	BlockTimeline    = "timeline"
	BlockNone        = "none"
)

var BlockKinds = []string{BlockChart, BlockProgress, BlockTable, BlockIssueList, BlockAgentStatus, BlockMetric, BlockTimeline}

var blockLexicon = []struct {
	kind  string
	words *regexp.Regexp
}{
	{BlockChart, regexp.MustCompile(`\b(charts?|charted|graphs?|graphed|plots?|plotted|(bar|line) (charts?|graphs?|plots?))\b`)},
	{BlockTable, regexp.MustCompile(`\b(tables?|tabulated?|tabular)\b`)},
	{BlockProgress, regexp.MustCompile(`\b(progress|how far along)\b`)},
	{BlockIssueList, regexp.MustCompile(`\b(issue list|list of (the |all )?(open |closed )?issues|list (the |all )?(open |closed )?issues)\b`)},
	{BlockAgentStatus, regexp.MustCompile(`\b(agent status|agents status|agents' status|status of (the |all )?agents|who is working|who's working|whos working|who are working)\b`)},
	{BlockMetric, regexp.MustCompile(`\b(metrics?|numbers?|count|how many)\b`)},
	{BlockTimeline, regexp.MustCompile(`\b(timelines?)\b`)},
}

func KindsNamed(words string) []string {
	text := strings.ToLower(strings.ReplaceAll(words, "\u2019", "'"))
	var named []string
	for _, entry := range blockLexicon {
		if entry.words.MatchString(text) {
			named = append(named, entry.kind)
		}
	}
	return named
}

func lexiconOf(kinds []string) *regexp.Regexp {
	var words []string
	for _, entry := range blockLexicon {
		if slices.Contains(kinds, entry.kind) {
			words = append(words, entry.words.String())
		}
	}
	return regexp.MustCompile(`(?i)` + strings.Join(words, "|"))
}

const blockNoneGuide = "\n\nWrite block kind none: these words ask for no block.\n"

const (
	MarkBar  = "bar"
	MarkLine = "line"

	chartPointMin = 2
	chartPointMax = 60
	tableRowMax   = 50

	FieldPriority         = "priority"
	FieldResolvedPriority = "resolved_priority"
	FieldPriorityFrom     = "priority_from"
	FieldProject          = "project"
	FieldClaim            = "claim"
)

var priorityNow = []string{FieldResolvedPriority, FieldPriorityFrom}

type BlockData struct {
	Kind  string           `json:"kind"`
	Title string           `json:"title"`
	Spec  json.RawMessage  `json:"spec"`
	Rows  []map[string]any `json:"rows"`
}

func project(rows []map[string]any, fields []string, max int, numeric []string) ([]map[string]any, error) {
	for _, field := range fields {
		if !slices.ContainsFunc(rows, func(row map[string]any) bool { _, held := row[field]; return held }) && len(rows) > 0 {
			return nil, fmt.Errorf("going: the read's rows hold no field %q", field)
		}
	}
	drawn := make([]map[string]any, 0, min(len(rows), max))
	for _, row := range rows {
		if len(drawn) == max {
			break
		}
		if slices.ContainsFunc(numeric, func(field string) bool { _, ok := row[field].(json.Number); return !ok }) {
			continue
		}
		kept := make(map[string]any, len(fields))
		for _, field := range fields {
			kept[field] = row[field]
		}
		drawn = append(drawn, kept)
	}
	return drawn, nil
}

func fillTable(rows []map[string]any, columns []string) ([]map[string]any, error) {
	drawn, err := project(rows, columns, tableRowMax, nil)
	if err != nil || !slices.Contains(columns, FieldPriority) {
		return drawn, err
	}
	for place, row := range drawn {
		for _, field := range priorityNow {
			if value, held := rows[place][field]; held {
				row[field] = value
			}
		}
	}
	return drawn, nil
}

func fillChart(spec RunBlock, rows []map[string]any) ([]map[string]any, error) {
	drawn, err := project(rows, []string{spec.X, spec.Y}, chartPointMax, []string{spec.Y})
	if err != nil {
		return nil, err
	}
	drawn = slices.DeleteFunc(drawn, func(row map[string]any) bool {
		switch row[spec.X].(type) {
		case string, json.Number:
			return false
		}
		return true
	})
	if len(drawn) < chartPointMin {
		points := "points"
		if len(drawn) == 1 {
			points = "point"
		}
		return nil, fmt.Errorf("going: the chart holds %d %s, and a chart plots at least %d points; draw a metric or a table for one", len(drawn), points, chartPointMin)
	}
	return drawn, nil
}

func fillMetric(spec RunBlock, rows []map[string]any) ([]map[string]any, error) {
	if len(rows) != 1 {
		return nil, fmt.Errorf("going: a metric reads a table of one row, and %q holds %d", "the chain's answer", len(rows))
	}
	fields := []string{spec.Field}
	numeric := []string{spec.Field}
	if spec.Compare != "" {
		fields = append(fields, spec.Compare)
		numeric = append(numeric, spec.Compare)
	}
	drawn, err := project(rows, fields, 1, numeric)
	if err != nil {
		return nil, err
	}
	if len(drawn) == 0 {
		return nil, fmt.Errorf("going: the metric's field is no number in its read")
	}
	return drawn, nil
}

var RunBlockKinds = []string{BlockChart, BlockTable, BlockMetric}

type RunBlock struct {
	Kind         string    `json:"kind"`
	Title        string    `json:"title"`
	Steps        []StepRef `json:"steps"`
	Chain        Chain     `json:"chain"`
	X            string    `json:"x,omitempty"`
	Y            string    `json:"y,omitempty"`
	Mark         string    `json:"mark,omitempty"`
	Columns      []string  `json:"columns,omitempty"`
	Field        string    `json:"field,omitempty"`
	Label        string    `json:"label,omitempty"`
	Compare      string    `json:"compare,omitempty"`
	CompareLabel string    `json:"compare_label,omitempty"`
}

// StepRef names a saved tool result that a block reads. Rows names the field of the result that holds its
// rows. Total makes the result one row instead: the fields of With and, under Total, the total the result
// counted, so that a block can show the counts of narrow reads where no read lists every row.
type StepRef struct {
	Step  int               `json:"step"`
	Call  int               `json:"call"`
	Rows  string            `json:"rows,omitempty"`
	Total string            `json:"total,omitempty"`
	With  map[string]string `json:"with,omitempty"`
}

var standaloneNumber = regexp.MustCompile(`(^|[^\p{L}\p{N}_])[+-]?\p{Nd}[\p{Nd},.]*%?($|[^\p{L}\p{N}_])`)

func ParseRunBlock(spec json.RawMessage) (RunBlock, error) {
	decoder := json.NewDecoder(bytes.NewReader(spec))
	decoder.UseNumber()
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil || fields == nil {
		return RunBlock{}, errors.New("going: a block spec is one JSON object")
	}
	if at, number, held := numberIn(fields); held {
		return RunBlock{}, fmt.Errorf("going: a block spec holds no number but a step's step and call and a filter's value, and its %s holds %s: every number a block shows is one the server's chain makes from the run's saved results, so name the steps and the chain that make it", at, number)
	}
	var block RunBlock
	strict := json.NewDecoder(bytes.NewReader(spec))
	strict.DisallowUnknownFields()
	if err := strict.Decode(&block); err != nil {
		return RunBlock{}, fmt.Errorf("going: the block spec does not fit draw_block's arguments: %v. %s", err, RunBlockArguments)
	}
	block.Title = strings.TrimSpace(block.Title)
	if !slices.Contains(RunBlockKinds, block.Kind) {
		return RunBlock{}, fmt.Errorf("going: a block of a run is a %s, not %q", strings.Join(RunBlockKinds, ", a "), block.Kind)
	}
	if len(block.Steps) == 0 {
		return RunBlock{}, errors.New("going: a block spec names the steps whose saved results it reads, and this one names none")
	}
	for index := range block.Steps {
		ref := &block.Steps[index]
		ref.Call = cmp.Or(ref.Call, 1)
		if ref.Step < 1 || ref.Call < 1 {
			return RunBlock{}, fmt.Errorf("going: step %d, call %d is no step of a run: each counts from 1", ref.Step, ref.Call)
		}
		if slices.ContainsFunc(block.Steps[:index], func(other StepRef) bool { return other.Step == ref.Step && other.Call == ref.Call }) {
			return RunBlock{}, fmt.Errorf("going: the block spec names step %d, call %d twice, which would read its rows twice", ref.Step, ref.Call)
		}
		ref.Total = strings.TrimSpace(ref.Total)
		switch {
		case ref.Total != "" && ref.Rows != "":
			return RunBlock{}, fmt.Errorf("going: step %d names rows and a total: a step gives its rows, or one row of its total", ref.Step)
		case ref.Total == "" && len(ref.With) > 0:
			return RunBlock{}, fmt.Errorf("going: step %d names with but no total: with gives the fields of the one row of a step's total", ref.Step)
		case ref.With[ref.Total] != "":
			return RunBlock{}, fmt.Errorf("going: step %d's with names %q, the field of its total", ref.Step, ref.Total)
		}
	}
	if err := block.Chain.check(); err != nil {
		return RunBlock{}, err
	}
	if err := block.fillColumns(); err != nil {
		return RunBlock{}, err
	}
	if err := block.settle(); err != nil {
		return RunBlock{}, err
	}
	type drawnText struct{ name, text string }
	drawn := make([]drawnText, 0, len(block.Chain)+3)
	drawn = append(drawn, drawnText{"title", block.Title})
	for index, step := range block.Chain {
		if step.As != "" {
			drawn = append(drawn, drawnText{fmt.Sprintf("chain[%d].as", index), step.As})
		}
	}
	drawn = append(drawn, drawnText{"label", block.Label}, drawnText{"compare_label", block.CompareLabel})
	for _, text := range drawn {
		if number := standaloneNumber.FindString(text.text); number != "" {
			return RunBlock{}, fmt.Errorf("going: a block spec holds no number, and its %s writes %q: every number a block shows is the server's, so write the %s without it", text.name, strings.TrimSpace(number), text.name)
		}
	}
	return block, nil
}

func (b *RunBlock) settle() error {
	switch b.Kind {
	case BlockChart:
		b.Mark = cmp.Or(strings.TrimSpace(b.Mark), MarkBar)
		if b.Mark != MarkBar && b.Mark != MarkLine {
			return fmt.Errorf("going: a chart is drawn as %s or %s, not %q", MarkBar, MarkLine, b.Mark)
		}
	case BlockTable:
		if slices.Contains(b.Columns, "") {
			return errors.New("going: a table's spec names no columns")
		}
	case BlockMetric:
		if strings.TrimSpace(b.Field) == "" {
			return errors.New("going: a metric block's spec names no field")
		}
		b.Label = cmp.Or(strings.TrimSpace(b.Label), strings.TrimSpace(b.Field))
		if b.Compare != "" {
			b.CompareLabel = cmp.Or(strings.TrimSpace(b.CompareLabel), strings.TrimSpace(b.Compare))
		} else {
			b.CompareLabel = ""
		}
	}
	return nil
}

const RunBlockArguments = "draw_block takes kind (chart, table or metric), title, steps - each {step, call, rows} naming a saved tool result of this run, or {step, call, total, with} for one row of its counted total under total, beside the fields of with - " +
	"and chain - each {op, ...} of filter (field and one of is, is_not, in, has, since, before or present), group (field, per, as), count (as), sum, mean, min and max (field, as) and sort (field, order) - " +
	"then x, y and mark for a chart, columns for a table, or field, label, compare and compare_label for a metric"

var filterOperands = []string{"is", "is_not", "in", "has", "since", "before", "present"}

func numberIn(spec map[string]any) (string, json.Number, bool) {
	var walk func(value any, at string, step bool) (string, json.Number, bool)
	walk = func(value any, at string, step bool) (string, json.Number, bool) {
		switch value := value.(type) {
		case json.Number:
			return at, value, true
		case []any:
			for index, element := range value {
				if where, number, held := walk(element, fmt.Sprintf("%s[%d]", at, index), false); held {
					return where, number, true
				}
			}
		case map[string]any:
			filter := step && value["op"] == TransformFilter
			for _, name := range slices.Sorted(maps.Keys(value)) {
				if _, isNumber := value[name].(json.Number); isNumber && (name == "step" || name == "call") {
					continue
				}
				if filter && slices.Contains(filterOperands, name) {
					continue
				}
				if where, number, held := walk(value[name], at+"."+name, false); held {
					return where, number, true
				}
			}
		}
		return "", "", false
	}
	for _, name := range slices.Sorted(maps.Keys(spec)) {
		if _, isNumber := spec[name].(json.Number); isNumber && (name == "step" || name == "call") {
			continue
		}
		if steps, isList := spec[name].([]any); isList && name == "chain" {
			for index, step := range steps {
				if where, number, held := walk(step, fmt.Sprintf("chain[%d]", index), true); held {
					return where, number, true
				}
			}
			continue
		}
		if where, number, held := walk(spec[name], name, false); held {
			return where, number, true
		}
	}
	return "", "", false
}

func (b *RunBlock) fillColumns() error {
	groups, aggregates, made := b.Chain.columns()
	answer := slices.Concat(groups, aggregates)
	held := "the rows it reads, each with its own fields, since it has no group, count, sum, mean, min or max"
	if made {
		held = "the columns " + strings.Join(answer, ", ")
	}
	switch b.Kind {
	case BlockChart:
		if len(groups) > 1 {
			return fmt.Errorf("going: a chart plots one series, and its chain groups by %s: draw a table for two fields, or chart one of them", strings.Join(groups, " and "))
		}
		if strings.TrimSpace(b.X) == "" && len(groups) == 1 {
			b.X = groups[0]
		}
		if strings.TrimSpace(b.Y) == "" && len(aggregates) == 1 {
			b.Y = aggregates[0]
		}
		for _, axis := range []struct{ name, value, what string }{{"x", b.X, "the column along the axis"}, {"y", b.Y, "the column of numbers it plots"}} {
			if strings.TrimSpace(axis.value) == "" {
				return fmt.Errorf("going: a chart block's spec names no %s, and its chain's answer holds %s: name %s, %s", axis.name, held, axis.name, axis.what)
			}
		}
	case BlockTable:
		if len(b.Columns) == 0 && made {
			b.Columns = answer
		}
		if len(b.Columns) == 0 {
			return fmt.Errorf("going: a table's spec names no columns, and its chain's answer holds %s: name the columns it shows", held)
		}
	}
	if !made {
		return nil
	}
	var named []string
	switch b.Kind {
	case BlockChart:
		named = []string{b.X, b.Y}
	case BlockTable:
		named = b.Columns
	case BlockMetric:
		named = []string{b.Field, b.Compare}
	}
	for _, column := range named {
		if column != "" && !slices.Contains(answer, column) {
			return b.unmadeColumn(column, held)
		}
	}
	return nil
}

func (b *RunBlock) unmadeColumn(column, held string) error {
	refusal := fmt.Sprintf("going: the %s draws %q, and its chain's answer holds no such column: it holds %s", b.Kind, column, held)
	for _, step := range b.Chain {
		written := cmp.Or(step.As, step.Per, step.Field)
		if step.Op == TransformGroup && written != column && (step.Field == column || strings.HasSuffix(step.Field, "."+column)) {
			refusal += fmt.Sprintf(". The group of %s writes its values in the column %s: draw %s", step.Field, written, written)
		}
	}
	return errors.New(refusal)
}

func (b RunBlock) StepNumbers() []int {
	steps := make([]int, 0, len(b.Steps))
	for _, ref := range b.Steps {
		steps = append(steps, ref.Step)
	}
	return steps
}

func (b RunBlock) Draw(results []Result) (BlockData, error) {
	pages := make([]resultPage, 0, len(b.Steps))
	for _, ref := range b.Steps {
		at := slices.IndexFunc(results, func(result Result) bool { return result.Step == ref.Step && result.Call == ref.Call })
		if at < 0 {
			return BlockData{}, fmt.Errorf("going: the run saved no tool result at step %d, call %d: name each result by the step and call it names", ref.Step, ref.Call)
		}
		page, err := readPage(ref, results[at])
		if err != nil {
			return BlockData{}, err
		}
		pages = append(pages, page)
	}
	rows, err := wholeRows(pages)
	if err != nil {
		return BlockData{}, err
	}
	answer, err := b.Chain.Run(rows)
	if err != nil {
		return BlockData{}, err
	}
	var drawn []map[string]any
	switch b.Kind {
	case BlockChart:
		drawn, err = fillChart(b, flattened(answer, b.X, b.Y))
	case BlockTable:
		drawn, err = fillTable(flattened(answer, b.Columns...), b.Columns)
	case BlockMetric:
		drawn, err = fillMetric(b, flattened(answer, b.Field, b.Compare))
	}
	if err != nil {
		return BlockData{}, err
	}
	if len(drawn) == 0 {
		return BlockData{}, fmt.Errorf("going: the %s block's chain answers no row to draw", b.Kind)
	}
	spec, err := json.Marshal(b)
	if err != nil {
		return BlockData{}, err
	}
	return BlockData{Kind: b.Kind, Title: b.Title, Spec: spec, Rows: drawn}, nil
}

func flattened(rows []map[string]any, columns ...string) []map[string]any {
	read := slices.DeleteFunc(slices.Clone(columns), func(column string) bool {
		return !strings.Contains(column, ".") && column != FieldProject && column != FieldClaim
	})
	if len(read) == 0 {
		return rows
	}
	names := holderNames(rows, FieldClaim)
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		copied := maps.Clone(row)
		for _, column := range read {
			if value, held := typedValue(row, column); held {
				copied[column] = named(value, names)
			}
		}
		out = append(out, copied)
	}
	labelGroups(out)
	return out
}
