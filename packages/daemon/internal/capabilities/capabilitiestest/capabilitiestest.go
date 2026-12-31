package capabilitiestest

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claudelaunch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
)

var binaries = []string{"gopls", "typescript-language-server", "pyright-langserver", "codegraph", "go", "gcc", "curl", "wget", "python3", "node", "bun", "uv", "kubectl", "jq", "ssh-keygen", "flock", "psql", "redis-cli", "sqlite3", "nc", "dig", "chromium", "npm"}

const BinaryScript = `#!/bin/sh
case "$1" in
version) echo "go version go1.27.5 linux/amd64" ;;
--version) echo "Chromium 141.0.0.0" ;;
esac
`

const CodeGraphLock = `{"plugins":{"@bopstack/pi-codegraph":{"version":"0.1.1","enabledFeatures":null,"enabled":true}}}`

func LockPath(home string) string {
	return filepath.Join(home, ".omp", "profiles", "legion", "plugins", "omp-plugins.lock.json")
}

func InstallBinaries(t testing.TB, bin string) {
	t.Helper()
	for _, name := range binaries {
		if err := execfile.Write(filepath.Join(bin, name), []byte(BinaryScript), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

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

const ClaudeCodeVersion = "2.1.310"

const ClaudeCodePackageJSON = `{
  "name": "legion-worker-claude-code",
  "private": true,
  "dependencies": {
    "@anthropic-ai/claude-code": "2.1.310"
  }
}
`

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

type ClaudeCodePlatform struct {
	Package, Integrity string
}

var ClaudeCodePlatforms = map[string]ClaudeCodePlatform{
	"amd64": {"@anthropic-ai/claude-code-linux-x64", "sha512-CuzpJrMBbqaR3+1SiLrBtPV3w/cFvcqBfhe9kNskzZ2Fm6KXa7v0l7tM+Ln6l5QLb79WoU0CcacXnYtsygbe6A=="},
	"arm64": {"@anthropic-ai/claude-code-linux-arm64", "sha512-iAukGiGmsInasuW34o4ExD8Gqh3b/CPUp6kjxsWIBT8tFBrVFxtWGfI7wfRy3owWrbuRekBCaHQFMiI2ddWUpA=="},
}

func ThisMachinesClaudeCodePlatform(t testing.TB) ClaudeCodePlatform {
	t.Helper()
	platform, ok := ClaudeCodePlatforms[runtime.GOARCH]
	if !ok {
		t.Fatalf("no Claude Code package runs on GOARCH %s", runtime.GOARCH)
	}
	return platform
}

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

func ClaudeCodePin(t testing.TB) string {
	t.Helper()
	return writeTree(t, map[string]string{"package.json": ClaudeCodePackageJSON, "package-lock.json": ClaudeCodeLock})
}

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
