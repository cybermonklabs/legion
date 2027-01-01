package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsurl"
)

type settingProblem struct {
	Name, Class string
	err         error
	replacement string
}

type settingProblems struct {
	found     []settingProblem
	logger    *slog.Logger
	firstOnly bool
}

func (p *settingProblems) first() error {
	if len(p.found) == 0 {
		return nil
	}
	return p.found[0].err
}

func (p *settingProblems) stop() bool { return p.firstOnly && len(p.found) > 0 }

func (p *settingProblems) add(name, class string, err error) {
	if err != nil {
		p.found = append(p.found, settingProblem{Name: name, Class: class, err: err})
	}
}

func (p *settingProblems) invalid(name string, err error) { p.add(name, "invalid", err) }

func (p *settingProblems) group(class string, err error, names ...string) {
	for _, name := range names {
		p.add(name, class, err)
	}
}

func (p *settingProblems) file(err *settingFileError) {
	if err != nil {
		p.add(err.name, err.class, err)
	}
}

func (p *settingProblems) has(names ...string) bool {
	for _, problem := range p.found {
		if slices.Contains(names, problem.Name) {
			return true
		}
	}
	return false
}

func configCommand(_ context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
	if len(args) != 1 || args[0] != "check" {
		printCommandOutput(stderr, "Usage: envoy-dispatch config check\n")
		return 2
	}
	_, _, problems := collectConfig(env, processEnvironNames())
	if !printConfigCheck(problems, stdout, stderr) {
		return 1
	}
	return 0
}

func printCommandOutput(out io.Writer, format string, args ...any) bool {
	if _, err := fmt.Fprintf(out, format, args...); err != nil {
		slog.Error("dispatch: write command output", "error", err)
		return false
	}
	return true
}

func printConfigCheck(problems []settingProblem, stdout, stderr io.Writer) bool {
	if len(problems) == 0 {
		return printCommandOutput(stdout, "config check: OK\n")
	}
	byName := make(map[string]settingProblem, len(problems))
	for _, problem := range problems {
		if prior, exists := byName[problem.Name]; !exists || prior.Class == "conflict" && problem.Class != "conflict" {
			byName[problem.Name] = problem
		}
	}
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		problem := byName[name]
		if strings.ContainsAny(name, "\r\n\t\x1b") {
			name = strconv.Quote(name)
		}
		separator := ""
		if problem.replacement != "" {
			separator = "; "
		}
		if !printCommandOutput(stderr, "%s: %s%s%s\n", name, problem.Class, separator, problem.replacement) {
			break
		}
	}
	return false
}

func collectConfig(env settingValues, names []string) (bootConfig, *config.EnvoyConfig, []settingProblem) {
	problems := settingProblems{logger: slog.New(slog.DiscardHandler)}
	for _, name := range names {
		if _, known := env[name]; !known && strings.HasPrefix(name, "DISPATCH_") {
			problems.found = append(problems.found, settingProblem{Name: name, Class: "unknown"})
		}
	}
	for _, removed := range removedSettings {
		if removed.isSet(env) {
			problems.found = append(problems.found, settingProblem{Name: removed.Name, Class: "removed", replacement: removed.Replacement})
		}
	}
	boot := collectBootConfig(env, &problems)
	for _, row := range settings() {
		if !row.File || (row.Name == "DISPATCH_AZURE_EMBED_KEY" && boot.Embedder.Place == embed.PlaceAzure) {
			continue
		}
		if row.Name == "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD" && strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_URL")) != "" {
			continue
		}
		if row.Name == "DISPATCH_CLICKHOUSE_READ_USER" && strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_URL")) != "" {
			continue
		}
		if row.Name == "DISPATCH_CLICKHOUSE_READ_PASSWORD" && clickHouseReadPasswordRead(env, &problems) {
			continue
		}
		if row.Name == natscred.NkeySeedEnvVar && boot.NATSSeedRead {
			continue
		}
		if _, set := env.lookup(row.fileVariable()); set {
			_, _, err := fileSetting(env, row.Name)
			problems.file(err)
		}
	}
	if !problems.has("DATABASE_URL") {
		pg, err := store.ConnConfig(boot.DatabaseURL)
		if err == nil {
			if _, declared := pg.RuntimeParams["pool_max_conns"]; declared {
				err = errors.New("the database pool size is set by Dispatch")
			}
		}
		if errors.Is(err, store.ErrQueryModeRefused) {
			problems.found = append(problems.found, settingProblem{Name: "DATABASE_URL", Class: "invalid", err: err, replacement: "remove default_query_exec_mode from it"})
		} else {
			problems.invalid("DATABASE_URL", err)
		}
	}
	if bucket, gcs := strings.CutPrefix(boot.FileStoreBucket, files.GCSScheme); gcs {
		problems.invalid("DISPATCH_FILE_STORE_BUCKET", files.CheckGCSBucket(bucket))
	}
	if boot.SpecRoots != "" {
		_, err := documents.NewSpecForm(boot.SpecRoots, text.Origins{}, &docs.Service{})
		problems.invalid("DISPATCH_SPEC_ROOTS", err)
	}
	problems.invalid("DISPATCH_NEW_ISSUE_LABEL", api.NewIssueSettingsRefusal(boot.NewIssueLabel, ""))
	problems.invalid("DISPATCH_NEW_ISSUE_SESSION", api.NewIssueSettingsRefusal("", boot.NewIssueSession))
	cfg := collectEnvoyConfig(env, &problems)
	serverURL := ""
	if cfg != nil && cfg.Dispatch != nil {
		serverURL = cfg.Dispatch.ServerURL
	}
	collectServedOrigins(boot, serverURL, &problems)
	if !problems.has("DISPATCH_SERVER_URL", "XDG_CONFIG_HOME") {
		problems.add(conversationFrameSetting, "conflict", checkConversationFrameOrigins(boot, serverURL))
	}
	if boot.DevSignIn && cfg != nil && !problems.has("DISPATCH_SERVER_URL", "XDG_CONFIG_HOME") {
		_, err := routes.DevSignInOrigin(serverURL)
		problems.invalid("DISPATCH_SERVER_URL", err)
	}
	if boot.DevSignIn && !problems.has("DISPATCH_GITHUB_API_BASE", "DISPATCH_CANCEL_APP_PEM_B64") {
		problems.add("DISPATCH_CANCEL_APP_PEM_B64", "conflict", devSignInCancelAppFence(boot))
	}
	if !problems.has("DISPATCH_SERVER_URL", "XDG_CONFIG_HOME") {
		class := "invalid"
		if serverURL == "" {
			class = "required"
		}
		_, err := brokerTokenVerifier(boot, &store.Store{}, serverURL)
		problems.add("DISPATCH_SERVER_URL", class, err)
	}
	app := collectAppCredentials(boot, env, &problems)
	collectMergeBotNeeds(boot, app, env, &problems)
	if !boot.NATSDisabled {
		collectNATSSettings(env, cfg, boot, &problems)
	}
	return boot, cfg, problems.found
}

func clickHouseReadPasswordRead(env settingValues, problems *settingProblems) bool {
	if strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_URL")) == "" {
		return false
	}
	if strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_READ_USER_FILE")) != "" {
		return !problems.has("DISPATCH_CLICKHOUSE_READ_USER_FILE")
	}
	return strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_READ_USER")) != ""
}

func collectEnvoyConfig(env settingValues, problems *settingProblems) *config.EnvoyConfig {
	var dropped []string
	var options config.LoadOptions
	lookup := func(name string) (string, bool) {
		if name == "XDG_CONFIG_HOME" && options.CWD != "" {
			return os.DevNull, true
		}
		if slices.Contains(dropped, name) {
			return "", false
		}
		return env.lookup(name)
	}
	for {
		cfg, err := loadEnvoyConfigLogged(lookup, options, problems.logger)
		if err == nil {
			return cfg
		}
		name := settingErrorPrefix(err, "", "XDG_CONFIG_HOME", "DISPATCH_SERVER_URL", "NATS_URLS")
		if name == "" {
			problems.invalid("XDG_CONFIG_HOME", err)
			if options.CWD != "" {
				return nil
			}
			options = config.LoadOptions{CWD: os.DevNull, HomeDir: os.DevNull}
			continue
		}
		problems.invalid(name, err)
		dropped = append(dropped, name)
	}
}

func collectMergeBotNeeds(boot bootConfig, app *auth.AppConfig, env settingValues, problems *settingProblems) {
	if problems.has("DISPATCH_MERGE_WINDOW_REPOS") {
		return
	}
	set := func(name string) bool { return strings.TrimSpace(env.get(name)) != "" }
	modesTaken := !problems.has("DISPATCH_MERGE_BOT_MODES")
	appTaken := !problems.has("HOME", "DISPATCH_APP_CLIENT_ID", "DISPATCH_APP_PEM_B64")
	if modesTaken && appTaken {
		missing := slices.DeleteFunc([]string{"DISPATCH_APP_CLIENT_ID", "DISPATCH_APP_PEM_B64"}, set)
		problems.group("required", mergeBotNeedsAppKey(boot, app), missing...)
	}
	if slices.ContainsFunc(brokerSettings, set) {
		return
	}
	if modesTaken {
		problems.group("required", mergeBotWithoutBroker(boot.MergeBotModes, boot.MergeWindowRepos), brokerSettings...)
	}
	windowOn := appTaken && app != nil && app.PEM != ""
	if windowOn && !problems.has("DISPATCH_MERGE_WINDOW_CI_GATE") {
		problems.group("required", ciGateWithoutBroker(boot.MergeWindowCIGate), brokerSettings...)
	}
}

func collectAppCredentials(boot bootConfig, env settingValues, problems *settingProblems) *auth.AppConfig {
	dataDir, err := defaultDataDir()
	if err != nil {
		problems.invalid("HOME", err)
		return nil
	}
	for {
		app, source, err := loadAppCredentials(env, dataDir)
		if err == nil {
			if boot.DevSignIn && !problems.has("DISPATCH_APP_PEM_B64") {
				name := "DISPATCH_APP_CLIENT_ID"
				if source.Path == "" {
					name = "DISPATCH_GITHUB_API_BASE"
				}
				if !problems.has(name) {
					problems.add(name, "conflict", devSignInAppFence(boot, app, source))
				}
			}
			reader := strings.TrimSpace(env.get(gitHubReadProfileSetting)) != ""
			problems.add(gitHubReadProfileSetting, "conflict", github.RefuseMixedGitHubCredentials(app, reader))
			_, err := githubapp.New(app, "")
			problems.invalid("DISPATCH_APP_CLIENT_ID", err)
			return app
		}
		name := settingErrorPrefix(err, "load app from env: ", "DISPATCH_APP_PEM_B64", "DISPATCH_APP_ID")
		if name == "" {
			problems.invalid("DISPATCH_APP_CLIENT_ID", err)
			return nil
		}
		problems.invalid(name, err)
		env = maps.Clone(env)
		env[name] = settingValue{}
	}
}

func settingErrorPrefix(err error, lead string, names ...string) string {
	message, ok := strings.CutPrefix(err.Error(), lead)
	if ok {
		for _, name := range names {
			if suffix, ok := strings.CutPrefix(message, name); ok && (strings.HasPrefix(suffix, ":") || strings.HasPrefix(suffix, " ") || strings.HasPrefix(suffix, "=")) {
				return name
			}
		}
	}
	return ""
}

func collectNATSSettings(env settingValues, cfg *config.EnvoyConfig, boot bootConfig, problems *settingProblems) {
	proxy, proxySet := env.lookup(natscred.SOCKS5ProxyEnvVar)
	allowRemote := env.get(natsurl.AllowRemoteEnvVar) == "1"
	if proxySet {
		problems.invalid(natscred.SOCKS5ProxyEnvVar, natscred.CheckSOCKS5Proxy(proxy))
		if !allowRemote {
			problems.add(natscred.SOCKS5ProxyEnvVar, "conflict", natsurl.ErrRemoteNATS)
		}
	}
	if cfg != nil && !problems.has("NATS_URLS") {
		urls, _, why := natsurl.Check(cfg.Envoy.NatsURLs)
		if why != "" {
			problems.invalid("NATS_URLS", fmt.Errorf("%s", why))
		} else if !allowRemote && namesRemoteNATS(urls) {
			problems.add("NATS_URLS", "conflict", natsurl.ErrRemoteNATS)
		}
	}
	if !allowRemote && namesRemoteNATS(boot.NativeNATSURLs) {
		problems.add(config.NativeNATSURLsVariable, "conflict", natsurl.ErrRemoteNATS)
	}
	var credentials []string
	services := 0
	for _, name := range [...]string{natscred.ServiceTokenFileEnvVar, natscred.ServiceGoogleAudienceEnvVar, natscred.NkeySeedFileEnvVar, natscred.NkeySeedEnvVar} {
		if _, set := env.lookup(name); set {
			credentials = append(credentials, name)
			if name == natscred.ServiceTokenFileEnvVar || name == natscred.ServiceGoogleAudienceEnvVar {
				services++
			}
		}
	}
	if len(credentials) == 0 {
		return
	}
	if services > 0 && len(credentials) > 1 {
		problems.group("conflict", fmt.Errorf("NATS credentials are mutually exclusive"), credentials...)
		return
	}
	name := credentials[0]
	if !problems.has(name) {
		if _, _, err := boot.NATSCredential.Option(); err != nil {
			problems.invalid(name, fmt.Errorf("unusable NATS credential"))
		}
	}
}

func namesRemoteNATS(urls []string) bool {
	return slices.ContainsFunc(urls, func(server string) bool { return !natsurl.LocalNATSURL(server) })
}
