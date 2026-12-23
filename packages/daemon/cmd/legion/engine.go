package main

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"

	"github.com/spf13/cobra"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func newEngineGroup(stdout io.Writer) *cobra.Command {
	engine := group(&cobra.Command{Use: "engine", Short: "Read Dispatch engine facts"},
		newEngineEventsCommand(stdout), newEngineSnapshotCommand(stdout), newEngineViewCommand(stdout))
	addTestEngineRequest(engine, stdout)
	return engine
}

func newEngineEventsCommand(stdout io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "events --project <KEY> [--after <sequence>]",
		Short: "Read one page of typed Dispatch events as JSON lines",
		Args:  noArguments,
	}
	project := cmd.Flags().String("project", "", "Dispatch project key")
	after := cmd.Flags().Int64("after", 0, "read events after this project sequence")
	configPath := cmd.Flags().String("config", defaultConfigPath, "path to legion.yaml for the Dispatch address; AGENT_SECRETS_* supplies the daemon identity")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if !legionclaim.IsProjectKey(*project) {
			return usageError{errors.New("--project must give a Dispatch project key")}
		}
		if *after < 0 {
			return usageError{errors.New("--after must be a nonnegative event sequence")}
		}
		client, err := engineReadClient(*configPath)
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

func newEngineSnapshotCommand(stdout io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "snapshot --project <KEY>",
		Short: "Read the current Dispatch engine snapshot as JSON",
		Args:  noArguments,
	}
	project := cmd.Flags().String("project", "", "Dispatch project key")
	configPath := cmd.Flags().String("config", defaultConfigPath, "path to legion.yaml for the Dispatch address; AGENT_SECRETS_* supplies the daemon identity")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if !legionclaim.IsProjectKey(*project) {
			return usageError{errors.New("--project must give a Dispatch project key")}
		}
		client, err := engineReadClient(*configPath)
		if err != nil {
			return err
		}
		snapshot, err := client.Snapshot(cmd.Context(), *project)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(snapshot)
	}
	return cmd
}

func engineReadClient(configPath string) (*dispatch.HTTPClient, error) {
	cfg, err := config.LoadForValidation(configPath, nil)
	if err != nil {
		return nil, err
	}
	endpoint, err := url.Parse(cfg.DispatchURL)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Host == "" ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" {
		return nil, errors.New("Dispatch address must be an HTTP or HTTPS URL without credentials, a query or a fragment")
	}
	return daemon.EngineReadClient(cfg, os.Getenv, slog.New(slog.DiscardHandler))
}
