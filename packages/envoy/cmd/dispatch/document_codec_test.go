package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
)

func TestTheServerGivesItsCodecToDocumentsAndTheAPI(t *testing.T) {
	t.Parallel()
	const writer = 77
	boot := resolveWith(t, nil)
	documents, _ := newDocumentService(boot, "", doctexttest.Renumbered(writer), docs.Deps{})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("stop the document service: %v", err)
		}
	})
	if got := documents.Codec().Writer(); got != writer {
		t.Errorf("the document service reads and writes as writer %d, want the process's %d", got, writer)
	}
	deps, err := api.NewDeps(api.DepsInput{Docs: documents})
	if err != nil {
		t.Fatal(err)
	}
	if got := deps.Text.Writer(); got != writer {
		t.Errorf("the API reads and writes as writer %d, want the document service's %d", got, writer)
	}
}

func TestOffIsTheGoCode(t *testing.T) {
	t.Parallel()
	codec, err := startDocumentCodec(t.Context(), resolveWith(t, nil).EditorCode, 24<<30, 18<<30)
	if err != nil || codec.Writer() != doctext.Go().Writer() {
		t.Errorf("a process without the setting reads with %v, %v; want the Go code", codec, err)
	}
}

func TestOnWithoutTheEditorsCodeRefusesToStart(t *testing.T) {
	t.Parallel()
	on := map[string]string{"DISPATCH_EDITOR_CODE": "on"}
	if codec, err := startDocumentCodec(t.Context(), true, 24<<30, 18<<30); !errors.Is(err, editorengine.ErrUnavailable) {
		t.Errorf("the server starts with %v, %v; want the refusal %v", codec, err, editorengine.ErrUnavailable)
	}
	boot := resolveWith(t, nil)
	boot.EditorCode = true
	if err := migrateRelease(t.Context(), boot, "", &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "DISPATCH_EDITOR_CODE") {
		t.Errorf("migrate: %v, want the refusal that names DISPATCH_EDITOR_CODE", err)
	}
	for _, command := range [][]string{{"config", "check"}, {"migrate"}, {"stored-order"}} {
		var stdout, stderr bytes.Buffer
		code := runSubcommand(t.Context(), command, envGetter(on), &stdout, &stderr)
		if out := stdout.String() + stderr.String(); code != 1 || !strings.Contains(out, "DISPATCH_EDITOR_CODE") {
			t.Errorf("%s: exit %d, %q; want 1 and the refusal that names DISPATCH_EDITOR_CODE", strings.Join(command, " "), code, out)
		}
	}
}
