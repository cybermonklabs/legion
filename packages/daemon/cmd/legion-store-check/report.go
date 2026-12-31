package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const lockNotAvailable = "55P03"

func serverFault(err error) bool {
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return refused.Code == lockNotAvailable || refused.Code == objectInUse ||
			slices.Contains([]string{"08", "40", "53", "57", "58", "XX"}, refused.Code[:min(2, len(refused.Code))])
	}
	var connection *pgconn.ConnectError
	var network net.Error
	return errors.As(err, &connection) || errors.As(err, &network) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, context.Canceled) || errors.Is(err, net.ErrClosed) || errors.Is(err, errNotBegun) ||
		strings.Contains(err.Error(), "conn closed")
}

type group struct {
	Stage      word          `json:"stage"`
	Table      word          `json:"table"`
	Difference difference    `json:"difference"`
	Columns    []word        `json:"columns,omitempty"`
	Values     map[word]word `json:"values,omitempty"`
	Now        map[word]word `json:"now,omitempty"`
	Count      int64         `json:"rows"`
	Issues     []word        `json:"issues,omitempty"`
	Unreviewed []word        `json:"unreviewed,omitempty"`
	Reviews    []groupReview `json:"reviews,omitempty"`

	seen  issues
	order []word
}

type groupReview struct {
	ID       word    `json:"id"`
	Cause    word    `json:"migration"`
	Verdict  verdict `json:"verdict"`
	Reason   word    `json:"reason"`
	Basis    basis   `json:"basis,omitempty"`
	Cites    word    `json:"cites,omitempty"`
	Evidence word    `json:"evidence,omitempty"`
	Differs  []word  `json:"differs,omitempty"`
}

func (g *group) text() word {
	text := g.Table + " " + word(strings.ReplaceAll(string(g.Difference), "_", " "))
	if len(g.Columns) > 0 {
		text += " [" + joined(g.Columns, " ") + "]"
	}
	for _, name := range g.order {
		now, moved := g.Now[name]
		if g.Values[name] == noWord && !moved {
			continue
		}
		text += " " + name + "=" + g.Values[name]
		if moved {
			text += "->" + now
		}
	}
	return text
}

type finding struct {
	Step   word   `json:"step"`
	Text   word   `json:"text"`
	Issues []word `json:"issues,omitempty"`
}

type stepResult struct {
	Name    word    `json:"name"`
	OK      bool    `json:"ok"`
	Summary word    `json:"summary"`
	Seconds float64 `json:"seconds"`
}

type report struct {
	out io.Writer

	Verdict  word         `json:"verdict"`
	Line     word         `json:"line"`
	Project  word         `json:"project,omitempty"`
	Dump     word         `json:"dump_sha256,omitempty"`
	Steps    []stepResult `json:"steps"`
	Findings []finding    `json:"findings"`
	Groups   []*group     `json:"groups"`
	Classes  []classCount `json:"classes"`
	Notes    []word       `json:"notes"`

	step       word
	broken     bool
	unmeasured int
	names      names
}

func (r *report) print(line word) { _, _ = io.WriteString(r.out, string(line)+"\n") }

func (r *report) note(format string, args ...any) {
	line := say(format, args...)
	r.Notes = append(r.Notes, line)
	r.print("  " + line)
}

func (r *report) find(keys []word, format string, args ...any) {
	text := say(format, args...)
	if len(keys) > 0 {
		text += ": " + shown(keys)
	}
	r.findNamed(keys, text)
}

func (r *report) findNamed(keys []word, text word) {
	r.Findings = append(r.Findings, finding{Step: r.step, Text: text, Issues: keys})
	r.print("  finding: " + text)
}

func (r *report) findDefinitions(lines []word) {
	slices.Sort(lines)
	for i, line := range lines {
		r.Findings = append(r.Findings, finding{Step: r.step, Text: line})
		if i < shownNames {
			r.print(line)
		}
	}
	if more := len(lines) - shownNames; more > 0 {
		r.print(say("definition more: %d", more))
	}
}

func (r *report) findUnmeasured(keys []word, format string, args ...any) {
	r.unmeasured++
	r.find(keys, format, args...)
}

func (r *report) run(name word, step func() (word, error)) error {
	r.step = name
	before, started := len(r.Findings), time.Now()
	summary, err := step()
	var stop unknownError
	ended := errors.As(err, &stop)
	switch {
	case ended:
		summary = "the check ends here"
	case err != nil:
		r.broken = true
		r.findUnmeasured(nil, "the step could not finish: %s", r.names.cause(err))
	}
	result := stepResult{Name: name, OK: !ended && len(r.Findings) == before, Summary: summary, Seconds: time.Since(started).Seconds()}
	r.Steps = append(r.Steps, result)
	state := word("ok")
	if !result.OK {
		state = say("FAIL %d finding(s);", len(r.Findings)-before)
	}
	r.print(say("step %s: %s %s (%.1f s)", name, state, summary, result.Seconds))
	if ended {
		return err
	}
	return nil
}

func (r *report) end(artifacts string, err error) int {
	code := exitOK
	switch {
	case err != nil:
		var stop unknownError
		text := r.names.cause(err)
		if errors.As(err, &stop) {
			text = stop.text
		}
		code, r.Verdict, r.Line = exitUnknown, "UNKNOWN", text
	case r.broken || len(r.Findings) == r.unmeasured && r.unmeasured > 0:
		code, r.Verdict, r.Line = exitUnknown, "UNKNOWN", "a part of the store was not judged"
		if r.broken {
			r.Line = "a step could not finish"
		}
		if found := len(r.Findings) - r.unmeasured; found > 0 {
			r.Line += say("; %d finding(s) stand in the report, which is incomplete", found)
		}
	case len(r.Findings) > 0:
		code, r.Verdict, r.Line = exitRefused, "REFUSED", say("%d finding(s)", len(r.Findings))
	default:
		r.Verdict, r.Line = "OK", cmp.Or(r.Project, "the store")+" loses no stored work"
	}
	for _, line := range r.names.explained() {
		r.note("%s", line)
	}
	if artifacts != "" {
		if written := r.write(artifacts); written != nil {
			r.print("  the reports could not be written into CHECK_ARTIFACTS")
			if code == exitOK {
				code, r.Verdict, r.Line = exitUnknown, "UNKNOWN", "the reports could not be written"
			}
		}
	}
	r.print("legion-store-check: " + r.Verdict + ": " + r.Line)
	return code
}

func (r *report) write(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "report.json"), append(encoded, '\n'), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "report.md"), []byte(r.markdown()), 0o644)
}

func (r *report) markdown() string {
	var b strings.Builder
	line := func(format string, args ...any) { b.WriteString(string(say(format, args...)) + "\n") }
	line("# legion-store-check\n\n%s: %s", r.Verdict, r.Line)
	if r.Project != "" {
		line("\nProject: %s", r.Project)
	}
	if r.Dump != "" {
		line("\nDump: sha256 %s", r.Dump)
	}
	line("\n## Findings\n")
	if len(r.Findings) == 0 {
		line("None.")
	}
	for _, found := range r.Findings {
		line("- **%s**: %s", found.Step, found.Text)
	}
	line("\n## Steps\n\n| step | result | summary | seconds |\n|---|---|---|---|")
	for _, step := range r.Steps {
		state := word("ok")
		if !step.OK {
			state = "FAIL"
		}
		line("| %s | %s | %s | %.1f |", step.Name, state, cell(step.Summary), step.Seconds)
	}
	line("\n## Notes\n")
	for _, note := range r.Notes {
		line("- %s", note)
	}
	line("\n## Protected classes\n\n| when | class | table | before | after | control row |\n|---|---|---|---|---|---|")
	for _, one := range r.Classes {
		line("| %s | %s | %s | %d | %d | %s |", one.Stage, one.Class, one.Table, one.Before, one.After, one.control())
	}
	line("\n## Every difference, with its reason\n\n| when | difference | class | rows | issues | verdict | cause | reason |\n|---|---|---|---|---|---|---|---|")
	for _, g := range r.Groups {
		row := func(verdict, cause, reason word) {
			line("| %s | %s | %s | %d | %s | %s | %s | %s |", g.Stage, cell(g.text()), cmp.Or(g.Values[classGroup], noWord), g.Count, shown(g.Issues), verdict, cell(cause), cell(reason))
		}
		if g.Difference == rowsAdded && len(g.Reviews)+len(g.Unreviewed) == 0 {
			row("added", "", "")
			continue
		}
		for _, review := range g.Reviews {
			reason := review.Reason
			switch review.Basis {
			case byRows:
				reason += " Proven by the rows."
			case byDecision, bySource:
				reason += " Rests on: " + review.Cites
			default:
				reason += " " + neededBeforeTheMove + review.Evidence
			}
			row(word(review.Verdict), review.Cause, reason)
		}
		if len(g.Unreviewed) > 0 {
			row("NOT REVIEWED", "", "")
		}
	}
	return b.String()
}

func cell(text word) word { return word(strings.ReplaceAll(string(text), "|", "\\|")) }

type unknownError struct{ text word }

func (e unknownError) Error() string { return string(e.text) }

func unknown(format string, args ...any) error { return unknownError{say(format, args...)} }
