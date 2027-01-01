package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const subjectNATSRequire = `require github.com/nats-io/nats.go v1.56.1-0.20261214110948-3817e088bf1f`

func subjectFixture(t *testing.T, files map[string]string) *world {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module example.org/fixture\n\ngo 1.27.3\n\n" + subjectNATSRequire + "\n"
	for name, text := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "mod", "tidy")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("resolve fixture dependencies: %v\n%s", err, log)
	}
	w, err := load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func subjectVia(t *testing.T, rows []row, expr string) via {
	t.Helper()
	for _, r := range rows {
		if r.Kind == "nats" && len(r.From) == 1 && r.From[0].Expr == expr {
			if len(r.Via) == 0 {
				t.Fatalf("%s has no via: %+v", expr, r)
			}
			return r.Via[0]
		}
	}
	t.Fatalf("no NATS row for %s", expr)
	return via{}
}

const subjectBuilders = `package subjects

import (
	"errors"
	"strconv"
)

const JobPrefix = "fixture.jobs."

const DeliverPrefix = "fixture.deliver."

// Job is a job's subject: the run number is decimal digits, one token.
func Job(run int) string { return JobPrefix + strconv.Itoa(run) + ".done" }

// Frames puts a session id between two dots. Nothing here proves the id holds no dot.
func Frames(session string) string { return "fixture.stream." + session + ".frames" }

// Deliver ends the subject in the session id.
func Deliver(session string) string { return DeliverPrefix + session }

// Checked returns the empty string beside an error when it refuses the id.
func Checked(session string) (string, error) {
	if session == "" {
		return "", errors.New("no session")
	}
	return DeliverPrefix + session, nil
}
`

func TestNATSPatternResolvesSubjectBuilders(t *testing.T) {
	w := subjectFixture(t, map[string]string{
		"subjects/subjects.go": subjectBuilders,
		"fixture.go": `package fixture

import (
	"github.com/nats-io/nats.go"

	"example.org/fixture/subjects"
)

func handle(*nats.Msg) {}

func send(nc *nats.Conn, run int, session string) {
	nc.Publish(subjects.Job(run), nil)
	nc.PublishMsg(&nats.Msg{Subject: subjects.Job(run)})
	nc.Publish(subjects.Frames(session), nil)
	nc.Subscribe(subjects.Deliver(session), handle)
	checked, err := subjects.Checked(session)
	if err != nil {
		return
	}
	nc.Publish(checked, nil)
	nc.Publish(session+".events", nil)
}
`,
	})
	rows := w.nats()
	for _, tc := range []struct {
		expr, name, group string
		how               []string
	}{
		{`nc.Publish(subjects.Job(run), nil)`, "fixture.jobs.*.done", "fixture.jobs.", []string{"strconv.Itoa", "subjects.Job", "subjects.JobPrefix"}},
		{`nc.PublishMsg(&nats.Msg{Subject: subjects.Job(run)})`, "fixture.jobs.*.done", "fixture.jobs.", []string{"strconv.Itoa"}},
		{`nc.Publish(subjects.Frames(session), nil)`, "fixture.stream.*.frames", "", []string{"taken as one token", "does not prove", "frames"}},
		{`nc.Subscribe(subjects.Deliver(session), handle)`, "fixture.deliver.>", "fixture.deliver.", []string{"subjects.Deliver", "parameter session", "is not proved to hold no dot"}},
		{`nc.Publish(checked, nil)`, "fixture.deliver.>", "fixture.deliver.", []string{"subjects.Checked", "error"}},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			v := subjectVia(t, rows, tc.expr)
			if v.Name != tc.name || !v.Pattern || v.Open != "" {
				t.Fatalf("got name %q pattern %v open %q, want pattern %q (how %q)", v.Name, v.Pattern, v.Open, tc.name, v.How)
			}
			if v.Group != tc.group {
				t.Errorf("group %q, want %q", v.Group, tc.group)
			}
			for _, fact := range tc.how {
				if !strings.Contains(v.How, fact) {
					t.Errorf("how %q does not cite %q", v.How, fact)
				}
			}
		})
	}
	t.Run("no fixed leading token", func(t *testing.T) {
		v := subjectVia(t, rows, `nc.Publish(session+".events", nil)`)
		if v.Name != "" || v.Open == "" {
			t.Fatalf("a subject led by a runtime value must stay open, got %+v", v)
		}
	})
}

func TestNATSPatternConfigConstantDefault(t *testing.T) {
	w := fixture(t, subjectNATSRequire, `
import "github.com/nats-io/nats.go"
const defaultSubject = "fixture.config.events"
type Config struct {
	Subject string
	Queue   string
}
func (c Config) subject() string {
	if c.Subject == "" {
		return defaultSubject
	}
	return c.Subject
}
func fixed(nc *nats.Conn) {
	cfg := Config{Queue: "workers"}
	nc.Publish(cfg.subject(), nil)
}
func overridden(nc *nats.Conn, fromFlag string) {
	cfg := Config{Subject: fromFlag}
	nc.Publish(cfg.subject(), nil)
}
`)
	var seen []string
	for _, r := range w.nats() {
		if len(r.From) != 1 || r.From[0].Expr != "nc.Publish(cfg.subject(), nil)" {
			continue
		}
		if len(r.Via) == 0 {
			t.Fatalf("%s in %s has no via: %+v", r.From[0].Expr, r.From[0].Symbol, r)
		}
		v := r.Via[0]
		switch {
		case strings.Contains(r.From[0].Symbol, "fixed"):
			if v.Name != "fixture.config.events" || v.Pattern || v.Open != "" || !strings.Contains(v.How, "the test at") {
				t.Errorf("the constant default should resolve with the decided test in how, got %+v", v)
			}
			seen = append(seen, "fixed")
		case strings.Contains(r.From[0].Symbol, "overridden"):
			if v.Name != "" || v.Open == "" {
				t.Errorf("a runtime override must not read as the default constant, got %+v", v)
			}
			seen = append(seen, "overridden")
		}
	}
	slices.Sort(seen)
	if !slices.Equal(seen, []string{"fixed", "overridden"}) {
		t.Fatalf("missing config publications, saw %v", seen)
	}
}

func TestNATSPatternNumericSendJoinsOnlyCoveringFilters(t *testing.T) {
	w := fixture(t, subjectNATSRequire, `
import (
	"strconv"

	"github.com/nats-io/nats.go"
)
func covering(*nats.Msg) {}
func wide(*nats.Msg) {}
func narrow(*nats.Msg) {}
func other(*nats.Msg) {}
func use(nc *nats.Conn, run int) {
	nc.Subscribe("fixture.jobs.*.done", covering)
	nc.Subscribe("fixture.jobs.>", wide)
	nc.Subscribe("fixture.jobs.7.done", narrow)
	nc.Subscribe("fixture.other.>", other)
	nc.Publish("fixture.jobs."+strconv.Itoa(run)+".done", nil)
}
`)
	for _, r := range w.nats() {
		if r.From[0].Expr != `nc.Publish("fixture.jobs."+strconv.Itoa(run)+".done", nil)` {
			continue
		}
		if len(r.Via) == 0 {
			t.Fatalf("the numeric send has no via: %+v", r)
		}
		if v := r.Via[0]; v.Name != "fixture.jobs.*.done" || !v.Pattern {
			t.Fatalf("the send should be one token pattern, got %+v", v)
		}
		ends, ok := r.To.([]end)
		if !ok {
			t.Fatalf("the send should join its covering subscribers, got %+v", r.To)
		}
		var got []string
		for _, e := range ends {
			got = append(got, e.Symbol[strings.LastIndex(e.Symbol, ".")+1:])
		}
		slices.Sort(got)
		if !slices.Equal(got, []string{"covering", "wide"}) {
			t.Fatalf("joined %v, want only the filters that cover every run: covering and wide", got)
		}
		return
	}
	t.Fatal("missing numeric publication")
}

// A run-time value that the code does not prove holds no dot can be several tokens. As the last
// token it is ">", which takes one or more, so the name holds the subjects the code sends: an
// event type such as "step.recorded" after a project and a key. Between fixed tokens NATS has no
// pattern for "one or more tokens", so there it stays "*" with its note. The elements of
// strings.SplitN(text, ".", n) before the last hold no dot, and the last is the rest of the text;
// strings.TrimPrefix of a shaped subject takes the fixed prefix off that shape.
func TestNATSPatternDottedTail(t *testing.T) {
	w := fixture(t, subjectNATSRequire, `
import (
	"strings"

	"github.com/nats-io/nats.go"
)

const copies = "fixture.copies."

func copySubject(rest string) string {
	parts := strings.SplitN(rest, ".", 3)
	return copies + parts[0] + "." + parts[1] + "." + parts[2]
}

func handle(*nats.Msg) {}
func every(*nats.Msg) {}
func three(*nats.Msg) {}

func send(nc *nats.Conn, project, key, typ, rest string) {
	nc.Subscribe("fixture.record.>", every)
	nc.Subscribe("fixture.record.*.*.*", three)
	nc.Publish("fixture.record."+project+"."+key+"."+typ, nil)
	nc.Publish("fixture.stream."+project+".frames", nil)
	copied := copySubject(rest)
	nc.Publish(copied, nil)
	nc.Publish("fixture.receipts."+strings.TrimPrefix(copied, copies), nil)
	nc.Publish(strings.TrimPrefix("fixture.other."+key, copies), nil)
}
`)
	rows := w.nats()
	for _, tc := range []struct {
		expr, name string
		how        []string
	}{
		{`nc.Publish("fixture.record."+project+"."+key+"."+typ, nil)`, "fixture.record.*.*.>",
			[]string{`typ is not proved to hold no dot, so from the token "{typ}" on the subject is one or more tokens (>)`, "project is taken as one token (*)"}},
		{`nc.Publish("fixture.stream."+project+".frames", nil)`, "fixture.stream.*.frames",
			[]string{"project is taken as one token (*)"}},
		{`nc.Publish(copied, nil)`, "fixture.copies.*.*.>",
			[]string{`element 0 of strings.SplitN(text, ".", 3)`, "holds no dot", `element 2, the last, of strings.SplitN(text, ".", 3)`, "can hold dots"}},
		{`nc.Publish("fixture.receipts."+strings.TrimPrefix(copied, copies), nil)`, "fixture.receipts.*.*.>",
			[]string{`strings.TrimPrefix`, `takes "fixture.copies." off`}},
		{`nc.Publish(strings.TrimPrefix("fixture.other."+key, copies), nil)`, "fixture.other.>",
			[]string{`does not start with "fixture.copies."`}},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			v := subjectVia(t, rows, tc.expr)
			if v.Name != tc.name || !v.Pattern || v.Open != "" {
				t.Fatalf("got name %q pattern %v open %q, want pattern %q (how %q)", v.Name, v.Pattern, v.Open, tc.name, v.How)
			}
			for _, fact := range tc.how {
				if !strings.Contains(v.How, fact) {
					t.Errorf("how %q does not cite %q", v.How, fact)
				}
			}
		})
	}
	for _, r := range rows {
		if len(r.From) != 1 || r.From[0].Expr != `nc.Publish("fixture.record."+project+"."+key+"."+typ, nil)` {
			continue
		}
		ends, ok := r.To.([]end)
		if !ok || len(ends) != 1 || !strings.HasSuffix(ends[0].Symbol, "every") {
			t.Fatalf("the record send should join only the fixture.record.> reader, got %+v", r.To)
		}
	}
}
