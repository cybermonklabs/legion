package main

import (
	"bytes"
	"os"
	"testing"
)

func TestHarnessTreeGolden(t *testing.T) {
	t.Parallel()
	root := newHarnessRoot(&bytes.Buffer{}, &bytes.Buffer{})
	want, err := os.ReadFile(treeGolden)
	if err != nil {
		t.Fatal(err)
	}
	if got := treeOf(root); got != string(want) {
		t.Fatalf("harness command tree changed:\n--- got\n%s--- want\n%s", got, want)
	}
}
