package builder

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"k8s.io/apimachinery/pkg/api/resource"
)

const (
	fixtureEngineHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	fixtureCommit     = "1234567890abcdef1234567890abcdef12345678"
	fixtureGeneration = "14ce0d88-4e74-4c90-90d8-fba4fe83e369"
	fixtureParent     = "5b847aab-870b-4af7-b0ab-f19267dffcc8"
)

// fixtureEngine stands in for the companion engine's Node runtime. It appends its verb and its
// whole environment to <engine directory>/invocations for each command, for fixtureInvocations.
// Build and update must run with the builder's heap limit in NODE_OPTIONS and engine-id with none.
const fixtureEngine = `#!/bin/sh
set -eu
{ printf 'invocation %s\n' "$3"; env; printf 'end\n'; } >> "$1/../invocations"
[ -z "${CODEGRAPH_INHERITED_TEST+x}${CODEGRAPH_SHARED_DIR+x}" ]
case "$3:${NODE_OPTIONS-unset}" in
  engine-id:unset) ;;
  build:--max-old-space-size=*|update:--max-old-space-size=*)
    case "${NODE_OPTIONS#--max-old-space-size=}" in ''|0*|*[!0-9]*) exit 1 ;; esac ;;
  *) exit 1 ;;
esac
[ -f "$1/lib/fixture-data" ]
shift
[ "$1" = base ]
if [ "$2" = engine-id ]; then
  [ "$#" = 2 ] && [ -z "${CODEGRAPH_SHARED_CONFIG+x}${CODEGRAPH_TRACE_PARSE+x}${CODEGRAPH_TRACE_PARSE_COMPLETE+x}" ]
  printf '%s\n' '{"engine":{"cli":"fixture"},"hash":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}'
  exit
fi
[ "$#" = 8 ] && [ "$3" = --repo ] && [ "$4" = github.com/example/repo ] && [ "$7" = --generation ]
[ "$PWD" = "$(dirname "$CODEGRAPH_SHARED_CONFIG")" ]
case "$2 $5 $6" in
  'build --commit 1234567890abcdef1234567890abcdef12345678')
    [ -z "${CODEGRAPH_TRACE_PARSE_COMPLETE+x}" ]
    parent=null ;;
  'update --parent 5b847aab-870b-4af7-b0ab-f19267dffcc8')
    parent='"5b847aab-870b-4af7-b0ab-f19267dffcc8"'
    [ "$CODEGRAPH_TRACE_PARSE_COMPLETE" = 1 ]
    printf 'changed.ts\n\000codegraph-parse-complete 11 237a5825e67caec38cb35c8357fcb63a0dea80ccb464e40be6e8fc93d106abee\n' >> "$CODEGRAPH_TRACE_PARSE"
    printf '%s\n' '{"write_bytes":24332}' >&2 ;;
  *) exit 1 ;;
esac
store=$(sed -n 's/.*"store":"\([^"]*\)".*/\1/p' "$CODEGRAPH_SHARED_CONFIG")
cp "$CODEGRAPH_SHARED_CONFIG" "$store/seen-config.json"
case "$8" in
  14ce0d88-4e74-4c90-90d8-fba4fe83e369) ;;
  00000000-0000-4000-8000-000000000001) printf '%s\n' '{"invariant":"nodes_fts"}'; exit 4 ;;
  00000000-0000-4000-8000-000000000002) printf '%s\n' 'unstructured failure'; printf '%s\n' 'database could not be sealed' >&2; exit 4 ;;
  00000000-0000-4000-8000-000000000003) printf '%s\n' '{"invariant":"nodes_fts"}'; exit 1 ;;
  00000000-0000-4000-8000-000000000004) printf '%s\n' '{"generation":"14ce0d88-4e74-4c90-90d8-fba4fe83e369"}'; exit 0 ;;
  00000000-0000-4000-8000-000000000005) ;;
  *) exit 1 ;;
esac
dir="$store/github.com/example/repo/bases/$8"
mkdir -p "$dir"
printf 'sealed data\n' > "$dir/codegraph.db"
chmod 400 "$dir/codegraph.db"
: > "$dir/lease"
printf '{"repo":"github.com/example/repo","repositoryId":123456789,"generation":"%s","commit":"1234567890abcdef1234567890abcdef12345678","parent":%s}\n' "$8" "$parent" | tee "$dir/manifest.json"
if [ "$8" = 00000000-0000-4000-8000-000000000005 ]; then
  sed 's/1234567890abcdef1234567890abcdef12345678/2234567890abcdef1234567890abcdef12345678/' "$dir/manifest.json" > "$dir/other-manifest.json"
  mv "$dir/other-manifest.json" "$dir/manifest.json"
fi
`

func TestPrepareEngineChecksBothArchiveDigestsAndEngineIdentity(t *testing.T) {
	t.Setenv("CODEGRAPH_VALUE_REFS", "1")
	t.Setenv("CODEGRAPH_SHARED_CONFIG", "/wrong/config.json")
	t.Setenv("CODEGRAPH_SHARED_DIR", "/wrong/store")
	t.Setenv("CODEGRAPH_TRACE_PARSE", "/wrong/trace")
	t.Setenv("CODEGRAPH_TRACE_PARSE_COMPLETE", "wrong")
	t.Setenv("CODEGRAPH_INHERITED_TEST", "1")
	t.Setenv("NODE_OPTIONS", "--wrong-option")
	archive := writeReleaseFixture(t, "")
	correct := fmt.Sprintf("%x", sha256.Sum256(archive))
	other := strings.Repeat("a", 64)
	for _, test := range []struct {
		name, published, pinned, engine, want string
	}{
		{"matching", correct, correct, fixtureEngineHash, ""},
		{"wrong pinned digest", correct, other, fixtureEngineHash, "pinned"},
		{"wrong published digest", other, correct, fixtureEngineHash, "SHA256SUMS"},
		{"wrong engine identity", correct, correct, other, "engine hash"},
	} {
		t.Run(test.name, func(t *testing.T) {
			in := engineFixtureInputs(t, archive, test.published)
			in.EngineHash, in.ArchiveSHA256 = test.engine, test.pinned
			_, err := PrepareEngine(t.Context(), in)
			if test.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, ErrEngineMismatch) || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("PrepareEngine error = %v, want engine mismatch mentioning %q", err, test.want)
			}
		})
	}
}

func TestPrepareEngineRefusesArchiveTraversal(t *testing.T) {
	archive := writeReleaseFixture(t, "codegraph-linux-x64/../../escaped")
	in := engineFixtureInputs(t, archive, fmt.Sprintf("%x", sha256.Sum256(archive)))
	if _, err := PrepareEngine(t.Context(), in); err == nil {
		t.Fatal("accepted an archive entry outside its bundle")
	}
	if _, err := os.Stat(filepath.Join(in.WorkDir, "escaped")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("escape path: %v", err)
	}
}

// Ruling 187: the builder accepts the three engine settings, and each reaches every engine
// command once, in place of the value that the builder's own environment holds.
func TestEngineSettingsReachEachEngineCommandOnce(t *testing.T) {
	settings := map[string]string{
		"CODEGRAPH_AMBIGUOUS_NAME_CEILING": "37",
		"CODEGRAPH_PARSE_TIMEOUT_MS":       "4321",
		"CODEGRAPH_VALUE_REFS":             "0",
	}
	for name := range settings {
		t.Setenv(name, "ambient-"+name)
	}
	archive := writeReleaseFixture(t, "")
	in := engineFixtureInputs(t, archive, fmt.Sprintf("%x", sha256.Sum256(archive)))
	in.Settings = settings
	cg, err := PrepareEngine(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	full := buildFixtureInputs(t)
	if _, err := cg.Build(t.Context(), full); err != nil {
		t.Fatal(err)
	}
	update := buildFixtureInputs(t)
	update.Parent, update.TracePath = fixtureParent, filepath.Join(t.TempDir(), "parse.trace")
	if _, err := cg.Build(t.Context(), update); err != nil {
		t.Fatal(err)
	}
	var verbs []string
	for _, invocation := range fixtureInvocations(t, filepath.Join(cg.workDir, "invocations")) {
		verbs = append(verbs, invocation.verb)
		for name, value := range settings {
			if got := invocation.values(name); !slices.Equal(got, []string{value}) {
				t.Errorf("codegraph base %s ran with %s = %q, want exactly [%q]", invocation.verb, name, got, value)
			}
		}
	}
	if want := []string{"engine-id", "build", "update"}; !slices.Equal(verbs, want) {
		t.Fatalf("engine commands = %q, want %q", verbs, want)
	}
}

// Ruling 187: "Any other setting is still refused". The refusal comes before the engine
// download; the accepted settings, run the same way, reach the release server.
func TestPrepareEngineRefusesOtherSettingsBeforeDownload(t *testing.T) {
	archive := writeReleaseFixture(t, "")
	published := fmt.Sprintf("%x", sha256.Sum256(archive))
	accepted := map[string]string{
		"CODEGRAPH_AMBIGUOUS_NAME_CEILING": "37", "CODEGRAPH_PARSE_TIMEOUT_MS": "4321", "CODEGRAPH_VALUE_REFS": "0",
	}
	// NODE_OPTIONS and the three pins of the engine's isolates are the builder's alone.
	for _, refused := range []string{"", "PATH", "NODE_OPTIONS", "CODEGRAPH_PARSE_WORKERS", "CODEGRAPH_NO_WATCHDOG", "CODEGRAPH_NO_STORE_WORKER",
		"CODEGRAPH_TRACE_PARSE", "CODEGRAPH_SHARED_CONFIG", "codegraph_value_refs"} {
		name := refused
		if name == "" {
			name = "accepted settings only"
		}
		t.Run(name, func(t *testing.T) {
			in, requests := countedEngineFixtureInputs(t, archive, published)
			in.Settings = maps.Clone(accepted)
			if refused != "" {
				in.Settings[refused] = "/refused/value"
			}
			_, err := PrepareEngine(t.Context(), in)
			if refused == "" {
				if err != nil || requests.Load() == 0 {
					t.Fatalf("accepted settings: PrepareEngine = %v after %d release requests, want success after a download", err, requests.Load())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), strconv.Quote(refused)) {
				t.Fatalf("PrepareEngine with %s = %v, want a refusal that names the setting", refused, err)
			}
			if requests.Load() != 0 {
				t.Fatalf("PrepareEngine sent %d release requests before refusing %s", requests.Load(), refused)
			}
			if entries, err := os.ReadDir(in.WorkDir); err != nil || len(entries) != 0 {
				t.Fatalf("work directory after refusing %s = %v, %v; want it empty", refused, entries, err)
			}
		})
	}
}

// Ruling 191 item 7 and the s4 lead's decision on INFRA-6812: `--max-old-space-size` caps every
// V8 isolate of the engine, and base build and update can run several of them at once. The
// builder pins the engine to one parse worker, no liveness watchdog and no store writer thread,
// and gives each isolate that can then be alive at once an equal share of three quarters of the
// Job's memory limit: the main thread and two parse isolates, because the parse pool starts a
// worker's replacement before the old worker exits. At a 16 GiB limit that share must not be
// less than the old space Node gives an isolate by default. The memory limit is the cgroup v2
// memory.max or the cgroup v1 memory.limit_in_bytes of the Job's group, or the memory limit that
// jobspec renders for the Job when that file is unreadable or sets no limit. engine-id runs with
// none of these settings, and the builder's own values of them never reach the engine.
func TestCodegraphBuildBoundsTheHeapOfEveryIsolate(t *testing.T) {
	// The heap rule below must give the old space that Node v24.22.1 chose, measured under
	// prlimit, for these memory sizes.
	for memory, measuredMiB := range map[int64]int64{3 << 30: 1536, 14 << 30: 2048, 15 << 30: 4096, 16 << 30: 4096} {
		if got := nodeDefaultOldSpaceBytes(memory); got != measuredMiB<<20 {
			t.Fatalf("Node's default old space for %d bytes of memory = %d bytes, measured %d MiB", memory, got, measuredMiB)
		}
	}
	t.Setenv("NODE_OPTIONS", "--wrong-option")
	t.Setenv("CODEGRAPH_PARSE_WORKERS", "7")
	t.Setenv("CODEGRAPH_NO_WATCHDOG", "0")
	t.Setenv("CODEGRAPH_NO_STORE_WORKER", "0")
	const parseWorkers = 1
	// The main thread, and each parse worker with the replacement that overlaps it as they swap.
	const isolates = 1 + 2*parseWorkers
	pins := map[string]string{
		"CODEGRAPH_PARSE_WORKERS": strconv.Itoa(parseWorkers), "CODEGRAPH_NO_WATCHDOG": "1", "CODEGRAPH_NO_STORE_WORKER": "1",
	}
	rendered := resource.MustParse(jobspec.JobMemory)
	jobMemory := rendered.Value()
	const v2, v1 = "0::/kube/builder\n", "0::/\n4:cpu,cpuacct:/other\n2:memory:/kube/builder\n"
	cg := prepareEngineFixture(t)
	invocationsPath := filepath.Join(cg.workDir, "invocations")
	sixteenGiB := 0
	for _, tc := range []struct {
		name, membership, file, body string
		limit                        int64 // the memory limit the bound derives from
	}{
		{"v2 group", v2, "kube/builder/memory.max", "17179869184\n", 16 << 30},
		{"v2 group, not MiB aligned", v2, "kube/builder/memory.max", "5000000007\n", 5000000007},
		{"v1 memory controller", v1, "memory/kube/builder/memory.limit_in_bytes", "6442450944\n", 6 << 30},
		{"v2 max", v2, "kube/builder/memory.max", "max\n", jobMemory},
		{"v2 unreadable", v2, "", "", jobMemory},
		{"v2 zero", v2, "kube/builder/memory.max", "0\n", jobMemory},
		{"v2 not a byte count", v2, "kube/builder/memory.max", "8 GiB\n", jobMemory},
		{"v1 without a limit", v1, "memory/kube/builder/memory.limit_in_bytes", "9223372036854771712\n", jobMemory},
		{"no membership", "", "kube/builder/memory.max", "8589934595\n", jobMemory},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			// The hierarchy roots hold other limits, which the Job's group must not take.
			writeCgroupFile(t, filepath.Join(root, "memory.max"), "1073741824\n")
			writeCgroupFile(t, filepath.Join(root, "memory", "memory.limit_in_bytes"), "2147483648\n")
			if tc.file != "" {
				writeCgroupFile(t, filepath.Join(root, tc.file), tc.body)
			}
			membership := filepath.Join(t.TempDir(), "cgroup")
			writeCgroupFile(t, membership, tc.membership)
			budget := new(big.Int).Div(new(big.Int).Mul(big.NewInt(tc.limit), big.NewInt(3)), big.NewInt(4))
			wantMiB := heapShareMiB(tc.limit, isolates)
			for _, verb := range []string{"build", "update"} {
				in := buildFixtureInputs(t)
				in.cgroupRoot, in.cgroupMembership = root, membership
				if verb == "update" {
					in.Parent, in.TracePath = fixtureParent, filepath.Join(t.TempDir(), "parse.trace")
				}
				if _, err := cg.Build(t.Context(), in); err != nil {
					t.Fatal(err)
				}
				invocations := fixtureInvocations(t, invocationsPath)
				last := invocations[len(invocations)-1]
				if last.verb != verb {
					t.Fatalf("last engine command = %q, want %q", last.verb, verb)
				}
				options := last.values("NODE_OPTIONS")
				if want := "--max-old-space-size=" + strconv.FormatInt(wantMiB, 10); !slices.Equal(options, []string{want}) {
					t.Errorf("codegraph base %s ran with NODE_OPTIONS %q, want exactly [%q]", verb, options, want)
				}
				for name, want := range pins {
					if got := last.values(name); !slices.Equal(got, []string{want}) {
						t.Errorf("codegraph base %s ran with %s %q, want exactly [%q]", verb, name, got, want)
					}
				}
				if len(options) != 1 {
					continue
				}
				mib, err := strconv.ParseInt(strings.TrimPrefix(options[0], "--max-old-space-size="), 10, 64)
				if err != nil {
					t.Errorf("codegraph base %s ran with NODE_OPTIONS %q, not a MiB count", verb, options)
					continue
				}
				// N × X ≤ B ≤ 0.75 × L: the isolates together stay within the budget, and the budget
				// within three quarters of the memory limit.
				all := new(big.Int).Mul(big.NewInt(isolates), big.NewInt(mib<<20))
				threeQuarters := new(big.Int).Mul(big.NewInt(tc.limit), big.NewInt(3))
				if all.Cmp(budget) > 0 || new(big.Int).Mul(budget, big.NewInt(4)).Cmp(threeQuarters) > 0 {
					t.Errorf("codegraph base %s: %d isolates of %d MiB = %s bytes, budget %s bytes, for a memory limit of %d bytes; want N × X ≤ B ≤ 0.75 L",
						verb, isolates, mib, all, budget, tc.limit)
				}
				if tc.limit == 16<<30 {
					sixteenGiB++
					if node := nodeDefaultOldSpaceBytes(tc.limit); mib<<20 < node {
						t.Errorf("codegraph base %s ran with %d MiB for each isolate at a 16 GiB limit, below Node's default old space of %d bytes", verb, mib, node)
					}
				}
			}
		})
	}
	if sixteenGiB == 0 {
		t.Fatal("no case compared the bound at a 16 GiB limit with Node's default old space")
	}
	first := fixtureInvocations(t, invocationsPath)[0]
	if first.verb != "engine-id" {
		t.Fatalf("first engine command = %q, want engine-id", first.verb)
	}
	for _, name := range append(slices.Sorted(maps.Keys(pins)), "NODE_OPTIONS") {
		if got := first.values(name); len(got) != 0 {
			t.Errorf("codegraph base engine-id ran with %s %q, want none", name, got)
		}
	}
}

// nodeDefaultOldSpaceBytes is the old space that Node v24.22.1 (V8 13.6, x64, pointer compression
// off) gives an isolate by default when it may use memory bytes. Node configures V8 with the
// smaller of the total and the cgroup-constrained memory (src/api/environment.cc:210-221). V8
// takes that memory / kPhysicalMemoryToOldGenerationRatio (4) × kHeapLimitMultiplier (the system
// pointer size / 4 = 2) (deps/v8/src/heap/heap.h:303-314, heap.cc:229-244), at most kMaxSize,
// 1024 MiB × kHeapLimitMultiplier, and at least kMinSize, 128 MiB × kHeapLimitMultiplier
// (heap-controller.h:17-18), with kMaxSize doubled when the memory is at least 15 whole GiB
// (heap.cc:291-311). V8 then rounds up to a whole page, which changes no value in these tests.
func nodeDefaultOldSpaceBytes(memory int64) int64 {
	const ratio, multiplier, mebibyte = 4, 2, 1 << 20
	maxSize, minSize := int64(1024*multiplier*mebibyte), int64(128*multiplier*mebibyte)
	if memory/(1<<30) >= 15 {
		maxSize *= 2
	}
	return max(min(memory/ratio*multiplier, maxSize), minSize)
}

func TestCodegraphBuildUsesFreshGenerationAndPrivateSettings(t *testing.T) {
	for _, update := range []bool{false, true} {
		name := "full"
		if update {
			name = "update"
		}
		t.Run(name, func(t *testing.T) {
			cg := prepareEngineFixture(t)
			in := buildFixtureInputs(t)
			if update {
				in.Parent = fixtureParent
				in.TracePath = filepath.Join(t.TempDir(), "parse.trace")
			}
			out, err := cg.Build(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			wantDir := filepath.Join(in.Store, "github.com/example/repo/bases/14ce0d88-4e74-4c90-90d8-fba4fe83e369")
			if out.Generation != fixtureGeneration || out.DatabasePath != filepath.Join(wantDir, "codegraph.db") ||
				out.ManifestPath != filepath.Join(wantDir, "manifest.json") || out.LeasePath != filepath.Join(wantDir, "lease") {
				t.Fatalf("build returned %+v", out)
			}
			if got, err := os.ReadFile(out.DatabasePath); err != nil || string(got) != "sealed data\n" {
				t.Fatalf("database = %q, %v", got, err)
			}
			data, err := os.ReadFile(filepath.Join(in.Store, "seen-config.json"))
			if err != nil {
				t.Fatal(err)
			}
			var config map[string]any
			if err := json.Unmarshal(data, &config); err != nil {
				t.Fatal(err)
			}
			wantConfig, err := json.Marshal(map[string]any{
				"store": in.Store,
				"repositories": []map[string]any{{
					"repo": "github.com/example/repo", "repositoryId": publicationRepositoryID, "defaultBranch": "trunk", "sourceClone": in.SourceClone,
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			gotConfig, err := json.Marshal(config)
			if err != nil || !bytes.Equal(gotConfig, wantConfig) {
				t.Fatalf("configuration = %s, %v; want %s", gotConfig, err, wantConfig)
			}
			if update {
				const expectedTrace = "changed.ts\n\x00codegraph-parse-complete 11 237a5825e67caec38cb35c8357fcb63a0dea80ccb464e40be6e8fc93d106abee\n"
				if got, err := os.ReadFile(in.TracePath); err != nil || string(got) != expectedTrace {
					t.Fatalf("trace = %q, %v", got, err)
				}
				if out.WriteBytes == nil || *out.WriteBytes != 24332 {
					t.Fatalf("write bytes = %v, want 24332", out.WriteBytes)
				}
			} else if out.WriteBytes != nil {
				t.Fatal("full build had unexpected update write bytes")
			}
		})
	}
}

func TestCodegraphBuildClassifiesInvariantOnlyWithItsExitCodeAndReport(t *testing.T) {
	cg := prepareEngineFixture(t)
	for _, test := range []struct {
		lastDigit, invariant string
	}{
		{"1", "nodes_fts"}, {"2", ""}, {"3", ""}, {"4", ""}, {"5", ""},
	} {
		in := buildFixtureInputs(t)
		in.Generation = "00000000-0000-4000-8000-00000000000" + test.lastDigit
		_, err := cg.Build(t.Context(), in)
		if err == nil {
			t.Fatalf("accepted generation %s after failed or inconsistent CLI output", in.Generation)
		}
		var invariant *InvariantError
		if errors.As(err, &invariant) {
			if invariant.Invariant != test.invariant {
				t.Errorf("generation %s: invariant %q, want %q", in.Generation, invariant.Invariant, test.invariant)
			}
		} else if test.invariant != "" {
			t.Errorf("generation %s: %v, want invariant %q", in.Generation, err, test.invariant)
		}
		if test.lastDigit != "2" {
			continue
		}
		// Ruling 145: the diagnostic stays in the typed error and out of its text.
		const diagnostic = "database could not be sealed\n"
		var failure *EngineFailure
		if !errors.As(err, &failure) || failure.Verb != "build" || string(failure.Diagnostic) != diagnostic {
			t.Errorf("normal build failure discarded the engine diagnostic: %#v", err)
		} else if strings.Contains(err.Error(), strings.TrimSpace(diagnostic)) {
			t.Errorf("normal build failure printed the engine diagnostic: %v", err)
		}
	}
}

func TestBuilderCompressionSharesNativeSettingsAndRereadsInput(t *testing.T) {
	bin := t.TempDir()
	compressor := `#!/bin/sh
set -eu
[ "$#" = 4 ] && [ "$1 $3 $4" = '-q -T4 -c' ]
case "$2" in -3|-9|-19) ;; *) exit 1 ;; esac
printf '%s:' "${2#-}"
cat
`
	if err := os.WriteFile(filepath.Join(bin, "zstd"), []byte(compressor), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var streamed bytes.Buffer
	if err := CompressDatabaseStream(t.Context(), strings.NewReader("sample\n"), &streamed); err != nil {
		t.Fatal(err)
	}
	if streamed.String() != "9:sample\n" {
		t.Fatalf("production compressor wrote %q", streamed.String())
	}
	dir := t.TempDir()
	database := filepath.Join(dir, "codegraph.db")
	if err := os.WriteFile(database, []byte("sample\n"), 0600); err != nil {
		t.Fatal(err)
	}
	compressed := filepath.Join(dir, "codegraph.db.zst")
	if err := CompressDatabase(t.Context(), database, compressed); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(compressed); err != nil || string(got) != "9:sample\n" {
		t.Fatalf("file compressor wrote %q, %v", got, err)
	}
	measurements, err := MeasureCompression(t.Context(), database, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(measurements) != 3 {
		t.Fatalf("measured %d levels, want 3", len(measurements))
	}
	for i, want := range []struct {
		level int
		bytes int64
	}{{3, 9}, {9, 9}, {19, 10}} {
		got := measurements[i]
		if got.Level != want.level || got.RawBytes != 7 || got.CompressedBytes != want.bytes || got.Elapsed <= 0 {
			t.Errorf("measurement %d = %+v, want level %d and 7 raw / %d compressed bytes", i, got, want.level, want.bytes)
		}
	}
}

func TestRealCompanionArchiveRuntime(t *testing.T) {
	archive := os.Getenv("CODEGRAPH_BUILDER_TEST_ARCHIVE")
	if archive == "" {
		t.Skip("set CODEGRAPH_BUILDER_TEST_ARCHIVE to a local companion Linux x64 archive")
	}
	version := os.Getenv("CODEGRAPH_BUILDER_TEST_VERSION")
	if version == "" {
		t.Fatal("set CODEGRAPH_BUILDER_TEST_VERSION to the companion release's package version")
	}
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := t.TempDir()
	if err := unpackEngineArchive(t.Context(), f, out); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	for _, tool := range []string{"dirname", "readlink"} {
		p, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(p, filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), filepath.Join(out, "codegraph-linux-x64/bin/codegraph"), "--version")
	cmd.Env = []string{"PATH=" + bin, "HOME=" + t.TempDir()}
	got, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(got), version) {
		t.Fatalf("bundled launcher version = %q, %v; want %s", got, err, version)
	}
}

func prepareEngineFixture(t *testing.T) *Codegraph {
	t.Helper()
	archive := writeReleaseFixture(t, "")
	cg, err := PrepareEngine(t.Context(), engineFixtureInputs(t, archive, fmt.Sprintf("%x", sha256.Sum256(archive))))
	if err != nil {
		t.Fatal(err)
	}
	return cg
}

func buildFixtureInputs(t *testing.T) BuildInputs {
	t.Helper()
	return BuildInputs{
		Store: t.TempDir(), SourceClone: t.TempDir(), Repo: "github.com/example/repo", Branch: "trunk",
		RepositoryID: publicationRepositoryID, Commit: fixtureCommit, Generation: fixtureGeneration,
	}
}

func engineFixtureInputs(t *testing.T, archive []byte, published string) EngineInputs {
	t.Helper()
	in, _ := countedEngineFixtureInputs(t, archive, published)
	return in
}

// countedEngineFixtureInputs also returns the number of requests that reached the release server.
func countedEngineFixtureInputs(t *testing.T, archive []byte, published string) (EngineInputs, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/repositories/releases/download/v99-fixture/codegraph-linux-x64.tar.gz":
			_, _ = w.Write(archive)
		case "/repositories/releases/download/v99-fixture/SHA256SUMS":
			_, _ = fmt.Fprintf(w, "%s  codegraph-linux-arm64.tar.gz\n%s  codegraph-linux-x64.tar.gz\n", strings.Repeat("0", 64), published)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return EngineInputs{
		ReleaseBaseURL: server.URL + "/repositories/releases/download/", Release: "v99-fixture",
		ArchiveSHA256: fmt.Sprintf("%x", sha256.Sum256(archive)), EngineHash: fixtureEngineHash,
		WorkDir: t.TempDir(), Settings: map[string]string{"CODEGRAPH_VALUE_REFS": "0"},
	}, &requests
}

// fixtureInvocation is one engine command as a fixture engine recorded it: the verb after
// `base`, and each NAME=VALUE entry of the command's environment.
type fixtureInvocation struct {
	verb string
	env  []string
}

// values returns the value of each entry for name in the command's environment.
func (i fixtureInvocation) values(name string) []string {
	var values []string
	for _, entry := range i.env {
		if value, ok := strings.CutPrefix(entry, name+"="); ok {
			values = append(values, value)
		}
	}
	return values
}

// fixtureInvocations reads the commands that a fixture engine recorded in path, in order.
func fixtureInvocations(t *testing.T, path string) []fixtureInvocation {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var invocations []fixtureInvocation
	open := false
	for line := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
		switch {
		case !open:
			verb, ok := strings.CutPrefix(line, "invocation ")
			if !ok {
				t.Fatalf("engine record %s has %q where an invocation starts", path, line)
			}
			invocations = append(invocations, fixtureInvocation{verb: verb})
			open = true
		case line == "end":
			open = false
		default:
			last := &invocations[len(invocations)-1]
			last.env = append(last.env, line)
		}
	}
	if open || len(invocations) == 0 {
		t.Fatalf("engine record %s is incomplete: %q", path, data)
	}
	return invocations
}

func writeReleaseFixture(t *testing.T, maliciousName string) []byte {
	t.Helper()
	return writeReleaseArchive(t, fixtureEngine, maliciousName)
}

func writeReleaseFixtureWithRuntime(t *testing.T, maliciousName, runtime string) []byte {
	t.Helper()
	return writeReleaseArchive(t, runtime, maliciousName)
}

// writeReleaseArchive packs engine as the release bundle's Node runtime.
func writeReleaseArchive(t *testing.T, engine, maliciousName string) []byte {
	t.Helper()
	var compressed bytes.Buffer
	zip := gzip.NewWriter(&compressed)
	archive := tar.NewWriter(zip)
	items := []struct {
		name, data string
		mode       int64
	}{
		{"codegraph-linux-x64/bin/codegraph", "#!/bin/sh\nbase=$(cd \"$(dirname \"$0\")/..\" && pwd)\nexec \"$base/node\" \"$base\" \"$@\"\n", 0755},
		{"codegraph-linux-x64/node", engine, 0755},
		{"codegraph-linux-x64/lib/fixture-data", "used by the fixture runtime", 0644},
	}
	if maliciousName != "" {
		items = append(items, struct {
			name, data string
			mode       int64
		}{maliciousName, "outside bundle", 0600})
	}
	for _, item := range items {
		if err := archive.WriteHeader(&tar.Header{Name: item.name, Mode: item.mode, Size: int64(len(item.data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write([]byte(item.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zip.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}
