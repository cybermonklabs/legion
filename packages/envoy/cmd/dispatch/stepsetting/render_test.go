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

// render runs docker compose config over the compose file at path, from its directory, with
// placeholder values of the settings the file requires and an empty settings file, so that no
// secret is printed, and answers the render's dispatch environment and its YAML.
func render(t *testing.T, path string) (map[string]any, string) {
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
	environment, yaml := render(t, path)
	for line := range strings.Lines(yaml) {
		if strings.Contains(line, step) {
			t.Logf("the render: %s", strings.TrimSpace(line))
		}
	}
	if got, ok := environment[step]; !ok || got != "off" {
		t.Fatalf("the render of %s gives %s=%v (present: %t), want off", composeFile, step, got, ok)
	}
	if token, ok := environment["NATS_SERVICE_TOKEN_FILE"]; ok {
		t.Logf("the render gives the NATS credential setting NATS_SERVICE_TOKEN_FILE=%v", token)
	}
}

func TestTheComposeRenderOfACopyWithoutTheStepLineHasNoStep(t *testing.T) {
	path := copyWithoutStepLines(t, checkout(t), composeFile, t.TempDir())
	environment, _ := render(t, path)
	if got, ok := environment[step]; ok {
		t.Fatalf("the render of a copy of %s without its %s line still gives %s=%v", composeFile, step, step, got)
	}
}
