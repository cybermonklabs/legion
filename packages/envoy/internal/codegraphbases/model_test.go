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
		if _, err := IndexObjectName(invalid, objectTestEngineHash); err == nil {
			t.Errorf("IndexObjectName accepted repository %q", invalid)
		}
	}
	if _, err := GenerationPrefix(objectTestRepo, strings.ToUpper(objectTestEngineHash), objectTestGeneration); err == nil {
		t.Error("GenerationPrefix accepted an uppercase hash")
	}
	if _, err := GenerationPrefix(objectTestRepo, objectTestEngineHash, "../another"); err == nil {
		t.Error("GenerationPrefix accepted an unsafe generation")
	}
	if _, err := RunResultObjectName(objectTestRepo, objectTestEngineHash, "a/b"); err == nil {
		t.Error("RunResultObjectName accepted an unsafe Job name")
	}
	want := "runs/v1/" + objectTestRepo + "/" + objectTestEngineHash + "/cgb-update-example.parse-trace.zst"
	if got, err := ParseTraceObjectName(objectTestRepo, objectTestEngineHash, "cgb-update-example"); err != nil || got != want {
		t.Fatalf("ParseTraceObjectName = %q, %v, want %q", got, err, want)
	}
}
