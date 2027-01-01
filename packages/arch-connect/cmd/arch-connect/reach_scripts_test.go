package main

import "testing"

// A release step that runs a repository script ships what the script builds: through a loop over
// fixed words, a ${name#pattern} expansion and a wrapper that runs the rest of its words. A main
// in a module the generator does not load by default is loaded and placed by the same rules.
func TestReachPlacementReleaseScripts(t *testing.T) {
	script := `#!/bin/bash
set -euo pipefail
phase() { shift; "$@"; }
cd packages/envoy
for entry in secrets=cipher secrets-helper=cipher-helper; do
  go build -o "out/${entry%%=*}" "./cmd/${entry#*=}"
done
cd ../..
phase "infra build" go -C packages/envoy/infra build ./cmd/envoy-infra
`
	main := "package main\n\nfunc main() {}\n"
	p := reachPlace(t, map[string]string{
		".github/workflows/release.yaml": `name: release
on:
  push:
    tags: ['v*']
jobs:
  build:
    runs-on: ubuntu-latest
    permissions:
      contents: write
    steps:
      - uses: actions/checkout@v5
      - run: .github/scripts/build.sh
`,
		".github/scripts/build.sh":                     script,
		"packages/envoy/go.mod":                        reachEnvoyMod,
		"packages/envoy/cmd/cipher/main.go":            main,
		"packages/envoy/cmd/cipher-helper/main.go":     main,
		"packages/envoy/infra/go.mod":                  "module github.com/sjawhar/envoy/infra\n\ngo 1.27.3\n",
		"packages/envoy/infra/cmd/envoy-infra/main.go": "package main\n\nfunc main() { apply() }\n\nfunc apply() {}\n",
	})
	for _, test := range []struct{ id, marker string }{
		{"prog:packages/envoy/cmd/cipher", "go build"},
		{"prog:packages/envoy/cmd/cipher-helper", "go build"},
		{"prog:packages/envoy/infra/cmd/envoy-infra", "go -C"},
	} {
		program := p.program(test.id)
		if program == nil {
			t.Errorf("%s is not a program; not_production = %+v, not_loaded = %+v", test.id, p.NotProduction, p.NotLoaded)
			continue
		}
		if got := program.Production; got.StartedBy != "release" || got.File != ".github/scripts/build.sh" || got.Line != reachLine(t, script, test.marker) {
			t.Errorf("%s production = %+v, want release at the script's go command", test.id, got)
		}
	}
	reachWantPlaced(t, p, "github.com/sjawhar/envoy/infra/cmd/envoy-infra.apply", "prog:packages/envoy/infra/cmd/envoy-infra")
	if len(p.NotLoaded) != 0 {
		t.Errorf("not_loaded = %+v, want none", p.NotLoaded)
	}
}
