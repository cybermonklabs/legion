package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/ghairlock"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// ghAirlockTick is how often `legion gh-airlock keep` brings the mirror to the role's gh files: a
// marker the daemon writes or removes reaches the relay within it, after the projection's sync.
const ghAirlockTick = 30 * time.Second

// newGhAirlockCommand is `legion gh-airlock`, the keeper of the broker grants a role's `legion gh`
// relay sends its GitHub calls through (internal/ghairlock): the worker shim starts `keep` beside
// its agent-secrets renewer, and `keep` runs `capture` as agent-secrets' child.
func newGhAirlockCommand(stderr io.Writer) *cobra.Command {
	return group(&cobra.Command{
		Use:    "gh-airlock",
		Short:  "the broker grants a role's legion gh sends its GitHub calls through: the worker shim runs keep, and keep runs capture under agent-secrets (never a person)",
		Hidden: true,
	},
		newGhAirlockKeepCommand(stderr),
		newGhAirlockCaptureCommand(stderr),
	)
}

// newGhAirlockKeepCommand is `legion gh-airlock keep`: every ghAirlockTick, and once with --once,
// a Keeper's Tick over the role's gh bundle (LEGION_GH_OWNERS_DIR), its agent-secrets key directory
// (AGENT_SECRETS_KEY_DIR) and the mirror (LEGION_GH_AIRLOCK_DIR), each release run by
// --agent-secrets-bin with this binary's `gh-airlock capture` as its child. A tick's failures are
// printed and the next tick tries again; with --once they exit 1.
func newGhAirlockKeepCommand(stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "keep --agent-secrets-bin <path> [--once] [--ttl <duration>] [--renew-before <duration>]",
		Short:  "keep a broker grant for each owner the role's gh files mark, in the airlock mirror",
		Hidden: true,
		Args:   noArguments,
	}
	flags := cmd.Flags()
	agentSecrets := flags.String("agent-secrets-bin", "", "the agent-secrets binary that releases each grant")
	once := flags.Bool("once", false, "run one tick and exit, 1 where it left an owner without its release")
	ttl := flags.Duration("ttl", ghairlock.DefaultTTL, "the lifetime each release asks for")
	renewBefore := flags.Duration("renew-before", ghairlock.DefaultRenewBefore, "release a grant's successor once less than this is left of its end")
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		switch {
		case *agentSecrets == "":
			return refuse(cmd, "--agent-secrets-bin is required")
		case *ttl <= 0:
			return refuse(cmd, "--ttl %s is not a positive duration", *ttl)
		case *renewBefore < 0 || *renewBefore >= *ttl:
			return refuse(cmd, "--renew-before %s is not at least 0 and less than --ttl %s, so every tick would renew", *renewBefore, *ttl)
		}
		keeper := &ghairlock.Keeper{AgentSecrets: *agentSecrets, TTL: *ttl, RenewBefore: *renewBefore, Env: os.Environ(), Now: time.Now,
			Run: func(ctx context.Context, argv, env []string) error { return runAgentSecrets(ctx, argv, env, stderr) }}
		for _, dir := range []struct {
			name string
			to   *string
		}{{"LEGION_GH_OWNERS_DIR", &keeper.Projection}, {"AGENT_SECRETS_KEY_DIR", &keeper.KeyDir}, {ghairlock.DirVar, &keeper.Mirror}} {
			if *dir.to = os.Getenv(dir.name); *dir.to == "" {
				fmt.Fprintf(stderr, "legion gh-airlock keep: %s is not set: the runtime names the role's gh bundle, agent-secrets key directory and airlock mirror\n", dir.name)
				return 1
			}
		}
		legion, err := os.Executable()
		if err != nil {
			printRefusal(stderr, "legion gh-airlock keep", fmt.Errorf("resolve this legion binary, which agent-secrets runs the capture with: %w", err))
			return 1
		}
		keeper.Legion = legion
		for {
			err := keeper.Tick(ctx)
			if err != nil {
				printRefusal(stderr, "legion gh-airlock keep", err)
			}
			if *once {
				if err != nil {
					return 1
				}
				return 0
			}
			select {
			case <-ctx.Done():
				return 0
			case <-time.After(ghAirlockTick):
			}
		}
	})
	return cmd
}

// runAgentSecrets is a Keeper's Run: argv under env, both its streams on stderr, and an exit's
// error naming the last line it wrote there, which is agent-secrets' refusal with its code or the
// capture's own error, without a URL's credential.
func runAgentSecrets(ctx context.Context, argv, env []string, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var output bytes.Buffer
	cmd.Env = env
	cmd.Stdout = stderr
	cmd.Stderr = io.MultiWriter(stderr, &output)
	err := cmd.Run()
	if err == nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
		return fmt.Errorf("agent-secrets: %w: %s", err, redact.URLCredentials(last))
	}
	return fmt.Errorf("agent-secrets: %w", err)
}

// newGhAirlockCaptureCommand is `legion gh-airlock capture`, which agent-secrets runs as its child
// for the keeper (ghairlock.Capture): it writes the grant agent-secrets released to --out, or exits
// 1 naming what it could not vouch for.
func newGhAirlockCaptureCommand(stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "capture --profile <NAME> --out <file>",
		Short:  "write the airlock grant agent-secrets released for a profile, for the keeper",
		Hidden: true,
		Args:   noArguments,
	}
	flags := cmd.Flags()
	profile := flags.String("profile", "", "the profile whose variable holds the grant's placeholder")
	out := flags.String("out", "", "the file the capture is written to, mode 0600")
	cmd.RunE = runs(func(context.Context, []string) int {
		if *profile == "" || *out == "" {
			return refuse(cmd, "--profile and --out are required")
		}
		if err := ghairlock.Capture(os.Environ(), *profile, *out); err != nil {
			printRefusal(stderr, "legion gh-airlock capture", err)
			return 1
		}
		return 0
	})
	return cmd
}
