package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestGeneratedProtocolIsCurrent(t *testing.T) {
	for _, output := range outputs() {
		t.Run(output.name, func(t *testing.T) {
			path := filepath.Join("..", output.directory, output.name)
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			want := output.render()
			if !bytes.Equal(got, want) {
				t.Fatalf("%s differs from its Go source; regenerate with go run ./agenthost/abi/protocolgen from packages/envoy", path)
			}
		})
	}
}
