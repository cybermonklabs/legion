package events

//ci:builds packages/daemon ./cmd/legion-sim-events ./cmd/legion-sim TestEveryContractEventKindIsEmittedAndRead builds the standalone reader and runs fixture inputs through the real emitter

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// This list covers the existing-model kinds of event-contract v19 independently of the writer.
// The gated flake kinds remain explicit failing rows below until their producer input exists.
var contractEventKinds = []string{
	"opening_snapshot", "ready_arrival", "pr_event", "queue_entered", "queue_stay_ended", "copy_outcome",
	"group_created", "group_replaced", "group_removed", "group_merged", "settings_changed", "jump",
	"workflow_created", "attempt_started", "run_cancel_requested", "run_completed", "job_ready", "job_started",
	"job_cancel_requested", "job_ended", "request_started", "response_received", "background_api_activity", "boundary_snapshot",
	"conflict_evaluated", "group_checks_completed", "check_reported", "job_wait_changed",
}

type contractEventCase struct {
	Kind        string   `json:"kind"`
	FixtureRun  string   `json:"fixture_run"`
	ReaderCheck string   `json:"reader_check"`
	Required    []string `json:"required"`
}

// Fixture descriptors name real replay inputs, not a hand-written output stream.
// cr-events supplies each named run when its input readers and emitter exist.
// The inventory fails by kind while a descriptor, emitted event or reader is absent.
type eventFixtureRun struct {
	EmitterArgs []string `json:"emitter_args"`
	ReaderArgs  []string `json:"reader_args"`
}

type emittedFixture struct {
	Directory  string
	Records    []map[string]json.RawMessage
	ReaderArgs []string
	Stream     string
	Err        error
}

var eventInventoryBuildDir string

var eventInventoryReader = sync.OnceValues(func() (string, error) { return buildInventoryCommand("legion-sim-events") })
var eventInventoryEmitter = sync.OnceValues(func() (string, error) { return buildInventoryCommand("legion-sim") })

func buildInventoryCommand(name string) (string, error) {
	binary := filepath.Join(eventInventoryBuildDir, name)
	args := []string{"build", "-p=1", "-o", binary}
	if name == "legion-sim" {
		// Label the controlled fixture build explicitly. This is a test link-time identity,
		// not a production flag that bypasses dirty/unknown revision refusal.
		args = append(args, "-ldflags", "-X main.linkedSimulatorCommit=fixture")
	}
	command := exec.Command("go", append(args, "./cmd/"+name)...)
	command.Dir = filepath.Join("..", "..", "..", "..")
	if out, err := command.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build ./cmd/%s: %w\n%s", name, err, out)
	}
	return binary, nil
}

// Follow cmd/legion-sim's build-once binary pattern, with the same TMPDIR-owned
// lifetime. A build error is returned to every kind, not a package-wide fatal.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "capacity-events-inventory-build-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	eventInventoryBuildDir = dir
	code := m.Run()
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	os.Exit(code)
}

func TestEveryContractEventKindIsEmittedAndRead(t *testing.T) {
	data, err := os.ReadFile("testdata/contract-inventory.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []contractEventCase
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	byKind := make(map[string]contractEventCase)
	for _, row := range rows {
		if _, exists := byKind[row.Kind]; exists {
			t.Errorf("%s: duplicate event inventory row", row.Kind)
		}
		if !slices.Contains(contractEventKinds, row.Kind) {
			t.Errorf("%s: no kind in event-contract v11", row.Kind)
		}
		byKind[row.Kind] = row
	}
	reader, buildErr := eventInventoryReader()
	fixtures := make(map[string]emittedFixture)
	parent := t // Cached fixture outputs outlive each kind's subtest.
	for _, kind := range contractEventKinds {
		t.Run(kind, func(t *testing.T) {
			row, ok := byKind[kind]
			if !ok {
				t.Errorf("%s: no emitting fixture run and standalone-reader required-payload check", kind)
				return
			}
			if row.FixtureRun == "" || row.ReaderCheck == "" || len(row.Required) == 0 {
				t.Errorf("%s: incomplete fixture/reader row: %+v", kind, row)
				return
			}
			if buildErr != nil {
				t.Errorf("%s: standalone reader cannot check %s: %v", kind, row.ReaderCheck, buildErr)
			}
			fixture, exists := fixtures[row.FixtureRun]
			if !exists {
				fixture = emitInventoryFixture(parent, row.FixtureRun, reader, buildErr)
				fixtures[row.FixtureRun] = fixture
			}
			if fixture.Err != nil {
				t.Errorf("%s: fixture run %s has no independently read emission: %v", kind, row.FixtureRun, fixture.Err)
				return
			}
			index := -1
			for i, record := range fixture.Records {
				var emittedKind string
				_ = json.Unmarshal(record["kind"], &emittedKind)
				if emittedKind == kind {
					index = i
					break
				}
			}
			if index < 0 {
				t.Errorf("%s: real fixture run %s emitted no event of this kind", kind, row.FixtureRun)
				return
			}
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(fixture.Records[index]["payload"], &payload); err != nil || payload == nil {
				t.Errorf("%s: no object payload: %v", kind, err)
				return
			}
			for _, field := range row.Required {
				// A dotted field checks the contents of a source identity object as well as
				// its top-level presence. Each mutant removes only that one member.
				original := fixture.Records[index]["payload"]
				changed, err := withoutInventoryField(original, strings.Split(field, "."))
				if err != nil {
					t.Errorf("%s fixture %s: required payload %s absent (%s): %v", kind, row.FixtureRun, field, row.ReaderCheck, err)
					continue
				}
				path := filepath.Join(t.TempDir(), "missing-"+field+".jsonl")
				if err := writeMutatedStream(path, fixture.Records, index, changed); err != nil {
					t.Fatal(err)
				}
				args := append(append([]string{"validate"}, fixture.ReaderArgs...), path)
				command := exec.Command(reader, args...)
				command.Dir = fixture.Directory
				out, err := command.CombinedOutput()
				if err == nil {
					t.Errorf("%s: standalone reader accepted missing %s (%s)", kind, field, row.ReaderCheck)
				} else if !bytes.Contains(out, []byte(field)) && !bytes.Contains(out, []byte(kind)) {
					t.Errorf("%s: refusal did not identify missing payload %s: %s", kind, field, out)
				}
			}
		})
	}
	for _, kind := range []string{"flake_introduced", "flake_fixed", "flake_failure"} {
		t.Run(kind, func(t *testing.T) {
			t.Errorf("cr-flakes: %s parameters, per-job failures and drawn-fix producer input are not collected; v19 row is not a passing existing-model fixture", kind)
		})
	}
	for _, gate := range []string{"cr-repos declared repository pools and coverage", "cr-heldout fit-set and decision evidence", "cr-required-checks collected manifest"} {
		t.Run(gate, func(t *testing.T) { t.Errorf("%s: required producer input is not collected", gate) })
	}
}

func emitInventoryFixture(t *testing.T, name, reader string, readerErr error) emittedFixture {
	t.Helper()
	directory, err := filepath.Abs(filepath.Join("testdata", "runs", name))
	if err != nil {
		return emittedFixture{Err: err}
	}
	data, err := os.ReadFile(filepath.Join(directory, "run.json"))
	if err != nil {
		return emittedFixture{Err: fmt.Errorf("emitting fixture descriptor: %w", err)}
	}
	var run eventFixtureRun
	if err := json.Unmarshal(data, &run); err != nil {
		return emittedFixture{Err: err}
	}
	if len(run.EmitterArgs) < 2 || run.EmitterArgs[0] != "capacity" || run.EmitterArgs[1] != "run" || len(run.ReaderArgs) == 0 {
		return emittedFixture{Err: fmt.Errorf("%s must run legion-sim capacity run and independently validate its inputs", name)}
	}
	if readerErr != nil {
		return emittedFixture{Err: readerErr}
	}
	emitter, err := eventInventoryEmitter()
	if err != nil {
		return emittedFixture{Err: err}
	}
	scratch := t.TempDir()
	eventsDir := filepath.Join(scratch, "events")
	expand := func(args []string) []string {
		out := make([]string, len(args))
		for i, arg := range args {
			out[i] = strings.ReplaceAll(arg, "{{scratch}}", scratch)
		}
		return out
	}
	args := append(expand(run.EmitterArgs), "--events-dir", eventsDir)
	command := exec.Command(emitter, args...)
	command.Dir = directory
	if out, err := command.CombinedOutput(); err != nil {
		return emittedFixture{Err: fmt.Errorf("fixture emitter: %w\n%s", err, out)}
	}
	streams, err := filepath.Glob(filepath.Join(eventsDir, "*.jsonl"))
	if err != nil || len(streams) != 1 {
		return emittedFixture{Err: fmt.Errorf("%s wrote %d streams, want its one seed/scenario: %v", name, len(streams), err)}
	}
	readerArgs := expand(run.ReaderArgs)
	for i := range readerArgs {
		readerArgs[i] = strings.ReplaceAll(readerArgs[i], "{{stream-report}}", strings.TrimSuffix(streams[0], ".jsonl")+".report.json")
	}
	command = exec.Command(reader, append(append([]string{"validate"}, readerArgs...), streams[0])...)
	command.Dir = directory
	if out, err := command.CombinedOutput(); err != nil {
		return emittedFixture{Err: fmt.Errorf("positive emitted stream refused: %w\n%s", err, out)}
	}
	file, err := os.Open(streams[0])
	if err != nil {
		return emittedFixture{Err: err}
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var records []map[string]json.RawMessage
	for scanner.Scan() {
		var record map[string]json.RawMessage
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			return emittedFixture{Err: err}
		}
		var kind string
		_ = json.Unmarshal(record["kind"], &kind)
		if kind != "" && !slices.Contains(contractEventKinds, kind) {
			t.Errorf("emitted kind %s has no event-contract inventory row", kind)
		}
		records = append(records, record)
	}
	if err := scanner.Err(); err != nil {
		return emittedFixture{Err: err}
	}
	return emittedFixture{Directory: directory, Records: records, ReaderArgs: readerArgs, Stream: streams[0]}
}

func writeMutatedStream(path string, records []map[string]json.RawMessage, index int, payload json.RawMessage) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(file)
	for i, record := range records {
		copy := make(map[string]json.RawMessage, len(record))
		for key, value := range record {
			copy[key] = value
		}
		if i == index {
			copy["payload"] = payload
		}
		if err := encoder.Encode(copy); err != nil {
			_ = file.Close()
			return err
		}
	}
	return file.Close()
}

func withoutInventoryField(data json.RawMessage, parts []string) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil || m == nil {
		return nil, fmt.Errorf("source identity is not an object")
	}
	key := parts[0]
	child, ok := m[key]
	if !ok {
		return nil, fmt.Errorf("member %s is missing", key)
	}
	if len(parts) == 1 {
		delete(m, key)
	} else {
		changed, err := withoutInventoryField(child, parts[1:])
		if err != nil {
			return nil, err
		}
		m[key] = changed
	}
	return json.Marshal(m)
}
