//go:build memory && testhooks

package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// speedExplainEnv, set to 1, has Postgres explain each statement of the server's sessions whose
// execution takes speedExplainLeast or more (auto_explain, with the rows, buffers and time of
// each node of its plan, and the parameters it ran with), log each parse, bind and execute step
// that takes as long (so a statement's planning, which auto_explain does not time, shows beside
// its execution), and log each lock wait past 1 ms; and c29 logs what Postgres logged in each
// window. Each statement's plan is timed, so the windows of such a run measure a slower server
// than production's.
const speedExplainEnv = "RUN_BOUNDS_TEST_EXPLAIN"

// speedExplainLeast is the shortest statement step that such a run logs.
const speedExplainLeast = "1ms"

// explainSettings are what the test's database sets for each session that the server opens
// once it explains: auto_explain loaded and set as speedExplainEnv says, statement steps and
// lock waits logged.
var explainSettings = []string{
	"session_preload_libraries = 'auto_explain'",
	"auto_explain.log_min_duration = '" + speedExplainLeast + "'",
	"auto_explain.log_analyze = on",
	"auto_explain.log_buffers = on",
	"auto_explain.log_timing = on",
	"auto_explain.log_nested_statements = on",
	"auto_explain.log_format = json",
	"auto_explain.log_parameter_max_length = -1",
	"log_min_duration_statement = '" + speedExplainLeast + "'",
	"log_parameter_max_length = -1",
	"log_lock_waits = on",
	"deadlock_timeout = '1ms'",
}

// explainLog is Postgres's log, where auto_explain writes, and the key of the fixed read's issue,
// which marks each statement the fixed read ran.
type explainLog struct {
	path, fixedKey string
}

// explainSlowStatements sets explainSettings on the test's database, before the server opens a
// session, and finds Postgres's log: the file that the test's Postgres service writes in this
// test's outputs.
func (s *runServer) explainSlowStatements(t *testing.T) (explainLog, error) {
	t.Helper()
	ctx := t.Context()
	pool := s.memory.database.Pool
	if _, err := pool.Exec(ctx, `load 'auto_explain'`); err != nil {
		return explainLog{}, fmt.Errorf("load auto_explain: %w", err)
	}
	var name string
	if err := pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		return explainLog{}, err
	}
	for _, setting := range explainSettings {
		if _, err := pool.Exec(ctx, "alter database "+pgx.Identifier{name}.Sanitize()+" set "+setting); err != nil {
			return explainLog{}, fmt.Errorf("set %s: %w", setting, err)
		}
	}
	path := filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), fmt.Sprintf("postgres-%d.log", pool.Config().ConnConfig.Port))
	if _, err := os.Stat(path); err != nil {
		return explainLog{}, fmt.Errorf("Postgres's log: %w", err)
	}
	return explainLog{path: path, fixedKey: s.memory.issue}, nil
}

func (l explainLog) size() int64 {
	info, err := os.Stat(l.path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// explained is one statement auto_explain explained: how long it took, its text, the parameters
// it ran with, and its plan.
type explained struct {
	took       time.Duration
	step       string
	text       string
	parameters string
	plan       explainNode
	generic    bool
}

// explainNode is one node of an explained plan, with what it did.
type explainNode struct {
	Type     string        `json:"Node Type"`
	Relation string        `json:"Relation Name"`
	Index    string        `json:"Index Name"`
	CTE      string        `json:"CTE Name"`
	Rows     float64       `json:"Actual Rows"`
	Loops    float64       `json:"Actual Loops"`
	Total    float64       `json:"Actual Total Time"`
	Hit      int64         `json:"Shared Hit Blocks"`
	Read     int64         `json:"Shared Read Blocks"`
	Removed  float64       `json:"Rows Removed by Filter"`
	Heap     float64       `json:"Heap Fetches"`
	Plans    []explainNode `json:"Plans"`
}

// logEntryStart is the start of each entry of Postgres's log: its time and its process.
var logEntryStart = regexp.MustCompile(`^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(\.\d+)? \S+ \[\d+\] `)

var explainedDuration = regexp.MustCompile(`duration: ([0-9.]+) ms\s+plan:`)

// logEntryPart is the start of a line of Postgres's log that goes on the entry before it.
var logEntryPart = regexp.MustCompile(`^DETAIL:`)

// loggedStep is a step of a statement that log_min_duration_statement logged: its time, the step
// and the statement.
var loggedStep = regexp.MustCompile(`(?s)duration: ([0-9.]+) ms\s+(parse|bind|execute) [^:]*: (.*?)(?:\nDETAIL:|$)`)

var loggedParameters = regexp.MustCompile(`(?m)Parameters: (.*)$`)

var planParameter = regexp.MustCompile(`\$\d+`)

// between reads the log from offset from to offset to: each statement auto_explain explained,
// and each entry that names a lock wait.
func (l explainLog) between(from, to int64) ([]explained, []string, error) {
	file, err := os.Open(l.path)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.NewSectionReader(file, from, max(0, to-from)))
	if err != nil {
		return nil, nil, err
	}
	var entries []string
	for line := range strings.Lines(string(raw)) {
		start := logEntryStart.FindStringIndex(line)
		if len(entries) == 0 || start != nil && !logEntryPart.MatchString(line[start[1]:]) {
			entries = append(entries, line)
			continue
		}
		if start != nil {
			line = line[start[1]:]
		}
		entries[len(entries)-1] += strings.TrimPrefix(line, "\t")
	}
	var statements []explained
	var waits []string
	for _, entry := range entries {
		if step := loggedStep.FindStringSubmatch(entry); step != nil {
			ms, err := strconv.ParseFloat(step[1], 64)
			if err != nil {
				continue
			}
			one := explained{took: time.Duration(ms * float64(time.Millisecond)), step: step[2], text: strings.Join(strings.Fields(step[3]), " ")}
			if parameters := loggedParameters.FindStringSubmatch(entry); parameters != nil {
				one.parameters = parameters[1]
			}
			statements = append(statements, one)
			continue
		}
		if strings.Contains(entry, "still waiting for") || (strings.Contains(entry, "acquired ") && strings.Contains(entry, " after ")) {
			waits = append(waits, strings.Join(strings.Fields(entry), " "))
			continue
		}
		match := explainedDuration.FindStringSubmatchIndex(entry)
		if match == nil {
			continue
		}
		ms, err := strconv.ParseFloat(entry[match[2]:match[3]], 64)
		if err != nil {
			continue
		}
		var body struct {
			Text       string          `json:"Query Text"`
			Parameters string          `json:"Query Parameters"`
			Plan       json.RawMessage `json:"Plan"`
		}
		if json.NewDecoder(strings.NewReader(entry[match[1]:])).Decode(&body) != nil {
			continue
		}
		one := explained{took: time.Duration(ms * float64(time.Millisecond)), text: strings.Join(strings.Fields(body.Text), " "),
			parameters: body.Parameters, generic: planParameter.Match(body.Plan)}
		if json.Unmarshal(body.Plan, &one.plan) != nil {
			continue
		}
		statements = append(statements, one)
	}
	return statements, waits, nil
}

// fixed tells whether the fixed read ran the statement: it ran with the fixed read's issue key.
func (l explainLog) fixed(one explained) bool {
	return strings.Contains(one.parameters, "'"+l.fixedKey+"'")
}

// explainWords words what Postgres logged over one window: for each kind (a plan auto_explain
// explained, or a parse, bind or execute step) of the fixed read's statements and of the eight
// other statements that took longest together, how many it logged, how long they took, the
// buffers their plans touched, and how many ran a generic plan; then the plan of the fixed read's
// slowest explained statement, a line for each node; then each lock wait.
func (l explainLog) explainWords(from, to int64) []string {
	statements, waits, err := l.between(from, to)
	if err != nil {
		return []string{"UNKNOWN: " + err.Error()}
	}
	type group struct {
		fixed   bool
		kind    string
		text    string
		took    []time.Duration
		buffers []int64
		generic int
	}
	groups := map[string]*group{}
	var slowest *explained
	for i := range statements {
		one := statements[i]
		fixed := l.fixed(one)
		kind := cmp.Or(one.step, "plan")
		key := fmt.Sprintf("%t %s %.90s", fixed, kind, one.text)
		g := groups[key]
		if g == nil {
			g = &group{fixed: fixed, kind: kind, text: fmt.Sprintf("%.90s", one.text)}
			groups[key] = g
		}
		g.took = append(g.took, one.took)
		g.buffers = append(g.buffers, one.plan.Hit+one.plan.Read)
		if one.generic {
			g.generic++
		}
		if fixed && one.step == "" && (slowest == nil || one.took > slowest.took) {
			slowest = &statements[i]
		}
	}
	total := func(g *group) time.Duration {
		var sum time.Duration
		for _, took := range g.took {
			sum += took
		}
		return sum
	}
	keys := slices.SortedFunc(maps.Keys(groups), func(a, b string) int {
		return cmp.Or(cmp.Compare(total(groups[b]), total(groups[a])), cmp.Compare(a, b))
	})
	lines := []string{fmt.Sprintf("%d plans and steps of %s or more logged, %d of the fixed read's, %d lock waits logged",
		len(statements), speedExplainLeast, countFixed(l, statements), len(waits))}
	others := 0
	for _, key := range keys {
		g := groups[key]
		if !g.fixed {
			if others == 8 {
				continue
			}
			others++
		}
		who := "the runs'"
		if g.fixed {
			who = "the fixed read's"
		}
		lines = append(lines, fmt.Sprintf("%s %s %d times, took p50 %v max %v, buffers p50 %d max %d, %d with a generic plan: %s",
			who, g.kind, len(g.took), middle(g.took).Round(10*time.Microsecond), slices.Max(g.took).Round(10*time.Microsecond),
			middle(g.buffers), slices.Max(g.buffers), g.generic, g.text))
	}
	if slowest != nil {
		lines = append(lines, fmt.Sprintf("the fixed read's slowest statement took %v, generic %t, with %.200s: %.200s",
			slowest.took.Round(10*time.Microsecond), slowest.generic, slowest.parameters, slowest.text))
		lines = append(lines, planLines(slowest.plan, 0)...)
	}
	for _, wait := range waits[:min(len(waits), 5)] {
		lines = append(lines, fmt.Sprintf("lock wait: %.400s", wait))
	}
	return lines
}

func countFixed(l explainLog, statements []explained) int {
	n := 0
	for _, one := range statements {
		if l.fixed(one) {
			n++
		}
	}
	return n
}

func middle[T cmp.Ordered](values []T) T {
	sorted := slices.Sorted(slices.Values(values))
	return sorted[len(sorted)/2]
}

// planLines words each node of a plan on a line of its own: what it read, the rows it gave, its
// loops, its time and its buffers.
func planLines(node explainNode, depth int) []string {
	on := strings.TrimSpace(strings.Join([]string{node.Relation, node.Index, node.CTE}, " "))
	lines := []string{fmt.Sprintf("%s%s %s: rows %.0f, loops %.0f, %.3f ms, buffers hit %d read %d, removed by filter %.0f, heap fetches %.0f",
		strings.Repeat("  ", depth), node.Type, on, node.Rows, node.Loops, node.Total, node.Hit, node.Read, node.Removed, node.Heap)}
	for _, child := range node.Plans {
		lines = append(lines, planLines(child, depth+1)...)
	}
	return lines
}
