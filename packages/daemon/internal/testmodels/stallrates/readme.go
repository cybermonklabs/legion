package stallrates

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const readmeHeader = "| Quantity | Fixed population / method | Result |"

var readmeNumber = regexp.MustCompile(`[+-]?\b[0-9][0-9,]*(?:\.[0-9]+)?\b`)

// readmeRow is a row of the README's rates table and the summary's value of each number its Result
// cell prints, in the cell's order.
type readmeRow struct {
	quantity string
	paths    []string
}

var readmeResults = []readmeRow{
	{"Merged PRs", []string{"merged_prs", "legion_merged_prs"}},
	{"Pushes to `main`", []string{"main_pushes", "main_pushes_per_hour.n", "main_pushes_per_hour.median", "main_pushes_per_hour.p90", "main_pushes_per_hour.max"}},
	{"Time between `main` pushes", []string{"main_push_gaps_minutes.median", "main_push_gaps_minutes.p90", "main_push_gaps_minutes.max"}},
	{"Merged `legion/*` PR lifetime", []string{"legion_lifetime_hours.median", "legion_lifetime_hours.p90", "legion_lifetime_hours.max"}},
	{"Head pushes per merged `legion/*` PR", []string{"head_pushes.median", "head_pushes.p90", "head_pushes.max", "head_pushes.sum"}},
	{"Head pushes while open", []string{"head_pushes_while_open.median", "head_pushes_while_open.p90", "head_pushes_while_open.max", "head_pushes_while_open.sum"}},
	{"PRs open on `main` concurrently", []string{"main_concurrency.hourly.n", "main_concurrency.hourly.median", "main_concurrency.hourly.p90", "main_concurrency.hourly.max", "main_concurrency.peak"}},
	{"Phases with a PR open", []string{"phases.total", "phases.instances.implementation", "phases.instances.testing", "phases.instances.review", "phases.instances.acceptance review", "phases.instances.retro", "phases.instances.merge", "phases.per_pr_instances.INFRA-1588", "phases.per_pr_instances.INFRA-4115", "phases.per_pr_instances.INFRA-6322", "phases.per_pr_instances.INFRA-6180"}},
}

// CheckReadme checks every number of each Result cell of the README's rates table against summary,
// a fresh measurement rather than expected.json or a second copy of the printed numbers, and
// answers how many cells it checked. A changed number fails as a README rate cell; an absent or
// incomplete table is UNKNOWN.
func CheckReadme(text string, summary Summary) (int, error) {
	tree, err := summary.tree()
	if err != nil {
		return 0, err
	}
	// total is derived from the measured phase instances; it is not a saved expected value.
	total := 0
	for _, count := range summary.Phases.Instances {
		total += count
	}
	for i := range tree {
		if tree[i].key == "phases" {
			tree[i].value = append(slices.Clone(tree[i].value.(object)), field{key: "total", value: float64(total)})
		}
	}
	seen := map[string]bool{}
	table := false
	for _, line := range splitLines(text) {
		if strings.TrimSpace(line) == readmeHeader {
			table = true
			continue
		}
		if !table {
			continue
		}
		if !strings.HasPrefix(line, "|") {
			break
		}
		parts := strings.Split(line, "|")
		cells := parts[1 : len(parts)-1]
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if len(cells) > 0 && strings.Trim(cells[0], "-: ") == "" {
			continue
		}
		at := -1
		if len(cells) == 3 {
			at = slices.IndexFunc(readmeResults, func(r readmeRow) bool { return r.quantity == cells[0] })
		}
		if at < 0 {
			return 0, fmt.Errorf("README rate cell has an unrecognized row: %s", line)
		}
		quantity := cells[0]
		if seen[quantity] {
			return 0, fmt.Errorf("README rate cell is duplicated: %s", quantity)
		}
		seen[quantity] = true
		var printed, measured []float64
		for _, token := range readmeNumber.FindAllString(cells[2], -1) {
			value, err := strconv.ParseFloat(strings.ReplaceAll(token, ",", ""), 64)
			if err != nil {
				return 0, err
			}
			printed = append(printed, value)
		}
		for _, path := range readmeResults[at].paths {
			value, err := valueAt(tree, path)
			if err != nil {
				return 0, err
			}
			measured = append(measured, value)
		}
		if !slices.Equal(printed, measured) {
			return 0, fmt.Errorf("README rate cell '%s': printed %s; measured %s", quantity, floats(printed), floats(measured))
		}
	}
	if len(seen) != len(readmeResults) {
		var missing []string
		for _, r := range readmeResults {
			if !seen[r.quantity] {
				missing = append(missing, "'"+r.quantity+"'")
			}
		}
		slices.Sort(missing)
		return 0, fmt.Errorf("UNKNOWN: README rates table is absent or incomplete; missing [%s]", strings.Join(missing, ", "))
	}
	return len(seen), nil
}

func valueAt(tree object, path string) (float64, error) {
	var at any = tree
	for _, key := range strings.Split(path, ".") {
		members, ok := at.(object)
		if !ok {
			return 0, fmt.Errorf("summary has no %s", path)
		}
		if at, ok = members.get(key); !ok {
			return 0, fmt.Errorf("summary has no %s", path)
		}
	}
	value, ok := at.(float64)
	if !ok {
		return 0, errors.New("summary's " + path + " is no number")
	}
	return value, nil
}

func floats(values []float64) string {
	texts := make([]string, len(values))
	for i, value := range values {
		texts[i] = number{value: value}.String()
	}
	return "[" + strings.Join(texts, ", ") + "]"
}
