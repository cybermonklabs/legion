// Package capabilitiestest is the worker image in miniature that internal/capabilities and
// cmd/legion's probe-image tests each build: a bin of stub binaries for the image rows that check
// PATH alone, the plugin lock the worker image's `omp plugin link` writes, with the CodeGraph
// plugin enabled, and the claude-envoy root and Claude Code pin the claude-code row reads.
package capabilitiestest

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
)

// binaries are the binaries the capability check's image rows look for.
var binaries = []string{"gopls", "typescript-language-server", "pyright-langserver", "codegraph", "go", "gcc", "curl", "wget", "python3", "node", "bun", "uv", "kubectl", "jq", "ssh-keygen", "flock", "psql", "redis-cli", "sqlite3", "nc", "dig", "chromium", "npm"}

// BinaryScript is what a stubbed binary runs: `go version` answers a Go version, `chromium
// --version` a Chromium one.
const BinaryScript = `#!/bin/sh
case "$1" in
version) echo "go version go1.27.3 linux/amd64" ;;
--version) echo "Chromium 141.0.0.0" ;;
esac
`

// CodeGraphLock is the plugin lock the worker image's `omp plugin link` writes, with the
// CodeGraph plugin enabled.
const CodeGraphLock = `{"plugins":{"@bopstack/pi-codegraph":{"version":"0.1.1","enabledFeatures":null,"enabled":true}}}`

// LockPath is where the legion profile under home keeps its plugin lock.
func LockPath(home string) string {
	return filepath.Join(home, ".omp", "profiles", "legion", "plugins", "omp-plugins.lock.json")
}

// InstallBinaries writes BinaryScript, executable, as every binary the image rows look for, under bin.
func InstallBinaries(t testing.TB, bin string) {
	t.Helper()
	for _, name := range binaries {
		if err := execfile.Write(filepath.Join(bin, name), []byte(BinaryScript), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// WriteLock writes content to LockPath(home), making the directories it needs.
func WriteLock(t testing.TB, home, content string) {
	t.Helper()
	path := LockPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// ClaudeCodeVersion is the version ClaudeCodePackageJSON pins and ClaudeCodeLock locks.
const ClaudeCodeVersion = "2.1.310"

// ClaudeCodePackageJSON is a Claude Code pin's package.json in the form
// packages/daemon/docker/claude-code commits it: @anthropic-ai/claude-code at one exact version,
// here ClaudeCodeVersion.
const ClaudeCodePackageJSON = `{
  "name": "legion-worker-claude-code",
  "private": true,
  "dependencies": {
    "@anthropic-ai/claude-code": "2.1.310"
  }
}
`

// ClaudeCodeLock is the pin's package-lock.json, cut to what a pod's install of it reads: the
// root package recording the pin, and @anthropic-ai/claude-code and the per-platform packages
// whose binary that install runs on an x86_64 or an aarch64 machine (ClaudeCodePlatforms), each
// at the pinned version with its sha512 integrity.
const ClaudeCodeLock = `{
  "name": "legion-worker-claude-code",
  "lockfileVersion": 3,
  "requires": true,
  "packages": {
    "": {
      "name": "legion-worker-claude-code",
      "dependencies": {
        "@anthropic-ai/claude-code": "2.1.310"
      }
    },
    "node_modules/@anthropic-ai/claude-code": {
      "version": "2.1.310",
      "resolved": "https://registry.npmjs.org/@anthropic-ai/claude-code/-/claude-code-2.1.310.tgz",
      "integrity": "sha512-EySpBwaocdU1nc9r7JH+GOlnMsbXc764d3HX7NL8fr7qqdxz2MiXI9hqf/rzeE/XgU23HHFltIqhb+Fq6G1CVw==",
      "optionalDependencies": {
        "@anthropic-ai/claude-code-linux-arm64": "2.1.310",
        "@anthropic-ai/claude-code-linux-x64": "2.1.310"
      }
    },
    "node_modules/@anthropic-ai/claude-code-linux-arm64": {
      "version": "2.1.310",
      "resolved": "https://registry.npmjs.org/@anthropic-ai/claude-code-linux-arm64/-/claude-code-linux-arm64-2.1.310.tgz",
      "integrity": "sha512-iAukGiGmsInasuW34o4ExD8Gqh3b/CPUp6kjxsWIBT8tFBrVFxtWGfI7wfRy3owWrbuRekBCaHQFMiI2ddWUpA==",
      "optional": true
    },
    "node_modules/@anthropic-ai/claude-code-linux-x64": {
      "version": "2.1.310",
      "resolved": "https://registry.npmjs.org/@anthropic-ai/claude-code-linux-x64/-/claude-code-linux-x64-2.1.310.tgz",
      "integrity": "sha512-CuzpJrMBbqaR3+1SiLrBtPV3w/cFvcqBfhe9kNskzZ2Fm6KXa7v0l7tM+Ln6l5QLb79WoU0CcacXnYtsygbe6A==",
      "optional": true
    }
  }
}
`

// ClaudeCodePlatform is a per-platform package ClaudeCodeLock locks: its name and the integrity
// the lock gives it.
type ClaudeCodePlatform struct {
	Package, Integrity string
}

// ClaudeCodePlatforms are ClaudeCodeLock's per-platform packages by the GOARCH of the machine a
// pod's install runs that package's binary on, spelled here from the feature rather than read
// from internal/capabilities.
var ClaudeCodePlatforms = map[string]ClaudeCodePlatform{
	"amd64": {"@anthropic-ai/claude-code-linux-x64", "sha512-CuzpJrMBbqaR3+1SiLrBtPV3w/cFvcqBfhe9kNskzZ2Fm6KXa7v0l7tM+Ln6l5QLb79WoU0CcacXnYtsygbe6A=="},
	"arm64": {"@anthropic-ai/claude-code-linux-arm64", "sha512-iAukGiGmsInasuW34o4ExD8Gqh3b/CPUp6kjxsWIBT8tFBrVFxtWGfI7wfRy3owWrbuRekBCaHQFMiI2ddWUpA=="},
}

// ThisMachinesClaudeCodePlatform is the entry of ClaudeCodePlatforms for the GOARCH the test
// runs on, the package `legion probe-image` run here holds the pin to. A machine with neither
// fails the test: the probe refuses every pin there.
func ThisMachinesClaudeCodePlatform(t testing.TB) ClaudeCodePlatform {
	t.Helper()
	platform, ok := ClaudeCodePlatforms[runtime.GOARCH]
	if !ok {
		t.Fatalf("no Claude Code package runs on GOARCH %s", runtime.GOARCH)
	}
	return platform
}

// ClaudeRoot creates a scratch plugin tree for boot probes at the given daemon API contract.
func ClaudeRoot(t testing.TB, contract string) string {
	t.Helper()
	files := map[string]string{
		"package.json":          `{"name":"@sjawhar/claude-envoy","version":"1.0.0","legion":{"daemonApiVersion":` + contract + `}}`,
		"dist/envoy-channel.js": "// the channel server\n",
	}
	for _, file := range claudelaunch.PluginFiles() {
		if file != "dist/envoy-channel.js" {
			files[file] = `{"name":"` + filepath.Base(filepath.Dir(filepath.Dir(file))) + `"}`
		}
	}
	return writeTree(t, files)
}

// ClaudeCodePin writes the image's Claude Code pin, ClaudeCodePackageJSON and ClaudeCodeLock,
// under a fresh directory and returns it.
func ClaudeCodePin(t testing.TB) string {
	t.Helper()
	return writeTree(t, map[string]string{"package.json": ClaudeCodePackageJSON, "package-lock.json": ClaudeCodeLock})
}

// writeTree writes files, slash-separated paths to their contents, under a fresh directory.
func writeTree(t testing.TB, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}
