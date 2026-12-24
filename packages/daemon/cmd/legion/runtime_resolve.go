package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
)

func newRuntimeCommand(stdout io.Writer) *cobra.Command {
	var configPath, key string
	resolve := &cobra.Command{
		Use:   "resolve",
		Short: "Show the work and prompt named by a runtime handle",
		Args:  noArguments,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.LoadForValidation(configPath, nil)
			if err != nil {
				return err
			}
			resolver := handle.New(cfg.DispatchURL, cfg.DispatchRuntimeTokenFile)
			work, err := resolver.Inspect(cmd.Context(), key)
			if err != nil {
				return err
			}
			dir, err := os.MkdirTemp("", "legion-runtime-resolve-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(dir)
			review := prompts.ReviewApprove
			if cfg.Projects[cfg.Project].CommentReviews {
				review = prompts.ReviewComment
			}
			composer, err := prompts.NewForReview(dir, review)
			if err != nil {
				return err
			}
			mode := "a2"
			if work.StepID != nil {
				mode = "a1"
			}
			spec := runtime.SpawnSpec{Issue: work.IssueKey, Role: legionclaim.Role(work.Role), Session: runtime.SessionStart{
				Issue: work.IssueKey, Role: work.Role, Mode: mode, RuntimeHandle: key,
			}}
			if cfg.InstructionsPath != "" {
				instructions, err := cfg.ReadInstructions()
				if err != nil {
					return err
				}
				if err := config.WriteDeploymentInstructions(instructions, dir, cfg.Project); err != nil {
					return err
				}
				spec.Prompt.DeploymentInstructionsPath = config.DeploymentInstructionsCopy(dir)
			}
			preparation := handle.SessionWork{Prompts: composer}
			if work.Checkout != nil {
				spec.Repository, err = ghrepo.Parse("runtime checkout repository", work.Checkout.Repo)
				if err != nil {
					return err
				}
				if err := checkRuntimeOverlayRepository(cmd.Context(), &cfg, spec.Repository); err != nil {
					return err
				}
				var closeReader func()
				preparation.ReadRole, closeReader, err = runtimeDiagnosticRoleReader(cfg, appauth.Options{})
				if err != nil {
					return err
				}
				defer closeReader()
			}
			if err := preparation.Compose(cmd.Context(), &spec, work); err != nil {
				return err
			}
			prompt, err := runtime.ComposePrompt(spec.Prompt)
			if err != nil {
				return err
			}
			out, err := json.MarshalIndent(work.Checkout, "", "  ")
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(stdout, "Role: %s\nModel: Oh My Pi configuration default (resolved at launch)\nCheckout: %s\n\n%s\n", work.Role, out, prompt)
			return err
		},
	}
	resolve.Flags().StringVar(&configPath, "config", "legion.yaml", "Legion configuration")
	resolve.Flags().StringVar(&key, "handle", "", "Dispatch runtime handle")
	_ = resolve.MarkFlagRequired("handle")
	return group(&cobra.Command{Use: "runtime", Short: "Inspect workspace runtime work"}, resolve)
}

func checkRuntimeOverlayRepository(ctx context.Context, cfg *config.Config, repo ghrepo.Repository) error {
	if cfg.OperatorTokenFile == "" {
		return fmt.Errorf("check the project's served repositories: operator_token_file is required")
	}
	bearer, err := config.ReadSecretPointer("operator_token_file", cfg.OperatorTokenFile)
	if err != nil {
		return err
	}
	address := net.JoinHostPort(dialHost(cfg.Bind), strconv.Itoa(cfg.Port))
	body, err := get(ctx, "http://"+address+"/legion/v1/state", bearer)
	if err != nil {
		return fmt.Errorf("check the project's served repositories: %w", err)
	}
	var state struct {
		Daemon       api.DaemonInfo       `json:"daemon"`
		Repositories api.RepositoriesView `json:"repositories"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		return fmt.Errorf("read the project's served repositories: %w", err)
	}
	if state.Daemon.Project != cfg.Project {
		return fmt.Errorf("the daemon serves project %s, not %s", state.Daemon.Project, cfg.Project)
	}
	repoName := repo.String()
	for i := range state.Repositories.Live {
		live := &state.Repositories.Live[i]
		if live.Apps != nil && live.Apps.Implement && live.Apps.Review &&
			strings.EqualFold(cmp.Or(live.ServedAs, live.Repo), repoName) {
			return nil
		}
	}
	return fmt.Errorf("the project does not serve overlay repository %s", repoName)
}

func runtimeDiagnosticRoleReader(cfg config.Config, options appauth.Options) (handle.RoleReader, func(), error) {
	git, err := exec.LookPath("git")
	if err != nil {
		return nil, nil, err
	}
	apps, err := config.ResolveGitHubApps(cfg.GitHubApps)
	if err != nil {
		return nil, nil, fmt.Errorf("configure the GitHub Review App read lease for role overlays: %w", err)
	}
	tokens := appauth.New(apps, options)
	return handle.NewRoleReader(git, cfg.GitOrigin, func(ctx context.Context, repo ghrepo.Repository) (string, error) {
		lease, err := tokens.ReadToken(ctx, appauth.Review, repo.Owner())
		if err != nil {
			return "", fmt.Errorf("get the GitHub Review App read lease for role overlays in %s: %w", repo, err)
		}
		return lease.Token, nil
	}), tokens.Close, nil
}
