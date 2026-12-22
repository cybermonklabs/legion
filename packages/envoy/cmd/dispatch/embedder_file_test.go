package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// The file DISPATCH_TEST_EMBEDDER_FILE names is the server's embedder, in place of the one
// DISPATCH_EMBEDDER names, beside which it is set here: a listed text is answered with the file's
// vector, the identity is the file's, and the server logs one line naming it.
func TestTheEmbedderFileIsTheServersEmbedder(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	listed := make([]float32, embed.Dimension)
	listed[0], listed[1] = 0.6, 0.8
	contents, err := json.Marshal(map[string][]float32{"a window of neighbouring blocks": listed})
	if err != nil {
		t.Fatal(err)
	}
	path := writeFile(t, "vectors.json", string(contents))
	boot := resolveWith(t, azureEmbedEnvironment(map[string]string{
		"DISPATCH_TEST_HOOKS":         "1",
		"DISPATCH_TEST_EMBEDDER_FILE": path,
	}))
	logged := capturedLog(t)
	embedder, err := selectEmbedder(context.Background(), boot)
	if err != nil {
		t.Fatalf("selectEmbedder: %v", err)
	}
	digest := sha256.Sum256(contents)
	identity := "dev:file-" + hex.EncodeToString(digest[:8])
	if embedder == nil || embedder.Identity() != identity {
		t.Fatalf("selectEmbedder built %v, want the file's embedder, of the identity %q", embedder, identity)
	}
	vectors, err := embedder.Embed(context.Background(), []string{"a window of neighbouring blocks"}, embed.InputQuery)
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(vectors) != 1 || !slices.Equal(vectors[0], listed) {
		t.Errorf("Embed answered the listed text with %v, want the file's vector", vectors)
	}
	if line := logged.String(); strings.Count(line, "\n") != 1 || !strings.Contains(line, "identity="+identity) {
		t.Errorf("logged %q, want one line naming the identity %s", line, identity)
	}
}

// A file the embedder cannot be built from fails the selection, which main refuses the start on,
// naming the file, rather than leave the test that set it searching by keyword alone.
func TestAnEmbedderFileOfTheWrongWidthFailsTheSelection(t *testing.T) {
	t.Parallel()
	path := writeFile(t, "vectors.json", `{"a window of neighbouring blocks": [0.6, 0.8]}`)
	embedder, err := selectEmbedder(context.Background(), resolveWith(t, map[string]string{
		"DISPATCH_TEST_HOOKS":         "1",
		"DISPATCH_TEST_EMBEDDER_FILE": path,
	}))
	if err == nil || embedder != nil || !strings.Contains(err.Error(), path) {
		t.Errorf("selectEmbedder = %v, %v, want no embedder and an error naming %s", embedder, err, path)
	}
}

// With no file the server builds the embedder it always did: the one DISPATCH_EMBEDDER names,
// Azure's here, since it calls nothing to be built, and none at all under
// DISPATCH_TEST_EMBEDDER_OFF=1.
func TestWithNoEmbedderFileTheServerBuildsTheEmbedderItAlwaysDid(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	capturedLog(t)
	embedder, err := selectEmbedder(context.Background(), resolveWith(t, azureEmbedEnvironment(nil)))
	if err != nil {
		t.Fatalf("selectEmbedder: %v", err)
	}
	if _, ok := embedder.(*embed.AzureClient); !ok {
		t.Errorf("selectEmbedder built %T, want *embed.AzureClient", embedder)
	}
	embedder, err = selectEmbedder(context.Background(), resolveWith(t, azureEmbedEnvironment(map[string]string{
		"DISPATCH_TEST_HOOKS":        "1",
		"DISPATCH_TEST_EMBEDDER_OFF": "1",
	})))
	if err != nil || embedder != nil {
		t.Errorf("DISPATCH_TEST_EMBEDDER_OFF=1: selectEmbedder = %v, %v, want no embedder and no error", embedder, err)
	}
}
