package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/spf13/cobra"
)

func runConfigView(cmd *cobra.Command, _ []string) error {
	out, err := configOutput(cmd)
	if err != nil {
		return err
	}
	config := configOps(cmd)
	view, err := envoyops.ViewConfig(config)
	if err != nil {
		return configProblem(err)
	}
	resolveSeed, resolveBearer := false, false
	if out.Fields != "" {
		resolveSeed, resolveBearer = configCredentialFields(out.Fields)
	}
	if resolveSeed {
		if err := envoyops.CheckSeed(cmd.Context(), config); err != nil {
			return configProblem(err)
		}
	}
	if resolveBearer {
		if err := envoyops.CheckBearer(cmd.Context(), config); err != nil {
			return configProblem(err)
		}
	}
	body, err := json.Marshal(view)
	if err != nil {
		return err
	}
	return out.Write(cmd.OutOrStdout(), clikit.Composite, append(body, '\n'), configViewText(view))
}

func configCredentialFields(selection string) (seed, bearer bool) {
	for _, field := range strings.Split(selection, ",") {
		switch strings.TrimPrefix(field, "/") {
		case "seed":
			seed = true
		case "bearer":
			bearer = true
		default:
			return false, false
		}
	}
	return seed, bearer
}

func configOutput(cmd *cobra.Command) (clikit.Output, error) {
	asJSON, err := cmd.Flags().GetBool("json")
	if err != nil {
		return clikit.Output{}, err
	}
	fields, err := cmd.Flags().GetString("fields")
	if err != nil {
		return clikit.Output{}, err
	}
	return clikit.Output{JSON: asJSON, Fields: fields}, nil
}

func configOps(cmd *cobra.Command) envoyops.Config {
	path, _ := cmd.Flags().GetString("config")
	return envoyops.Config{Lookup: settings.Lookup, Ancestry: agentsession.ProcessAncestry, SettingsPath: path}
}

func configProblem(err error) error {
	var refused *envoyops.Error
	if !errors.As(err, &refused) {
		return err
	}
	return clikit.Failure(clikit.Problem{Code: refused.Code, Detail: refused.Detail, Applied: clikit.AppliedNo})
}

func configViewText(view envoyops.ConfigView) string {
	var b strings.Builder
	line := func(label, format string, args ...any) {
		fmt.Fprintf(&b, "%-8s %s\n", label, fmt.Sprintf(format, args...))
	}
	exists := "no file there"
	if view.Reason.FileExists {
		exists = "the file exists"
	}
	line("path", "%s (%s; %s)", view.Path, view.Reason.Path, exists)
	switch {
	case view.Enabled && view.Reason.EnabledBy != nil:
		line("enabled", "yes (%s)", *view.Reason.EnabledBy)
	case view.Enabled:
		line("enabled", "yes")
	case view.Reason.Off != nil:
		line("enabled", "no: %s", *view.Reason.Off)
	default:
		line("enabled", "no")
	}
	if view.URL != nil && view.Reason.URL != nil {
		line("url", "%s (%s)", *view.URL, *view.Reason.URL)
	} else {
		line("url", "none")
	}
	switch {
	case view.Bearer.Source == nil:
		line("bearer", "none")
	case view.Bearer.Kind == "command":
		line("bearer", "command (%s; not run)", *view.Bearer.Source)
	case view.Bearer.Kind == "file":
		line("bearer", "file (%s; not read)", *view.Bearer.Source)
	default:
		line("bearer", "%s (%s)", view.Bearer.Kind, *view.Bearer.Source)
	}
	line("seed", "%s", view.Seed)
	s := view.Session
	switch {
	case !s.Agent:
		line("session", "not an agent session")
	case s.Socket != nil:
		line("session", "agent session behind the socket %s, whose GET /session names it (not read)", *s.Socket)
	default:
		text := "agent session"
		if s.OwnerSession != nil {
			text += " " + *s.OwnerSession
		}
		if s.Harness != nil {
			text += " under " + *s.Harness
			if s.HarnessPID != nil {
				text += fmt.Sprintf(" (pid %d)", *s.HarnessPID)
			}
		}
		if s.ReplyAddress != nil {
			text += ", reply address " + *s.ReplyAddress
		}
		line("session", "%s", text)
	}
	switch {
	case s.TradeName == "socket":
		line("trade", "the socket's session")
	case s.TradeName == "session" && s.OwnerSession != nil:
		line("trade", "the session %s", *s.OwnerSession)
	default:
		line("trade", "cipherclient names the broker trade's session from its own environment")
	}
	return b.String()
}
