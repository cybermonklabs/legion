package testbin

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type OMPFrame struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	ID      string `json:"id"`
	Data    struct {
		Model struct {
			ID       string `json:"id"`
			Provider string `json:"provider"`
		} `json:"model"`
	} `json:"data"`
	Message struct {
		Provider string `json:"provider"`
		Model    string `json:"model"`
	} `json:"message"`
	Rules []struct {
		Name string `json:"name"`
		Path string `json:"path"`
	} `json:"rules"`
}

func WriteOMPProfile(t *testing.T, home, models, config string) string {
	t.Helper()
	agent := filepath.Join(home, ".omp", "profiles", "legion", "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"models.yml": models, "config.yml": config} {
		if err := os.WriteFile(filepath.Join(agent, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return agent
}

// OMPFakeModel is the model of the profile that WriteOMPFakeModel writes.
const OMPFakeModel = "fake/m1"

// WriteOMPFakeModel writes a profile whose one model is served over chat completions at baseURL.
func WriteOMPFakeModel(t *testing.T, home, baseURL, config string) {
	t.Helper()
	WriteOMPProfile(t, home, "providers:\n  fake:\n    baseUrl: "+baseURL+"\n    api: openai-completions\n    apiKey: a-key\n"+
		"    models:\n      - id: m1\n        reasoning: false\n        contextWindow: 200000\n        maxTokens: 4096\n", config)
}

func OMPEnviron(home string) []string {
	return []string{"HOME=" + home, "OMP_PROFILE=legion", "PATH=/usr/local/bin:/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED=true"}
}

// OMPSetting is the value of the setting name that Oh My Pi reads in dir under env.
func OMPSetting[T any](t *testing.T, omp, dir string, env []string, name string) T {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), omp, "config", "get", name, "--json")
	cmd.Dir, cmd.Env = dir, env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("omp config get %s in %s: %v\n%s%s", name, dir, err, raw, stderr.String())
	}
	var setting struct{ Value *T }
	if err := json.Unmarshal(raw, &setting); err != nil || setting.Value == nil {
		t.Fatalf("omp config get %s printed %q (%v), want a value of type %T", name, raw, err, setting.Value)
	}
	return *setting.Value
}

func StateModel(t *testing.T, stdout string) string {
	t.Helper()
	for _, line := range strings.Split(stdout, "\n") {
		var frame OMPFrame
		if json.Unmarshal([]byte(line), &frame) != nil || frame.Type != "response" || frame.Command != "get_state" {
			continue
		}
		return frame.Data.Model.Provider + "/" + frame.Data.Model.ID
	}
	t.Fatalf("no answer to get_state in:\n%s", stdout)
	return ""
}

func SessionFiles(t *testing.T, sessions string) []string {
	t.Helper()
	var files []string
	if err := filepath.WalkDir(sessions, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".jsonl") {
			files = append(files, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	return files
}

func ModelChanges(t *testing.T, sessionFile string) []string {
	t.Helper()
	contents, err := os.ReadFile(sessionFile)
	if err != nil {
		t.Fatal(err)
	}
	var models []string
	for _, line := range bytes.Split(contents, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var record struct {
			Type  string `json:"type"`
			Model string `json:"model"`
		}
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatalf("parse session record %q: %v", line, err)
		}
		if record.Type == "model_change" {
			models = append(models, record.Model)
		}
	}
	return models
}
