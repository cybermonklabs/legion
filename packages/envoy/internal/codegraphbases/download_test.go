package codegraphbases

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"cloud.google.com/go/storage"
	"github.com/klauspost/compress/zstd"
)

const objectTestEngineHash = "c27407fd350b437894d7a8675827a2f40254bd50ab30623078e207586903ba2c"

func objectTestIndexName() string {
	return "v1/" + objectTestRepo + "/repositories/123456789/engines/" + objectTestEngineHash + "/index.json"
}

func objectTestGenerationPrefix(generation string) string {
	return "v1/" + objectTestRepo + "/repositories/123456789/engines/" + objectTestEngineHash + "/generations/" + generation + "/"
}

type objectTestGenerationFixture struct {
	entry                     Entry
	engine                    Engine
	manifest, raw, compressed []byte
}

func objectTestDigest(raw []byte) Digest {
	return Digest{Size: int64(len(raw)), SHA256: fmt.Sprintf("%x", sha256.Sum256(raw))}
}

func seedObjectTestGeneration(t *testing.T, fake *objectTestServer) objectTestGenerationFixture {
	t.Helper()
	f := objectTestGenerationFixture{
		engine:   Engine{Hash: objectTestEngineHash, Release: "v1.0.0", Settings: map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "1000"}},
		manifest: readObjectGolden(t, "manifest"),
		raw:      []byte("sealed database fixture data"),
	}
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	f.compressed = encoder.EncodeAll(f.raw, nil)
	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}
	f.entry = Entry{
		RepositoryID: objectTestRepositoryID,
		Generation:   objectTestGeneration, Commit: objectTestCommit, Tree: objectTestTree,
		Manifest: f.putObject(fake, "manifest.json", f.manifest),
		Database: f.putObject(fake, "codegraph.db.zst", f.compressed),
		Raw:      objectTestDigest(f.raw),
	}
	return f
}

func (f objectTestGenerationFixture) putObject(fake *objectTestServer, leaf string, data []byte) ObjectRef {
	name := objectTestGenerationPrefix(objectTestGeneration) + leaf
	return ObjectRef{Object: name, ObjectGeneration: fake.put(name, data), Size: int64(len(data)), SHA256: objectTestDigest(data).SHA256}
}

func TestDownloadUsesNamedVersionsAndStagesASealedGeneration(t *testing.T) {
	fake, store := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	fake.put(fixture.entry.Manifest.Object, []byte("newer manifest"))
	fake.put(fixture.entry.Database.Object, []byte("newer compressed data"))
	root := t.TempDir()
	stage := filepath.Join(root, "staging", objectTestGeneration)
	if err := os.MkdirAll(stage, 0700); err != nil {
		t.Fatal(err)
	}
	count, err := store.Download(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, fixture.entry, stage)
	if err != nil || count != int64(len(fixture.compressed)) {
		t.Fatalf("Download returned %d, %v", count, err)
	}
	for file, want := range map[string][]byte{"manifest.json": fixture.manifest, "codegraph.db": fixture.raw, "lease": {}, "source-bucket": []byte(objectTestBucket + "\n")} {
		got, err := os.ReadFile(filepath.Join(stage, file))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("staged %s = %q, %v", file, got, err)
		}
	}
	database, err := os.Stat(filepath.Join(stage, "codegraph.db"))
	if err != nil || database.Mode().Perm() != 0400 {
		t.Fatalf("database mode = %v, %v", database, err)
	}
	if _, err := os.Stat(filepath.Join(root, "bases", objectTestGeneration)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Download itself exposed a generation: %v", err)
	}
	want := []storageTestRequest{
		{"media", fixture.entry.Manifest.Object, strconv.FormatInt(fixture.entry.Manifest.ObjectGeneration, 10)},
		{"media", fixture.entry.Database.Object, strconv.FormatInt(fixture.entry.Database.ObjectGeneration, 10)},
	}
	if got := fake.history(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("Cloud Storage requests = %v, want %v", got, want)
	}
}

func TestDownloadRejectsWrongGenerationObjectAndIntegrity(t *testing.T) {
	for _, scenario := range []string{
		"unexpected object name", "missing named object", "wrong response generation", "manifest digest", "manifest size",
		"parent", "engine order", "repository ID alias", "compressed digest", "compressed size", "raw digest", "raw size underrun", "raw size overrun",
	} {
		t.Run(scenario, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			fixture := seedObjectTestGeneration(t, fake)
			e := fixture.entry
			badDigest := strings.Repeat("0", 64)
			switch scenario {
			case "unexpected object name":
				e.Manifest.Object = objectTestGenerationPrefix(objectTestOtherGeneration) + "manifest.json"
			case "missing named object":
				e.Database.ObjectGeneration = 999
			case "wrong response generation":
				fake.mu.Lock()
				fake.mediaGeneration[e.Database.Object] = e.Database.ObjectGeneration + 1
				fake.mu.Unlock()
			case "manifest digest":
				e.Manifest.SHA256 = badDigest
			case "manifest size":
				e.Manifest.Size++
			case "parent":
				parent := objectTestOtherGeneration
				e.Parent = &parent
			case "engine order":
				reordered := bytes.Replace(fixture.manifest, []byte(`"cli": "1.0.0", "extraction": 9`), []byte(`"extraction": 9, "cli": "1.0.0"`), 1)
				if bytes.Equal(reordered, fixture.manifest) {
					t.Fatal("control did not reorder engine keys")
				}
				e.Manifest = fixture.putObject(fake, "manifest.json", reordered)
			case "repository ID alias":
				wrong := bytes.Replace(fixture.manifest, []byte(`"repositoryId": 123456789`),
					[]byte(`"repositoryId": 987654321, "RepositoryId": 123456789`), 1)
				if bytes.Equal(wrong, fixture.manifest) {
					t.Fatal("control did not change the manifest repository ID")
				}
				e.Manifest = fixture.putObject(fake, "manifest.json", wrong)
			case "compressed digest":
				e.Database.SHA256 = badDigest
			case "compressed size":
				e.Database.Size++
			case "raw digest":
				e.Raw.SHA256 = badDigest
			case "raw size underrun":
				e.Raw.Size++
			case "raw size overrun":
				e.Raw.Size--
			}
			root := t.TempDir()
			stage := filepath.Join(root, "stage")
			if err := os.Mkdir(stage, 0700); err != nil {
				t.Fatal(err)
			}
			_, err := store.Download(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, e, stage)
			if err == nil || (scenario == "missing named object" && !errors.Is(err, storage.ErrObjectNotExist)) {
				t.Fatalf("Download accepted %s or replaced the not-found error: %v", scenario, err)
			}
			if _, err := os.Stat(filepath.Join(root, "bases", objectTestGeneration)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a failed download exposed a generation: %v", err)
			}
			if _, err := os.Stat(filepath.Join(stage, "lease")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a failed integrity check created a lease: %v", err)
			}
			if scenario == "unexpected object name" && len(fake.history()) != 0 {
				t.Fatal("Download requested an object outside the generation prefix")
			}
			if scenario == "raw size overrun" {
				file, err := os.Stat(filepath.Join(stage, "codegraph.db"))
				if err != nil || file.Size() > e.Raw.Size {
					t.Fatalf("download wrote beyond the reserved size: %v, %v", file, err)
				}
			}
		})
	}
}

func TestDownloadPreservesExistingStagingFiles(t *testing.T) {
	fake, store := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	stage := t.TempDir()
	sentinel := filepath.Join(stage, "codegraph.db")
	if err := os.WriteFile(sentinel, []byte("existing data"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := store.Download(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, fixture.entry, stage)
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("Download should return the file creation error: %v", err)
	}
	if got, err := os.ReadFile(sentinel); string(got) != "existing data" || err != nil {
		t.Fatalf("existing staging file = %q, %v", got, err)
	}
}
