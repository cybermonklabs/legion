package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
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
			var checkout string
			if work.Checkout != nil {
				repo, err := ghrepo.Parse("runtime checkout repository", work.Checkout.Repo)
				if err != nil {
					return err
				}
				location, err := workspace.Location(cfg.StateDir, repo, work.IssueKey)
				if err != nil {
					return err
				}
				if info, err := os.Stat(location.Clone); err == nil && info.IsDir() {
					checkout = location.Clone
				}
			}
			preparation := runtime.SessionWork{Prompts: composer, Models: cfg.ListedModels()}
			if err := preparation.Compose(cmd.Context(), &spec, work, checkout); err != nil {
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
			_, err = fmt.Fprintf(stdout, "Role: %s\nModel: %s\nCheckout: %s\n\n%s\n", work.Role, spec.OhMyPiModel(), out, prompt)
			return err
		},
	}
	resolve.Flags().StringVar(&configPath, "config", "legion.yaml", "Legion configuration")
	resolve.Flags().StringVar(&key, "handle", "", "Dispatch runtime handle")
	_ = resolve.MarkFlagRequired("handle")
	return group(&cobra.Command{Use: "runtime", Short: "Inspect workspace runtime work"}, resolve)
}
