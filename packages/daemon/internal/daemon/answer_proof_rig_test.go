package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

type proofResult struct {
	Row       string  `json:"row"`
	Verdict   string  `json:"verdict"`
	Assertion string  `json:"assertion"`
	Seconds   float64 `json:"seconds"`
	Evidence  string  `json:"evidence"`
}

type answerProof struct {
	Variant string        `json:"variant"`
	Scope   string        `json:"scope"`
	Rows    []proofResult `json:"rows"`
	t       *testing.T
	dir     string
	inner   string
	loop    string
	engine  string
	groups  []proofGroup
}

func newAnswerProof(t *testing.T, variant string) *answerProof {
	t.Helper()
	p := &answerProof{t: t, Variant: variant, Scope: "targeted isolated assertions only; live acceptance and complete plan matrix not established"}
	p.dir = os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if p.dir == "" {
		p.dir = t.TempDir()
	}
	if err := os.MkdirAll(p.dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if len(p.Rows) == 0 {
			t.Error("UNKNOWN: no proof assertion executed")
		}
		data, err := json.MarshalIndent(p, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(filepath.Join(p.dir, "answer-proof-summary.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(append(data, '\n')); err != nil {
			t.Error(err)
		}
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	locate := func(name string) string {
		value := os.Getenv(name)
		if value == "" {
			t.Fatalf("%s must name the tagged test binary", name)
		}
		if !filepath.IsAbs(value) {
			value = filepath.Join(os.Getenv("TEST_SRCDIR"), value)
		}
		if info, err := os.Stat(value); err != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
			t.Fatalf("%s is not an executable file: %v", name, err)
		}
		return value
	}
	p.inner = locate("LEGION_TEST_ANSWER_DAEMON")
	p.loop = locate("LEGION_E2E_ANSWER_PROOF_BINARY")
	if variant != "broker" {
		p.engine = locate("LEGION_TEST_ANSWER_ENGINE")
	}
	return p
}

func (p *answerProof) check(row, assertion string, run func(*testing.T) string) {
	p.checkMeasured(row, assertion, 0, run)
}

func (p *answerProof) checkMeasured(row, assertion string, elapsed time.Duration, run func(*testing.T) string) {
	p.t.Helper()
	p.t.Run(row, func(t *testing.T) {
		start := time.Now()
		t.Log("==", row, assertion)
		result := proofResult{Row: row, Assertion: assertion, Verdict: "FAIL"}
		defer func() {
			if elapsed == 0 {
				elapsed = time.Since(start)
			}
			result.Seconds = elapsed.Seconds()
			if t.Skipped() {
				p.t.Errorf("UNKNOWN: proof row %s skipped", row)
			}
			p.Rows = append(p.Rows, result)
		}()
		result.Evidence = run(t)
		if t.Failed() || result.Evidence == "" {
			t.Fatalf("%s: no successful assertion", assertion)
		}
		result.Verdict = "PASS"
		t.Log("ok", row, result.Evidence)
	})
}

// These binaries own separate temporary databases. The tagged daemon runs
// the scratch broker, and starts the tagged loop as the original agent.
func (p *answerProof) execute(t *testing.T, binary string, tests ...string) string {
	t.Helper()
	return p.executeTimed(t, binary, nil, tests...)
}

// Observe each selected Go test's run and pass lines. The timestamp span
// includes any pause while a parallel test waited for a slot.
type proofSpan struct{ start, end time.Time }

func (p *answerProof) executeTimed(t *testing.T, binary string, spans map[string]proofSpan, tests ...string) string {
	t.Helper()
	if len(tests) == 0 {
		t.Fatal("no named proof cases")
	}
	pattern := "^(" + strings.Join(tests, "|") + ")$"
	if len(tests) == 1 && strings.Contains(tests[0], "/") {
		pattern = "^" + strings.ReplaceAll(tests[0], "/", "$/^") + "$"
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-test.v", "-test.count=1", "-test.run="+pattern)
	if binary == p.loop {
		cmd.Dir = "../answerloop"
	} else if binary == p.engine {
		cmd.Dir = "../answer"
	}
	cmd.Env = append(os.Environ(), "BROKER_TEST_DATABASE_URL="+os.Getenv("LEGION_TEST_PG_DSN"), "LEGION_E2E_ANSWER_PROOF_BINARY="+p.loop)
	cmd.Args = append(cmd.Args, "-test.parallel=2")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	reader := bufio.NewReader(pipe)
	for {
		line, readErr := reader.ReadString('\n')
		output.WriteString(line)
		if spans != nil {
			if name, ok := strings.CutPrefix(line, "=== RUN   "); ok {
				spans[strings.TrimSpace(name)] = proofSpan{start: time.Now()}
			} else if result, ok := strings.CutPrefix(line, "--- PASS: "); ok {
				name, _, _ := strings.Cut(result, " ")
				span := spans[name]
				span.end = time.Now()
				spans[name] = span
			}
		}
		if readErr != nil {
			break
		}
	}
	err = cmd.Wait()
	log := output.String()
	if err != nil || strings.Contains(log, "--- SKIP:") || strings.Contains(log, "--- FAIL:") {
		t.Fatalf("proof %s: %v\n%s", pattern, err, log)
	}
	for _, name := range tests {
		if strings.Count(log, "--- PASS: "+name+" (") != 1 {
			t.Fatalf("UNKNOWN: expected one result for %s\n%s", name, log)
		}
	}
	return log
}

func (p *answerProof) architect(backend, row string) {
	var trace string
	p.check(row, "one delegated answer in the original ask, stopped session and saved fact after replay", func(t *testing.T) string {
		trace = p.execute(t, p.inner, "TestStoppedArchitectAtTheBroker/"+backend)
		for _, required := range []string{"foreign registrar denied twice; neither delivery acknowledged or sent upstream", "worker starts=0 all descendants exited", "process short-lived start rejected", "answer child pid=", "A03 valid 241-second stored control rejected by timestamp"} {
			if strings.Count(trace, required) != 1 {
				t.Fatalf("missing or repeated architect evidence: %s", required)
			}
		}
		if backend == "postgres" && strings.Count(trace, "runner reaped answer pid=") != 1 {
			t.Fatal("the PostgreSQL answer needs one reaped runner invocation")
		}
		waits := regexp.MustCompile(`task starts=([0-9]+) terminal waits=([0-9]+)`).FindAllStringSubmatch(trace, -1)
		if len(waits) != 2 || waits[0][1] != "3" || waits[1][1] == "1" {
			t.Fatal("missing worker control or answer descendant tree")
		}
		for _, pair := range waits {
			if pair[1] != pair[2] {
				t.Fatal("a traced task is missing its terminal wait")
			}
		}
		lines := regexp.MustCompile(`(?m)^.*A03 comments issue=.*$`).FindAllString(trace, -1)
		if len(lines) != 1 {
			t.Fatal("missing or ambiguous submission and answer timestamps")
		}
		for _, line := range strings.Split(trace, "\n") {
			if strings.Contains(line, "A03 ") || strings.Contains(line, "A04 ") || strings.Contains(line, "watch rejected silent loss") ||
				strings.Contains(line, "foreign registrar") || strings.Contains(line, "negative control") || strings.Contains(line, "runner reaped answer pid=") {
				t.Log(line)
			}
		}
		return strings.TrimSpace(lines[0])
	})
	p.check("F/"+row, "wrong fact, nondelegated actor and duplicate answer fail the same readers", func(t *testing.T) string {
		if trace == "" {
			if p.t.Failed() {
				t.Fatal("no successful original delivery to check")
			}
			trace = p.execute(t, p.inner, "TestStoppedArchitectAtTheBroker/"+backend)
		}
		const control = "negative control: wrong fact, own daemon identity and duplicate answer rejected"
		if strings.Count(trace, control) != 1 {
			t.Fatal("the identity and thread controls did not run")
		}
		return control
	})
	p.check("A04", "a complete simulated Pod and Sandbox watch rejects lost interior events and catches ephemeral starts", func(t *testing.T) string {
		if trace == "" {
			trace = p.execute(t, p.inner, "TestArchitectResourceWatchContinuity")
		}
		for _, kind := range []string{"Pod", "Sandbox"} {
			for _, n := range []int{1, 2} {
				if !strings.Contains(trace, fmt.Sprintf("%s watch rejected silent loss of %d interior events", kind, n)) {
					t.Fatalf("%s: incomplete watch evidence", kind)
				}
			}
			if !strings.Contains(trace, "client-go fake "+kind+": short-lived start caught between identical snapshots, gap unknown, clean watch 7 to 8") {
				t.Fatalf("%s: missing ephemeral or clean interval", kind)
			}
		}
		return "two simulated resource kinds, four lost-event controls, both ephemeral starts observed"
	})
}

type proofGroup struct {
	row, assertion, binary string
	tests                  []string
}

func (p *answerProof) cases(row, assertion string, binary string, tests ...string) {
	p.groups = append(p.groups, proofGroup{row, assertion, binary, tests})
}

// Each package shares one invocation and one database template. Individual
// rows still require exactly one success per named case and their own timing.
func (p *answerProof) runCases() {
	families := []struct {
		name, binary string
		spans        map[string]proofSpan
	}{
		{name: "loop", binary: p.loop},
		{name: "engine", binary: p.engine},
		{name: "daemon", binary: p.inner},
	}
	p.t.Run("component proofs", func(t *testing.T) {
		for i := range families {
			family := &families[i]
			var tests []string
			for _, g := range p.groups {
				if g.binary == family.binary {
					tests = append(tests, g.tests...)
				}
			}
			if len(tests) == 0 {
				continue
			}
			t.Run(family.name, func(t *testing.T) {
				t.Parallel()
				family.spans = make(map[string]proofSpan)
				p.executeTimed(t, family.binary, family.spans, tests...)
			})
		}
	})
	for _, family := range families {
		for _, g := range p.groups {
			if g.binary != family.binary {
				continue
			}
			var first, last time.Time
			for _, test := range g.tests {
				s := family.spans[test]
				if s.start.IsZero() || !s.end.After(s.start) {
					p.t.Fatalf("missing measured run for %s", test)
				}
				if first.IsZero() || s.start.Before(first) {
					first = s.start
				}
				if s.end.After(last) {
					last = s.end
				}
			}
			p.checkMeasured(g.row, g.assertion, last.Sub(first), func(*testing.T) string {
				return strings.Join(g.tests, ", ")
			})
		}
	}
}
