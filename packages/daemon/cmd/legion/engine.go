package main

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/api"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func newEngineEventsCommand(stdout io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "events --project <KEY> [--after <sequence>]",
		Short: "Read one page of typed Dispatch events as JSON lines",
		Args:  noArguments,
	}
	project := cmd.Flags().String("project", "", "Dispatch project key")
	after := cmd.Flags().Int64("after", 0, "read events after this project sequence")
	configPath := cmd.Flags().String("config", defaultConfigPath, "path to legion.yaml for the Dispatch address and daemon identity")
	base := cmd.Flags().String("dispatch-url", "", "Dispatch service base URL (default from legion.yaml)")
	tokenFile := cmd.Flags().String("dispatch-token-file", "", "file holding an explicit Dispatch daemon bearer token")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if !legionclaim.IsProjectKey(*project) {
			return usageError{errors.New("--project must give a Dispatch project key")}
		}
		if *after < 0 {
			return usageError{errors.New("--after must be a nonnegative event sequence")}
		}
		client, err := engineReadClient(*configPath, *base, *tokenFile)
		if err != nil {
			return err
		}
		page, err := client.EngineEventsAfter(cmd.Context(), *project, *after)
		if err != nil {
			return err
		}
		// Do not print a cursor a caller might save until the entire page has decoded.
		events := make([]any, 0, len(page.Events))
		for _, wire := range page.Events {
			event, err := intake.DecodeEngineEvent(wire)
			if err != nil {
				return err
			}
			events = append(events, event.Value)
		}
		out := json.NewEncoder(stdout)
		for _, event := range events {
			if err := out.Encode(event); err != nil {
				return err
			}
		}
		return nil
	}
	return cmd
}

func engineReadClient(configPath, base, tokenFile string) (*dispatch.HTTPClient, error) {
	var cfg config.Config
	if base == "" || tokenFile == "" {
		var err error
		cfg, err = config.LoadForValidation(configPath, nil)
		if err != nil {
			return nil, err
		}
	}
	if base != "" {
		cfg.DispatchURL = base
	}
	endpoint, err := url.Parse(cfg.DispatchURL)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Host == "" ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" {
		return nil, errors.New("Dispatch address must be an HTTP or HTTPS URL without credentials, a query or a fragment")
	}
	if tokenFile == "" {
		return daemon.EngineReadClient(cfg, os.Getenv, slog.New(slog.DiscardHandler))
	}
	token, err := config.ReadSecretPointer("dispatch-token-file", tokenFile)
	if err != nil {
		return nil, err
	}
	return dispatch.New(cfg.DispatchURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)), nil
}
