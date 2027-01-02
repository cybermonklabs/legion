package hook

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const standbyLogLimitBytes = 1024 * 1024

var standbyBaseEnv = []string{"HOME", "PATH", "USER", "TMPDIR", "TEMP", "TMP", "LANG", "LC_ALL"}

var standbyPluginEnv = []string{
	"ACTIONS_ID_TOKEN_REQUEST_TOKEN", "ACTIONS_ID_TOKEN_REQUEST_URL", "AGENTBOX_HOST",
	"AGENT_SECRETS_DEVICE_LOGIN_FILE", "AGENT_SECRETS_ENROLL_WAIT", "AGENT_SECRETS_KEY_DIR",
	"AGENT_SECRETS_MACHINE_AUDIENCE", "AGENT_SECRETS_MACHINE_IDENTITY", "AGENT_SECRETS_MACHINE_TOKEN_FILE",
	"AGENT_SECRETS_PANE_REGISTRAR", "AGENT_SECRETS_PERSON", "AGENT_SECRETS_POOL_ACCOUNT",
	"AGENT_SECRETS_POOL_AUDIENCE", "AGENT_SECRETS_PROJECTS", "AGENT_SECRETS_SESSION",
	"AGENT_SECRETS_SIGNIN_CLIENT_ID", "AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE", "AGENT_SECRETS_SIGNIN_DIR",
	"AGENT_SECRETS_SIGNIN_ISSUER", "AGENT_SECRETS_URL", "AGENT_SESSION_OMP_ID", "CIPHER_TOKEN_FILE",
	"CODEX_HOME", "CODEX_ENVOY_POD_REGISTRATION_PID", "DISPATCH_BROKER_DPOP_KEY_FILE",
	"DISPATCH_BROKER_TOKEN_FILE", "DISPATCH_PUBLIC_URL", "DISPATCH_STATE_DIR", "DISPATCH_TOKEN",
	"DISPATCH_TOKEN_BROKER", "DISPATCH_TOKEN_BROKER_AS_OF", "DISPATCH_TOKEN_BROKER_READ",
	"DISPATCH_TOKEN_FILE", "DISPATCH_URL", "ENVOY_CONFIG_FILE", "ENVOY_HEARTBEAT_MS", "ENVOY_INBOUND",
	"ENVOY_MACHINE_ID", "ENVOY_NATIVE_NATS_URL", "ENVOY_NATS_URL", "ENVOY_SESSION_TITLE", "ENVOY_TOKEN",
	"ENVOY_TOKEN_FILE", "ENVOY_URL", "GCE_METADATA_HOST", "LEGION_CODEX_PANE_RECEIPT",
	"LEGION_CODEX_QUEUE_REMOTE", "LEGION_CODEX_THREAD_FILE", "LEGION_GENERATION", "NATS_AUTH",
	"NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE", "PERSON_SIGNIN_TRADE", "SLACK_POST_SECRET_NAME", "TMUX",
	"TMUX_PANE", "XDG_CONFIG_HOME", "XDG_RUNTIME_DIR", "XDG_STATE_HOME",
}

func codexStandbyLogFile(servers string) string { return filepath.Join(servers, "standby.log") }

func openStandbyLog(file string) (*os.File, error) {
	if err := hookkit.MkdirAllMode(filepath.Dir(file), 0o700); err != nil {
		return nil, err
	}
	var size int64
	if info, err := os.Stat(file); err == nil {
		size = info.Size()
	}
	log, err := os.OpenFile(file, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, hookkit.NodeError(err, "open", file, "")
	}
	if size >= standbyLogLimitBytes {
		if err := log.Truncate(0); err != nil {
			_ = log.Close()
			return nil, hookkit.NodeError(err, "ftruncate", "", "")
		}
	}
	if err := log.Chmod(0o600); err != nil {
		_ = log.Close()
		return nil, hookkit.NodeError(err, "fchmod", "", "")
	}
	return log, nil
}

type standbyStartError struct{ message string }

func (e *standbyStartError) Error() string { return e.message }

func (r *Run) standbyBundle() (string, error) {
	root, ok := r.ConfiguredEnv("PLUGIN_ROOT")
	if !ok {
		return "", &standbyStartError{"PLUGIN_ROOT is unset, so the Envoy channel bundle (<PLUGIN_ROOT>/dist/envoy-channel.js) cannot be found"}
	}
	return filepath.Join(root, "dist", "envoy-channel.js"), nil
}

func (r *Run) spawnCodexEnvoyStandby(pd string, pid int, started, logFile string) error {
	log, err := openStandbyLog(logFile)
	if err != nil {
		return err
	}
	defer log.Close()
	bundle, err := r.standbyBundle()
	if err != nil {
		return err
	}
	path, _ := r.Lookup("PATH")
	bun, err := lookPathIn("bun", path)
	if err != nil {
		return &standbyStartError{"spawn bun ENOENT"}
	}
	if resolved, err := filepath.EvalSymlinks(bun); err == nil {
		bun = resolved
	}
	env := []string{"PLUGIN_DATA=" + pd}
	for _, name := range append(append([]string{}, standbyBaseEnv...), standbyPluginEnv...) {
		if value, ok := r.Lookup(name); ok {
			env = append(env, name+"="+value)
		}
	}
	cmd := exec.Command(bun, bundle, "--codex-standby", strconv.Itoa(pid), started, "--from-hook")
	cmd.Dir = filepath.Dir(filepath.Dir(bundle))
	cmd.Env = env
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return &standbyStartError{hookkit.MessageFor(err)}
	}
	return cmd.Process.Release()
}
