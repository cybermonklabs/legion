package builder

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

func TestUpdatePublishesOnlyCompleteParserTrace(t *testing.T) {
	const footer = "\x00codegraph-parse-complete "
	const emptyHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	const emptyReceipt = footer + "0 " + emptyHash + "\n"
	const records = "src/café.ts\nsrc/with\\nline.ts\n"
	const jobName = "example-update"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(records)))
	recordReceipt := fmt.Sprintf("%s%d %s\n", footer, len(records), digest)
	largeRecords := strings.Repeat(records, 10000)
	largeReceipt := fmt.Sprintf("%s%d %x\n", footer, len(largeRecords), sha256.Sum256([]byte(largeRecords)))
	for _, tc := range []struct {
		name, trace, diagnostic string
		valid, appendAfterBuild bool
	}{
		{name: "empty_without_footer"},
		{name: "records_without_footer", trace: records},
		{name: "malformed_footer", trace: footer + "+0 " + emptyHash + "\n"},
		{name: "uppercase_digest", trace: footer + "0 " + strings.ToUpper(emptyHash) + "\n"},
		{name: "wrong_byte_count", trace: records + fmt.Sprintf("%s%d %s\n", footer, len([]rune(records)), digest)},
		{name: "wrong_digest", trace: records + fmt.Sprintf("%s%d %s\n", footer, len(records), emptyHash)},
		{name: "wrong_order", trace: "src/with\\nline.ts\nsrc/café.ts\n" + recordReceipt},
		{name: "missing_final_newline", trace: strings.TrimSuffix(emptyReceipt, "\n")},
		{name: "trailing_bytes", trace: emptyReceipt + "unexpected\n"},
		{name: "trailing_footer", trace: emptyReceipt + emptyReceipt},
		{name: "trailing_footer_with_matching_digest", trace: emptyReceipt + fmt.Sprintf("%s%d %x\n", footer, len(emptyReceipt), sha256.Sum256([]byte(emptyReceipt)))},
		{name: "trailing_bytes_after_engine_exit", trace: emptyReceipt, appendAfterBuild: true},
		{name: "stderr_reports_incomplete", trace: emptyReceipt, diagnostic: "CODEGRAPH_TRACE_PARSE is incomplete"},
		{name: "valid_empty", trace: emptyReceipt, valid: true},
		{name: "valid_records", trace: records + recordReceipt, valid: true},
		{name: "valid_multichunk_records", trace: largeRecords + largeReceipt, valid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, store := newPublicationStore(t)
			engine := publicationEngine()
			base := publishFixture(t, store, publicationWest, publicationEntry(1, 1, fake.now()), "parent base")
			entry := publicationEntry(2, 2, fake.now())
			entry.Parent = &base.Generation
			j := testBuildJob(jobspec.Update)
			b := jobStorage{store: store, request: Request{
				Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: engine, Run: "cgb-update-2", RunSequence: 2,
			}, stderr: io.Discard}
			scratch := t.TempDir()
			launcher := filepath.Join(scratch, "codegraph")
			const cli = `#!/bin/sh
set -eu
[ "$1" = base ] && [ "$2" = update ] && [ "$5" = --parent ]
store=$(sed -n 's/.*"store":"\([^"]*\)".*/\1/p' "$CODEGRAPH_SHARED_CONFIG")
dir="$store/$4/bases/$8"
mkdir -p "$dir"
printf 'sealed database\n' > "$dir/codegraph.db"
chmod 400 "$dir/codegraph.db"
: > "$dir/lease"
cat "$0.trace" >> "$CODEGRAPH_TRACE_PARSE"
cat "$0.diagnostic" >&2
printf '%s\n' '{"write_bytes":24332}' >&2
printf '%s' "${CODEGRAPH_TRACE_PARSE_COMPLETE:-}" > "$0.complete"
cp "$0.manifest" "$dir/manifest.json"
cat "$dir/manifest.json"
`
			manifest := fmt.Sprintf(`{"repo":%q,"repositoryId":%d,"generation":%q,"parent":%q,"commit":%q,"tree":%q,"engine":%s,"extractionInputs":[],"resolutionInputs":[],"files":[]}`,
				publicationRepo, publicationRepositoryID, entry.Generation, base.Generation, entry.Commit, entry.Tree, publicationEngineJSON)
			for path, body := range map[string]string{launcher: cli, launcher + ".trace": tc.trace, launcher + ".manifest": manifest, launcher + ".diagnostic": tc.diagnostic + "\n"} {
				if err := os.WriteFile(path, []byte(body), 0700); err != nil {
					t.Fatal(err)
				}
			}
			tracePath := filepath.Join(scratch, "parser-trace")
			cg := Codegraph{launcher: launcher, workDir: scratch}
			out, err := cg.Build(t.Context(), BuildInputs{
				Store: filepath.Join(scratch, "store"), SourceClone: scratch, Repo: publicationRepo,
				RepositoryID: publicationRepositoryID, Branch: "trunk", Commit: entry.Commit,
				Parent: base.Generation, Generation: entry.Generation, TracePath: tracePath,
			})
			requested, readErr := os.ReadFile(launcher + ".complete")
			if readErr != nil {
				t.Fatalf("stub CLI did not finish emitting trace: %v (build error: %v)", readErr, err)
			}
			if tc.appendAfterBuild {
				if err != nil {
					t.Fatalf("engine did not finish before the trace was changed: %v", err)
				}
				if err := os.WriteFile(tracePath, []byte(tc.trace+"late record\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err == nil {
				if out.WriteBytes == nil || *out.WriteBytes != 24332 {
					t.Fatalf("update write bytes = %v, want 24332", out.WriteBytes)
				}
				var prepared preparedBuild
				prepared, err = b.compress(t.Context(), j, out, tracePath, entry.Tree)
				if err == nil {
					defer prepared.generation.Close()
					result, _, publishErr := b.publish(t.Context(), publicationWest, jobName, fixturePodUID, prepared)
					if publishErr != nil || result.Result != "ok" || result.Entry != entry.Generation {
						t.Fatalf("publish update = %+v, %v", result, publishErr)
					}
				}
			}
			name, nameErr := codegraphbases.ParseTraceObjectName(publicationRepo, publicationRepositoryID, engine.Hash, jobName, fixturePodUID)
			if nameErr != nil {
				t.Fatal(nameErr)
			}
			object, uploaded := fake.object(publicationWest, name)
			index := readPublicationIndex(t, store, publicationWest, engine)
			if !tc.valid {
				if err == nil || !strings.Contains(err.Error(), "parser trace") || uploaded || len(index.Entries) != 1 {
					t.Fatalf("invalid parser trace: update error=%v, trace uploaded=%v (%d compressed bytes), indexed generations=%d", err, uploaded, len(object.body), len(index.Entries))
				}
				if tc.diagnostic == "" && !strings.Contains(err.Error(), "UNKNOWN:") {
					t.Fatalf("invalid parser trace was not marked UNKNOWN: %v", err)
				}
				return
			}
			if err != nil || string(requested) != "1" || !uploaded || len(index.Entries) != 2 {
				t.Fatalf("valid parser trace: update error=%v, opted in=%q, trace uploaded=%v, indexed generations=%d", err, requested, uploaded, len(index.Entries))
			}
			decoder := exec.CommandContext(t.Context(), "zstd", "-q", "-d", "-c")
			decoder.Stdin = bytes.NewReader(object.body)
			if got, err := decoder.Output(); err != nil || string(got) != tc.trace {
				t.Fatalf("published parser trace differs from engine output: got %d bytes, want %d bytes, decompression error=%v", len(got), len(tc.trace), err)
			}
		})
	}
}

func TestTraceCompressionRetainsFooterWhenNativeCompressorExitsEarly(t *testing.T) {
	zstd, err := exec.LookPath("zstd")
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	if err := os.WriteFile(filepath.Join(scratch, "zstd"), []byte("#!/bin/sh\nexec 0<&-\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", scratch+string(os.PathListSeparator)+os.Getenv("PATH"))
	trace := filepath.Join(scratch, "trace")
	target := trace + ".zst"
	const footer = "\x00codegraph-parse-complete 0 e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\n"
	if err := os.WriteFile(trace, []byte(footer), 0600); err != nil {
		t.Fatal(err)
	}
	if err := compressParseTrace(t.Context(), trace, target); err != nil {
		t.Fatal(err)
	}
	got, err := exec.CommandContext(t.Context(), zstd, "-q", "-d", "-c", target).CombinedOutput()
	if err != nil || string(got) != footer {
		t.Fatalf("compressed trace lost the footer: output=%q, error=%v", got, err)
	}
}

func TestParseTraceVerifierAcceptsEverySplitPoint(t *testing.T) {
	const records = "bad.ts\n"
	trace := fmt.Sprintf("%s\x00codegraph-parse-complete 7 %x\n", records, sha256.Sum256([]byte(records)))
	for split := 0; split <= len(trace); split++ {
		verifier := &parseTraceVerifier{digest: sha256.New()}
		if _, err := io.WriteString(verifier, trace[:split]); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(verifier, trace[split:]); err != nil {
			t.Fatal(err)
		}
		if err := verifier.verify(); err != nil {
			t.Fatalf("split after byte %d: %v", split, err)
		}
	}
}
