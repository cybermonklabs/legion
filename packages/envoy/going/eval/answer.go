package eval

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/going/chips"
)

func MissingLinks(links []string, answer string, blocks []json.RawMessage) []string {
	targets := linkTargets(answer, blocks)
	var missing []string
	for _, link := range links {
		if !slices.ContainsFunc(targets, func(target string) bool { return linksTo(target, link) }) {
			missing = append(missing, link)
		}
	}
	return missing
}

var markdownTarget = regexp.MustCompile(`\]\(([^()\s]+)\)`)

// TableText is the cells of each table among blocks, a row to a line, so that what a table shows
// counts as said.
func TableText(blocks []json.RawMessage) string {
	var lines []string
	for _, raw := range blocks {
		var block struct {
			Kind    string           `json:"kind"`
			Columns []string         `json:"columns"`
			Rows    []map[string]any `json:"rows"`
			Spec    struct {
				Columns []string `json:"columns"`
			} `json:"spec"`
		}
		if json.Unmarshal(raw, &block) != nil || block.Kind != "table" {
			continue
		}
		columns := block.Columns
		if len(columns) == 0 {
			columns = block.Spec.Columns
		}
		for _, row := range block.Rows {
			if len(columns) == 0 {
				columns = slices.Sorted(maps.Keys(row))
			}
			cells := make([]string, 0, len(columns))
			for _, column := range columns {
				if value, held := row[column]; held && value != nil {
					cells = append(cells, fmt.Sprint(value))
				}
			}
			lines = append(lines, strings.Join(cells, " · "))
		}
	}
	return strings.Join(lines, "\n")
}

func linkTargets(answer string, blocks []json.RawMessage) []string {
	var targets []string
	for _, found := range markdownTarget.FindAllStringSubmatch(answer, -1) {
		targets = append(targets, found[1])
	}
	for _, raw := range blocks {
		var block struct {
			Kind    string           `json:"kind"`
			Columns []string         `json:"columns"`
			Rows    []map[string]any `json:"rows"`
			Spec    struct {
				Columns []string `json:"columns"`
			} `json:"spec"`
		}
		if json.Unmarshal(raw, &block) == nil && block.Kind == "table" {
			columns := block.Columns
			if len(columns) == 0 {
				columns = block.Spec.Columns
			}
			if len(columns) > 0 {
				for _, row := range block.Rows {
					if key, held := row[columns[0]].(string); held {
						targets = append(targets, "dispatch://"+key)
					}
				}
			}
		}
		var whole any
		if json.Unmarshal(raw, &whole) == nil {
			targets = append(targets, hrefs(whole)...)
		}
	}
	return targets
}

func hrefs(value any) []string {
	var found []string
	switch value := value.(type) {
	case map[string]any:
		for name, inner := range value {
			if href, held := inner.(string); held && name == "href" {
				found = append(found, href)
				continue
			}
			found = append(found, hrefs(inner)...)
		}
	case []any:
		for _, inner := range value {
			found = append(found, hrefs(inner)...)
		}
	}
	return found
}

func linksTo(target, ref string) bool {
	lower := strings.ToLower(target)
	for _, kind := range []string{"ask", "comment", "message"} {
		if owner, id, found := strings.Cut(ref, "/"+kind+"/"); found {
			stored := ItemID(kind, id)
			return strings.Contains(lower, stored) || strings.Contains(lower, strings.ToLower(owner+"/"+kind+"/"+id))
		}
	}
	if !strings.Contains(ref, "/") {
		return strings.EqualFold(target, "dispatch://"+ref) || strings.EqualFold(target, "/issues/"+ref)
	}
	forms := []string{ref}
	if owner, slug, found := strings.Cut(ref, "/artifact/"); found {
		if strings.Contains(owner, "-") {
			forms = append(forms, "/issues/"+owner+"/artifacts/"+slug)
		} else {
			forms = append(forms, "/projects/"+owner+"/documents/"+slug)
		}
	}
	if key, found := strings.CutSuffix(ref, "/spec"); found {
		forms = append(forms, "/issues/"+key+"/spec")
	}
	for _, form := range forms {
		if i := strings.Index(lower, strings.ToLower(form)); i >= 0 {
			if end := i + len(form); end == len(lower) || !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789-", rune(lower[end])) {
				return true
			}
		}
	}
	return false
}

func MissingChartRows(rows []ChartRow, answer string, blocks []json.RawMessage) []string {
	var drawn []drawnBlock
	for _, block := range blocks {
		var data drawnBlock
		if json.Unmarshal(block, &data) == nil {
			drawn = append(drawn, data)
		}
	}
	lines := strings.Split(strings.ToLower(linkWords.ReplaceAllString(answer, "$1")), "\n")
	var missing []string
	for _, row := range rows {
		if !inBlocks(drawn, row) && !inLines(lines, row) {
			missing = append(missing, fmt.Sprintf("%s=%d", row.Label, row.Count))
		}
	}
	return missing
}

// RepeatedRows is each row of a drawn table or chart whose label and count the answer's words
// also write, near each other, as label=count. A count is the value of a column the block's
// chain counts or sums; a table of the items themselves has none. The table or chart is the
// answer, so its words repeat none of its rows.
func RepeatedRows(answer string, blocks []json.RawMessage) []string {
	lines := strings.Split(strings.ToLower(linkWords.ReplaceAllString(answer, "$1")), "\n")
	var repeated []string
	for _, raw := range blocks {
		var block drawnBlock
		if json.Unmarshal(raw, &block) != nil || block.Kind != "table" && block.Kind != "chart" {
			continue
		}
		_, aggregates := block.countColumns()
		for _, row := range block.Rows {
			for _, label := range row {
				text, isText := label.(string)
				if !isText || len([]rune(text)) < 2 {
					continue
				}
				for _, aggregate := range aggregates {
					number, isNumber := row[aggregate].(float64)
					if !isNumber || number != float64(int(number)) {
						continue
					}
					shown := ChartRow{Label: text, Count: int(number)}
					if inLines(lines, shown) {
						repeated = append(repeated, fmt.Sprintf("%s=%d", text, int(number)))
					}
				}
			}
		}
	}
	return repeated
}

type drawnBlock struct {
	Kind string `json:"kind"`
	Spec struct {
		X       string   `json:"x"`
		Y       string   `json:"y"`
		Columns []string `json:"columns"`
		Chain   []struct {
			Op string `json:"op"`
			As string `json:"as"`
		} `json:"chain"`
	} `json:"spec"`
	Rows []map[string]any `json:"rows"`
}

func (b drawnBlock) countColumns() (counts, aggregates []string) {
	for _, step := range b.Spec.Chain {
		switch step.Op {
		case "count", "sum", "mean", "min", "max":
			column := cmp.Or(step.As, step.Op)
			aggregates = append(aggregates, column)
			if step.Op == "count" {
				counts = append(counts, column)
			}
		}
	}
	switch b.Kind {
	case "chart":
		if b.Spec.Y != "" && (len(aggregates) == 0 || slices.Contains(counts, b.Spec.Y)) {
			return []string{b.Spec.Y}, aggregates
		}
	case "table":
		return slices.DeleteFunc(counts, func(column string) bool { return !slices.Contains(b.Spec.Columns, column) }), aggregates
	}
	return nil, aggregates
}

func (b drawnBlock) labelColumns(aggregates []string) []string {
	if b.Kind == "chart" {
		return []string{b.Spec.X}
	}
	return slices.DeleteFunc(slices.Clone(b.Spec.Columns), func(column string) bool { return slices.Contains(aggregates, column) })
}

func inBlocks(drawn []drawnBlock, row ChartRow) bool {
	for _, block := range drawn {
		counts, aggregates := block.countColumns()
		if len(counts) == 0 {
			continue
		}
		labels := block.labelColumns(aggregates)
		if slices.ContainsFunc(block.Rows, func(values map[string]any) bool { return rowIs(values, labels, counts, row) }) {
			return true
		}
	}
	return false
}

func rowIs(values map[string]any, labels, counts []string, row ChartRow) bool {
	return slices.ContainsFunc(labels, func(column string) bool { return labelCell(column, values[column], row.Label) }) &&
		slices.ContainsFunc(counts, func(column string) bool {
			v, isNumber := values[column].(float64)
			return isNumber && v == float64(row.Count)
		})
}

// ExtraChartRows is each row of a drawn chart or table that counts, which is no row of rows: a
// label the task's rows do not hold, a count other than its label's, or a second row for a label
// the block draws already. A chart that draws a row more than the task's rows is a wrong chart,
// however many of the task's rows it also draws.
func ExtraChartRows(rows []ChartRow, blocks []json.RawMessage) []string {
	var extra []string
	for _, raw := range blocks {
		var block drawnBlock
		if json.Unmarshal(raw, &block) != nil || block.Kind != "table" && block.Kind != "chart" {
			continue
		}
		counts, aggregates := block.countColumns()
		if len(counts) == 0 {
			continue
		}
		labels := block.labelColumns(aggregates)
		drawn := make([]bool, len(rows))
		for _, values := range block.Rows {
			at := slices.IndexFunc(rows, func(row ChartRow) bool { return rowIs(values, labels, counts, row) })
			if at >= 0 && !drawn[at] {
				drawn[at] = true
				continue
			}
			cells := make([]string, 0, len(labels)+len(counts))
			for _, column := range slices.Concat(labels, counts) {
				cells = append(cells, fmt.Sprintf("%s=%v", column, values[column]))
			}
			extra = append(extra, strings.Join(cells, " "))
		}
	}
	return extra
}

func labelCell(column string, value any, label string) bool {
	switch v := value.(type) {
	case string:
		return sameLabel(v, label)
	case float64:
		return column == "priority" && label != "" && strings.EqualFold(priorityLabel(v), label)
	case nil:
		return label == "none"
	}
	return false
}

func priorityLabel(number float64) string {
	if number < 0 || number > 3 || number != float64(int(number)) {
		return ""
	}
	return fmt.Sprintf("P%d", int(number))
}

var isoWeek = regexp.MustCompile(`^(\d{4})-W(\d{2})$`)

func sameLabel(value, label string) bool {
	value = strings.TrimSpace(value)
	if strings.EqualFold(value, label) {
		return true
	}
	week := isoWeek.FindStringSubmatch(label)
	if week == nil {
		return false
	}
	day, err := time.Parse("2006-01-02", value)
	if err != nil {
		if day, err = time.Parse(time.RFC3339, value); err != nil {
			return false
		}
	}
	year, number := day.UTC().ISOWeek()
	return fmt.Sprintf("%d-W%02d", year, number) == label
}

func inLines(lines []string, row ChartRow) bool {
	forms := []string{strings.ToLower(row.Label)}
	words, isStatus := chips.StatusWords[row.Label]
	if isStatus && !strings.EqualFold(words, row.Label) {
		forms = append(forms, strings.ToLower(words))
	}
	count := regexp.MustCompile(`(^|[^\p{L}\p{N}.-])` + strconv.Itoa(row.Count) + `($|[^\p{L}\p{N}.]|\.($|[^\p{N}]))`)
	for _, line := range lines {
		for _, form := range forms {
			for start := 0; start < len(line); {
				i := strings.Index(line[start:], form)
				if i < 0 {
					break
				}
				i += start
				end := i + len(form)
				if labelBounds(line, i, end) && count.MatchString(line[max(0, i-rowNear):i]+" "+line[end:min(len(line), end+rowNear)]) {
					return true
				}
				start = i + 1
			}
		}
	}
	return false
}

const rowNear = 40

var linkWords = regexp.MustCompile(`!?\[([^\[\]\n]*)\]\([^()\s]*\)`)

func labelBounds(line string, from, to int) bool {
	joined := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' }
	if from > 0 {
		if before, _ := utf8.DecodeLastRuneInString(line[:from]); joined(before) {
			return false
		}
	}
	if to < len(line) {
		if after, _ := utf8.DecodeRuneInString(line[to:]); joined(after) {
			return false
		}
	}
	return true
}

func wholeIndex(line, form string) int {
	for start := 0; start < len(line); {
		index := strings.Index(line[start:], form)
		if index < 0 {
			return -1
		}
		if at := start + index; onWordBounds(line, at, at+len(form)) {
			return at
		}
		start += index + 1
	}
	return -1
}
