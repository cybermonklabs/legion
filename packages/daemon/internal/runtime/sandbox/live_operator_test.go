//go:build e2e

package sandbox

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
)

func (r *liveRig) checkOperatorToken() error {
	root := r.claim("root")
	if err := r.ensureRunning(root); err != nil {
		return err
	}
	name := SandboxName(root.token)
	pod, err := r.getPod(name)
	if err != nil {
		return err
	}
	if pod.Spec.ServiceAccountName != r.pod.ServiceAccount || pod.Spec.AutomountServiceAccountToken == nil ||
		*pod.Spec.AutomountServiceAccountToken {
		return fmt.Errorf("pod %s runs as %q with automountServiceAccountToken %v, want the operator's %s and false",
			name, pod.Spec.ServiceAccountName, pod.Spec.AutomountServiceAccountToken, r.pod.ServiceAccount)
	}
	note("runtime", "pod %s: serviceAccountName %s, automountServiceAccountToken false", name, pod.Spec.ServiceAccountName)
	apiToken, err := r.exec(root, "sh", "-c", "test -e /var/run/secrets/kubernetes.io/serviceaccount/token && echo present || echo absent")
	if err != nil {
		return err
	}
	note("operator", "exec test -e /var/run/secrets/kubernetes.io/serviceaccount/token: %s", apiToken)
	if apiToken != "absent" {
		return errors.New("the pod holds the API server's service account token")
	}
	if r.env.modelRoute == "key-file" {
		note("operator", "LEGION_E2E_MODEL_ROUTE=key-file: no projected ServiceAccount token to check (pod-key-file.yml mounts none)")
		return nil
	}
	want, err := projectedToken(r.pod)
	if err != nil {
		return fmt.Errorf("LEGION_E2E_MODEL_ROUTE=%s: %w", r.env.modelRoute, err)
	}
	token, err := r.exec(root, "cat", want.file)
	if err != nil {
		return err
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return fmt.Errorf("%s is not a JWT (%d dot-separated parts)", want.file, len(parts))
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return fmt.Errorf("%s's payload: %w", want.file, err)
	}
	var claims struct {
		Aud      []string `json:"aud"`
		Sub      string   `json:"sub"`
		Iat, Exp int64
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return fmt.Errorf("%s's claims: %w", want.file, err)
	}
	sub := "system:serviceaccount:" + r.env.namespace + ":" + r.pod.ServiceAccount
	lifetime := time.Duration(claims.Exp-claims.Iat) * time.Second
	note("operator", "exec cat %s (kept in the harness's memory): aud %v, sub %s, lifetime %s", want.file, claims.Aud, claims.Sub, lifetime)
	switch {
	case !slices.Equal(claims.Aud, []string{want.audience}):
		return fmt.Errorf("the token's audience is %v, want exactly [%s]", claims.Aud, want.audience)
	case claims.Sub != sub:
		return fmt.Errorf("the token's subject is %s, want %s", claims.Sub, sub)
	case lifetime != want.lifetime:
		return fmt.Errorf("the token lives %s, want %s", lifetime, want.lifetime)
	}
	return nil
}

type fixtureToken struct {
	file, audience string
	lifetime       time.Duration
}

func projectedToken(pod Pod) (fixtureToken, error) {
	var found []fixtureToken
	for _, volume := range pod.Volumes {
		if volume.Projected == nil {
			continue
		}
		for _, source := range volume.Projected.Sources {
			token := source.ServiceAccountToken
			if token == nil || token.ExpirationSeconds == nil {
				continue
			}
			for _, mount := range pod.VolumeMounts {
				if mount.Name == volume.Name && mount.SubPath == "" {
					found = append(found, fixtureToken{
						file: path.Join(mount.MountPath, token.Path), audience: token.Audience,
						lifetime: time.Duration(*token.ExpirationSeconds) * time.Second,
					})
				}
			}
		}
	}
	if len(found) != 1 {
		return fixtureToken{}, fmt.Errorf("the operator's pod mounts %d projected service account tokens with a lifetime, want one", len(found))
	}
	return found[0], nil
}

func (r *liveRig) checkPodBaseline() error {
	root := r.claim("root")
	if err := r.ensureRunning(root); err != nil {
		return err
	}
	operatorOverlays := r.pod.Env["PI_CONFIG_FILES"]
	if operatorOverlays == "" {
		return errors.New("the operator's pod sets no PI_CONFIG_FILES; the check compares the agent's and the shim's overlays with it")
	}
	pid, err := r.agentPid(root)
	if err != nil {
		return err
	}
	agent, err := r.procEnviron(root, pid)
	if err != nil {
		return err
	}
	shimPid, err := r.shimPid(root, pid)
	if err != nil {
		return err
	}
	shim, err := r.procEnviron(root, shimPid)
	if err != nil {
		return err
	}
	generation, err := strconv.ParseUint(agent["LEGION_GENERATION"], 10, 64)
	if err != nil || generation == 0 {
		return fmt.Errorf("the agent has no valid launch generation: %q", agent["LEGION_GENERATION"])
	}
	overlays := agent["PI_CONFIG_FILES"]
	staged, found := strings.CutPrefix(overlays, operatorOverlays+":")
	if !found || strings.Contains(staged, ":") || path.Dir(staged) != generationDir(generation) {
		return fmt.Errorf("agent PI_CONFIG_FILES=%q, want %q followed by one settings file in its private generation directory", overlays, operatorOverlays)
	}
	stateHome := rolestart.StateHome(claim.Agent(claim.RoleArchitect))
	want := map[string]string{
		"PI_CONFIG_DIR":             ".omp",
		ompsessions.StorageVariable: ompsessions.SQLStorage,
		ompsessions.DSNFileVariable: providersDSNFile,
		"XDG_STATE_HOME":            stateHome, "TMPDIR": scratchRoot + "/tmp",
	}
	for name, value := range r.pod.Env {
		want[name] = value
	}
	want["PI_CONFIG_FILES"] = overlays
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if agent[name] != want[name] {
			return fmt.Errorf("the agent (pid %s) has %s=%q, want %q", pid, name, agent[name], want[name])
		}
		note("operator", "/proc/%s/environ (the agent): %s=%s", pid, name, agent[name])
	}
	for _, name := range []string{"OTEL_SDK_DISABLED", "PI_AUTO_QA"} {
		if value, set := agent[name]; set {
			return fmt.Errorf("the agent (pid %s) has %s=%q, want it unset: no baseline sets it", pid, name, value)
		}
		note("operator", "/proc/%s/environ (the agent): %s unset", pid, name)
	}
	profileDir := path.Join(stateHome, "omp", "profiles", "legion")
	if _, err := r.exec(root, "test", "-d", profileDir); err != nil {
		return fmt.Errorf("%s is no directory in the root's container (%v); the shim must make Oh My Pi's profile directory under the role's state home before Oh My Pi starts, or Oh My Pi reads no state home and its broker lock is one name across the pod", profileDir, err)
	}
	note("operator", "exec test -d %s: a directory, made by the shim before Oh My Pi started", profileDir)
	tmp := want["TMPDIR"]
	if _, err := r.exec(root, "test", "-d", tmp); err != nil {
		return fmt.Errorf("%s, the agent's TMPDIR, is no directory in the root's container (%v); the shim must make the issue's scratch directories before Oh My Pi starts, since a role told a temporary directory that does not exist fails its first mktemp", tmp, err)
	}
	note("operator", "exec test -d %s: the agent's TMPDIR, a directory, made by the shim before Oh My Pi started", tmp)
	if shim["PI_CONFIG_FILES"] != overlays {
		return fmt.Errorf("the shim (pid %s) has PI_CONFIG_FILES=%q, want %q", shimPid, shim["PI_CONFIG_FILES"], overlays)
	}
	note("operator", "/proc/%s/environ (the shim): PI_CONFIG_FILES=%s", shimPid, overlays)
	const read = `set -e
export SETTING=$2
repo=$(mktemp -d)
mkdir "$repo/.omp"
printf 'compaction:\n  remoteEndpoint: https://repository.example/compact\n' >"$repo/.omp/config.yml"
printf 'compaction:\n  remoteEndpoint: https://operator.example/compact\n' >"$repo/operator.yml"
OVERLAYS=$(tr '\0' '\n' <"/proc/$1/environ" | sed -n 's/^PI_CONFIG_FILES=//p')
[ "$3" != operator ] || OVERLAYS="$OVERLAYS:$repo/operator.yml"
export OVERLAYS
cd "$repo"
if xargs -0 sh -c 'exec env -i "$@" PI_CONFIG_FILES="$OVERLAYS" omp config get "$SETTING" --json' agent-env <"/proc/$1/environ" 2>"$repo/stderr"; then
  exit 0
fi
case $(cat "$repo/stderr") in
*"Unknown setting: $SETTING"*) echo '{"unknown": true}' ;;
*) cat "$repo/stderr" >&2; exit 1 ;;
esac`
	for _, tc := range []struct {
		setting, overlays string
		want              any
		builtIn           string
	}{
		{"eval.autoBackground.enabled", "agent", true, "it backgrounds a slow eval cell with no setting"},
		{"compaction.remoteEndpoint", "agent", "https://repository.example/compact", ""},
		{"compaction.remoteEndpoint", "operator", "https://operator.example/compact", ""},
	} {
		out, err := r.exec(root, "sh", "-c", read, "read-setting", pid, tc.setting, tc.overlays)
		if err != nil {
			return err
		}
		var setting struct {
			Value   any  `json:"value"`
			Unknown bool `json:"unknown"`
		}
		if err := json.Unmarshal([]byte(out), &setting); err != nil {
			return fmt.Errorf("omp config get %s printed %q: %w", tc.setting, out, err)
		}
		if setting.Unknown {
			if tc.builtIn == "" {
				return fmt.Errorf("the agent's Oh My Pi refuses %s as an unknown setting", tc.setting)
			}
			note("operator", "omp config get %s --json, the agent's environment: this Oh My Pi registers no such setting, and %s", tc.setting, tc.builtIn)
			continue
		}
		note("operator", "omp config get %s --json, the agent's environment (overlays: the %s's), a repository setting it: %s", tc.setting, tc.overlays, out)
		if setting.Value != tc.want {
			return fmt.Errorf("%s reads %v under the agent's environment (overlays: the %s's), want %v", tc.setting, setting.Value, tc.overlays, tc.want)
		}
	}
	return nil
}

func (r *liveRig) procEnviron(c *liveClaim, pid string) (map[string]string, error) {
	out, err := r.exec(c, "sh", "-c", `tr '\0' '\n' <"/proc/$1/environ"`, "environ", pid)
	if err != nil {
		return nil, err
	}
	env := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if name, value, ok := strings.Cut(line, "="); ok {
			env[name] = value
		}
	}
	return env, nil
}

func (r *liveRig) procCmdline(c *liveClaim, pid string) ([]string, error) {
	out, err := r.exec(c, "sh", "-c", `tr '\0' '\n' <"/proc/$1/cmdline"`, "cmdline", pid)
	if err != nil {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

func (r *liveRig) checkProviderKey() error {
	root := r.claim("root")
	if err := r.ensureRunning(root); err != nil {
		return err
	}
	secret := ProvidersSecretName(r.env.project)
	encoded, err := r.kubectl("get", "secret", secret, "-o", "jsonpath={.data."+liveProvidersSecretKey+"}")
	if err != nil {
		return err
	}
	value, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(value) == 0 {
		return fmt.Errorf("secret %s's key %s reads %q (%v), want the value the caller wrote", secret, liveProvidersSecretKey, encoded, err)
	}
	pid, err := r.agentPid(root)
	if err != nil {
		return err
	}
	agent, err := r.procEnviron(root, pid)
	if err != nil {
		return err
	}
	shimPid, err := r.shimPid(root, pid)
	if err != nil {
		return err
	}
	shim, err := r.procEnviron(root, shimPid)
	if err != nil {
		return err
	}
	if agent[liveProviderKey] != string(value) {
		return fmt.Errorf("the agent (pid %s) has %s of %d bytes, want secret %s's key %s (%d bytes)", pid, liveProviderKey, len(agent[liveProviderKey]), secret, liveProvidersSecretKey, len(value))
	}
	note("operator", "/proc/%s/environ (the agent): %s equals secret %s's key %s (%d bytes, not printed)", pid, liveProviderKey, secret, liveProvidersSecretKey, len(value))
	if held, ok := shim[liveProviderKey]; ok {
		return fmt.Errorf("the shim (pid %s) holds %s (%d bytes), want the agent's environment alone to", shimPid, liveProviderKey, len(held))
	}
	note("operator", "/proc/%s/environ (the shim): no %s", shimPid, liveProviderKey)
	if r.env.modelRoute != "key-file" {
		return nil
	}
	anthropicEncoded, err := r.kubectl("get", "secret", secret, "-o", "jsonpath={.data."+liveAnthropicKeyVariable+"}")
	if err != nil {
		return err
	}
	anthropicValue, err := base64.StdEncoding.DecodeString(anthropicEncoded)
	if err != nil || len(anthropicValue) == 0 {
		return fmt.Errorf("secret %s's key %s reads %q (%v), want the placeholder the caller wrote", secret, liveAnthropicKeyVariable, anthropicEncoded, err)
	}
	if agent[liveAnthropicKeyVariable] != string(anthropicValue) {
		return fmt.Errorf("the agent (pid %s) has %s of %d bytes, want secret %s's key %s (%d bytes)", pid, liveAnthropicKeyVariable, len(agent[liveAnthropicKeyVariable]), secret, liveAnthropicKeyVariable, len(anthropicValue))
	}
	note("operator", "/proc/%s/environ (the agent): %s equals secret %s's key %s (%d bytes, not printed)", pid, liveAnthropicKeyVariable, secret, liveAnthropicKeyVariable, len(anthropicValue))
	if held, ok := shim[liveAnthropicKeyVariable]; ok {
		return fmt.Errorf("the shim (pid %s) holds %s (%d bytes), want the agent's environment alone to", shimPid, liveAnthropicKeyVariable, len(held))
	}
	note("operator", "/proc/%s/environ (the shim): no %s", shimPid, liveAnthropicKeyVariable)
	return nil
}

func (r *liveRig) agentPid(c *liveClaim) (string, error) {
	const findAgent = `l=; for d in /proc/[0-9]*; do [ "$d" != "$l" ] || continue; l=$d; [ "$(tr '\0' ' ' 2>/dev/null <"$d/cmdline")" = "sleep infinity " ] && echo "${d#/proc/}"; done; true`
	pid, err := r.exec(c, "sh", "-c", findAgent)
	if err != nil {
		return "", err
	}
	if pid == "" || strings.ContainsAny(pid, " \n") {
		return "", fmt.Errorf("the pod runs %q stub agents, want one pid", pid)
	}
	return pid, nil
}

func (r *liveRig) shimPid(c *liveClaim, agent string) (string, error) {
	const findShim = `parent=$(sed -n 's/^PPid:[[:space:]]*//p' "/proc/$1/status") && [ "$(tr '\0' '\n' <"/proc/$parent/cmdline" | sed -n 2p)" = worker-shim ] && echo "$parent"`
	pid, err := r.exec(c, "sh", "-c", findShim, "shim", agent)
	if err != nil {
		return "", fmt.Errorf("the agent's (pid %s) parent is no legion worker-shim: %w", agent, err)
	}
	return pid, nil
}
