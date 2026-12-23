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

// The seven kinds of block (R3), a closed list, and BlockNone, the kind a structured reply
// that draws no block names. The card draws none: its call makes no read to fill one, and the
// words that name a kind decide what the check holds the answer to (answerRun.check).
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

// BlockKinds is every kind, in the order a call is told them.
var BlockKinds = []string{BlockChart, BlockProgress, BlockTable, BlockIssueList, BlockAgentStatus, BlockMetric, BlockTimeline}

// blockLexicon is the words that name each kind, matched as whole words in the
// typed words lowercased. "bar" and "line" name a chart only beside chart, graph or plot, since
// alone they are words of every other kind of question ("the command bar", "in line with").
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

// KindsNamed is every kind the typed words name, in BlockKinds' order.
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

// lexiconOf is the words that name a kind of block among kinds (blockLexicon) as one pattern,
// matched in any case.
func lexiconOf(kinds []string) *regexp.Regexp {
	var words []string
	for _, entry := range blockLexicon {
		if slices.Contains(kinds, entry.kind) {
			words = append(words, entry.words.String())
		}
	}
	return regexp.MustCompile(`(?i)` + strings.Join(words, "|"))
}

// blockNoneGuide is what the structured call is told of the block field beside the question: it
// writes none.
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
)

var priorityNow = []string{FieldResolvedPriority, FieldPriorityFrom}

// BlockData is the block drawn from the run's saved reads. Spec includes the
// defaults chosen by the server; Rows contains the selected columns.
type BlockData struct {
	Kind  string           `json:"kind"`
	Title string           `json:"title"`
	Spec  json.RawMessage  `json:"spec"`
	Rows  []map[string]any `json:"rows"`
}

// project is rows cut to fields, at most max of them. A field no row holds is a field the read
// does not have, and the block is not drawn; numeric names fields that must be numbers in every
// row kept, and a row whose value is not one is left out.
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

// fillTable is rows cut to columns, at most tableRowMax of them (project), each row that a
// priority column draws keeping beside it the fields of priorityNow its row holds: the web draws
// a row's priority from all three (TableBlock's issuePriorityOf), so an issue with no priority of
// its own reads as the one it takes from an issue above it, with that issue, and not as none.
func fillTable(rows []map[string]any, columns []string) ([]map[string]any, error) {
	drawn, err := project(rows, columns, tableRowMax, nil)
	if err != nil || !slices.Contains(columns, FieldPriority) {
		return drawn, err
	}
	// With no numeric field, project keeps the first rows in their order, so each drawn row is
	// the row of rows at its place.
	for place, row := range drawn {
		for _, field := range priorityNow {
			if value, held := rows[place][field]; held {
				row[field] = value
			}
		}
	}
	return drawn, nil
}

// fillChart is one series: x along the axis, y a number, at least chartPointMin points. Fewer is
// refused with what to draw instead, so the model's next call draws a block and does not give up
// on it.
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

// fillMetric is one number with its label and at most one comparison, read from a table of one
// row: a table of more is no one number.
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

// RunBlockKinds are the kinds a block of a run is drawn as: a chart, a table, or one number.
var RunBlockKinds = []string{BlockChart, BlockTable, BlockMetric}

// RunBlock is a block of a run (settlement 9 of the plan): its kind and title, the saved tool
// results of the run it reads, each by its step and its call's number within the step, the chain
// the server runs over their rows (transform.go), and the columns of the chain's answer it draws
// - a chart's x, y and mark, a table's columns, a metric's field and label and the field it is
// compared with. The model writes it as the arguments of draw_block, and the server draws it from
// the run's saved results alone (Draw).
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

// StepRef names one saved tool result of a run: its step, its call's number within the step, and
// where its rows are in its answer, empty for the answer itself where it is a list, or its one
// field that holds a list.
type StepRef struct {
	Step int    `json:"step"`
	Call int    `json:"call"`
	Rows string `json:"rows,omitempty"`
}

// standaloneNumber matches a number written on its own in text a block draws, such as "42" or
// "3.5%": a number of the model's, which a title, a label or the name a chain's step gives its
// column (as) may not carry. A digit inside a word, as in P0 or Q3, is part of a name.
var standaloneNumber = regexp.MustCompile(`(^|[^\p{L}\p{N}_])[+-]?\p{Nd}[\p{Nd},.]*%?($|[^\p{L}\p{N}_])`)

// ParseRunBlock holds the spec a run's model wrote to RunBlock's schema. A spec that holds a
// number is refused - a JSON number anywhere but a step and a call naming a saved result and a
// filter's value, which picks rows and is never drawn (numberIn), or a number written on its own
// in the title, a step's as, or a label as the block draws it, which is the name of the field it
// labels where the spec writes none (settle) - so every number the block shows is the server's.
// So is a spec of a kind no block of a run is, one naming a field RunBlock has not, which is told
// every argument draw_block takes (RunBlockArguments), one that names no step or the same step
// twice, one whose chain refuses a step, and one that leaves a column to draw unnamed where its
// chain does not name it (fillColumns).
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
	// The text the block draws: its title, the column each step of its chain names (as), and its
	// labels as settle filled them.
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

// settle checks the columns that a block draws and fills its defaults.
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

// RunBlockArguments is each of draw_block's arguments, which a spec that does not fit RunBlock's
// shape is told, so the model can write the spec again in one call, and which the agent's system
// prompt gives, so the model calls draw_block without looking it up first.
const RunBlockArguments = "draw_block takes kind (chart, table or metric), title, steps - each {step, call, rows} naming a saved tool result of this run - " +
	"and chain - each {op, ...} of filter (field and one of is, is_not, in, has, since, before or present), group (field, per, as), count (as), sum, mean, min and max (field, as) and sort (field, order) - " +
	"then x, y and mark for a chart, columns for a table, or field, label, compare and compare_label for a metric"

// filterOperands is the fields of a filter step that hold its condition: values the rows' field is
// compared with, which pick the rows the chain reads and are never drawn, so a number there, such
// as the priorities in [0, 1], is no number a block shows.
var filterOperands = []string{"is", "is_not", "in", "has", "since", "before", "present"}

// numberIn is the first JSON number of a spec, in its fields' order, with where it is, outside
// the places a spec writes one: a step's step and call, and the condition of a filter of its chain
// (filterOperands). A step or a call under any other name is still a result the model names, not
// a number it writes, so it is left to the strict decode, which names the field it is under (a
// spec whose steps are under data is refused for data); so is a number in a filter's since,
// before or present, which take no number.
func numberIn(spec map[string]any) (string, json.Number, bool) {
	// walk is the first number of value; step says value is a step of the spec's chain, whose
	// condition is passed over where it is a filter.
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

// fillColumns names what a chart or a table leaves unnamed where the chain's answer has one
// choice for it (Chain.columns): a chart's x is the column of the chain's one group, its y the one
// column a count, sum, mean, min or max writes, and a table's columns are the groups' and then
// those, in the chain's order. Where a count, sum, mean, min or max reads the groups' rows as one
// group (Chain.readsRows), it answers one row, and the answer's columns are only those of the last
// such step and of the aggregates after it. Anything else left unnamed is refused, naming the
// columns the chain's answer holds, so the model can write them in its next call. So is a column
// named that a chain which groups or counts does not write
// (unmadeColumn), and a chart whose chain groups by two fields: a chart plots one series, and its
// x would hold each value of the first field once for each value of the second.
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

// unmadeColumn is the refusal of column, which the block draws and its chain's answer does not
// hold: a chain that groups or counts answers only the columns it writes. Where column is the
// field a group reads, or the last part of it, the refusal names the column the group writes its
// values in.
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

// StepNumbers is the number of each step the block reads.
func (b RunBlock) StepNumbers() []int {
	steps := make([]int, 0, len(b.Steps))
	for _, ref := range b.Steps {
		steps = append(steps, ref.Step)
	}
	return steps
}

// Draw draws the block from results, the run's saved tool results, and from nothing else: the
// rows of each step it names, refused unless they are the whole of what their reads list
// (readPage, wholeRows), through its chain, cut to the columns it draws. Every number the block
// holds is one a result held or a step of the chain made. An error is a refusal the model can act
// on: it names what to read, or what to write instead; where the data was not whole it says so.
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

// flattened is rows with each of columns that names a nested field (a.b) set to that field's
// value, so a block draws it as one column; rows themselves are left as they are.
func flattened(rows []map[string]any, columns ...string) []map[string]any {
	nested := slices.DeleteFunc(slices.Clone(columns), func(column string) bool { return !strings.Contains(column, ".") })
	if len(nested) == 0 {
		return rows
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		copied := maps.Clone(row)
		for _, column := range nested {
			if value, held := fieldValue(row, column); held {
				copied[column] = value
			}
		}
		out = append(out, copied)
	}
	return out
}
