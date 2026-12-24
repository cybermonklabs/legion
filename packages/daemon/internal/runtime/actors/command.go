package actors

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
)

const actorLegion = "/opt/legion/bin/legion"
const actorOMP = "/opt/omp/bin/omp"
const claudePluginRoot = "/opt/legion/claude-envoy"

func RoleStart(address, caFile string) func(context.Context, store.ActorOwnerRecord, runtime.SpawnSpec) (shimwire.LauncherStart, error) {
	return func(ctx context.Context, row store.ActorOwnerRecord, spec runtime.SpawnSpec) (shimwire.LauncherStart, error) {
		if err := ctx.Err(); err != nil {
			return shimwire.LauncherStart{}, err
		}
		if err := transport.ValidateAddress(address); err != nil {
			return shimwire.LauncherStart{}, err
		}
		if !path.IsAbs(caFile) {
			return shimwire.LauncherStart{}, errors.New("actor worker stream needs an absolute guest CA path")
		}
		prompt, arms, err := runtime.ComposeLaunchPrompt(&spec)
		if err != nil {
			return shimwire.LauncherStart{}, err
		}
		dir := shimwire.GenerationDir(spec.Generation)
		const tokenFile = "LEGION_BOOT_TOKEN"
		files := map[string]string{tokenFile: spec.BootToken, runtime.SystemPromptFile: prompt}
		env := make(map[string]string, len(spec.Env)+6)
		maps.Copy(env, spec.Env)
		for _, name := range []string{"DISPATCH_TOKEN", "DISPATCH_TOKEN_FILE", "NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE", "MODEL_GATEWAY_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS"} {
			delete(env, name)
		}
		env[tokenFile+"_FILE"] = path.Join(dir, tokenFile)
		env[transport.CAFileEnv] = caFile
		env["AGENT_ADMISSION_SOCKET"] = "/tmp/legion-actor-admission.sock"
		env["LEGION_ACTOR_UID"] = row.ActorUID
		if arms != "" {
			name := runtime.SystemPromptFile + runtime.SystemPromptArmsSuffix
			files[name] = arms
			env[runtime.SystemPromptArmsVariable] = path.Join(dir, name)
		}
		args := []string{actorLegion, "worker-shim", "--connect", address, "--boot-token-file", path.Join(dir, tokenFile), "--"}
		frame := shimwire.LauncherStart{ID: fmt.Sprintf("start-%d", spec.Generation), Generation: spec.Generation, Files: files}
		env["LEGION_ACTOR_SUSPEND"] = "1"
		promptPath := path.Join(dir, runtime.SystemPromptFile)
		switch runtime.Of(spec.Backend) {
		case runtime.BackendOmp:
			frame.AgentExecutable = actorOMP
			args = append(args, actorOMP, "--mode", "rpc", "--extension", "/opt/legion/pi-envoy", "--extension", "/opt/legion/pi-legion",
				"--model", spec.OhMyPiModel(), "--append-system-prompt", promptPath)
			switch {
			case spec.ResumeSession != "":
				args = append(args, "--resume="+spec.ResumeSession, "--resume-in-cwd")
				if !spec.ResumeByAgent {
					frame.ResumeSession = spec.ResumeSession
				}
			case spec.ResumeSessionFile != "":
				args = append(args, "--resume="+spec.ResumeSessionFile, "--resume-in-cwd")
				frame.ResumeFile = spec.ResumeSessionFile
			case spec.ResumeSessionID != "":
				args = append(args, "--resume", spec.ResumeSessionID, "--resume-in-cwd")
			}
		case runtime.BackendClaude:
			configDir := path.Join("/legion/.claude", string(spec.Role))
			mcp, err := claudelaunch.MCPConfig("/usr/local/bin/bun", claudePluginRoot, configDir)
			if err != nil {
				return frame, err
			}
			const mcpName = "claude-mcp.json"
			files[mcpName] = string(mcp)
			id := spec.ResumeSessionID
			if id == "" {
				id = spec.ResumeSession
			}
			if id == "" && spec.ResumeSessionFile != "" {
				var ok bool
				id, ok = claudelaunch.Transcript(spec.ResumeSessionFile)
				if !ok {
					return frame, errors.New("the recorded Claude transcript does not identify a session")
				}
			}
			resuming := id != ""
			if resuming && !claudelaunch.IsSessionID(id) {
				return frame, errors.New("the recorded Claude session ID is invalid")
			}
			if !resuming {
				id = claudelaunch.NewSessionID()
			}
			args = append(args, claudelaunch.Argv(claudelaunch.Paths{Legion: actorLegion, Claude: "/opt/legion/claude-code/bin/claude", PluginDir: claudePluginRoot},
				claudelaunch.Args{Role: spec.Role, MCPConfig: path.Join(dir, mcpName), Session: id, Resume: resuming, PromptFile: promptPath, Model: spec.Model})...)
			for _, entry := range claudelaunch.Environment(configDir) {
				name, value, _ := strings.Cut(entry, "=")
				env[name] = value
			}
			env[claudelaunch.SessionVariable] = id
		default:
			return frame, fmt.Errorf("unsupported agent backend %q", spec.Backend)
		}
		frame.Argv = args
		for _, name := range slices.Sorted(maps.Keys(env)) {
			frame.Env = append(frame.Env, name+"="+env[name])
		}
		return frame, frame.Validate()
	}
}
