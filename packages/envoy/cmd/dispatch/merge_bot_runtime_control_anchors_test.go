package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMergeBotRuntimeControlAnchorsOccurExactlyOnce(t *testing.T) {
	root := runtimeSource(t)
	if len(runtimeControls) == 0 {
		t.Fatal("runtime control registry is empty")
	}
	names := make([]string, 0, len(runtimeControls))
	for name := range runtimeControls {
		names = append(names, name)
	}
	slices.Sort(names)
	sources := make(map[string]string)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			control := runtimeControls[name]
			if len(control.Mutations) == 0 {
				t.Fatalf("control %s has no mutations", name)
			}
			for i, mutation := range control.Mutations {
				text, loaded := sources[mutation.File]
				if !loaded {
					body, err := os.ReadFile(filepath.Join(root, mutation.File))
					if err != nil {
						t.Errorf("control %s mutation %d: read %s: %v", name, i, mutation.File, err)
						continue
					}
					text = string(body)
					sources[mutation.File] = text
				}
				if count := strings.Count(text, mutation.Old); count != 1 {
					t.Errorf("control %s mutation %d: anchor %q occurs %d times in %s, want 1", name, i, mutation.Old, count, mutation.File)
				}
			}
		})
	}
}
