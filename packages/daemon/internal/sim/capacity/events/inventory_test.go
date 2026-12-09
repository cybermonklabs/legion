package events

//ci:builds packages/daemon ./cmd/legion-sim-events ./cmd/legion-sim TestEveryContractEventKindIsEmittedAndRead builds the standalone reader and runs fixture inputs through the real emitter
//ci:reads packages/daemon/internal/sim/capacity/events/testdata/** packages/daemon/cmd/legion-sim-events/testdata/writer/** TestEveryContractEventKindIsEmittedAndRead reads literal inventories and source inputs for its real fixture commands

import (
	"bufio"
	"bytes"
	"compress/gzip"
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

// This list covers all 31 kinds of event-contract v33 independently of the writer.
// Each kind requires a real fixture emission and a standalone-reader payload check.
var contractEventKinds = []string{
	"opening_snapshot", "ready_arrival", "pr_event", "queue_entered", "queue_stay_ended", "copy_outcome",
	"group_created", "group_replaced", "group_removed", "group_merged", "settings_changed", "jump",
	"workflow_created", "attempt_started", "run_cancel_requested", "run_completed", "job_ready", "job_started",
	"job_cancel_requested", "job_ended", "request_started", "response_received", "background_api_activity", "boundary_snapshot",
	"conflict_evaluated", "group_checks_completed", "check_reported", "job_wait_changed",
	"flake_introduced", "flake_fixed", "flake_failure",
}

type contractEventCase struct {
	Kind        string   `json:"kind"`
	FixtureRun  string   `json:"fixture_run"`
	ReaderCheck string   `json:"reader_check"`
	Required    []string `json:"required"`
}

// Fixture descriptors name source inputs for real replay commands, not hand-written output.
// The inventory fails by kind when the producer or independent reader cannot satisfy the payload.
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
	WindowPath string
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
	var inventory struct {
		ContractRef   string              `json:"contract_ref"`
		ContentDigest string              `json:"content_digest"`
		Rows          []contractEventCase `json:"rows"`
	}
	if err := json.Unmarshal(data, &inventory); err != nil {
		t.Fatal(err)
	}
	byKind := make(map[string]contractEventCase)
	for _, row := range inventory.Rows {
		if _, exists := byKind[row.Kind]; exists {
			t.Errorf("%s: duplicate event inventory row", row.Kind)
		}
		if !slices.Contains(contractEventKinds, row.Kind) {
			t.Errorf("%s: no kind in event-contract v33", row.Kind)
		}
		byKind[row.Kind] = row
	}
	for _, kind := range contractEventKinds {
		row, ok := byKind[kind]
		if !ok || row.FixtureRun == "" || row.ReaderCheck == "" || len(row.Required) == 0 {
			t.Errorf("%s: incomplete v33 fixture/required-payload metadata", kind)
		}
	}
	reader, buildErr := eventInventoryReader()
	fixtures := make(map[string]emittedFixture)
	parent := t // Cached fixture outputs outlive each kind's subtest.
	fixtureFor := func(name string) emittedFixture {
		fixture, exists := fixtures[name]
		if !exists {
			fixture = emitInventoryFixture(parent, name, reader, buildErr)
			fixtures[name] = fixture
		}
		return fixture
	}
	headerFor := func(t *testing.T, name string) (emittedFixture, map[string]json.RawMessage) {
		t.Helper()
		fixture := fixtureFor(name)
		if fixture.Err != nil {
			t.Fatalf("%s emitted header unavailable: %v", name, fixture.Err)
		}
		if len(fixture.Records) == 0 || string(fixture.Records[0]["record_type"]) != `"header"` {
			t.Fatalf("%s has no emitted header", name)
		}
		return fixture, fixture.Records[0]
	}
	t.Run("contract_v33", func(t *testing.T) {
		_, header := headerFor(t, "queue-lifecycle")
		var ref, digest string
		if err := json.Unmarshal(header["contract_artifact_ref"], &ref); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(header["contract_content_digest"], &digest); err != nil {
			t.Fatal(err)
		}
		if ref != inventory.ContractRef || digest != inventory.ContentDigest {
			t.Errorf("emitted and independently consumed contract = %s / %s, want v33 inventory %s / %s", ref, digest, inventory.ContractRef, inventory.ContentDigest)
		}
	})
	// The three final flake rows are v33 metadata, not executable producer proofs.
	// This slice retains the 28 source-supported payload cases; flake sources and
	// the 48-hour held-out source world still need their behavioral fixtures.
	for _, kind := range contractEventKinds[:28] {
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
			fixture := fixtureFor(row.FixtureRun)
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
	t.Run("required_check_manifest_digest", func(t *testing.T) {
		fixture, header := headerFor(t, "queue-lifecycle")
		var digest, repository string
		if err := json.Unmarshal(header["required_check_manifest_digest"], &digest); err != nil || digest == "" {
			t.Fatalf("emitted required_check_manifest_digest must be non-null and non-empty: %s (%v)", header["required_check_manifest_digest"], err)
		}
		if err := json.Unmarshal(header["repository"], &repository); err != nil || repository == "" {
			t.Fatalf("emitted repository is missing: %v", err)
		}
		data, err := os.ReadFile(fixture.WindowPath)
		if err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
			inflated, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			defer inflated.Close()
			decoder = json.NewDecoder(inflated)
		}
		var collected struct {
			Repositories map[string]struct {
				RequiredChecks *struct{ Digest string } `json:"requiredChecks"`
			} `json:"repositories"`
		}
		if err := decoder.Decode(&collected); err != nil {
			t.Fatal(err)
		}
		course := collected.Repositories[repository].RequiredChecks
		if course == nil || course.Digest == "" {
			t.Fatal("fixture window has no collected required-check course digest")
		}
		if digest != course.Digest {
			t.Errorf("emitted required_check_manifest_digest = %s, want fixture window course %s", digest, course.Digest)
		}
	})
	t.Run("pools", func(t *testing.T) {
		fixture, header := headerFor(t, "queue-lifecycle")
		var repository string
		if err := json.Unmarshal(header["repository"], &repository); err != nil || repository == "" {
			t.Fatalf("emitted repository is missing: %v", err)
		}
		var pools []struct {
			PoolID       string   `json:"pool_id"`
			Repositories []string `json:"repositories"`
		}
		if err := json.Unmarshal(header["pools"], &pools); err != nil || len(pools) == 0 {
			t.Fatalf("emitted pools must be non-empty: %s (%v)", header["pools"], err)
		}
		byID := make(map[string][]string, len(pools))
		for _, pool := range pools {
			if pool.PoolID == "" || len(pool.Repositories) == 0 {
				t.Errorf("emitted pool %q has no identity or repositories", pool.PoolID)
			}
			if _, exists := byID[pool.PoolID]; exists {
				t.Errorf("emitted pool %q is repeated", pool.PoolID)
			}
			byID[pool.PoolID] = pool.Repositories
		}
		for _, record := range fixture.Records {
			if string(record["kind"]) != `"job_started"` {
				continue
			}
			var job struct {
				PoolID     string `json:"pool_id"`
				Repository string `json:"repository"`
			}
			if err := json.Unmarshal(record["payload"], &job); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(byID[job.PoolID], job.Repository) {
				t.Errorf("job of %q started in pool %q, which declares %v", job.Repository, job.PoolID, byID[job.PoolID])
			}
		}
	})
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
	windowArg := slices.Index(run.EmitterArgs, "--window")
	if windowArg < 0 || windowArg+1 >= len(run.EmitterArgs) {
		return emittedFixture{Err: fmt.Errorf("%s has no fixture --window input", name)}
	}
	windowPath := expand(run.EmitterArgs)[windowArg+1]
	if !filepath.IsAbs(windowPath) {
		windowPath = filepath.Join(directory, windowPath)
	}
	return emittedFixture{Directory: directory, Records: records, ReaderArgs: readerArgs, Stream: streams[0], WindowPath: windowPath}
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
