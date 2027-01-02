package builder

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	fixtureEngineHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	fixtureCommit     = "1234567890abcdef1234567890abcdef12345678"
	fixtureGeneration = "14ce0d88-4e74-4c90-90d8-fba4fe83e369"
	fixtureParent     = "5b847aab-870b-4af7-b0ab-f19267dffcc8"
)

const fixtureEngine = `#!/bin/sh
set -eu
[ -z "${CODEGRAPH_INHERITED_TEST+x}${CODEGRAPH_SHARED_DIR+x}${NODE_OPTIONS+x}" ]
[ "${CODEGRAPH_VALUE_REFS:-}" = 0 ]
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
		if test.lastDigit == "2" && !strings.Contains(err.Error(), "database could not be sealed") {
			t.Errorf("normal build failure discarded the engine diagnostic: %v", err)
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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	}
}

func writeReleaseFixture(t *testing.T, maliciousName string) []byte {
	t.Helper()
	return writeReleaseFixtureWithRuntime(t, maliciousName, fixtureEngine)
}

func writeReleaseFixtureWithRuntime(t *testing.T, maliciousName, runtime string) []byte {
	t.Helper()
	var compressed bytes.Buffer
	zip := gzip.NewWriter(&compressed)
	archive := tar.NewWriter(zip)
	items := []struct {
		name, data string
		mode       int64
	}{
		{"codegraph-linux-x64/bin/codegraph", "#!/bin/sh\nbase=$(cd \"$(dirname \"$0\")/..\" && pwd)\nexec \"$base/node\" \"$base\" \"$@\"\n", 0755},
		{"codegraph-linux-x64/node", runtime, 0755},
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
