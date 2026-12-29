package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCommandWholeDiskAndWrongInput(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	meta := filepath.Join(root, "jetstream", "SYS_CUSTOM", "_js_", "_meta_")
	if err := os.MkdirAll(meta, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(meta, "peers.idx"), []byte{3, 0, 0, 0, 0, 0, 0, 0, 0, 0}, 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if exit := run(context.Background(), []string{"--store-dir", root, "--server", "n2", "--servers", "n0,n1,n2", "--namespace", "example"}, &output); exit != 0 {
		t.Fatalf("whole disk exit%d: %s", exit, &output)
	}
	output.Reset()
	if exit := run(context.Background(), []string{"--store-dir", root, "--server", "n2", "--servers", "n0,n1,n1", "--namespace", "example"}, &output); exit != 2 {
		t.Fatalf("wrong input exit%d: %s", exit, &output)
	}
}
