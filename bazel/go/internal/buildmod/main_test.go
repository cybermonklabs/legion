package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const base = `module github.com/sjawhar/example

go 1.27.3

require (
	github.com/one/direct v1.2.0
	github.com/two/direct v0.4.1
)

require (
	github.com/three/indirect v1.0.0 // indirect
	github.com/four/indirect v1.3.0 // indirect
)

replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4

exclude github.com/five/bad v1.1.1
`

// Each of these edits leaves the build the same: only Go's own bookkeeping of which requirement a
// package imports directly moved. A projection that differs here invalidates every build action
// that reads the manifest, which is what the projection exists to stop.
var same = map[string]string{
	"a marker moves to another requirement": `module github.com/sjawhar/example

go 1.27.3

require (
	github.com/one/direct v1.2.0
	github.com/three/indirect v1.0.0
)

require (
	github.com/two/direct v0.4.1 // indirect
	github.com/four/indirect v1.3.0 // indirect
)

replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4

exclude github.com/five/bad v1.1.1
`,
	"the blocks become one and the order changes": `module github.com/sjawhar/example

go 1.27.3

require (
	github.com/two/direct v0.4.1
	github.com/four/indirect v1.3.0 // indirect
	github.com/one/direct v1.2.0
	github.com/three/indirect v1.0.0 // indirect
)

replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4

exclude github.com/five/bad v1.1.1
`,
	"a requirement stands on its own line": `module github.com/sjawhar/example

go 1.27.3

require github.com/one/direct v1.2.0

require (
	github.com/two/direct v0.4.1
	github.com/three/indirect v1.0.0 // indirect
	github.com/four/indirect v1.3.0 // indirect
)

replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4

exclude github.com/five/bad v1.1.1
`,
}

// Each of these edits changes what the build compiles, so the projection must differ and the
// actions that read it must run again.
var other = map[string]string{
	"a replacement points elsewhere": `module github.com/sjawhar/example

go 1.27.3

require (
	github.com/one/direct v1.2.0
	github.com/two/direct v0.4.1
	github.com/three/indirect v1.0.0 // indirect
	github.com/four/indirect v1.3.0 // indirect
)

replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.5

exclude github.com/five/bad v1.1.1
`,
	"a replacement is removed": `module github.com/sjawhar/example

go 1.27.3

require (
	github.com/one/direct v1.2.0
	github.com/two/direct v0.4.1
	github.com/three/indirect v1.0.0 // indirect
	github.com/four/indirect v1.3.0 // indirect
)

exclude github.com/five/bad v1.1.1
`,
	"a requirement moves to another version": `module github.com/sjawhar/example

go 1.27.3

require (
	github.com/one/direct v1.2.1
	github.com/two/direct v0.4.1
	github.com/three/indirect v1.0.0 // indirect
	github.com/four/indirect v1.3.0 // indirect
)

replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4

exclude github.com/five/bad v1.1.1
`,
	"a requirement is added": `module github.com/sjawhar/example

go 1.27.3

require (
	github.com/one/direct v1.2.0
	github.com/two/direct v0.4.1
	github.com/three/indirect v1.0.0 // indirect
	github.com/four/indirect v1.3.0 // indirect
	github.com/six/added v1.0.0 // indirect
)

replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4

exclude github.com/five/bad v1.1.1
`,
	"the language version moves": `module github.com/sjawhar/example

go 1.27.4

require (
	github.com/one/direct v1.2.0
	github.com/two/direct v0.4.1
	github.com/three/indirect v1.0.0 // indirect
	github.com/four/indirect v1.3.0 // indirect
)

replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4

exclude github.com/five/bad v1.1.1
`,
}

func project(t *testing.T, name, text string) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "go.mod")
	dst := filepath.Join(dir, "projected", "go.mod")
	if err := os.WriteFile(src, []byte(text), 0o644); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if err := writeBuildMod(src, dst); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	written, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return string(written)
}

func TestADirectnessOnlyEditLeavesTheManifestAsItIs(t *testing.T) {
	want := project(t, "base", base)
	if want == "" {
		t.Fatal("the projection of the base manifest is empty")
	}
	for name, text := range same {
		t.Run(name, func(t *testing.T) {
			if got := project(t, name, text); got != want {
				t.Errorf("the projection differs after an edit that changes no build:\nbase:\n%s\nedit:\n%s", want, got)
			}
		})
	}
}

func TestAnEditOfWhatTheBuildReadsChangesTheManifest(t *testing.T) {
	want := project(t, "base", base)
	for name, text := range other {
		t.Run(name, func(t *testing.T) {
			if got := project(t, name, text); got == want {
				t.Errorf("the projection is unchanged after an edit the build must see:\n%s", got)
			}
		})
	}
}

func TestTheProjectionKeepsEveryDirectiveTheBuildReads(t *testing.T) {
	got := project(t, "base", base)
	for _, want := range []string{
		"module github.com/sjawhar/example",
		"go 1.27.3",
		"replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4",
		"exclude github.com/five/bad v1.1.1",
		"github.com/four/indirect v1.3.0",
		"github.com/one/direct v1.2.0",
		"github.com/three/indirect v1.0.0",
		"github.com/two/direct v0.4.1",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the projection drops %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "// indirect") {
		t.Errorf("the projection keeps a directness annotation:\n%s", got)
	}
}
