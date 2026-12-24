package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/spf13/cobra"
)

func newActorCommand(stderr io.Writer) *cobra.Command {
	return group(&cobra.Command{Use: "actor", Short: "diagnose actor session storage on staging"},
		newActorDiagnosticCommand(false, stderr), newActorDiagnosticCommand(true, stderr))
}

func newActorDiagnosticCommand(rebind bool, stderr io.Writer) *cobra.Command {
	name, route := "store-check", api.ActorStoreCheckPath
	if rebind {
		name, route = "rebind", api.ActorRebindPath
	}
	cmd := &cobra.Command{Use: name, Short: "run an operator-authenticated staging actor diagnostic"}
	flags := cmd.Flags()
	project := flags.String("project", "", "project whose Legion daemon holds the actor")
	issue := flags.String("issue", "", "issue whose held actor to diagnose")
	role := flags.String("role", "", "role whose Cipher identity to check")
	launcher := new(bool)
	if !rebind {
		launcher = flags.Bool("launcher", false, "check the actor launcher's own credential")
	}
	origin := flags.String("daemon-url", "", "HTTPS origin of the project daemon, overriding the actor worker origin in legion.yaml")
	ca := flags.String("ca-file", "", "public CA bundle of the project's worker endpoint")
	configuration := flags.String("config", "", "path to legion.yaml")
	token := flags.String("operator-token-file", "", "the file holding the daemon's operator bearer")
	cmd.RunE = runs(func(ctx context.Context, args []string) int {
		err := runActorDiagnostic(ctx, *project, *issue, *role, *launcher, *origin, *ca, *configuration, *token, route, args)
		if err != nil {
			printRefusal(stderr, "legion actor "+name, err)
			return 1
		}
		return 0
	})
	return cmd
}

func runActorDiagnostic(ctx context.Context, project, issue, role string, launcher bool, origin, caFile, configPath, tokenFile, route string, args []string) error {
	if project == "" || issue == "" || caFile == "" || launcher == (role != "") {
		return errors.New("use --project, --issue, --ca-file and exactly one role or launcher selector")
	}
	if route == api.ActorRebindPath && (launcher || len(args) != 0) {
		return errors.New("actor rebind takes a role and no extra arguments")
	}
	if origin == "" || tokenFile == "" {
		if configPath == "" {
			configPath = defaultConfigPath
		}
		cfg, err := config.LoadForValidation(configPath, nil)
		if err != nil {
			return err
		}
		if !strings.EqualFold(cfg.Project, project) || cfg.Runtime.Actors == nil {
			return errors.New("legion.yaml does not name the requested actor daemon")
		}
		if tokenFile == "" {
			tokenFile = cfg.OperatorTokenFile
		}
		if origin == "" {
			origin = "https://" + cfg.Runtime.Actors.Egress.DaemonStream
		}
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || (u.Path != "" && u.Path != "/") {
		return errors.New("actor diagnostics require the project's HTTPS origin")
	}
	token, err := config.ReadPrivateSecretPointer("operator_token_file", tokenFile)
	if err != nil {
		return err
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return errors.New("cannot read the actor diagnostic CA file")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return errors.New("actor diagnostic CA bundle has no certificate")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 21 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	body, err := json.Marshal(api.ActorDiagnosticRequest{Issue: issue, Role: role, Launcher: launcher, Arguments: args})
	if err != nil {
		return err
	}
	u.Path = route
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("could not reach the actor daemon over authenticated TLS")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("actor daemon refused the diagnostic: HTTP %d", resp.StatusCode)
	}
	return nil
}
