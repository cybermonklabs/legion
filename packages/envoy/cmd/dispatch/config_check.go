package main

import (
	"cmp"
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
	"github.com/sjawhar/envoy/pgdsn"
)

type settingProblem struct {
	Name, Class string
	err         error
	replacement string
	bases       []string
}

func (p settingProblem) rank() int {
	switch {
	case p.Class == "required":
		return 3
	case p.Class == "conflict" || len(p.bases) > 0:
		return 2
	}
	return 1
}

type settingProblems struct {
	found   []settingProblem
	logger  *slog.Logger
	restsOn map[string][]string
	groups  []*togetherGroup
}

func (p *settingProblems) add(name, class string, err error) {
	var refusal besideRefusal
	switch {
	case err == nil:
	case errors.As(err, &refusal):
		p.beside(name, class, err, refusal.bases...)
	default:
		p.found = append(p.found, settingProblem{Name: name, Class: class, err: err})
	}
}

func (p *settingProblems) invalid(name string, err error) { p.add(name, "invalid", err) }

func (p *settingProblems) first() error {
	if found := reported(p.found); len(found) > 0 {
		return found[0].err
	}
	return nil
}

// beside files err, a refusal of name by a check against bases, and records that whether name is
// taken rests on bases, whether or not this run's check refused it (err nil). Where a base is
// refused or open, settle calls name open and drops the refusal, since a fix of that base may take
// name or refuse it.
func (p *settingProblems) beside(name, class string, err error, bases ...string) {
	if p.restsOn == nil {
		p.restsOn = map[string][]string{}
	}
	p.restsOn[name] = append(p.restsOn[name], bases...)
	if err != nil {
		p.found = append(p.found, settingProblem{Name: name, Class: class, err: err, bases: bases})
	}
}

type besideRefusal struct {
	error
	bases []string
}

func (r besideRefusal) Unwrap() error { return r.error }

func refusedBeside(err error, bases ...string) error {
	if err == nil {
		return nil
	}
	return besideRefusal{err, bases}
}

type togetherMember struct {
	names, set []string
}

func member(name string, set bool) togetherMember {
	m := togetherMember{names: []string{name}}
	if set {
		m.set = m.names
	}
	return m
}

func oneOf(alternatives ...togetherMember) togetherMember {
	var m togetherMember
	for _, alternative := range alternatives {
		m.names = append(m.names, alternative.names...)
		m.set = append(m.set, alternative.set...)
	}
	slices.Sort(m.names)
	return m
}

// whole is safe for building a candidate before later fences run: any later refusal stops startup.
type togetherGroup struct {
	members []togetherMember
	enabled func(accepted func(name string) bool) bool
	why     func(unset []string) error
	whole   bool
}

func (g *togetherGroup) needed(accepted func(name string) bool) bool {
	if g.enabled != nil && g.enabled(accepted) {
		return true
	}
	return slices.ContainsFunc(g.members, func(member togetherMember) bool { return slices.ContainsFunc(member.set, accepted) })
}

// setTogether records a group for the rule every group set together follows, which settle applies
// once every setting's own value and every check against another setting is judged. A needed
// group names each unset member required, for why(unset); a group that is not needed names none,
// since the fix of each refused or open member may unset it. enabled, which may be nil, says
// whether an enabling setting the first pass accepted requires the group; accepted answers for a
// set setting.
func (p *settingProblems) setTogether(members []togetherMember, enabled func(accepted func(name string) bool) bool, why func(unset []string) error) *togetherGroup {
	group := &togetherGroup{members: members, enabled: enabled, why: why, whole: true}
	for _, member := range members {
		if !slices.ContainsFunc(member.set, func(name string) bool { return !p.has(name) }) {
			group.whole = false
		}
	}
	p.groups = append(p.groups, group)
	return group
}

// accepted resolves cross-check dependencies without filing group requirements.
// A cycle with no independent judgment stays open rather than enabling a group.
func (p *settingProblems) accepted() func(string) bool {
	const (
		taken = iota + 1
		open
		refused
	)
	states := make(map[string]int, len(p.restsOn))
	checks := make(map[string][]settingProblem)
	for name, bases := range p.restsOn {
		states[name] = 0
		for _, base := range bases {
			states[base] = 0
		}
	}
	for _, problem := range p.found {
		if len(problem.bases) == 0 {
			states[problem.Name] = refused
		} else {
			checks[problem.Name] = append(checks[problem.Name], problem)
		}
	}
	for changed := true; changed; {
		changed = false
		for name, state := range states {
			if state != 0 {
				continue
			}
			pendingRefusal, rejected := false, false
			for _, check := range checks[name] {
				allTaken, possible := true, true
				for _, base := range check.bases {
					switch states[base] {
					case 0:
						allTaken = false
					case taken:
					default:
						allTaken, possible = false, false
					}
				}
				if allTaken {
					rejected = true
					break
				}
				pendingRefusal = pendingRefusal || possible
			}
			if rejected {
				states[name], changed = refused, true
				continue
			}
			if pendingRefusal {
				continue
			}
			next, pending := taken, false
			for _, base := range p.restsOn[name] {
				switch states[base] {
				case 0:
					pending = true
				case taken:
				default:
					next = open
				}
			}
			if !pending {
				states[name], changed = next, true
			}
		}
	}
	return func(name string) bool {
		state, known := states[name]
		return !known || state == taken
	}
}

// settle derives every group's requirements from the same completed judgment.
func (p *settingProblems) settle() {
	isAccepted := p.accepted()
	kept := make([]settingProblem, 0, len(p.found))
	for _, problem := range p.found {
		if !slices.ContainsFunc(problem.bases, func(base string) bool { return !isAccepted(base) }) {
			kept = append(kept, problem)
		}
	}
	filed := func(names ...string) bool {
		return slices.ContainsFunc(kept, func(problem settingProblem) bool { return slices.Contains(names, problem.Name) })
	}
	var requirements []settingProblem
	for _, group := range p.groups {
		if !group.needed(isAccepted) {
			continue
		}
		var unset []string
		for _, member := range group.members {
			name := strings.Join(member.names, " or ")
			if len(member.set) == 0 && !filed(member.names...) && !slices.ContainsFunc(requirements, func(problem settingProblem) bool { return problem.Name == name }) {
				unset = append(unset, name)
			}
		}
		if len(unset) > 0 {
			err := group.why(unset)
			for _, name := range unset {
				requirements = append(requirements, settingProblem{Name: name, Class: "required", err: err})
			}
		}
	}
	p.found = append(kept, requirements...)
	p.groups = nil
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
	for _, problem := range reported(problems) {
		name := problem.Name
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

func reported(problems []settingProblem) []settingProblem {
	byName := make(map[string]settingProblem, len(problems))
	for _, problem := range problems {
		prior, exists := byName[problem.Name]
		if !exists || problem.rank() < prior.rank() || problem.rank() == prior.rank() && prior.Class == "conflict" && problem.Class != "conflict" {
			byName[problem.Name] = problem
		}
	}
	ordered := slices.Collect(maps.Values(byName))
	slices.SortFunc(ordered, func(a, b settingProblem) int {
		return cmp.Or(cmp.Compare(a.rank(), b.rank()), strings.Compare(a.Name, b.Name))
	})
	return ordered
}

func collectConfig(env settingValues, names []string) (bootConfig, *config.EnvoyConfig, []settingProblem) {
	return collectConfigLogged(env, names, slog.New(slog.DiscardHandler))
}

func collectConfigLogged(env settingValues, names []string, logger *slog.Logger) (bootConfig, *config.EnvoyConfig, []settingProblem) {
	problems := settingProblems{logger: logger}
	for _, name := range names {
		if _, known := env[name]; !known && strings.HasPrefix(name, "DISPATCH_") {
			problems.found = append(problems.found, settingProblem{Name: name, Class: "unknown", err: fmt.Errorf("%s is unknown", name)})
		}
	}
	for _, removed := range removedSettings {
		if removed.isSet(env) {
			problems.found = append(problems.found, settingProblem{Name: removed.Name, Class: "removed", replacement: removed.Replacement,
				err: fmt.Errorf("%s is no longer read and must be unset: %s", removed.Name, removed.Replacement)})
		}
	}
	boot := collectBootConfig(env, &problems)
	for _, row := range settings() {
		if !row.File || (row.Name == "DISPATCH_AZURE_EMBED_KEY" && boot.Embedder.key != nil) {
			continue
		}
		if row.Name == "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD" && strings.TrimSpace(env.get("DISPATCH_CLICKHOUSE_URL")) != "" {
			continue
		}
		if row.Name == "DISPATCH_CLICKHOUSE_READ_USER" {
			continue
		}
		if row.Name == natscred.NkeySeedEnvVar && !boot.NATSDisabled {
			continue
		}
		if row.Name == "DISPATCH_CLICKHOUSE_READ_PASSWORD" && clickHouseReadPasswordRead(env, &problems) {
			continue
		}
		if _, set := env.lookup(row.fileVariable()); set {
			if _, err := fileSetting(env, row.Name); err != nil {
				problems.file(err)
			}
		}
	}
	if boot.DatabaseURL != "" && pgdsn.Refusal(store.DSNSetting, boot.DatabaseURL) == nil {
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
		_, err := api.NewSpecForm(boot.SpecRoots, text.Origins{}, &docs.Service{})
		problems.invalid("DISPATCH_SPEC_ROOTS", err)
	}
	cfg := collectEnvoyConfig(env, &problems)
	serverURL := ""
	if cfg != nil && cfg.Dispatch != nil {
		serverURL = cfg.Dispatch.ServerURL
	}
	collectServedOrigins(boot, serverURL, &problems)
	if !problems.has("DISPATCH_SERVER_URL", "XDG_CONFIG_HOME") {
		problems.beside(conversationFrameSetting, "conflict", checkConversationFrameOrigins(boot, serverURL), "DISPATCH_SERVER_URL", "XDG_CONFIG_HOME", "DISPATCH_SERVED_ORIGINS", "DISPATCH_FORMER_ORIGINS")
	}
	var originErr error
	if boot.DevSignIn && cfg != nil {
		_, originErr = routes.DevSignInOrigin(serverURL)
	}
	problems.beside("DISPATCH_SERVER_URL", "invalid", originErr, "DISPATCH_DEV_SIGNIN", "XDG_CONFIG_HOME")
	collectAppCredentials(boot, env, &problems)
	if !boot.NATSDisabled {
		collectNATSSettings(env, cfg, &problems)
	}
	problems.settle()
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
			name := "DISPATCH_APP_CLIENT_ID"
			bases := []string{"DISPATCH_DEV_SIGNIN", "DISPATCH_APP_PEM_B64"}
			if source.Path == "" {
				name = "DISPATCH_APP_PEM_B64"
				bases = []string{"DISPATCH_DEV_SIGNIN", "DISPATCH_GITHUB_API_BASE"}
			}
			var fenceErr error
			if boot.DevSignIn && !problems.has("DISPATCH_APP_PEM_B64") {
				fenceErr = devSignInAppFence(boot, app, source)
			}
			problems.beside(name, "conflict", fenceErr, bases...)
			var mixedErr error
			if originalLoad && app != nil && app.PEM != "" && strings.TrimSpace(env.get(gitHubReadProfileSetting)) != "" {
				mixedErr = errors.New("DISPATCH_GITHUB_READ_BROKER_PROFILE cannot be used with a GitHub App private key")
			}
			problems.beside(gitHubReadProfileSetting, "conflict", mixedErr, "DISPATCH_APP_CLIENT_ID", "DISPATCH_APP_PEM_B64", "DISPATCH_APP_ID")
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
