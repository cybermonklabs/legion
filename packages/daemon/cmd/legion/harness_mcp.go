package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/pgdsn"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func init() {
	registerHarnessCommand(newHarnessMCPCommand)
}

// newHarnessMCPCommand is `legion harness mcp`: the MCP servers of a harness configuration, reached
// by an operator outside any session.
func newHarnessMCPCommand(stdout, stderr io.Writer) *cobra.Command {
	return group(&cobra.Command{Use: "mcp", Short: "list the MCP servers of a harness configuration, or log in to one that takes OAuth"},
		newHarnessMCPListCommand(stdout, stderr), newHarnessMCPLoginCommand(stdout, stderr))
}

// newHarnessMCPListCommand is `legion harness mcp list`: each server of the configuration, reached
// from this host as a session's executor or driver would reach it.
func newHarnessMCPListCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "connect to each MCP server of a harness configuration from this host, print its placement, protocol, status and tools, and exit 1 when one is unavailable",
		Args:  noArguments,
	}
	var config, workspace string
	cmd.Flags().StringVar(&config, "config", "", "the harness configuration file whose harness.extensions.mcp_servers are listed")
	cmd.Flags().StringVar(&workspace, "workspace", "", "the workspace a stdio server starts in, as beside an executor; this directory when empty")
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		return runHarnessMCPList(ctx, config, workspace, stdout, stderr)
	})
	return cmd
}

// newHarnessMCPLoginCommand is `legion harness mcp login`: the one step a person takes for an
// OAuth server, whose token every driver then shares.
func newHarnessMCPLoginCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "login <server>",
		Short: "authorize the harness at an MCP server of auth oauth: open its authorization page, wait for its redirect, and store the token in the harness database through the driver's login",
		Args:  cobra.ExactArgs(1),
	}
	var config string
	var noBrowser bool
	cmd.Flags().StringVar(&config, "config", "", "the harness configuration file that names the server and harness.postgres_dsn_file")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the authorization URL only, without opening a browser")
	cmd.RunE = runs(func(ctx context.Context, args []string) int {
		return runHarnessMCPLogin(ctx, config, args[0], noBrowser, stdout, stderr)
	})
	return cmd
}

// harnessMCPConfig is the part of a harness configuration file the mcp commands read.
type harnessMCPConfig struct {
	Harness struct {
		PostgresDSNFile string `yaml:"postgres_dsn_file"`
		Extensions      struct {
			MCPServers map[string]any `yaml:"mcp_servers"`
		} `yaml:"extensions"`
	} `yaml:"harness"`
}

// readHarnessMCPConfig is the configuration file at path and the specs of its
// harness.extensions.mcp_servers, the deployment's own.
func readHarnessMCPConfig(path string) (harnessMCPConfig, []mcpclient.ServerSpec, error) {
	var config harnessMCPConfig
	if path == "" {
		return config, nil, fmt.Errorf("--config names no file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return config, nil, err
	}
	if err := yaml.Unmarshal(raw, &config); err != nil {
		return config, nil, fmt.Errorf("%s: %v", path, err)
	}
	object, err := json.Marshal(config.Harness.Extensions.MCPServers)
	if err != nil {
		return config, nil, fmt.Errorf("%s: harness.extensions.mcp_servers: %v", path, err)
	}
	specs, err := mcpclient.ParseServers(hooks.Source{Kind: hooks.SourceDeployment, Name: hooks.SourceDeployment}, object)
	if err != nil {
		return config, nil, fmt.Errorf("%s: harness.extensions.mcp_servers: %v", path, err)
	}
	return config, specs, nil
}

// harnessTokens is the token store of the harness database the configuration names, through the
// login its DSN file holds, and how to close it.
func harnessTokens(ctx context.Context, config harnessMCPConfig) (mcpclient.TokenStore, func(), error) {
	if config.Harness.PostgresDSNFile == "" {
		return nil, nil, fmt.Errorf("%s is not set", sessionlog.DSNSetting)
	}
	raw, err := os.ReadFile(config.Harness.PostgresDSNFile)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", sessionlog.DSNSetting, err)
	}
	dsn := strings.TrimSpace(string(raw))
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, nil, pgdsn.ConnectError(sessionlog.DSNSetting, dsn, err)
	}
	return mcpclient.NewPGTokenStore(pool), pool.Close, nil
}

func runHarnessMCPList(ctx context.Context, configPath, workspace string, stdout, stderr io.Writer) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "legion harness mcp list: "+format+"\n", a...)
		return 1
	}
	config, specs, err := readHarnessMCPConfig(configPath)
	if err != nil {
		return fail("%v", err)
	}
	if workspace == "" {
		if workspace, err = os.Getwd(); err != nil {
			return fail("%v", err)
		}
	}
	var o mcpclient.Options
	for _, s := range specs {
		if s.Auth == mcpclient.AuthOAuth && config.Harness.PostgresDSNFile != "" {
			tokens, closeTokens, err := harnessTokens(ctx, config)
			if err != nil {
				return fail("%v", err)
			}
			defer closeTokens()
			o.Tokens = tokens
			break
		}
	}
	m := mcpclient.NewManager(o)
	code := 0
	for _, s := range specs {
		k := mcpclient.ConnKey{Server: s.Name}
		if s.Type == mcpclient.TypeStdio {
			k.Workspace = workspace
		}
		st := m.List(ctx, k, s)
		_ = m.Close(k)
		line := fmt.Sprintf("server=%s placement=%s protocol=%s status=%s tools=%d", st.Server, st.Placement, st.Protocol, st.Status, len(st.Tools))
		if st.Error != "" {
			line += fmt.Sprintf(" error=%q", st.Error)
		}
		fmt.Fprintln(stdout, line)
		for _, t := range st.Tools {
			fmt.Fprintln(stdout, "  "+t.ModelName)
		}
		if st.Status != mcpclient.StatusOK {
			code = 1
		}
	}
	return code
}

func runHarnessMCPLogin(ctx context.Context, configPath, server string, noBrowser bool, stdout, stderr io.Writer) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "legion harness mcp login: "+format+"\n", a...)
		return 1
	}
	config, specs, err := readHarnessMCPConfig(configPath)
	if err != nil {
		return fail("%v", err)
	}
	var spec *mcpclient.ServerSpec
	for i := range specs {
		if specs[i].Name == server {
			spec = &specs[i]
		}
	}
	if spec == nil {
		return fail("%s names no MCP server %q", configPath, server)
	}
	if spec.Auth != mcpclient.AuthOAuth {
		return fail("%s is not a server of auth oauth", server)
	}
	tokens, closeTokens, err := harnessTokens(ctx, config)
	if err != nil {
		return fail("%v", err)
	}
	defer closeTokens()
	key, err := mcpclient.Login(ctx, *spec, tokens, mcpclient.LoginOptions{Open: func(ctx context.Context, authURL string) error {
		fmt.Fprintf(stdout, "Open this URL to authorize the harness at %s, then wait here:\n%s\n", server, authURL)
		if !noBrowser {
			opener := exec.CommandContext(ctx, "xdg-open", authURL)
			if err := opener.Start(); err != nil {
				fmt.Fprintf(stderr, "legion harness mcp login: no browser opened (%v); open the URL yourself\n", err)
			} else {
				go func() { _ = opener.Wait() }()
			}
		}
		return nil
	}})
	if err != nil {
		return fail("%v", err)
	}
	fmt.Fprintf(stdout, "logged in to %s: the token of client %s for %s, issued by %s, is stored\n", server, key.ClientID, key.Resource, key.Issuer)
	return 0
}
