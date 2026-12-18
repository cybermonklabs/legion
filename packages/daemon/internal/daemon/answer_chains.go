package daemon

import (
	"context"
	"path/filepath"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/answerchains"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// answerChainsUnreadable is the stable log message of each overlay a role may start on that the
// daemon's own process cannot read, which boot logs once the answer loop is on (checkAnswersHost)
// with answerchains.BootLine's text as its line.
const answerChainsUnreadable = "answers: a role's overlay the daemon cannot read"

// answerOperatorOverlays is the operator's share of every launch's PI_CONFIG_FILES, the overlays
// it names before the role's own (answerchains.Overlays' operator). It is the list each runtime
// names first:
//
//   - Under tmux, runtime.tmux.pi_config_files as the file lists it: runtime/tmux's panePairs
//     joins it before the role's role_config_files and its arms' overlays, and its checkPaneEnv
//     refuses a pane_env entry that would set PI_CONFIG_FILES itself.
//   - Under kubernetes, the entries of runtime.kubernetes.pod.env's PI_CONFIG_FILES, empty ones
//     left out as Oh My Pi leaves them out: runtime/sandbox's roleOperatorEnv puts the operator's
//     value before a launch's own overlays, and its operatorOverlays reads the same entries. A
//     launch that keeps a pod is told the whole value the pod was made with instead
//     (runtime/sandbox's launch.overlays), whose operator share is this list as it read then.
//
// It is none where the runtime's block names none, or there is no block.
func answerOperatorOverlays(cfg config.Config) []string {
	switch {
	case cfg.Runtime.Tmux != nil:
		return cfg.Runtime.Tmux.PiConfigFiles
	case cfg.Runtime.Kubernetes != nil:
		return capabilities.OverlayEntries(cfg.Runtime.Kubernetes.Pod.Env["PI_CONFIG_FILES"])
	}
	return nil
}

// answerChainsHome is the HOME of the read of an asking agent's fallback chains
// (answerchains.Read's home): a directory of its own under engineDir, the engine's directory
// (answerEngineDir), so under Kubernetes it is on the answer runner's shared volume, where the
// runner's container sees it too. It is not the engine's own home (`<engineDir>/home`): the engine
// writes its own settings there as Oh My Pi's default profile (`.omp/agent/config.yml`, which sets
// `retry.fallbackChains.judge` among others; answer's settings), and Oh My Pi reads that profile
// under its HOME, so a read there would compose the engine's settings with the asking agent's
// overlays and answer chains the agent never ran with.
func answerChainsHome(engineDir string) string {
	return filepath.Join(engineDir, "chains-home")
}

// answerWithChains reads the asking agent's whole overlay list afresh for each question, through
// the answer's starter, in one Oh My Pi run (answerchains.Read) under answerChainsHome and in a
// working directory of its own under the engine's work directory (answer.WorkDirectory), both of
// dir, the engine's directory. It hands ParseFallbackChains both configured objects in their key
// order: retry.fallbackChains and the complete raw merged modelRoles. Go neither normalizes roles
// nor expands chains. The answering Oh My Pi normalizes the roles and gives each assigned role
// without its own chain the default chain. Keeping both orders also preserves which chain wins
// when two keys match the refused model equally.
func (w *workflowRuntime) answerWithChains(cfg config.Config, rt runtime.Runtime, st *store.Store, dir string, environ []string, runAnswer func(context.Context, answer.Request) (answer.Reply, error)) func(context.Context, answer.Request) (answer.Reply, error) {
	getenv := func(name string) string {
		value, _ := envValue(environ, name)
		return value
	}
	resolver := answerchains.Resolver{
		Operator: answerOperatorOverlays(cfg), RoleFiles: cfg.RoleConfigFiles,
		Arms: launchVariants(st, cfg.ExperimentsDeclared(), cfg.StateDir),
		Read: answerchains.Read(cfg.OmpInvocation, getenv, answerChainsHome(dir), answer.WorkDirectory(dir), w.answers.start),
		Log:  w.log,
	}
	resolver.Launch, _ = rt.(runtime.LaunchOverlayReader)
	return func(ctx context.Context, req answer.Request) (answer.Reply, error) {
		req.FallbackChains = answer.FallbackChains{}
		var issue *record.Issue
		err := store.TransactWith(ctx, st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			issue, err = w.records.Issue(ctx, tx, req.Agent.Issue)
			return err
		})
		if err != nil {
			w.log.Warn("answer chains: the asking agent's issue could not be read, so its question carries no fallback chains",
				"role", req.Agent.Role, "issue", req.Agent.Issue, "error", err)
		} else if issue == nil {
			w.log.Warn("answer chains: the asking agent has no issue record, so its question carries no fallback chains",
				"role", req.Agent.Role, "issue", req.Agent.Issue)
		} else if settings := resolver.Chains(ctx, issue.Tree, req.Agent.Issue, req.Agent.Token, req.Agent.Role); settings.FallbackChains != nil {
			chains, err := answer.ParseFallbackChains(settings.FallbackChains, settings.ModelRoles)
			if err != nil {
				w.log.Warn("answer chains: the asking role's fallback chains could not be decoded, so its question carries none",
					"role", req.Agent.Role, "issue", req.Agent.Issue, "error", err)
			} else {
				req.FallbackChains = chains
			}
		}
		return runAnswer(ctx, req)
	}
}
