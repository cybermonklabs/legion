package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/infra/internal/censusfixturetest"
)

const (
	censusRunID   = "9007199254740993"
	censusAttempt = "1"
	layoutPath    = "/api/v1/namespaces/hub/configmaps/envoy-layout-step"
)

type processResult struct {
	Command string `json:"command"`
	Exit    int    `json:"exit"`
}

type releasedPlugin struct {
	plugin, home, work, out string
	processes               []processResult
}

func (p *releasedPlugin) run(ctx context.Context, dir string, env []string, label string, args ...string) ([]byte, []byte, error) {
	stdout, stderr, exit, err := execSplit(ctx, dir, env, args[0], args[1:]...)
	p.processes = append(p.processes, processResult{Command: label, Exit: exit})
	return stdout, stderr, err
}

func (p *releasedPlugin) stack(ctx context.Context, name string, program map[string]any) (string, []string, error) {
	dir := filepath.Join(p.work, name)
	if err := os.MkdirAll(filepath.Join(dir, "backend"), 0o700); err != nil {
		return "", nil, err
	}
	program["name"] = name
	program["runtime"] = "yaml"
	program["plugins"] = map[string]any{"providers": []any{map[string]any{"name": "envoy-infra", "path": filepath.Dir(p.plugin)}}}
	text, err := json.MarshalIndent(program, "", "  ")
	if err != nil {
		return "", nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "Pulumi.yaml"), text, 0o600); err != nil {
		return "", nil, err
	}
	env := append(os.Environ(),
		"PULUMI_HOME="+p.home,
		"PULUMI_BACKEND_URL=file://"+filepath.Join(dir, "backend"),
		"PULUMI_CONFIG_PASSPHRASE=test",
		"PULUMI_SKIP_UPDATE_CHECK=true",
		"PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION=true",
		"PULUMI_DISABLE_REGISTRY_RESOLVE=true",
		"PULUMI_IGNORE_AMBIENT_PLUGINS=true",
	)
	if _, stderr, err := p.run(ctx, dir, env, "pulumi stack init ("+name+")", "pulumi", "stack", "init", "test", "--non-interactive"); err != nil {
		return "", nil, fmt.Errorf("pulumi stack init %s: %w: %s", name, err, stderr)
	}
	return dir, env, nil
}

func (p *releasedPlugin) kubeconfigStack(ctx context.Context, name string, program map[string]any, kubeconfig string) (string, []string, error) {
	program["config"] = map[string]any{"kubeconfig": map[string]any{"type": "string", "secret": true}}
	dir, env, err := p.stack(ctx, name, program)
	if err != nil {
		return "", nil, err
	}
	cmd := exec.CommandContext(ctx, "pulumi", "config", "set", "kubeconfig", "--secret", "--stack", "test", "--non-interactive")
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdin = strings.NewReader(kubeconfig)
	err = cmd.Run()
	exit := -1
	if cmd.ProcessState != nil {
		exit = cmd.ProcessState.ExitCode()
	}
	p.processes = append(p.processes, processResult{Command: "pulumi config set kubeconfig (" + name + ")", Exit: exit})
	if err != nil {
		return "", nil, fmt.Errorf("pulumi config set kubeconfig %s: %w", name, err)
	}
	return dir, env, nil
}

func runPluginAndCommand(ctx context.Context, p *releasedPlugin, cli, version, commit string, obs *observations) ([]censusfixturetest.Request, error) {
	problems := errors.Join(readSchema(ctx, p, version), digestGraphs(ctx, p, obs))
	fixture, err := censusfixturetest.New(filepath.Join(p.work, "census-fixture"))
	if err != nil {
		return nil, errors.Join(problems, err)
	}
	defer fixture.Close()
	problems = errors.Join(problems, previewGate(ctx, p, fixture, obs))
	fixture.SetKubernetesReadStatus("configmap", 403)
	problems = errors.Join(problems, readRefusedStep(ctx, p, fixture, obs), readRefusedCensus(ctx, p, fixture, cli, commit, obs))
	return fixture.Trace(), problems
}

func readSchema(ctx context.Context, p *releasedPlugin, version string) error {
	schema, stderr, err := p.run(ctx, p.work, append(os.Environ(), "PULUMI_HOME="+p.home), "pulumi package get-schema", "pulumi", "package", "get-schema", p.plugin)
	if writeErr := os.WriteFile(filepath.Join(p.out, "schema.json"), schema, 0o600); writeErr != nil {
		return writeErr
	}
	if err != nil {
		return fmt.Errorf("pulumi package get-schema: %w: %s", err, stderr)
	}
	return checkSchema(schema, version)
}

func digestGraphs(ctx context.Context, p *releasedPlugin, obs *observations) error {
	invoke := func(authConf string) map[string]any {
		return map[string]any{"fn::invoke": map[string]any{
			"function":  "envoy-infra:index:declaredGraphDigest",
			"arguments": map[string]any{"authConf": authConf},
			"return":    "digest",
		}}
	}
	dir, env, err := p.stack(ctx, "early-provider-digest", map[string]any{
		"variables": map[string]any{"base": invoke(baseGraphFixture), "mutated": invoke(mutatedGraphFixture)},
		"outputs":   map[string]any{"base": "${base}", "mutated": "${mutated}"},
	})
	if err != nil {
		return err
	}
	up, stderr, err := p.run(ctx, dir, env, "pulumi up (digest)", "pulumi", "up", "--stack", "test", "--yes", "--skip-preview", "--non-interactive")
	if writeErr := os.WriteFile(filepath.Join(p.out, "digest-up.log"), append(up, stderr...), 0o600); writeErr != nil {
		return writeErr
	}
	if err != nil {
		return fmt.Errorf("pulumi up of the digest program: %w", err)
	}
	outputs, stderr, err := p.run(ctx, dir, env, "pulumi stack output (digest)", "pulumi", "stack", "output", "--stack", "test", "--json", "--show-secrets", "--non-interactive")
	if err != nil {
		return fmt.Errorf("pulumi stack output of the digest program: %w: %s", err, stderr)
	}
	var digests struct{ Base, Mutated string }
	if err := json.Unmarshal(outputs, &digests); err != nil {
		return fmt.Errorf("read the digest program's outputs: %w", err)
	}
	obs.Digest, obs.MutatedDigest = digests.Base, digests.Mutated
	return nil
}

func previewGate(ctx context.Context, p *releasedPlugin, fixture *censusfixturetest.Fixture, obs *observations) error {
	dir, env, err := p.kubeconfigStack(ctx, "early-provider-gate", map[string]any{"resources": map[string]any{"gate": map[string]any{
		"type": "envoy-infra:index:CensusGate",
		"properties": map[string]any{
			"source":    "live",
			"dropKinds": []string{"example-kind"},
			"live": map[string]any{
				"kubeconfig":           "${kubeconfig}",
				"hubNamespace":         "hub",
				"censusNamespace":      "census",
				"statefulSetName":      "hub",
				"brokerUrl":            fixture.BrokerURL,
				"credentialsFile":      fixture.CredentialsFile,
				"readerServiceAccount": fixture.ReaderServiceAccount,
				"brokerAudience":       fixture.BrokerAudience,
			},
		},
	}}}, fixture.Kubeconfig)
	if err != nil {
		return err
	}
	before, requests := fixture.Effects(), len(fixture.Trace())
	preview, stderr, err := p.run(ctx, dir, env, "pulumi preview (gate)", "pulumi", "preview", "--stack", "test", "--json", "--non-interactive")
	if writeErr := os.WriteFile(filepath.Join(p.out, "gate-preview.json"), preview, 0o600); writeErr != nil {
		return writeErr
	}
	after := fixture.Effects()
	obs.PreviewSucceeded = err == nil
	obs.PreviewJobs = after.Jobs - before.Jobs
	obs.PreviewMints = after.Mints - before.Mints
	obs.PreviewHoldReads = after.HoldReads - before.HoldReads
	obs.PreviewDeletes = after.Deletes - before.Deletes
	obs.PreviewRequests = len(fixture.Trace()) - requests
	if err != nil {
		return os.WriteFile(filepath.Join(p.out, "gate-preview.stderr.log"), stderr, 0o600)
	}
	var steps struct {
		Steps []struct{ Op, URN string } `json:"steps"`
	}
	if err := json.Unmarshal(preview, &steps); err != nil {
		return fmt.Errorf("read the gate's preview: %w", err)
	}
	for _, step := range steps.Steps {
		obs.PreviewHasGateCreate = obs.PreviewHasGateCreate || (step.Op == "create" && strings.HasSuffix(step.URN, "::envoy-infra:index:CensusGate::gate"))
	}
	return nil
}

func readRefusedStep(ctx context.Context, p *releasedPlugin, fixture *censusfixturetest.Fixture, obs *observations) error {
	dir, env, err := p.kubeconfigStack(ctx, "early-provider-step", map[string]any{
		"variables": map[string]any{"step": map[string]any{"fn::invoke": map[string]any{
			"function":  "envoy-infra:index:readLayoutStep",
			"arguments": map[string]any{"kubeconfig": "${kubeconfig}", "namespace": "hub", "statefulSetName": "hub"},
			"return":    "step",
		}}},
		"outputs": map[string]any{"step": "${step}"},
	}, fixture.Kubeconfig)
	if err != nil {
		return err
	}
	requests := len(fixture.Trace())
	stdout, stderr, err := p.run(ctx, dir, env, "pulumi preview (refused step read)", "pulumi", "preview", "--stack", "test", "--non-interactive")
	output := append(stdout, stderr...)
	obs.StepRefused = err != nil
	obs.StepLeakedSecret = bytes.Contains(output, []byte("explicit-kube-token"))
	obs.StepReadRequests = refusedLayoutReads(fixture.Trace()[requests:])
	return os.WriteFile(filepath.Join(p.out, "step-preview.log"), output, 0o600)
}

func readRefusedCensus(ctx context.Context, p *releasedPlugin, fixture *censusfixturetest.Fixture, cli, commit string, obs *observations) error {
	before, requests := fixture.Effects(), len(fixture.Trace())
	stdout, stderr, exit, _ := execSplit(ctx, "", commandEnv(fixture.Env()), cli, "census", "read",
		"--kubeconfig", fixture.KubeconfigFile,
		"--hub-namespace", "hub",
		"--census-namespace", "census",
		"--statefulset", "hub",
		"--broker-url", fixture.BrokerURL,
		"--credentials-file", fixture.CredentialsFile,
		"--reader-service-account", fixture.ReaderServiceAccount,
		"--broker-audience", fixture.BrokerAudience,
		"--run-id", censusRunID,
		"--attempt", censusAttempt,
		"--commit", commit)
	p.processes = append(p.processes, processResult{Command: "envoy-infra census read", Exit: exit})
	obs.CLIExit = exit
	obs.CLIJobs = fixture.Effects().Jobs - before.Jobs
	obs.CLIConfigMapRequests = refusedLayoutReads(fixture.Trace()[requests:])
	if err := checkRefusedEnvelope(stdout, censusRunID, censusAttempt, commit); err != nil {
		obs.CLIEnvelopeProblem = err.Error()
	}
	return errors.Join(
		os.WriteFile(filepath.Join(p.out, "cli-stdout.json"), stdout, 0o600),
		os.WriteFile(filepath.Join(p.out, "cli-stderr.log"), stderr, 0o600))
}

func refusedLayoutReads(trace []censusfixturetest.Request) int {
	count := 0
	for _, request := range trace {
		if request.Method == "GET" && request.Path == layoutPath && request.Status == 403 {
			count++
		}
	}
	return count
}

func commandEnv(fixture []string) []string {
	var env []string
	for _, entry := range append(os.Environ(), fixture...) {
		if !strings.HasPrefix(entry, "ENVOY_TEST_HUB_RULE=") {
			env = append(env, entry)
		}
	}
	return env
}

func execSplit(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, []byte, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	exit := 0
	if err != nil {
		exit = -1
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			exit = exitErr.ExitCode()
		}
	}
	return stdout.Bytes(), stderr.Bytes(), exit, err
}
