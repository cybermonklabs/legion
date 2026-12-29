package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store"
)

var (
	issueKey    = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,15}-[0-9]{1,9}$`)
	unknownName = regexp.MustCompile(`unknown field "([^"]*)"`)
)

type issues map[string]bool

func (s issues) add(key string) {
	switch {
	case key == "":
	case issueKey.MatchString(key):
		s[key] = true
	default:
		s["(no issue key)"] = true
	}
}

func (s issues) sorted() []string {
	keys := make([]string, 0, len(s))
	for key := range s {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int { return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b)) })
	return keys
}

const issuesShown = 20

func shown(keys []string) string {
	if len(keys) <= issuesShown {
		return strings.Join(keys, " ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(keys[:issuesShown], " "), len(keys)-issuesShown)
}

func cause(err error) string {
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		text := "SQLSTATE " + refused.Code
		if refused.ConstraintName != "" {
			text += ", constraint " + refused.ConstraintName
		}
		return text
	}
	var connection *pgconn.ConnectError
	var network net.Error
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "the check was stopped"
	case errors.As(err, &connection), errors.As(err, &network):
		return "no connection to the scratch server"
	case errors.Is(err, store.ErrRetainedTaskInput):
		return store.ErrRetainedTaskInput.Error()
	case errors.Is(err, errNotBegun):
		return errNotBegun.Error()
	}
	if match := unknownName.FindStringSubmatch(err.Error()); match != nil {
		return "a field that the build does not know: " + field(match[1])
	}
	if strings.Contains(err.Error(), "unknown kind") || strings.Contains(err.Error(), "notice kind") {
		return "a kind that the build does not know"
	}
	return "a value that the build refuses"
}

func serverFault(err error) bool {
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return slices.Contains([]string{"08", "53", "57", "58", "XX"}, refused.Code[:min(2, len(refused.Code))])
	}
	var connection *pgconn.ConnectError
	return errors.As(err, &connection) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.Canceled) || errors.Is(err, net.ErrClosed) || errors.Is(err, errNotBegun)
}

type group struct {
	Stage      string            `json:"stage"`
	Table      string            `json:"table"`
	Difference difference        `json:"difference"`
	Columns    []string          `json:"columns,omitempty"`
	Values     map[string]string `json:"values,omitempty"`
	Now        map[string]string `json:"now,omitempty"`
	Count      int64             `json:"rows"`
	Issues     []string          `json:"issues,omitempty"`
	Unreviewed []string          `json:"unreviewed,omitempty"`
	Reviews    []groupReview     `json:"reviews,omitempty"`

	seen    issues
	entries []*change
	order   []string
}

type groupReview struct {
	ID      string  `json:"id"`
	Cause   string  `json:"migration"`
	Verdict verdict `json:"verdict"`
	Reason  string  `json:"reason"`
}

func (g *group) String() string {
	var b strings.Builder
	b.WriteString(g.Table + " " + strings.ReplaceAll(string(g.Difference), "_", " "))
	if len(g.Columns) > 0 {
		b.WriteString(" [" + strings.Join(g.Columns, " ") + "]")
	}
	for _, name := range g.order {
		now, moved := g.Now[name]
		if g.Values[name] == noWord && !moved {
			continue
		}
		b.WriteString(" " + name + "=" + g.Values[name])
		if moved {
			b.WriteString("->" + now)
		}
	}
	return b.String()
}

type finding struct {
	Step   string   `json:"step"`
	Text   string   `json:"text"`
	Issues []string `json:"issues,omitempty"`
}

type stepResult struct {
	Name    string  `json:"name"`
	OK      bool    `json:"ok"`
	Summary string  `json:"summary"`
	Seconds float64 `json:"seconds"`
}

type report struct {
	out io.Writer

	Verdict  string       `json:"verdict"`
	Line     string       `json:"line"`
	Project  string       `json:"project,omitempty"`
	Name     string       `json:"name,omitempty"`
	Steps    []stepResult `json:"steps"`
	Findings []finding    `json:"findings"`
	Groups   []*group     `json:"groups"`
	Notes    []string     `json:"notes"`

	step       string
	broken     bool
	unmeasured int
	words      wordList
}

func (r *report) print(format string, args ...any) { _, _ = fmt.Fprintf(r.out, format, args...) }

func (r *report) note(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	r.Notes = append(r.Notes, line)
	r.print("  %s\n", line)
}

func (r *report) find(keys []string, format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	if len(keys) > 0 {
		text += ": " + shown(keys)
	}
	r.findNamed(keys, text)
}

func (r *report) findNamed(keys []string, text string) {
	r.Findings = append(r.Findings, finding{Step: r.step, Text: text, Issues: keys})
	r.print("  finding: %s\n", text)
}

func (r *report) findUnmeasured(format string, args ...any) {
	r.unmeasured++
	r.find(nil, format, args...)
}

func (r *report) run(name string, step func() (string, error)) error {
	r.step = name
	before, started := len(r.Findings), time.Now()
	summary, err := step()
	var stop unknownError
	if errors.As(err, &stop) {
		return err
	}
	switch {
	case err == nil:
	case serverFault(err):
		r.broken = true
		r.findUnmeasured("the step could not finish: %s", cause(err))
	default:
		r.find(nil, "the step could not finish: %s", cause(err))
	}
	result := stepResult{Name: name, OK: len(r.Findings) == before, Summary: summary, Seconds: time.Since(started).Seconds()}
	r.Steps = append(r.Steps, result)
	state := "ok"
	if !result.OK {
		state = fmt.Sprintf("FAIL %d finding(s);", len(r.Findings)-before)
	}
	r.print("step %s: %s %s (%.1f s)\n", name, state, summary, result.Seconds)
	return nil
}

func (r *report) end(artifacts string, err error) int {
	code := exitOK
	subject := strings.TrimSpace(r.Project + " " + r.Name)
	switch {
	case err != nil:
		var stop unknownError
		text := cause(err)
		if errors.As(err, &stop) {
			text = stop.text
		}
		code, r.Verdict, r.Line = exitUnknown, "UNKNOWN", text
	case len(r.Findings) > r.unmeasured:
		code, r.Verdict, r.Line = exitRefused, "REFUSED", fmt.Sprintf("%d finding(s)", len(r.Findings))
		if r.broken {
			r.Line += "; a step could not finish, so there can be more"
		}
	case r.unmeasured > 0:
		code, r.Verdict, r.Line = exitUnknown, "UNKNOWN", "a step could not finish, and no other step found a loss"
	default:
		if subject == "" {
			subject = "the store"
		}
		r.Verdict, r.Line = "OK", subject+" loses no stored work"
	}
	for _, line := range r.words.explained() {
		r.note("%s", line)
	}
	if artifacts != "" {
		if written := r.write(artifacts); written != nil {
			r.print("  the reports could not be written into CHECK_ARTIFACTS\n")
			if code == exitOK {
				code, r.Verdict, r.Line = exitUnknown, "UNKNOWN", "the reports could not be written"
			}
		}
	}
	r.print("legion-store-check: %s: %s\n", r.Verdict, r.Line)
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
	fmt.Fprintf(&b, "# legion-store-check\n\n%s: %s\n", r.Verdict, r.Line)
	if r.Project+r.Name != "" {
		fmt.Fprintf(&b, "\nSnapshot: %s %s\n", r.Project, r.Name)
	}
	b.WriteString("\n## Findings\n\n")
	if len(r.Findings) == 0 {
		b.WriteString("None.\n")
	}
	for _, found := range r.Findings {
		fmt.Fprintf(&b, "- **%s**: %s\n", found.Step, found.Text)
	}
	b.WriteString("\n## Steps\n\n| step | result | summary | seconds |\n|---|---|---|---|\n")
	for _, step := range r.Steps {
		state := "ok"
		if !step.OK {
			state = "FAIL"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %.1f |\n", step.Name, state, cell(step.Summary), step.Seconds)
	}
	b.WriteString("\n## Notes\n\n")
	for _, note := range r.Notes {
		fmt.Fprintf(&b, "- %s\n", note)
	}
	b.WriteString("\n## Every difference, with its reason\n\n| when | difference | rows | issues | verdict | cause | reason |\n|---|---|---|---|---|---|---|\n")
	for _, g := range r.Groups {
		if g.Difference == rowsAdded {
			fmt.Fprintf(&b, "| %s | %s | %d | %s | added | | |\n", g.Stage, cell(g.String()), g.Count, shown(g.Issues))
			continue
		}
		for _, review := range g.Reviews {
			fmt.Fprintf(&b, "| %s | %s | %d | %s | %s | %s | %s |\n", g.Stage, cell(g.String()), g.Count, shown(g.Issues), review.Verdict, cell(review.Cause), cell(review.Reason))
		}
		if len(g.Unreviewed) > 0 {
			fmt.Fprintf(&b, "| %s | %s | %d | %s | NOT REVIEWED | | |\n", g.Stage, cell(g.String()), g.Count, shown(g.Issues))
		}
	}
	return b.String()
}

func cell(text string) string { return strings.ReplaceAll(text, "|", "\\|") }
