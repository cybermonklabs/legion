package hooks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
)

type stepsFile struct {
	Name  string         `json:"name"`
	Note  string         `json:"note,omitempty"`
	Steps []scenarioFile `json:"steps"`
}

func readSteps(t testing.TB, path string) *stepsFile {
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var steps stepsFile
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&steps); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if steps.Name == "" {
		steps.Name = strings.TrimSuffix(filepath.Base(path), ".json")
	}
	return &steps
}

func runSteps(t *testing.T, steps []scenarioFile, record bool) []outcome {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"home", "tmp", "work", "bin"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	box := &sandbox{
		root:     root,
		self:     self,
		dispatch: startDispatch(t, nil, []string{"Authorization"}),
		marker:   fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano()),
		anchor:   time.Now(),
		ppid:     strconv.Itoa(os.Getpid()),
		pstart:   procStart(os.Getpid()),
	}
	if record {
		box.repo = testcheckout.RepositoryRoot(t)
	} else {
		box.repo = "/nonexistent-repository-root"
	}
	t.Cleanup(box.reap)
	outcomes := make([]outcome, 0, len(steps))
	for i := range steps {
		sc := &steps[i]
		fake := box.dispatch
		fake.mu.Lock()
		fake.exchanges = sc.Dispatch
		fake.used = make([]bool, len(sc.Dispatch))
		fake.headers = append([]string{"Authorization"}, sc.RequestHeaders...)
		fake.requests = nil
		fake.mu.Unlock()
		box.write(t, sc.Files)
		before := snapshot(t, root)
		result := box.run(t, sc, record)
		box.settle(t, sc)
		after := snapshot(t, root)
		if !record && sc.MaxElapsedMs > 0 && result.elapsed > time.Duration(sc.MaxElapsedMs)*time.Millisecond {
			t.Errorf("step %d: the hook took %s, past its bound of %d ms", i+1, result.elapsed, sc.MaxElapsedMs)
		}
		got := outcome{Stdout: result.stdout, Stderr: result.stderr, Exit: result.exit, Files: changed(before, after), Requests: box.dispatch.seen()}
		outcomes = append(outcomes, box.normaliser(sc, result.pid).outcome(got, sc.Ignore))
	}
	return outcomes
}

// TestAnswersOmissionSteps runs each file of testdata/parity/answers/steps as fresh hook processes,
// one per step, that share one sandbox, one session directory and one fake Dispatch, and compares
// each step with the Bun hook's recording of the same step.
func TestAnswersOmissionSteps(t *testing.T) {
	record := os.Getenv("HOOK_PARITY_RECORD") == "1"
	only := os.Getenv("HOOK_PARITY_ONLY")
	paths, err := filepath.Glob(filepath.Join("testdata", "parity", "answers", "steps", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		t.Fatal("no step files under testdata/parity/answers/steps")
	}
	for _, path := range paths {
		if only != "" && !regexp.MustCompile(only).MatchString(path) {
			continue
		}
		file := readSteps(t, path)
		t.Run(file.Name, func(t *testing.T) {
			if record {
				got := runSteps(t, file.Steps, true)
				for i := range file.Steps {
					file.Steps[i].Recorded = &got[i]
				}
				var buffer bytes.Buffer
				encoder := json.NewEncoder(&buffer)
				encoder.SetEscapeHTML(false)
				encoder.SetIndent("", "  ")
				if err := encoder.Encode(file); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, buffer.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			for i, step := range file.Steps {
				if step.Recorded == nil {
					t.Fatalf("%s step %d holds no recording", path, i+1)
				}
			}
			got := runSteps(t, file.Steps, false)
			for i := range file.Steps {
				t.Run(fmt.Sprintf("step-%d", i+1), func(t *testing.T) {
					compareOutcome(t, *file.Steps[i].Recorded, got[i])
				})
			}
		})
	}
}
