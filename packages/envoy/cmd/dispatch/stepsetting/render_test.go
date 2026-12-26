package stepsetting

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const composeFile = "packages/envoy/deploy/compose/dispatch.compose.yml"

func render(t *testing.T, path string, env ...string) (map[string]any, string) {
	t.Helper()
	compose := tool(t, "DOCKER_COMPOSE_2_40_3")
	scratch := t.TempDir()
	settings := filepath.Join(scratch, "no-settings.env")
	if err := os.WriteFile(settings, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(extra ...string) []byte {
		t.Helper()
		args := append([]string{"--env-file", settings, "--project-directory", filepath.Dir(path), "-f", path, "config"}, extra...)
		command := exec.CommandContext(testwait.Context(t), compose, args...)
		command.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + scratch,
			"DOCKER_CONFIG=" + filepath.Join(scratch, "docker"),
			"ENVOY_IMAGE_TAG=placeholder",
			"DATABASE_URL=postgres://placeholder@127.0.0.1:5432/dispatch",
			"DISPATCH_AGENT_TOKEN=placeholder",
			"DISPATCH_SERVER_URL=https://dispatch.example",
			"NATS_URLS=nats://127.0.0.1:4222",
		}
		command.Env = append(command.Env, env...)
		var stderr bytes.Buffer
		command.Stderr = &stderr
		out, err := command.Output()
		if err != nil {
			t.Fatalf("docker compose config %s refused %s: %v\n%s", strings.Join(extra, " "), path, err, stderr.String())
		}
		return out
	}
	yaml := string(run())
	var config struct {
		Services map[string]struct {
			Environment map[string]any `json:"environment"`
		} `json:"services"`
	}
	if err := json.Unmarshal(run("--format", "json"), &config); err != nil {
		t.Fatalf("docker compose config --format json gave no JSON render: %v", err)
	}
	dispatch, ok := config.Services["dispatch"]
	if !ok {
		t.Fatalf("the render of %s holds no dispatch service", path)
	}
	return dispatch.Environment, yaml
}

func TestTheComposeRenderGivesTheStepOff(t *testing.T) {
	path := filepath.Join(checkout(t), composeFile)
	for _, tc := range []struct {
		name          string
		env           []string
		wantTokenFile string
	}{
		{
			name:          "configured_token_directory",
			env:           []string{"DISPATCH_NATS_TOKEN_DIR=/placeholder/dispatch-nats"},
			wantTokenFile: "/run/dispatch-nats/token",
		},
		{
			name:          "explicitly_empty_token_directory",
			env:           []string{"DISPATCH_NATS_TOKEN_DIR="},
			wantTokenFile: "",
		},
		{
			name:          "unset_token_directory",
			wantTokenFile: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			environment, yaml := render(t, path, tc.env...)
			for line := range strings.Lines(yaml) {
				if strings.Contains(line, step) || strings.Contains(line, "NATS_SERVICE_TOKEN_FILE") {
					t.Logf("the render: %s", strings.TrimSpace(line))
				}
			}
			if got, ok := environment[step]; !ok || got != "off" {
				t.Fatalf("the render of %s gives %s=%v (present: %t), want off", composeFile, step, got, ok)
			}
			if got, ok := environment["NATS_SERVICE_TOKEN_FILE"]; !ok || got != tc.wantTokenFile {
				t.Fatalf("the render of %s gives NATS_SERVICE_TOKEN_FILE=%v (present: %t), want %q", composeFile, got, ok, tc.wantTokenFile)
			}
		})
	}
}

func TestTheComposeRenderOfACopyWithoutTheStepLineHasNoStep(t *testing.T) {
	path := copyWithoutStepLines(t, checkout(t), composeFile, t.TempDir())
	environment, _ := render(t, path)
	if got, ok := environment[step]; ok {
		t.Fatalf("the render of a copy of %s without its %s line still gives %s=%v", composeFile, step, step, got)
	}
}
