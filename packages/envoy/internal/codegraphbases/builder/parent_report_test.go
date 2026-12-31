package builder

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

func parentReportEngine(hash, manifest, emptyTraceDigest string) string {
	return `#!/bin/sh
set -eu
shift
if [ "$2" = engine-id ]; then
  printf '%s\n' '{"hash":"` + hash + `"}'
  exit
fi
[ "$2" = update ] && [ "$#" = 8 ] && [ "$5" = --parent ] && [ "$7" = --generation ]
printf '%s\n' '{"event":"start","phase":"parse","wallMs":0}' '{"phase":"parse","wallMs":5}' >> "$CODEGRAPH_TRACE_SHARED_PHASES"
store=$(sed -n 's/.*"store":"\([^"]*\)".*/\1/p' "$CODEGRAPH_SHARED_CONFIG")
[ -f "$store/$4/bases/$6/codegraph.db" ]
dir="$store/$4/bases/$8"
mkdir -p "$dir"
printf 'updated data\n' > "$dir/codegraph.db"
chmod 400 "$dir/codegraph.db"
: > "$dir/lease"
printf '\000codegraph-parse-complete 0 ` + emptyTraceDigest + `\n' >> "$CODEGRAPH_TRACE_PARSE"
printf '%s\n' '` + manifest + `' | sed "s/@GENERATION@/$8/; s/@PARENT@/$6/" > "$dir/manifest.json"
cat "$dir/manifest.json"
`
}

// Rulings 196b item 2, 196d item 2 and 145 through the update Job's real path, with the store
// library reading fake Cloud Storage. West lists a verified parent, or nothing. The first read of
// central's index, which is the parent read, either answers with an index whose decode fails (a
// partial read) or fails with HTTP 403 (an index that cannot be read); later reads, such as the
// publication's, get the stored index. The stored run result names each such read with one typed
// reason line, index-partial or index-unreadable followed by the index object's gs:// name, also
// when the parent installs and the Job publishes: a successful run then has the reason lines alone.
// With no parent, a partial read alone gives parent-missing and an unreadable index gives source.
// The planted text, which the store library copies into its own errors, reaches neither the run
// result, nor the Job's error, which main prints to the pod's stderr, nor the pod's stderr itself.
// Execute has no stdout writer. The same holds for a listed parent whose manifest decode fails
// during the download: that error keeps the region and generation and no manifest bytes.
//
// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process environment.
func TestExecuteUpdateReportsEachPartialOrUnreadableIndexRead(t *testing.T) {
	const job = "example-reporting-update"
	const plantedPath = "src/private/secret-handler.ts"
	const plantedLine = "codegraph: parsed 12 symbols in " + plantedPath
	origin, first, target, _ := sourceFixture(t)
	parentTree := sourceFixtureGit(t, origin, "rev-parse", first+"^{tree}")
	targetTree := sourceFixtureGit(t, origin, "rev-parse", target+"^{tree}")
	bundlePath := filepath.Join(t.TempDir(), "source.bundle")
	sourceFixtureGit(t, origin, "bundle", "create", bundlePath, "refs/heads/requested")
	bundle, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	engine := publicationEngine()
	manifest := fmt.Sprintf(`{"repo":%q,"repositoryId":%d,"generation":"@GENERATION@","parent":"@PARENT@","commit":%q,"tree":%q,"engine":%s,"extractionInputs":[],"resolutionInputs":[],"files":[]}`,
		publicationRepo, publicationRepositoryID, target, targetTree, publicationEngineJSON)
	archive := writeReleaseFixtureWithRuntime(t, "", parentReportEngine(engine.Hash, manifest, fmt.Sprintf("%x", sha256.Sum256(nil))))
	release := engineFixtureInputs(t, archive, fmt.Sprintf("%x", sha256.Sum256(archive)))
	engine.Release = release.Release
	indexName, err := codegraphbases.IndexObjectName(publicationRepo, publicationRepositoryID, engine.Hash)
	if err != nil {
		t.Fatal(err)
	}
	buckets := codegraphbases.BucketPair{"us-west1": publicationWest, "us-central1": publicationCentral}
	plantedTwin := strings.ToUpper(plantedLine[:1]) + plantedLine[1:]
	plantedIndex := fmt.Appendf(nil, `{"engine":{"hash":%q,"release":%q,"settings":{}},"entries":[],"withdrawn":[],"retired":[],%q:1,%q:2}`,
		engine.Hash, engine.Release, plantedLine, plantedTwin)
	for _, tc := range []struct {
		name          string
		westParent    bool
		plantManifest bool
		central       string
		outcome       string
		reason        string
	}{
		{name: "complete reads and a parent", westParent: true},
		{name: "partial central read and a parent", westParent: true, central: "partial", reason: "index-partial"},
		{name: "unreadable central index and a parent", westParent: true, central: "unreadable", reason: "index-unreadable"},
		{name: "complete reads and no parent", outcome: "parent-missing"},
		{name: "partial central read and no parent", central: "partial", outcome: "parent-missing", reason: "index-partial"},
		{name: "unreadable central index and no parent", central: "unreadable", outcome: "source", reason: "index-unreadable"},
		{name: "parent manifest that fails its decode", westParent: true, plantManifest: true, outcome: "source"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			fake, store := newPublicationStore(t)
			for _, bucket := range buckets {
				fake.put(bucket, "v1/bucket-role.json", []byte(`{"role":"test"}`), fake.now())
				if err := store.InitializeIndex(ctx, bucket, publicationRepo, publicationRepositoryID, engine); err != nil {
					t.Fatal(err)
				}
			}
			parent := publicationEntry(1, 1, fake.now())
			parent.Commit, parent.Tree = first, parentTree
			if tc.westParent {
				status, listed, err := store.PublishPreparedGeneration(ctx, publicationWest, publicationRepo, engine, parent, preparePublicationFixture(t, parent, "verified parent database"), nil)
				if err != nil || status != "ok" {
					t.Fatalf("seed parent in %s: %s, %v", publicationWest, status, err)
				}
				parent = listed
			}
			if tc.plantManifest {
				body := fmt.Appendf(nil, `{"repo":%q,"repositoryId":%d,"generation":%q,"parent":null,"commit":%q,"tree":%q,"engine":%s,"extractionInputs":[],"resolutionInputs":[],"files":[],%q:1,%q:2}`,
					publicationRepo, publicationRepositoryID, parent.Generation, parent.Commit, parent.Tree, publicationEngineJSON, plantedLine, plantedTwin)
				object := fake.put(publicationWest, parent.Manifest.Object, body, fake.now())
				parent.Manifest.ObjectGeneration, parent.Manifest.Size = object.generation, int64(len(body))
				parent.Manifest.SHA256 = fmt.Sprintf("%x", sha256.Sum256(body))
				index := readPublicationIndex(t, store, publicationWest, engine)
				index.Entries = []codegraphbases.Entry{parent}
				fake.putJSON(publicationWest, indexName, index, fake.now())
				_, err := store.Download(ctx, publicationWest, publicationRepo, publicationRepositoryID, engine.Hash, parent, t.TempDir())
				if !errors.Is(err, codegraphbases.ErrObjectIntegrity) || err == nil || !strings.Contains(err.Error(), plantedPath) {
					t.Fatalf("control: the store's download error = %v, want an integrity failure that quotes the planted manifest bytes", err)
				}
			}
			req := Request{
				Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: engine,
				Commit: target, DefaultBranch: "main", Run: fixtureListRun, RunSequence: 2, Attempt: 1,
				Predecessor: parent.Generation, ReleaseBaseURL: release.ReleaseBaseURL, ArchiveSHA256: release.ArchiveSHA256,
				Test: true, Buckets: buckets, TestBuckets: buckets,
				ProductionBuckets: codegraphbases.BucketPair{"us-west1": "example-prod-west", "us-central1": "example-prod-central"},
				Sources: codegraphbases.Sources{Revision: 1, Sources: []codegraphbases.Source{
					{Repo: publicationRepo, RepositoryID: publicationRepositoryID, DefaultBranch: "main"},
				}},
				Bundle: &SourceBundle{
					Bucket: "example-source", RepositoryID: publicationRepositoryID,
					Object: "acceptance/" + fixtureListRun + "/v1/" + publicationRepo + "/repositories/123456789/source.bundle",
				},
			}
			fake.put(req.Bundle.Bucket, req.Bundle.Object, bundle, fake.now())

			var armed atomic.Bool
			var served atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/computeMetadata/v1/") {
					serveBuilderFixtureMetadata(w, r, "us-west1")
					return
				}
				bucket, object, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/storage/v1/b/"), "/o/")
				if tc.central != "" && r.Method == http.MethodGet && bucket == publicationCentral && object == indexName &&
					r.URL.Query().Get("alt") == "media" && armed.CompareAndSwap(true, false) {
					served.Add(1)
					w.Header().Set("Content-Type", "application/json")
					if tc.central == "partial" {
						w.Header().Set("X-Goog-Generation", "7")
						w.Header().Set("Content-Length", strconv.Itoa(len(plantedIndex)))
						_, _ = w.Write(plantedIndex)
						return
					}
					w.WriteHeader(http.StatusForbidden)
					_, _ = fmt.Fprintf(w, `{"error":{"code":403,"message":%q,"errors":[{"domain":"global","reason":"forbidden","message":%q}]}}`, plantedLine, plantedLine)
					return
				}
				fake.serve(w, r)
			}))
			t.Cleanup(server.Close)
			t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
			t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
			t.Setenv("POD_JOB_NAME", job)
			t.Setenv("POD_NAMESPACE", "builds")
			t.Setenv("POD_SERVICE_ACCOUNT", "example-builder")
			t.Setenv("POD_UID", fixturePodUID)
			t.Setenv("CODEGRAPH_BASES_FAULT", "")
			if tc.central != "" {
				client, err := codegraphbases.NewClient(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				probe := codegraphbases.Store{Client: client}
				armed.Store(true)
				_, err = probe.ReadParentCandidates(ctx, publicationCentral, publicationRepo, publicationRepositoryID, engine.Hash)
				if served.Load() != 1 || err == nil || !strings.Contains(err.Error(), plantedPath) || errors.Is(err, codegraphbases.ErrIndexPartial) != (tc.central == "partial") {
					t.Fatalf("control: the store's read of the planted %s index = %v (served %d), want an error that quotes the planted text and matches ErrIndexPartial only for a partial read", tc.central, err, served.Load())
				}
				armed.Store(true)
			}

			var pod bytes.Buffer
			runErr := Execute(ctx, jobspec.Update, req, &pod)
			if tc.central != "" && (served.Load() != 2 || armed.Load()) {
				t.Fatalf("the Job's parent read did not get the planted %s index (served %d)", tc.central, served.Load())
			}
			receipt, err := store.ReadRunResult(ctx, publicationWest, publicationRepo, publicationRepositoryID, engine.Hash, job, fixturePodUID)
			if err != nil {
				t.Fatalf("read the update's run result: %v (Job error: %v)", err, runErr)
			}
			var want []string
			if tc.reason != "" {
				want = []string{tc.reason + ": gs://" + publicationCentral + "/" + indexName}
			}
			var lines []string
			if receipt.Reason != "" {
				lines = strings.Split(receipt.Reason, "\n")
			}
			if tc.outcome == "" {
				if runErr != nil || receipt.Outcome != "" || receipt.Parent == nil || receipt.Parent.Generation != parent.Generation || receipt.Parent.Bucket != "us-west1" {
					t.Fatalf("update = %v, outcome %q, parent %+v; want a published update from parent %s in us-west1 (reason %q)", runErr, receipt.Outcome, receipt.Parent, parent.Generation, receipt.Reason)
				}
				for region := range buckets {
					if got := receipt.Buckets[region]; got.Result != "ok" {
						t.Errorf("update result in %s = %+v, want ok", region, got)
					}
				}
				if !slices.Equal(lines, want) {
					t.Errorf("reason of the published update = %q, want the lines %q", receipt.Reason, want)
				}
			} else {
				if runErr == nil || receipt.Outcome != tc.outcome || receipt.Parent != nil {
					t.Errorf("update = %v, outcome %q, parent %+v; want outcome %s with no parent (reason %q)", runErr, receipt.Outcome, receipt.Parent, tc.outcome, receipt.Reason)
				}
				for _, reason := range want {
					if n := len(slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return line != reason })); n != 1 {
						t.Errorf("reason holds %d lines %q, want 1; reason:\n%s", n, reason, receipt.Reason)
					}
				}
				for _, line := range lines {
					if (strings.HasPrefix(line, "index-partial") || strings.HasPrefix(line, "index-unreadable")) && !slices.Contains(want, line) {
						t.Errorf("reason line %q is not an expected typed reason; reason:\n%s", line, receipt.Reason)
					}
				}
				if tc.plantManifest && !slices.ContainsFunc(lines, func(line string) bool {
					return strings.Contains(line, "us-west1") && strings.Contains(line, parent.Generation)
				}) {
					t.Errorf("reason names no failed download of us-west1 parent %s:\n%s", parent.Generation, receipt.Reason)
				}
			}
			outputs := map[string]string{"the run result's reason": receipt.Reason, "the pod's stderr": pod.String()}
			if runErr != nil {
				outputs["the Job's error"] = runErr.Error()
			}
			for name, text := range outputs {
				for _, private := range []string{plantedPath, plantedLine} {
					if strings.Contains(text, private) {
						t.Errorf("%s holds the planted text %q:\n%s", name, private, text)
					}
				}
			}
		})
	}
}
