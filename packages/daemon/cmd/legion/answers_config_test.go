package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

func TestConfigCheckSaysTheLoopIsOffWithNoOhMyPiOnTheHost(t *testing.T) {
	legionState(t)
	path := kubernetesCheckConfig(t, `leak_check:
  repository: example-org/deployment
  manifest_sha256: `+strings.Repeat("5e", 32)+`
answers:
  routes_file: ./models.yml
  providers:
    openai: {base_url: https://gateway.internal.example/openai, api_key_command: "exit 1"}
  prices:
    openai/gpt-6.1: {input: 1, output: 1, cache_write: 1, cache_read: 1}
  conversation_store:
    dsn_file: ./session-dsn
`)
	dir := filepath.Dir(path)
	for name, body := range map[string]string{
		"models.yml":  "providers:\n  openai: {api: openai-responses}\n",
		"session-dsn": "postgres://legion@127.0.0.1:1/sessions\n",
		"gh":          "\x7fELF\x02\x01\x01\x00",
	} {
		mode := os.FileMode(0o600)
		if name == "gh" {
			mode = 0o700
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("LEGION_GH_PATH", filepath.Join(dir, "gh"))
	t.Setenv(leakguard.TagVariable, "leak-check-v15")
	omp := filepath.Join(dir, "test-omp")
	t.Setenv("LEGION_OMP_PATH", omp)
	check := func(want string) {
		t.Helper()
		var out, errOut bytes.Buffer
		code := run(context.Background(), []string{"legion", "config", "check", "--config", path}, &out, &errOut)
		if code != 0 || !strings.Contains(out.String(), want) {
			t.Fatalf("config check = %d, stdout %q, stderr %q; want %q with exit 0", code, out.String(), errOut.String(), want)
		}
	}
	check("answers: off: ")
	if err := os.WriteFile(omp, []byte("#!/bin/sh\n[ \"$1\" = --version ] && printf '%s\\n' '17.2.3-cli-fixture'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	check("answers: Oh My Pi 17.2.3-cli-fixture (")
}
