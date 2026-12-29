package codegraphbases

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestStoreGoldenWireFields(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"index", &Index{}},
		{"sources", &Sources{}},
		{"run-result", &RunResult{}},
		{"list-run-result", &ListRunResult{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			golden := readObjectGolden(t, tc.name)
			if err := json.Unmarshal(golden, tc.value); err != nil {
				t.Fatal(err)
			}
			var want bytes.Buffer
			if err := json.Compact(&want, golden); err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal(tc.value)
			if err != nil || !bytes.Equal(got, want.Bytes()) {
				t.Fatalf("wire JSON = %s, %v\nwant %s", got, err, want.Bytes())
			}
		})
	}
}

func TestSealedGenerationUsesOrderedEngineJSON(t *testing.T) {
	sealed, _ := objectTestSealed(t)
	manifest, raw, err := ReadSealedGeneration(sealed)
	if err != nil || manifest.Repo != objectTestRepo || manifest.Generation != objectTestGeneration || manifest.Parent != nil || len(manifest.Files) != 1 || manifest.Files[0].Path != "src/main.go" {
		t.Fatalf("sealed manifest = %+v, %v", manifest, err)
	}
	if raw != objectTestDigest([]byte("database from the local builder")) {
		t.Fatalf("raw digest = %+v", raw)
	}
	hash, err := ManifestEngineHash(manifest.Engine)
	if err != nil || hash != objectTestEngineHash {
		t.Fatalf("ordered engine hash = %q, %v", hash, err)
	}
}

func TestStoreObjectNamesRejectUnsafeComponents(t *testing.T) {
	for _, invalid := range []string{"..", "github.com/../widget", "github.com/example/widget;print", "github.com/example/wi%2Fget", "github.com/example/widget/"} {
		if _, err := IndexObjectName(invalid, objectTestRepositoryID, objectTestEngineHash); err == nil {
			t.Errorf("IndexObjectName accepted repository %q", invalid)
		}
	}
	if _, err := GenerationPrefix(objectTestRepo, objectTestRepositoryID, strings.ToUpper(objectTestEngineHash), objectTestGeneration); err == nil {
		t.Error("GenerationPrefix accepted an uppercase hash")
	}
	if _, err := GenerationPrefix(objectTestRepo, objectTestRepositoryID, objectTestEngineHash, "../another"); err == nil {
		t.Error("GenerationPrefix accepted an unsafe generation")
	}
	if _, err := RunResultObjectName(objectTestRepo, objectTestRepositoryID, objectTestEngineHash, "a/b", objectTestPodUID); err == nil {
		t.Error("RunResultObjectName accepted an unsafe Job name")
	}
	if _, err := RunResultObjectName(objectTestRepo, objectTestRepositoryID, objectTestEngineHash, "cgb-update-1", "../pod"); err == nil {
		t.Error("RunResultObjectName accepted an unsafe pod UID")
	}
	if _, err := IndexObjectName(objectTestRepo, 0, objectTestEngineHash); err == nil {
		t.Error("IndexObjectName accepted a missing repository ID")
	}
}

func TestRepositoryScopedWireKeys(t *testing.T) {
	const repo = "github.com/theorem-labs/agent-infra"
	const generation = "0b6f4c1e-2d0a-4f7e-9a51-3c8e7d2b9f10"
	hash := strings.Repeat("0", 64)
	const prefix = "runs/v1/github.com/theorem-labs/agent-infra/repositories/123456789/"
	match := func(want string, build func() (string, error)) {
		t.Helper()
		if got, err := build(); err != nil || got != want {
			t.Errorf("object key = %q, %v, want %q", got, err, want)
		}
	}
	match(prefix+hash+"/cgb-probe-1/660f80d4-3795-42da-8831-93813afc462f.json", func() (string, error) {
		return RunResultObjectName(repo, objectTestRepositoryID, hash, "cgb-probe-1", objectTestPodUID)
	})
	match(prefix+hash+"/cgb-update-1/660f80d4-3795-42da-8831-93813afc462f.parse-trace.zst", func() (string, error) {
		return ParseTraceObjectName(repo, objectTestRepositoryID, hash, "cgb-update-1", objectTestPodUID)
	})
	match(prefix+hash+"/cgb-update-1/660f80d4-3795-42da-8831-93813afc462f.phase-2.json", func() (string, error) {
		return PhaseReceiptObjectName(repo, objectTestRepositoryID, hash, "cgb-update-1", objectTestPodUID, 2)
	})
	match(prefix+hash+"/cgb-update-1.0b6f4c1e-2d0a-4f7e-9a51-3c8e7d2b9f10.measurements.json", func() (string, error) {
		return MeasurementsObjectName(repo, objectTestRepositoryID, hash, "cgb-update-1", generation)
	})
	match("harness/v1/github.com/theorem-labs/agent-infra/repositories/123456789/run-1/", func() (string, error) {
		key, err := RepositoryObjectPrefix("harness", repo, objectTestRepositoryID)
		return key + "run-1/", err
	})
}
