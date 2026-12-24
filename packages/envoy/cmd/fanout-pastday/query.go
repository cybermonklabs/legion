package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/docs/queries"
)

// pastdayFiles are the query files the query command runs, in its order.
var pastdayFiles = []string{"pastday_fanout.sql", "pastday_absent.sql", "pastday_registrations.sql"}

type queryRun struct {
	duckdb     string
	stream     string
	logs       string
	gauge      string
	prepared   string
	from, to   time.Time
	liveWindow time.Duration
}

// provenLag is how much older a registration record's stamp can be than its line: the
// registration's budget (3.5 s), then the record's write (1 s) and the bucket's read (250 ms)
// (cmd/listener/api.go), so a line proves its session live for the live window less this.
const provenLag = 4750 * time.Millisecond

func runQuery(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("fanout-pastday query", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var run queryRun
	var from, to string
	flags.StringVar(&run.stream, "stream", "", "the stream copy's directory (required)")
	flags.StringVar(&run.logs, "logs", "", "the log read's directory (required)")
	flags.StringVar(&run.gauge, "gauge", "", "the gauge read's directory (required)")
	flags.StringVar(&run.prepared, "prepared", "", "the directory prepare wrote (required)")
	flags.StringVar(&run.duckdb, "duckdb", "duckdb", "the DuckDB command-line program")
	flags.StringVar(&from, "from", "2026-12-23T00:00:00Z", "the start of the day, RFC 3339")
	flags.StringVar(&to, "to", "2026-12-24T00:00:00Z", "the end of the day, RFC 3339, not included")
	flags.DurationVar(&run.liveWindow, "live-window", 0, "the listener's session live window, in place of the one its start lines name")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	var err error
	if run.from, err = time.Parse(time.RFC3339, from); err != nil {
		fmt.Fprintf(stderr, "fanout-pastday query: -from: %v\n", err)
		return 2
	}
	if run.to, err = time.Parse(time.RFC3339, to); err != nil {
		fmt.Fprintf(stderr, "fanout-pastday query: -to: %v\n", err)
		return 2
	}
	if run.stream == "" || run.logs == "" || run.gauge == "" || run.prepared == "" || !run.from.Before(run.to) {
		fmt.Fprintln(stderr, "fanout-pastday query: -stream, -logs, -gauge and -prepared are required, and -from must be before -to")
		flags.Usage()
		return 2
	}
	empty, err := os.MkdirTemp("", "fanout-pastday-empty-")
	if err != nil {
		fmt.Fprintf(stderr, "fanout-pastday query: %v\n", err)
		return 1
	}
	defer os.RemoveAll(empty)
	variables, err := run.variables(empty, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "fanout-pastday query: %v\n", err)
		return 1
	}
	for _, name := range pastdayFiles {
		text, err := queries.Files.ReadFile(name)
		if err != nil {
			fmt.Fprintf(stderr, "fanout-pastday query: %v\n", err)
			return 1
		}
		rows, err := runSQL(ctx, run.duckdb, string(text), variables)
		if err != nil {
			fmt.Fprintf(stderr, "fanout-pastday query: %s: %v\n", name, err)
			return 1
		}
		printQuery(stdout, name, string(text), variables, rows)
	}
	return 0
}

// variables are the DuckDB variables the query files read, each input's files by name.
func (run queryRun) variables(empty string, stderr io.Writer) (map[string]string, error) {
	inputs := []struct{ name, pattern string }{
		{"stream", filepath.Join(run.stream, "stream-*.jsonl")},
		{"entries", filepath.Join(run.gauge, "entries-*.jsonl")},
		{"gauge", filepath.Join(run.gauge, "gauge-*.jsonl")},
		{"lines", filepath.Join(run.prepared, "lines.jsonl")},
		{"lifetime", filepath.Join(run.logs, "lifetime-*.jsonl")},
		{"relay_gone", filepath.Join(run.logs, "relay-gone-*.jsonl")},
		{"role_claims", filepath.Join(run.logs, "role-*.jsonl")},
		{"pods", filepath.Join(run.prepared, "pods.jsonl")},
		{"epochs", filepath.Join(run.prepared, "epochs.jsonl")},
		{"subjects", filepath.Join(run.prepared, "subjects.jsonl")},
		{"matches", filepath.Join(run.prepared, "matches.jsonl")},
		{"versions", filepath.Join(run.prepared, "versions.jsonl")},
		{"heavy", filepath.Join(run.prepared, "heavy.jsonl")},
	}
	live := run.liveWindow
	if live == 0 {
		var err error
		if live, err = liveWindowOf(filepath.Join(run.logs, "lifetime-*.jsonl"), run.to); err != nil {
			return nil, err
		}
	}
	if live <= provenLag {
		return nil, fmt.Errorf("the live window %s is no longer than the %s a line can lag its record", live, provenLag)
	}
	variables := map[string]string{
		"window_start":  "TIMESTAMPTZ " + sqlString(run.from.UTC().Format(time.RFC3339Nano)),
		"window_end":    "TIMESTAMPTZ " + sqlString(run.to.UTC().Format(time.RFC3339Nano)),
		"live_window":   strconv.FormatFloat(live.Seconds(), 'f', -1, 64),
		"proven_window": strconv.FormatFloat((live - provenLag).Seconds(), 'f', -1, 64),
	}
	for _, input := range inputs {
		files, err := filepath.Glob(input.pattern)
		if err != nil {
			return nil, err
		}
		if len(files) == 0 {
			fmt.Fprintf(stderr, "fanout-pastday query: no file matches %s; %s is read as empty\n", input.pattern, input.name)
			path := filepath.Join(empty, input.name+".jsonl")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				return nil, err
			}
			files = []string{path}
		}
		for _, file := range files {
			// DuckDB reads each path as a glob pattern.
			if strings.ContainsAny(file, "*?[") {
				return nil, fmt.Errorf("%s holds a glob character, which DuckDB would read as a pattern", file)
			}
		}
		quoted := make([]string, len(files))
		for i, file := range files {
			quoted[i] = sqlString(file)
		}
		variables[input.name] = "[" + strings.Join(quoted, ", ") + "]"
	}
	return variables, nil
}

// liveWindowOf is the one live window the start lines in the files pattern names, of the lines
// written before end.
func liveWindowOf(pattern string, end time.Time) (time.Duration, error) {
	var named []string
	err := eachRow(pattern, func(data []byte) error {
		var line struct {
			Timestamp  time.Time `json:"timestamp"`
			LiveWindow string    `json:"live_window"`
		}
		if err := json.Unmarshal(data, &line); err != nil {
			return err
		}
		if line.LiveWindow != "" && line.Timestamp.Before(end) && !slices.Contains(named, line.LiveWindow) {
			named = append(named, line.LiveWindow)
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("%s: %w", pattern, err)
	}
	switch len(named) {
	case 0:
		return 0, fmt.Errorf("no start line in %s names a live window; read lifetime again, or set -live-window", pattern)
	case 1:
		return time.ParseDuration(named[0])
	}
	return 0, fmt.Errorf("the start lines in %s name the live windows %q; set -live-window", pattern, named)
}

func sqlString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// runSQL runs sql with the pinned settings every query file of docs/queries runs under, after
// setting variables, and returns the rows it prints, each a JSON object.
func runSQL(ctx context.Context, duckdb, sql string, variables map[string]string) ([]map[string]any, error) {
	dir, err := os.MkdirTemp("", "fanout-pastday-sql-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	query := filepath.Join(dir, "query.sql")
	if err := os.WriteFile(query, []byte(sql), 0o600); err != nil {
		return nil, err
	}
	var set strings.Builder
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range variables {
			if !yield(name) {
				return
			}
		}
	}) {
		fmt.Fprintf(&set, "SET VARIABLE %s = %s; ", name, variables[name])
	}
	cmd := exec.CommandContext(ctx, duckdb, "-no-init", "-no-agent", "-bail", "-jsonlines", "-cmd", set.String(), "-f", query)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("duckdb: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var rows []map[string]any
	for line := range strings.Lines(stdout.String()) {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, fmt.Errorf("duckdb printed %q: %w", line, err)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// cannotSee is the paragraph of a query file's header that says what it cannot see.
func cannotSee(sql string) string {
	var lines []string
	inside := false
	for line := range strings.Lines(sql) {
		line = strings.TrimRight(line, "\n")
		switch {
		case strings.TrimSpace(line) == "-- Cannot see:":
			inside = true
		case inside && strings.HasPrefix(line, "--"):
			lines = append(lines, strings.TrimSpace(strings.TrimPrefix(line, "--")))
		case inside:
			return strings.Join(lines, "\n")
		}
	}
	return strings.Join(lines, "\n")
}

func printQuery(w io.Writer, name, sql string, variables map[string]string, rows []map[string]any) {
	fmt.Fprintf(w, "==== %s\n---- SQL\n%s\n---- variables\n", name, strings.TrimRight(sql, "\n"))
	for _, variable := range slices.Sorted(func(yield func(string) bool) {
		for v := range variables {
			if !yield(v) {
				return
			}
		}
	}) {
		fmt.Fprintf(w, "%s = %s\n", variable, variables[variable])
	}
	fmt.Fprintf(w, "---- rows: %d\n", len(rows))
	for _, row := range rows {
		line, _ := json.Marshal(row)
		fmt.Fprintf(w, "%s\n", line)
	}
	fmt.Fprintf(w, "---- cannot see\n%s\n\n", cannotSee(sql))
}
