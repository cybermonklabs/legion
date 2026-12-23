package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

// settingProblem separates the public name and class from the boot error, which may hold a value.
type settingProblem struct {
	Name, Class string
	err         error
	replacement string // Fixed guidance from removedSettings, never from the environment.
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

// togetherMember is one setting of a group set together, or of the settings an enabling setting
// requires: whether it is set and, set, whether it is taken, which nothing in the run refuses:
// neither its own reader nor any check of it against a setting outside the group.
type togetherMember struct {
	name       string
	set, taken bool
}

// setTogether is the set-together rule every such group follows. The group is needed where a set
// member is taken, or where enabled says an enabling setting that is itself taken requires it.
// A needed group names each unset member required, for why(unset); a group that is not needed
// names none, since the fix of each refused member may unset it. The caller files each refused
// member's own refusal first, so the boot, which refuses with the first problem, names it before
// any requirement, and files what rests on an unset member only where setTogether reports the
// group needed, and a conflict between members only among taken ones.
func (p *settingProblems) setTogether(members []togetherMember, enabled bool, why func(unset []string) error) bool {
	needed := enabled
	var unset []string
	for _, member := range members {
		switch {
		case !member.set:
			unset = append(unset, member.name)
		case member.taken:
			needed = true
		}
	}
	if needed && len(unset) > 0 {
		p.group("required", why(unset), unset...)
	}
	return needed
}

func (p *settingProblems) group(class string, err error, names ...string) {
	for _, name := range names {
		p.add(name, class, err)
	}
}

func (p *settingProblems) file(err *settingFileError) {
	p.add(err.name, err.class, err)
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

// printCommandOutput reports a failed write even when the command is already exiting nonzero.
func printCommandOutput(out io.Writer, format string, args ...any) bool {
	if _, err := fmt.Fprintf(out, format, args...); err != nil {
		slog.Error("dispatch: write command output", "error", err)
		return false
	}
	return true
}

// printConfigCheck reports at most one problem per setting. A parse or file error takes precedence
// over a conflict involving that setting. Never print a problem's underlying error.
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

// collectConfig checks the settings and the local files the boot reads, without starting a client.
// Migrate uses the resulting configuration rather than reading those settings and files twice.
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
		if !row.File || (row.Name == "DISPATCH_AZURE_EMBED_KEY" && boot.Embedder.key != nil) {
			continue // resolveEmbedder read the key, and named its file's refusal, where a place reads it.
		}
		if row.Name == "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD" && strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_URL")) != "" {
			continue // clickHouseConfig already read the password beside a URL.
		}
		if row.Name == "DISPATCH_CLICKHOUSE_READ_USER" {
			continue // clickHouseConfig reads the read user whatever else is set.
		}
		if row.Name == natscred.NkeySeedEnvVar && !boot.NATSDisabled {
			continue // collectNATSSettings reads the seed file once, and names its refusal.
		}
		if row.Name == "DISPATCH_CLICKHOUSE_READ_PASSWORD" && clickHouseReadPasswordRead(env, &problems) {
			continue // clickHouseConfig already read the read password beside a URL and a read user.
		}
		if _, set := env.lookup(row.fileVariable()); set {
			if _, err := fileSetting(env, row.Name); err != nil {
				problems.file(err)
			}
		}
	}
	if !problems.has("DATABASE_URL") {
		pg, err := store.ConnConfig(boot.DatabaseURL)
		if err == nil {
			if _, declared := pg.RuntimeParams["pool_max_conns"]; declared {
				err = errors.New("the database pool size is set by Dispatch")
			}
		}
		problems.invalid("DATABASE_URL", err)
	}
	if bucket, gcs := strings.CutPrefix(boot.FileStoreBucket, files.GCSScheme); gcs {
		problems.invalid("DISPATCH_FILE_STORE_BUCKET", files.CheckGCSBucket(bucket))
	}
	if boot.SpecRoots != "" {
		// NewSpecForm only parses the roots and sets a gate on this unused document service.
		_, err := api.NewSpecForm(boot.SpecRoots, text.Origins{}, &docs.Service{})
		problems.invalid("DISPATCH_SPEC_ROOTS", err)
	}
	cfg := collectEnvoyConfig(env, &problems)
	serverURL := ""
	if cfg != nil && cfg.Dispatch != nil {
		serverURL = cfg.Dispatch.ServerURL
	}
	collectServedOrigins(boot, serverURL, &problems)
	// The sites that may frame the conversation page are judged beside the same addresses, as the
	// boot judges them once the canonical origin resolves (checkAddresses).
	if !problems.has("DISPATCH_SERVER_URL", "XDG_CONFIG_HOME") {
		problems.add(conversationFrameSetting, "conflict", checkConversationFrameOrigins(boot, serverURL))
	}
	if boot.DevSignIn && cfg != nil && !problems.has("DISPATCH_SERVER_URL", "XDG_CONFIG_HOME") {
		_, err := routes.DevSignInOrigin(serverURL)
		problems.invalid("DISPATCH_SERVER_URL", err)
	}
	// Check the cancel key before the primary App can add its own API-base conflict.
	if boot.DevSignIn && !problems.has("DISPATCH_GITHUB_API_BASE", "DISPATCH_CANCEL_APP_PEM_B64") {
		problems.add("DISPATCH_CANCEL_APP_PEM_B64", "conflict", devSignInCancelAppFence(boot))
	}
	collectAppCredentials(boot, env, &problems)
	if !boot.NATSDisabled {
		collectNATSSettings(env, cfg, &problems)
	}
	return boot, cfg, problems.found
}

// clickHouseReadPasswordRead is whether clickHouseConfig read DISPATCH_CLICKHOUSE_READ_PASSWORD,
// which it does beside a URL once it holds a read user: the file's text where
// DISPATCH_CLICKHOUSE_READ_USER_FILE is set and was read without a problem, else the variable's.
func clickHouseReadPasswordRead(env settingValues, problems *settingProblems) bool {
	if strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_URL")) == "" {
		return false
	}
	if strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_READ_USER_FILE")) != "" {
		return !problems.has("DISPATCH_CLICKHOUSE_READ_USER_FILE")
	}
	return strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_READ_USER")) != ""
}

// collectEnvoyConfig reuses the same loader and overrides as boot, but suppresses its warnings
// and retries only after an override is refused. A bad config file prevents reading the file's
// settings, not validating independently set overrides.
func collectEnvoyConfig(env settingValues, problems *settingProblems) *config.EnvoyConfig {
	var dropped []string
	var options config.LoadOptions
	lookup := func(name string) (string, bool) {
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
			// Both paths constructed by the loader are under a non-directory. This pass
			// can validate the overrides without retrying the bad file or reading another.
			options = config.LoadOptions{CWD: os.DevNull, HomeDir: os.DevNull}
			dropped = append(dropped, "XDG_CONFIG_HOME")
			continue
		}
		problems.invalid(name, err)
		dropped = append(dropped, name)
	}
}

func collectAppCredentials(boot bootConfig, env settingValues, problems *settingProblems) {
	dataDir, err := defaultDataDir()
	if err != nil {
		problems.invalid("HOME", err)
		return
	}
	for originalLoad := true; ; originalLoad = false {
		app, source, err := loadAppCredentials(env, dataDir)
		if err == nil {
			if boot.DevSignIn && !problems.has("DISPATCH_APP_PEM_B64") {
				name := "DISPATCH_APP_CLIENT_ID" // Set this to use an environment App instead of app.json.
				if source.Path == "" {
					name = "DISPATCH_GITHUB_API_BASE"
				}
				if !problems.has(name) {
					problems.add(name, "conflict", devSignInAppFence(boot, app, source))
				}
			}
			if originalLoad {
				problems.add(gitHubReadProfileSetting, "conflict", api.RefuseMixedGitHubCredentials(app, boot.ResultsGitHubTokenSource))
			}
			return
		}
		name := settingErrorPrefix(err, "load app from env: ", "DISPATCH_APP_PEM_B64", "DISPATCH_APP_ID")
		if name == "" {
			problems.invalid("DISPATCH_APP_CLIENT_ID", err)
			return
		}
		problems.invalid(name, err)
		env = maps.Clone(env)
		env[name] = settingValue{}
	}
}

// settingErrorPrefix attributes errors from parsers that name the setting at the start of their
// message but do not provide a typed error. The message itself never becomes public output.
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

func collectNATSSettings(env settingValues, cfg *config.EnvoyConfig, problems *settingProblems) {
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
		} else if !allowRemote {
			for _, server := range urls {
				if !natsurl.LocalNATSURL(server) {
					problems.add("NATS_URLS", "conflict", natsurl.ErrRemoteNATS)
					break
				}
			}
		}
	}
	// A credential whose own value is refused is named alone: unsetting it may leave one
	// credential. The conflict names the credentials whose own values are taken, when two or more
	// remain. Credentials reads the credential files but builds nothing, and no description holding
	// a path is printed. The seed file is read there alone (collectConfig leaves it to that read),
	// and a file that cannot be read or is empty is classed as fileSetting classes a file row's.
	credentials := natscred.Credentials(env.lookup)
	var taken []string
	takenCredentials := 0
	for _, credential := range credentials {
		if credential.Err == nil {
			taken = append(taken, credential.Variables...)
			takenCredentials++
			continue
		}
		name := credential.Variables[0]
		if problems.has(name) {
			continue
		}
		class := "invalid"
		var unread *fs.PathError
		switch {
		case name != natscred.NkeySeedFileEnvVar:
		case errors.As(credential.Err, &unread):
			class = fileerr.Class(credential.Err)
		case errors.Is(credential.Err, natscred.ErrEmptyFile):
			class = "empty"
		}
		problems.add(name, class, errors.New("unusable NATS credential"))
	}
	if takenCredentials > 1 {
		problems.group("conflict", errors.New("NATS credentials are mutually exclusive"), taken...)
	}
}
