package runner

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

func groupOptions(t *testing.T, jobs int) Options {
	t.Helper()
	return Options{Depth: "ci", Jobs: jobs, Concurrent: true}
}

func groupFixture(t *testing.T, stages ...string) (*session, []selection.Model) {
	t.Helper()
	s, m := searchFixture(t)
	t.Setenv("MODELS_JAVA", "1")
	s.env["JAVA_HOME"], s.env["APALACHE_VERSION"] = "/jre", "0.62.4"
	s.Tools = func(bool) (map[string]string, error) { return maps.Clone(s.env), nil }
	var models []selection.Model
	for _, id := range []string{"first", "second", "third"} {
		model := *m
		model.ID = id
		model.Depths = maps.Clone(m.Depths)
		models = append(models, selected(model, stages...))
	}
	return s, models
}

func TestConcurrentModelsOverlapAndKeepResultsIsolated(t *testing.T) {
	s, models := groupFixture(t, "simulate")
	options := groupOptions(t, 3)
	options.Report, options.Summary = filepath.Join(s.work, "events.jsonl"), filepath.Join(s.work, "summary.md")
	var mu sync.Mutex
	paths := map[string]bool{}
	active, peak := 0, 0
	synctest.Test(t, func(t *testing.T) {
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			mu.Lock()
			paths[c.Dir] = true
			active++
			peak = max(peak, active)
			mu.Unlock()
			time.Sleep(time.Second)
			mu.Lock()
			active--
			mu.Unlock()
			return checker.Output{Text: simOK, Elapsed: new(time.Second)}
		}
		status, err := s.Run(t.Context(), models, options)
		if status != 0 || err != nil {
			t.Fatalf("status=%d err=%v", status, err)
		}
	})
	if peak != 3 || len(paths) != 3 {
		t.Fatalf("peak=%d isolated model trees=%d, want 3 and 3", peak, len(paths))
	}
	var resultOrder []string
	for _, line := range strings.Split(s.Stdout.(*bytes.Buffer).String(), "\n") {
		if strings.HasPrefix(line, "PASS ") {
			resultOrder = append(resultOrder, strings.Fields(line)[1])
		}
	}
	if !slices.Equal(resultOrder, []string{"first", "second", "third"}) {
		t.Fatalf("result order=%v", resultOrder)
	}
	var ended []string
	for _, event := range reportEvents(t, options.Report) {
		if event.Action == "pass" && event.Test == "mutex" {
			ended = append(ended, event.Package)
		}
	}
	if !slices.Equal(ended, []string{"models:first", "models:second", "models:third"}) {
		t.Fatalf("property report ownership=%v", ended)
	}
	for _, id := range []string{"first", "second", "third"} {
		if !strings.Contains(contents(t, options.Summary), "`"+id+"`") {
			t.Errorf("summary lost %s", id)
		}
	}
}

func TestConcurrentModelsBoundActualTLCWorkers(t *testing.T) {
	s, models := groupFixture(t, "exhaustive")
	for i := range models {
		depth := models[i].Depths["ci"]
		search := *depth.Exhaustive
		search.Workers = "2"
		depth.Exhaustive = &search
		models[i].Depths["ci"] = depth
	}
	active, peak, checked := 0, 0, 0
	var mu sync.Mutex
	synctest.Test(t, func(t *testing.T) {
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			weight := 1
			out := checker.Output{Text: transpiled}
			if isTLC(c) {
				weight, _ = strconv.Atoi(c.Args[slices.Index(c.Args, "-workers")+1])
				out.Text = tlcOK
			}
			mu.Lock()
			active += weight
			peak = max(peak, active)
			if isTLC(c) {
				checked++
			}
			mu.Unlock()
			time.Sleep(time.Second)
			mu.Lock()
			active -= weight
			mu.Unlock()
			return out
		}
		status, err := s.Run(t.Context(), models, groupOptions(t, 3))
		if status != 0 || err != nil {
			t.Fatalf("status=%d err=%v", status, err)
		}
	})
	if peak > 3 || checked != 3 {
		t.Fatalf("actual configured workers peak=%d TLC runs=%d, want <=3 and 3", peak, checked)
	}
}

func TestConcurrentModelsRefuseOversizedCheckerBeforeStarting(t *testing.T) {
	s, models := groupFixture(t, "exhaustive")
	for i := range models {
		models[i].Depths["ci"].Exhaustive.Workers = "4"
	}
	calls := 0
	s.Capture = func(context.Context, checker.Command) checker.Output {
		calls++
		return checker.Output{Text: tlcOK}
	}
	status, err := s.Run(t.Context(), models, groupOptions(t, 1))
	if status != 2 || err == nil || calls != 0 {
		t.Fatalf("status=%d err=%v checker calls=%d, want usage failure before any checker", status, err, calls)
	}
}

func TestConcurrentModelsPropagateChildFailureAndMissingResult(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprint(missing), func(t *testing.T) {
			s, models := groupFixture(t, "simulate")
			if missing {
				depth := models[1].Depths["ci"]
				depth.Simulate = nil
				models[1].Depths["ci"] = depth
			} else {
				models[1].Quint.Main = "broken.qnt"
				file(t, s.Root, "model/broken.qnt", "broken\n")
			}
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				if slices.ContainsFunc(c.Args, func(arg string) bool { return strings.HasSuffix(arg, "/broken.qnt") }) {
					return checker.Output{Code: 1, Text: "[violation] Found an issue\nInvariant mutex violated\n"}
				}
				return checker.Output{Text: simOK}
			}
			options := groupOptions(t, 3)
			options.Report = filepath.Join(s.work, "events.jsonl")
			status, err := s.Run(t.Context(), models, options)
			if status != 1 || err != nil {
				t.Fatalf("status=%d err=%v", status, err)
			}
			var passed, failed []string
			for _, event := range reportEvents(t, options.Report) {
				if event.Test == "" && event.Action == "pass" {
					passed = append(passed, event.Package)
				}
				if event.Test == "" && event.Action == "fail" {
					failed = append(failed, event.Package)
				}
			}
			if !slices.Equal(passed, []string{"models:first", "models:third"}) || !slices.Equal(failed, []string{"models:second"}) {
				t.Fatalf("passed=%v failed=%v", passed, failed)
			}
		})
	}
}

func TestConcurrentModelsGroupDeadlineIncludesQueuedChildren(t *testing.T) {
	s, models := groupFixture(t, "simulate")
	for i := range models {
		depth := models[i].Depths["ci"]
		depth.Limit = "2s"
		models[i].Depths["ci"] = depth
	}
	calls := 0
	synctest.Test(t, func(t *testing.T) {
		s.Capture = func(ctx context.Context, _ checker.Command) checker.Output {
			calls++
			select {
			case <-time.After(1500 * time.Millisecond):
				return checker.Output{Text: simOK}
			case <-ctx.Done():
				return checker.Output{Code: -1, Problem: checker.Interrupted}
			}
		}
		options := groupOptions(t, 1)
		options.EnforceLimit = true
		start := time.Now()
		status, err := s.Run(t.Context(), models, options)
		if status != 1 || err != nil || time.Since(start) != 2*time.Second || calls != 2 {
			t.Fatalf("status=%d err=%v elapsed=%s checker calls=%d, want failure at 2s with 2 started", status, err, time.Since(start), calls)
		}
	})
	rows := map[string]string{}
	passed, unfinished := 0, 0
	for _, line := range strings.Split(s.Stdout.(*bytes.Buffer).String(), "\n") {
		if !strings.HasPrefix(line, "PASS ") && !strings.HasPrefix(line, "NORESULT ") {
			continue
		}
		fields := strings.Fields(line)
		if _, duplicate := rows[fields[1]]; duplicate {
			t.Fatalf("duplicate child result: %s", line)
		}
		rows[fields[1]] = fields[0]
		if fields[0] == "PASS" {
			passed++
		} else {
			unfinished++
			if !strings.Contains(line, "reached the ci limit of 2s") {
				t.Fatalf("unfinished child lost its deadline: %s", line)
			}
		}
	}
	for _, id := range []string{"first", "second", "third"} {
		if rows[id] == "" {
			t.Errorf("missing result for child %s", id)
		}
	}
	if passed != 1 || unfinished != 2 || len(rows) != 3 {
		t.Fatalf("child results=%v, want one PASS and two deadline NORESULTs", rows)
	}
}

func TestConcurrentModelsCancellationStopsRealChildProcesses(t *testing.T) {
	s, models := groupFixture(t, "simulate")
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan checker.Output, len(models))
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		c.Args = []string{"/bin/sh", "-c", `"$1" -test.run='^TestConcurrentModelProcessHolder$' & wait`, "sh", exe}
		c.Env = maps.Clone(c.Env)
		c.Env["MODELS_GROUP_PROCESS_HOLDER"] = listener.Addr().String()
		c.Env["LEGION_TEST_CHECKOUT"] = s.Root
		out := checker.Capture(ctx, c)
		stopped <- out
		return out
	}
	options := groupOptions(t, 3)
	options.Report = filepath.Join(s.work, "events.jsonl")
	done := make(chan int, 1)
	go func() {
		status, _ := s.Run(ctx, models, options)
		done <- status
	}()
	var connections []net.Conn
	for range models {
		conn, err := listener.Accept()
		if err != nil {
			t.Fatalf("running child did not connect: %v", err)
		}
		defer conn.Close()
		connections = append(connections, conn)
	}
	cancel()
	select {
	case status := <-done:
		if status != 1 {
			t.Fatalf("status=%d", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("group did not stop after cancellation")
	}
	for _, conn := range connections {
		if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if n, err := conn.Read(make([]byte, 1)); n != 0 || err != io.EOF {
			t.Errorf("child survived cancellation: read %d bytes, %v", n, err)
		}
	}
	close(stopped)
	for out := range stopped {
		if out.Problem != checker.Interrupted || out.Elapsed == nil {
			t.Errorf("running child result=%+v", out)
		}
	}
	var failed []string
	for _, event := range reportEvents(t, options.Report) {
		if event.Test == "" && event.Action == "fail" {
			failed = append(failed, event.Package)
		}
	}
	if !slices.Equal(failed, []string{"models:first", "models:second", "models:third"}) {
		t.Fatalf("unfinished model report=%v", failed)
	}
}

func TestConcurrentModelProcessHolder(t *testing.T) {
	if address := os.Getenv("MODELS_GROUP_PROCESS_HOLDER"); address != "" {
		conn, err := net.Dial("tcp4", address)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := io.Copy(io.Discard, conn); err != nil {
			t.Fatal(err)
		}
	}
}

func TestModelsRemainSerialByDefaultAndSingleModelKeepsWorkers(t *testing.T) {
	for _, single := range []bool{false, true} {
		t.Run(fmt.Sprint(single), func(t *testing.T) {
			s, models := groupFixture(t, "exhaustive")
			if single {
				models = models[:1]
			}
			for i := range models {
				models[i].Depths["ci"].Exhaustive.Workers = "4"
			}
			active, peak := 0, 0
			var mu sync.Mutex
			synctest.Test(t, func(t *testing.T) {
				s.Capture = func(_ context.Context, c checker.Command) checker.Output {
					if !isTLC(c) {
						return checker.Output{Text: transpiled}
					}
					if c.Args[slices.Index(c.Args, "-workers")+1] != "4" {
						t.Errorf("changed configured TLC workers: %v", c.Args)
					}
					mu.Lock()
					active++
					peak = max(peak, active)
					mu.Unlock()
					time.Sleep(time.Second)
					mu.Lock()
					active--
					mu.Unlock()
					return checker.Output{Text: tlcOK}
				}
				status, err := s.Run(t.Context(), models, Options{Depth: "ci", Jobs: 1})
				if status != 0 || err != nil || peak != 1 {
					t.Fatalf("status=%d err=%v concurrent processes=%d", status, err, peak)
				}
			})
		})
	}
}

func TestConcurrentModelsKeepIndependentLimits(t *testing.T) {
	s, models := groupFixture(t, "simulate")
	for i := range models {
		depth := models[i].Depths["ci"]
		depth.Limit = "3s"
		if i == 0 {
			depth.Limit = "1s"
			models[i].Quint.Main = "slow.qnt"
			file(t, s.Root, "model/slow.qnt", "slow\n")
		}
		models[i].Depths["ci"] = depth
	}
	synctest.Test(t, func(t *testing.T) {
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			if slices.ContainsFunc(c.Args, func(arg string) bool { return strings.HasSuffix(arg, "/slow.qnt") }) {
				<-ctx.Done()
				return checker.Output{Code: -1, Problem: checker.Interrupted}
			}
			time.Sleep(500 * time.Millisecond)
			return checker.Output{Text: simOK}
		}
		options := groupOptions(t, 3)
		options.EnforceLimit = true
		status, err := s.Run(t.Context(), models, options)
		if status != 1 || err != nil {
			t.Fatalf("status=%d err=%v", status, err)
		}
	})
	text := s.Stdout.(*bytes.Buffer).String()
	if !strings.Contains(text, "NORESULT first") || !strings.Contains(text, "PASS second") || !strings.Contains(text, "PASS third") {
		t.Fatal(text)
	}
}

func TestConcurrentModelsShareSlotsAcrossSearchKindsAndFaults(t *testing.T) {
	s, models := groupFixture(t, "typecheck", "test", "simulate", "exhaustive")
	patch := faultPatch(t, s, "broken", "model/model.qnt", "baseline", "fault")
	patch.Violates = "mutex"
	for i := range models {
		models[i].Properties = []manifest.Property{
			{Name: "mutex", Kind: "hold"},
			{Name: "reached", Kind: "witness", Stage: "exhaustive"},
			{Name: "expected", Kind: "violate", Stage: "exhaustive"},
			{Name: "live", Kind: "hold", Temporal: true},
		}
		models[i].Faults = []manifest.Fault{patch}
		search := *models[i].Depths["ci"].Exhaustive
		search.Workers = "2"
		depth := models[i].Depths["ci"]
		depth.Exhaustive = &search
		models[i].Depths["ci"] = depth
	}
	active, peak := 0, 0
	counts := map[string]int{}
	var mu sync.Mutex
	synctest.Test(t, func(t *testing.T) {
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			if c.Args[0] == "git" {
				return checker.Capture(ctx, c)
			}
			weight, kind := 1, "transpile"
			out := checker.Output{}
			switch {
			case isTranspile(c):
				out = transpiledFrom(t, c)
			case isTLC(c):
				weight, _ = strconv.Atoi(c.Args[slices.Index(c.Args, "-workers")+1])
				operator := tlcCheckOf(t, c)
				switch {
				case strings.HasPrefix(operator, "q_noObservation0"):
					kind, out.Text, out.Code = "witness", tlcWitness, 1
				case strings.HasPrefix(operator, "q_temporalProps"):
					kind, out.Text = "temporal", tlcOK
				case strings.Contains(operator, "expected"):
					kind, out.Text, out.Code = "violate", tlcBad, 1
				case tlcSourceOf(t, c) == "fault":
					kind, out.Text, out.Code = "fault", tlcBad, 1
				default:
					kind, out.Text = "hold", tlcOK
				}
			case c.Args[1] == "typecheck":
				kind = "typecheck"
				if err := os.WriteFile(c.Args[len(c.Args)-1], []byte(`{"stage":"typechecking","modules":[{}],"types":{}}`), 0o600); err != nil {
					t.Fatal(err)
				}
			case c.Args[1] == "test":
				kind, out.Text = "test", "1 passing (2ms)\n"
			case c.Args[1] == "run":
				kind, out.Text = "simulate", simOK
			}
			mu.Lock()
			active += weight
			peak = max(peak, active)
			counts[kind]++
			mu.Unlock()
			time.Sleep(time.Second)
			mu.Lock()
			active -= weight
			mu.Unlock()
			return out
		}
		status, err := s.Run(t.Context(), models, groupOptions(t, 3))
		if status != 0 || err != nil {
			t.Fatalf("status=%d err=%v output=%s", status, err, s.Stdout)
		}
	})
	if peak > 3 {
		t.Fatalf("actual checker workers peak=%d, want <=3", peak)
	}
	for _, kind := range []string{"typecheck", "test", "simulate", "transpile", "hold", "witness", "violate", "temporal", "fault"} {
		if counts[kind] < 3 {
			t.Errorf("kind %s ran %d checks, want at least one per model", kind, counts[kind])
		}
	}
}

func TestConcurrentModelsShareSlotsAcrossGoAndLean(t *testing.T) {
	s, m, _ := fixture(t)
	m.GoTests[0].Tags, m.GoTests[0].Run = nil, "^TestComp$"
	models := []selection.Model{selected(m, "go-tests"), selected(m, "go-tests")}
	models[0].ID, models[1].ID = "go-first", "go-second"
	lean, model, _ := leanFixture(t)
	for _, path := range []string{"lean/lean-toolchain", "lean/README.md", "lean/Proofs.lean", "scripts/axioms.sh"} {
		file(t, s.Root, path, contents(t, filepath.Join(lean.Root, path)))
	}
	model.Stages = []string{"build", "axioms"}
	models = append(models, model)
	s.PrepareLean = func(context.Context, checker.Env, string) error { return nil }
	s.Tools = func(bool) (map[string]string, error) { return maps.Clone(s.env), nil }
	active, peak := 0, 0
	counts := map[string]int{}
	var mu sync.Mutex
	synctest.Test(t, func(t *testing.T) {
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			kind := "go"
			out := reply(c)
			if c.Args[0] == "lake" {
				kind = "lean build"
				file(t, c.Dir, ".lake/build/bin/airlock-model", "")
				out.Text = "Build completed successfully.\n"
			} else if c.Args[0] == "bash" {
				kind = "lean axioms"
				out.Text = "'Airlock.T1' depends on axioms: []\n'Airlock.T2' depends on axioms: []\n"
			}
			mu.Lock()
			active++
			peak = max(peak, active)
			counts[kind]++
			mu.Unlock()
			time.Sleep(time.Second)
			mu.Lock()
			active--
			mu.Unlock()
			return out
		}
		status, err := s.Run(t.Context(), models, groupOptions(t, 2))
		if status != 0 || err != nil {
			t.Fatalf("status=%d err=%v output=%s", status, err, s.Stdout)
		}
	})
	if peak > 2 || counts["go"] == 0 || counts["lean build"] != 1 || counts["lean axioms"] != 1 {
		t.Fatalf("checker peak=%d counts=%v", peak, counts)
	}
}
