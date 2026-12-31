package builder

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

// boundaryEngine is pipelineEngine with the engine's outputs left to the test. In the Job's
// scratch directory the test leaves engine-manifest.json (the sealed manifest) and may leave
// engine-report (stdout in place of the sealed manifest), engine-stderr-lines (stderr),
// engine-phases (the phase trace in place of one parse pair) and engine-exit (the exit status in
// place of 0). With exit status 4 the engine seals nothing, as a failed invariant check does.
const boundaryEngine = `#!/bin/sh
set -eu
work=$(dirname "$(dirname "$1")")
shift
if [ "$2" = engine-id ]; then
  printf '%s\n' '{"engine":{"cli":"fixture"},"hash":"` + fixtureEngineHash + `"}'
  exit
fi
[ "$2" = build ] && [ "$#" = 8 ]
if [ -f "$work/engine-phases" ]; then
  cat "$work/engine-phases" >> "$CODEGRAPH_TRACE_SHARED_PHASES"
else
  printf '%s\n' '{"event":"start","phase":"parse","wallMs":0}' '{"phase":"parse","wallMs":5}' >> "$CODEGRAPH_TRACE_SHARED_PHASES"
fi
status=0
if [ -f "$work/engine-exit" ]; then status=$(cat "$work/engine-exit"); fi
if [ "$status" != 4 ]; then
  store=$(sed -n 's/.*"store":"\([^"]*\)".*/\1/p' "$CODEGRAPH_SHARED_CONFIG")
  dir="$store/$4/bases/$8"
  mkdir -p "$dir"
  printf 'sealed data\n' > "$dir/codegraph.db"
  chmod 400 "$dir/codegraph.db"
  : > "$dir/lease"
  cp "$work/engine-manifest.json" "$dir/manifest.json"
fi
if [ -f "$work/engine-report" ]; then cat "$work/engine-report"; else cat "$work/engine-manifest.json"; fi
if [ -f "$work/engine-stderr-lines" ]; then cat "$work/engine-stderr-lines" >&2; fi
exit "$status"
`

// boundaryManifest is the sealed manifest of p's build with the raw JSON members repositoryID and
// files in place of the right ones.
func boundaryManifest(p *pipelineFixture, repositoryID, files string) string {
	return fmt.Sprintf(`{"repo":%q,"repositoryId":%s,"generation":%q,"parent":null,"commit":%q,"tree":%q,"engine":%s,"extractionInputs":[],"resolutionInputs":[],"files":%s}`+"\n",
		fixtureRepo, repositoryID, p.generation, p.job.request.Commit, strings.Repeat("b", 40), publicationEngineJSON, files)
}

// newBoundaryFixture is a full build Job whose engine is boundaryEngine and writes the outputs
// that outputs names for the fixture.
func newBoundaryFixture(t *testing.T, outputs func(*pipelineFixture) map[string]string) *pipelineFixture {
	t.Helper()
	p := newPipelineFixtureWithEngine(t, boundaryEngine)
	for name, body := range outputs(p) {
		if err := os.WriteFile(filepath.Join(p.scratch, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// boundaryRun is one Job run: its error, which main prints to the pod's stderr, and each text the
// Job writes where ruling 145 forbids engine bytes.
type boundaryRun struct {
	err     error
	result  codegraphbases.RunResult
	outputs map[string]string
}

func runBoundaryJob(t *testing.T, p *pipelineFixture) boundaryRun {
	t.Helper()
	p.job.receiptBuckets = [2]string{publicationWest, publicationCentral}
	var pod bytes.Buffer
	err := p.job.run(t.Context(), p.backend(&pod, nil).operations(jobspec.Full, p.generation, p.job.result.Job, p.job.result.PodUID))
	errText := ""
	if err != nil {
		errText = err.Error()
	}
	if saveErr := p.job.saveReceipts(t.Context(), p.generation, p.store, nil, &pod); saveErr != nil {
		t.Fatal(saveErr)
	}
	name, nameErr := codegraphbases.RunResultObjectName(fixtureRepo, fixtureRepoID, fixtureEngineHash, p.job.result.Job, p.job.result.PodUID)
	if nameErr != nil {
		t.Fatal(nameErr)
	}
	stored, ok := p.fake.object(publicationWest, name)
	if !ok {
		t.Fatalf("no run result at %s", name)
	}
	var result codegraphbases.RunResult
	if err := json.Unmarshal(stored.body, &result); err != nil {
		t.Fatal(err)
	}
	return boundaryRun{err: err, result: result, outputs: map[string]string{
		"the Job's error": errText, "the pod's stderr": pod.String(),
		"the run result's reason": p.job.result.Reason, "the stored run result": string(stored.body),
	}}
}

func (r boundaryRun) refuteBytes(t *testing.T, planted string) {
	t.Helper()
	for name, text := range r.outputs {
		if strings.Contains(text, planted) {
			t.Errorf("%s holds the engine's bytes %q:\n%s", name, planted, text)
		}
	}
}

// Ruling 145: engine output can hold repository paths and source text, so none of its bytes may
// reach the Job's error (main prints it to the pod's stderr), the pod's stderr, the run result's
// reason or the stored run result. Go's JSON decoder copies a number or string it cannot store
// into its error, so each case plants two different values where the builder decodes engine output
// and requires the same reason for both, with neither value in any output.
func TestEngineOutputFailuresHoldNoEngineBytes(t *testing.T) {
	digits := [2]string{"31415926535897932384626433832795028841971693993751", "27182818284590452353602874713526624977572470936999"}
	paths := [2]string{"planted-private-path/src/secret-file.ts", "other-private-path/lib/hidden-module.go"}
	phases := [2]string{"planted-secret-phase", "other-hidden-phase"}
	for _, tc := range []struct {
		name    string
		planted [2]string
		outputs func(p *pipelineFixture, planted string) map[string]string
	}{
		{"write_bytes number overflows int64", digits, func(p *pipelineFixture, planted string) map[string]string {
			return map[string]string{"engine-stderr-lines": `{"write_bytes":` + planted + "}\n"}
		}},
		{"write_bytes is a string", paths, func(p *pipelineFixture, planted string) map[string]string {
			return map[string]string{"engine-stderr-lines": `{"write_bytes":"` + planted + `"}` + "\n"}
		}},
		{"report repositoryId overflows int64", digits, func(p *pipelineFixture, planted string) map[string]string {
			return map[string]string{"engine-report": boundaryManifest(p, planted, "[]")}
		}},
		{"report repositoryId is a string", paths, func(p *pipelineFixture, planted string) map[string]string {
			return map[string]string{"engine-report": boundaryManifest(p, `"`+planted+`"`, "[]")}
		}},
		{"sealed manifest repositoryId overflows int64", digits, func(p *pipelineFixture, planted string) map[string]string {
			return map[string]string{"engine-manifest.json": boundaryManifest(p, planted, "[]"), "engine-report": boundaryManifest(p, "12345", "[]")}
		}},
		{"sealed manifest file list is a path", paths, func(p *pipelineFixture, planted string) map[string]string {
			return map[string]string{"engine-manifest.json": boundaryManifest(p, "12345", `"`+planted+`"`)}
		}},
		{"sealed manifest names a member in two cases", paths, func(p *pipelineFixture, planted string) map[string]string {
			members := `[],"` + planted + `":1,"` + strings.ToUpper(planted) + `":1`
			return map[string]string{"engine-manifest.json": boundaryManifest(p, "12345", members)}
		}},
		{"phase completes without a start", phases, func(p *pipelineFixture, planted string) map[string]string {
			return map[string]string{"engine-phases": `{"phase":"` + planted + `","wallMs":5}` + "\n"}
		}},
		{"phase starts twice", phases, func(p *pipelineFixture, planted string) map[string]string {
			start := `{"event":"start","phase":"` + planted + `","wallMs":0}` + "\n"
			return map[string]string{"engine-phases": start + start}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reasons [2]string
			for i, planted := range tc.planted {
				run := runBoundaryJob(t, newBoundaryFixture(t, func(p *pipelineFixture) map[string]string { return tc.outputs(p, planted) }))
				if run.err == nil {
					t.Fatalf("the Job succeeded with planted engine output %q", planted)
				}
				run.refuteBytes(t, planted)
				if !strings.HasPrefix(tc.name, "phase") && !errors.Is(run.err, ErrEngineOutputMalformed) {
					t.Errorf("error %v, want the typed cause ErrEngineOutputMalformed", run.err)
				}
				reasons[i] = run.result.Reason
			}
			if reasons[0] == "" || reasons[0] != reasons[1] {
				t.Errorf("reasons %q and %q for two planted values, want one fixed reason", reasons[0], reasons[1])
			}
		})
	}
	// Control: the same engine with well-formed output builds and compresses the generation.
	t.Run("well-formed output", func(t *testing.T) {
		p := newBoundaryFixture(t, func(*pipelineFixture) map[string]string {
			return map[string]string{"engine-stderr-lines": `{"write_bytes":24332}` + "\n"}
		})
		var pod bytes.Buffer
		prepared, err := p.backend(&pod, nil).build(t.Context(), p.job, p.generation)
		if err != nil {
			t.Fatalf("build with well-formed engine output: %v", err)
		}
		defer prepared.generation.Close()
		if !strings.Contains(pod.String(), "wrote 24332 bytes") {
			t.Errorf("pod stderr lacks the write_bytes measurement:\n%s", &pod)
		}
	})
}

// The phase receipt writer, the receipt emitter and the parse trace footer check each report a
// failure without the engine's phase name or claimed byte count; those errors become the reason.
func TestEngineEvidenceErrorsHoldNoEngineBytes(t *testing.T) {
	const phase = "planted-secret-phase"
	t.Run("phase receipt write", func(t *testing.T) {
		refused := errors.New("bucket refused the receipt")
		for _, engine := range []bool{true, false} {
			r := &phaseRecorder{now: time.Now, write: func(context.Context, phaseReceipt) error { return refused }}
			err := r.emit(t.Context(), phaseReceipt{Event: "start", Phase: phase, engine: engine}, 0, false)
			// Control: a builder phase's own name stays in the error.
			if !errors.Is(err, refused) || strings.Contains(err.Error(), phase) != !engine {
				t.Errorf("engine=%t: emit error %v, want the refusal and the phase name only for a builder phase", engine, err)
			}
		}
	})
	t.Run("phase receipt emit", func(t *testing.T) {
		refused := errors.New("receipt refused")
		cmd := exec.CommandContext(t.Context(), "sh", "-eu", "-c", `printf '%s\n' "$1" >> "$CODEGRAPH_TRACE_SHARED_PHASES"`,
			"trace-fixture", `{"event":"start","phase":"`+phase+`","wallMs":0}`)
		_, traceErr := runTracedEngine(t.Context(), cmd, filepath.Join(t.TempDir(), "trace"), func(context.Context, enginePhase) error { return refused })
		if !errors.Is(traceErr, refused) || strings.Contains(traceErr.Error(), phase) {
			t.Errorf("trace error %v, want the refusal without the engine's phase name", traceErr)
		}
	})
	t.Run("parse trace footer", func(t *testing.T) {
		const records, claimed = "src/a.ts\n", "98765432109876543"
		for _, count := range []string{claimed, fmt.Sprint(len(records))} {
			path := filepath.Join(t.TempDir(), "trace")
			footer := fmt.Sprintf("%s\x00codegraph-parse-complete %s %x\n", records, count, sha256.Sum256([]byte(records)))
			if err := os.WriteFile(path, []byte(footer), 0600); err != nil {
				t.Fatal(err)
			}
			err := compressParseTrace(t.Context(), path, path+".zst")
			if count == claimed && (err == nil || strings.Contains(err.Error(), claimed)) {
				t.Errorf("footer claiming %s bytes: %v, want a failure without the claimed count", claimed, err)
			}
			if count != claimed && err != nil { // control: the true count passes
				t.Errorf("footer with the true count: %v", err)
			}
		}
	})
}

// forkInvariantCodes are the codes that the fork's `codegraph base build|update` prints as
// {"invariant": <code>} with exit status 4, read from sjawhar/codegraph
// ec85bcba8307c049f2f6858b28fe58445a746071: src/bin/codegraph.ts:989-991 prints
// BaseInvariantError.invariant, and every BaseInvariantError is built with one of these literals
// (src/shared/base-invariants.ts:15-52, base-resolution-replay.ts:93-157,
// base-resolution-scope.ts:148-154, base-reuse.ts:67-85, build.ts:179-380, store.ts:143).
var forkInvariantCodes = []string{"dependency_selection", "edge_endpoints", "extraction_context", "manifest_files",
	"nodes_fts", "quick_check", "raw_facts", "resolution_scope"}

// On exit 4 the builder passes on only an invariant code that the pinned engine prints. Any other
// value becomes "unrecognized-" and the first 12 hex digits of its SHA-256 (ruling 145).
func TestInvariantPassesOnlyThePinnedEngineCodes(t *testing.T) {
	const planted = "planted-private-path/src/secret-file.ts"
	for _, reported := range append([]string{planted}, forkInvariantCodes...) {
		t.Run(reported, func(t *testing.T) {
			p := newBoundaryFixture(t, func(*pipelineFixture) map[string]string {
				return map[string]string{"engine-exit": "4", "engine-report": `{"invariant":"` + reported + `"}` + "\n"}
			})
			run := runBoundaryJob(t, p)
			want := reported
			if reported == planted {
				want = fmt.Sprintf("unrecognized-%x", sha256.Sum256([]byte(planted)))[:len("unrecognized-")+12]
				run.refuteBytes(t, planted)
			}
			var invariant *InvariantError
			if !errors.As(run.err, &invariant) || invariant.Invariant != want || run.result.Outcome != "invariant" ||
				!strings.Contains(run.result.Reason, want) {
				t.Errorf("engine invariant %q: error %v, outcome %q, reason %q; want invariant %q", reported, run.err, run.result.Outcome, run.result.Reason, want)
			}
		})
	}
}

// A setting outside the three that the engine reads (ruling 187) can never give the row's engine
// hash, so the run ends with the terminal outcome engine-mismatch (spec: no retry; a person corrects
// the release or its record), not with source, which the scheduler retries with backoff.
func TestUnsupportedEngineSettingIsAnEngineMismatch(t *testing.T) {
	for _, extra := range []string{"", "CODEGRAPH_UNSUPPORTED_SETTING"} {
		t.Run("extra="+extra, func(t *testing.T) {
			p := newPipelineFixture(t)
			settings := maps.Clone(p.job.request.Engine.Settings)
			if extra != "" {
				settings[extra] = "1"
			}
			p.job.request.Engine.Settings = settings
			run := runBoundaryJob(t, p)
			if extra == "" { // control: supported settings reach the engine and no mismatch
				if run.result.Outcome == "engine-mismatch" || len(p.invocations(t)) < 2 {
					t.Errorf("supported settings: outcome %q, %d engine commands", run.result.Outcome, len(p.invocations(t)))
				}
				return
			}
			if !errors.Is(run.err, ErrEngineMismatch) || run.result.Outcome != "engine-mismatch" {
				t.Errorf("unsupported setting: error %v, outcome %q; want engine-mismatch", run.err, run.result.Outcome)
			}
		})
	}
}

// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process
// environment. initialize-index creates a canonical empty index that carries the request's engine
// settings, so it checks them as the build path does (ruling 187) before any storage write.
func TestInitializeIndexRefusesUnsupportedSettingBeforeStorage(t *testing.T) {
	// The three settings of ruling 187.
	supported := map[string]string{"CODEGRAPH_AMBIGUOUS_NAME_CEILING": "64", "CODEGRAPH_PARSE_TIMEOUT_MS": "1000", "CODEGRAPH_VALUE_REFS": "1"}
	for _, extra := range []string{"", "CODEGRAPH_UNSUPPORTED_SETTING"} {
		t.Run("extra="+extra, func(t *testing.T) {
			fake, _ := newPublicationStore(t)
			for _, bucket := range []string{publicationWest, publicationCentral} {
				fake.put(bucket, "v1/bucket-role.json", []byte(`{"role":"production"}`), fake.now())
			}
			var writes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/computeMetadata/v1/") {
					serveBuilderFixtureMetadata(w, r, "example-central")
					return
				}
				if r.Method != http.MethodGet {
					writes.Add(1)
				}
				fake.serve(w, r)
			}))
			defer server.Close()
			t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
			t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
			t.Setenv("POD_JOB_NAME", "example-initialize-index")
			t.Setenv("POD_NAMESPACE", "builds")
			t.Setenv("POD_SERVICE_ACCOUNT", "example-builder")
			t.Setenv("POD_UID", fixturePodUID)
			t.Setenv("CODEGRAPH_BASES_FAULT", "")
			engine := publicationEngine()
			engine.Settings = maps.Clone(supported)
			if extra != "" {
				engine.Settings[extra] = "1"
			}
			production := codegraphbases.BucketPair{"example-west": publicationWest, "example-central": publicationCentral}
			req := Request{
				Repo: publicationRepo, RepositoryID: publicationRepositoryID, Attempt: 1, Engine: engine,
				Run: "00000000-0000-4000-8000-000000000041", DefaultBranch: "main",
				Sources: codegraphbases.Sources{Revision: 1, Sources: []codegraphbases.Source{
					{Repo: publicationRepo, RepositoryID: publicationRepositoryID, DefaultBranch: "main"},
				}},
				Buckets: production, ProductionBuckets: production,
				TestBuckets: codegraphbases.BucketPair{"example-west": "example-test-west", "example-central": "example-test-central"},
			}
			err := Execute(t.Context(), jobspec.InitializeIndex, req, io.Discard)
			_, indexed := fake.object(publicationWest, publicationIndex(engine))
			if extra == "" { // control: the supported settings initialize the index
				if err != nil || !indexed {
					t.Fatalf("supported settings: indexed %t, error %v", indexed, err)
				}
				return
			}
			if err == nil || writes.Load() != 0 || indexed {
				t.Fatalf("unsupported setting: error %v, %d storage writes, indexed %t; want a refusal before any write", err, writes.Load(), indexed)
			}
		})
	}
}
