package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func newRankReadersCommand(stdout io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rank-readers --since <RFC3339>",
		Short: "check which project daemons have recorded delivery rank since the reader release deployed",
		Long: `Read the latest admission blocks Dispatch stores for projects with a Legion setting.
Use a Dispatch bearer token that can list all projects. This command changes nothing.
Exit 0 for CLEAR, 1 when it lists projects that need checking, 3 for UNKNOWN, or 2 for invalid usage.`,
		Args: clicmd.NoArguments,
	}
	sinceText := cmd.Flags().String("since", "", "reader release deploy time in RFC3339")
	configPath := cmd.Flags().String("config", clicmd.DefaultConfigPath, "path to legion.yaml for Dispatch defaults")
	dispatchURL := cmd.Flags().String("dispatch-url", "", "Dispatch service base URL (default from legion.yaml)")
	tokenFile := cmd.Flags().String("dispatch-token-file", "", "file holding a Dispatch bearer token (default from legion.yaml)")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		since, err := time.Parse(time.RFC3339, *sinceText)
		if err != nil {
			return clicmd.Refuse(cmd, "--since must give the deploy time in RFC3339")
		}
		base, file := *dispatchURL, *tokenFile
		if base == "" || file == "" {
			cfg, err := config.LoadForValidation(*configPath, nil)
			if err != nil {
				return clicmd.Refuse(cmd, "cannot load Dispatch defaults from legion.yaml; check the configuration or supply both Dispatch flags")
			}
			if base == "" {
				base = cfg.DispatchURL
			}
			if file == "" {
				file = cfg.DispatchTokenFile
			}
		}
		endpoint, err := url.Parse(base)
		if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Host == "" ||
			endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" {
			return clicmd.Refuse(cmd, "--dispatch-url must give an HTTP or HTTPS service base URL without credentials, a query or a fragment")
		}
		if file == "" {
			return clicmd.Refuse(cmd, "--dispatch-token-file must name a Dispatch bearer token file")
		}
		token, err := config.ReadSecretPointer("--dispatch-token-file", file)
		if err != nil {
			return clicmd.Refuse(cmd, "cannot read a nonempty bearer token from --dispatch-token-file")
		}
		client := dispatch.New(endpoint.String(), api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
		return runRankReaders(ctx, client, token, since, *sinceText, stdout)
	})
	return cmd
}

var dispatchRefusalCode = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

func runRankReaders(ctx context.Context, client *dispatch.HTTPClient, token string, since time.Time, sinceText string, stdout io.Writer) int {
	unknown := func(why string) int {
		fmt.Fprintln(stdout, "UNKNOWN: "+why)
		return 3
	}
	projects, err := readAdmissionBlocks(ctx, client)
	var refusal *dispatch.Error
	switch {
	case errors.As(err, &refusal):
		why := fmt.Sprintf("Dispatch returned HTTP %d", refusal.Status)
		if dispatchRefusalCode.MatchString(refusal.Code) && !strings.Contains(refusal.Code, token) {
			why += " " + refusal.Code
		}
		return unknown(why)
	case dispatch.Unreachable(err), dispatch.TransportRefusal(err):
		return unknown("Dispatch did not answer the admission block read")
	case err != nil:
		return unknown("Dispatch returned an unreadable admission block list")
	}
	stored := 0
	for _, project := range projects {
		if project.block != nil {
			stored++
		}
	}
	fmt.Fprintf(stdout, "listed %d projects with a Legion setting; read %d admission blocks; deploy time %s\n", len(projects), stored, sinceText)
	if len(projects) == 0 {
		return unknown("Dispatch listed no projects with a Legion setting")
	}
	named := 0
	for _, project := range projects {
		block := project.block
		var why string
		switch {
		case block == nil:
			why = "no admission block"
		case block.Admission.Rank == nil:
			why = "its admission block holds no rank object"
		case block.ObservedAt == nil:
			return unknown("Dispatch did not give the storage time of an admission block")
		case block.ObservedAt.Before(since):
			why = fmt.Sprintf("its admission block was stored at %s, before %s", block.ObservedAt.Format(time.RFC3339Nano), sinceText)
		default:
			continue
		}
		fmt.Fprintf(stdout, "%s: %s\n", project.key, why)
		named++
	}
	if named == 0 {
		fmt.Fprintln(stdout, "CLEAR")
		return 0
	}
	fmt.Fprintf(stdout, "NAMED %d\n", named)
	return 1
}

type readProject struct {
	key   string
	block *legion.ProjectAdmissionBlock
}

func readAdmissionBlocks(ctx context.Context, client *dispatch.HTTPClient) ([]readProject, error) {
	listed, err := client.ProjectKeys(ctx)
	if err != nil {
		return nil, err
	}
	var projects []readProject
	for _, key := range listed {
		block, err := client.AdmissionBlock(ctx, key)
		if err != nil {
			return nil, err
		}
		if block == nil {
			named, err := client.NamesDaemon(ctx, key)
			if err != nil {
				return nil, err
			}
			if !named {
				continue
			}
		}
		projects = append(projects, readProject{key, block})
	}
	return projects, nil
}
