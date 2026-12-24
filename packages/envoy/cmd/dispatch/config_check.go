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
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files"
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
	cross       bool
	registration
	trigger string
}

func (p settingProblem) rank() int {
	switch {
	case p.Class == "required":
		return 3
	case p.Class == "conflict" || p.cross:
		return 2
	}
	return 1
}

type settingProblems struct {
	found         []settingProblem
	logger        *slog.Logger
	groups        []*togetherGroup
	judgments     *settingJudgments
	constructors  []settingConstructor
	registrations map[registrationKey]int
	config        *config.EnvoyConfig
	app           *auth.AppConfig
	appSource     appCredentialSource
	dataDir       string
}

type settingConstructor struct {
	name  string
	reads []string
	run   func(*bootConfig) error
	registration
}

type registrationKey struct {
	origin      uintptr
	name, class string
}

func (p *settingProblems) ensure(env settingValues) {
	if p.judgments == nil {
		p.judgments = newSettingJudgments(env.rawLookup)
	}
}

func (p *settingProblems) register(origin uintptr, name, class string) registration {
	if p.registrations == nil {
		p.registrations = map[registrationKey]int{}
	}
	key := registrationKey{origin, name, class}
	occurrence := p.registrations[key]
	p.registrations[key]++
	return registration{origin, occurrence}
}

func (p *settingProblems) judge(env settingValues, name, class string, check func(settingValues) error) {
	p.ensure(env)
	origin, _, _, _ := runtime.Caller(1)
	registered := p.register(origin, name, class)
	view := &judgmentView{set: p.judgments}
	env.view = view
	err := check(env)
	var file *settingFileError
	if errors.As(err, &file) {
		name, class = file.name, file.class
	}
	p.judgments.checks = append(p.judgments.checks, settingJudgment{
		name: name, class: class, err: err, reads: view.reads,
		dependencies: view.dependencies, facts: view.facts, registration: registered,
	})
}

func (p *settingProblems) constructor(env settingValues, name string, prepare func(settingValues) func(*bootConfig) error) {
	p.ensure(env)
	origin, _, _, _ := runtime.Caller(1)
	registered := p.register(origin, name, "")
	view := &judgmentView{set: p.judgments}
	env.view = view
	run := prepare(env)
	if run != nil {
		p.constructors = append(p.constructors, settingConstructor{name: name, reads: view.reads, run: run, registration: registered})
	}
}

func (p *settingProblems) add(name, class string, err error) {
	if err != nil {
		p.found = append(p.found, settingProblem{Name: name, Class: class, err: err})
	}
}

func (p *settingProblems) first() error {
	if found := reported(p.found); len(found) > 0 {
		if strings.Contains(found[0].err.Error(), found[0].Name) {
			return found[0].err
		}
		return fmt.Errorf("%s: %w", found[0].Name, found[0].err)
	}
	return nil
}

type togetherMember struct {
	names, set []string
}

func newTogetherMember(name string, set bool) togetherMember {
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

type togetherGroup struct {
	members []togetherMember
	enabled func(accepted func(name string) bool) bool
	why     func(unset []string) error
	whole   bool
	registration
}

func (p *settingProblems) setTogether(members []togetherMember, enabled func(accepted func(name string) bool) bool, why func(unset []string) error) *togetherGroup {
	group := &togetherGroup{members: members, enabled: enabled, why: why, whole: true}
	origin, _, _, _ := runtime.Caller(1)
	group.registration = p.register(origin, "", "")
	for _, member := range members {
		if len(member.set) == 0 {
			group.whole = false
		}
	}
	p.groups = append(p.groups, group)
	return group
}

func (p *settingProblems) settle() {
	for groupIndex, group := range p.groups {
		var set []string
		for _, member := range group.members {
			set = append(set, member.set...)
		}
		for _, missing := range group.members {
			if len(missing.set) != 0 {
				continue
			}
			name := strings.Join(missing.names, " or ")
			register := func(triggerName string, trigger func(*judgmentView) bool) {
				p.judgments.require(name, func(view *judgmentView) error {
					if !trigger(view) {
						return nil
					}
					for _, alternative := range missing.names {
						if !view.accepted(alternative) {
							return nil
						}
					}
					return group.why([]string{name})
				})
				requirement := &p.judgments.requirements[len(p.judgments.requirements)-1]
				requirement.registration, requirement.trigger = group.registration, triggerName
				requirement.group = groupIndex + 1
			}
			for _, member := range group.members {
				for _, trigger := range member.set {
					register(trigger, func(view *judgmentView) bool { return view.triggers(trigger, set) })
				}
			}
			if group.enabled != nil {
				register("enabled", func(view *judgmentView) bool { return group.enabled(view.accepted) })
			}
		}
	}
	p.judgments.settle()
	for _, check := range p.judgments.checks {
		if check.state != judgmentRefused || check.err == nil {
			continue
		}
		cross := slices.ContainsFunc(check.reads, func(name string) bool { return name != check.name })
		p.found = append(p.found, settingProblem{Name: check.name, Class: check.class, err: check.err, cross: cross, registration: check.registration, trigger: check.trigger})
	}
	p.found = reported(p.found)
}

func (p *settingProblems) construct(boot *bootConfig) {
	for _, constructor := range p.constructors {
		if slices.ContainsFunc(constructor.reads, func(name string) bool { return p.judgments.state(name) != judgmentAccepted }) {
			continue
		}
		if err := constructor.run(boot); err != nil {
			p.judgments.states[constructor.name] = judgmentRefused
			p.judgments.valueStates[constructor.name] = judgmentRefused
			p.found = append(p.found, settingProblem{Name: constructor.name, Class: "invalid", err: err, registration: constructor.registration})
		}
	}
	p.found = reported(p.found)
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
	boot, cfg, problems := collectConfigJudgedLogged(env, names, logger)
	return boot, cfg, problems.found
}

func collectConfigJudgedLogged(env settingValues, names []string, logger *slog.Logger) (bootConfig, *config.EnvoyConfig, *settingProblems) {
	problems := &settingProblems{logger: logger}
	problems.ensure(env)
	for _, name := range names {
		if _, known := env.values[name]; !known && strings.HasPrefix(name, "DISPATCH_") {
			problems.add(name, "unknown", fmt.Errorf("%s is unknown", name))
		}
	}
	for _, removed := range removedSettings {
		if removed.isSet(env) {
			problems.found = append(problems.found, settingProblem{Name: removed.Name, Class: "removed", replacement: removed.Replacement,
				err: fmt.Errorf("%s is no longer read and must be unset: %s", removed.Name, removed.Replacement)})
		}
	}
	cfg := collectEnvoyConfig(env, problems)
	boot := collectBootConfig(env, problems)
	for _, row := range settings() {
		if !row.File || row.Name == natscred.NkeySeedEnvVar {
			continue
		}
		problems.judge(env, row.fileVariable(), "invalid", func(env settingValues) error {
			if strings.TrimSpace(env.get(row.fileVariable())) == "" {
				return nil
			}
			_, err := fileSetting(env, row.Name)
			if err != nil {
				return err
			}
			return nil
		})
	}
	problems.judge(env, "DATABASE_URL", "invalid", func(env settingValues) error {
		raw := strings.TrimSpace(env.get("DATABASE_URL"))
		if raw == "" || pgdsn.Refusal(store.DSNSetting, raw) != nil {
			return nil
		}
		pg, err := store.ConnConfig(raw)
		if err == nil {
			if _, declared := pg.RuntimeParams["pool_max_conns"]; declared {
				err = errors.New("the database pool size is set by Dispatch")
			}
		}
		return err
	})
	problems.judge(env, "DISPATCH_FILE_STORE_BUCKET", "invalid", func(env settingValues) error {
		if bucket, gcs := strings.CutPrefix(strings.TrimSpace(env.get("DISPATCH_FILE_STORE_BUCKET")), files.GCSScheme); gcs {
			return files.CheckGCSBucket(bucket)
		}
		return nil
	})
	problems.judge(env, "DISPATCH_SPEC_ROOTS", "invalid", func(env settingValues) error {
		if roots := specRootsSetting(env); roots != "" {
			_, err := api.NewSpecForm(roots, text.Origins{}, &docs.Service{})
			return err
		}
		return nil
	})
	collectAddressJudgments(env, problems)
	collectAppCredentials(env, problems)
	collectNATSSettings(env, problems)
	problems.settle()
	problems.construct(&boot)
	boot.envoyConfig, boot.appConfig, boot.appSource, boot.dataDir = cfg, problems.app, problems.appSource, problems.dataDir
	return boot, cfg, problems
}

func collectEnvoyConfig(env settingValues, problems *settingProblems) *config.EnvoyConfig {
	cfg := &config.EnvoyConfig{}
	problems.judge(env, "XDG_CONFIG_HOME", "invalid", func(env settingValues) error {
		configHome, _ := env.lookup("XDG_CONFIG_HOME")
		return config.ConfigHomeRefusal(configHome)
	})
	problems.judge(env, "XDG_CONFIG_HOME", "invalid", func(env settingValues) error {
		if configHome, _ := env.lookup("XDG_CONFIG_HOME"); config.ConfigHomeRefusal(configHome) != nil {
			return nil
		}
		home := env.get("HOME")
		if home == "" {
			// Without a home the Envoy config's paths cannot be built; HOME's own judgment refuses it.
			return nil
		}
		lookup := func(name string) (string, bool) {
			if name == "XDG_CONFIG_HOME" {
				return env.lookup(name)
			}
			return "", false
		}
		loaded, err := loadEnvoyConfigLogged(lookup, config.LoadOptions{HomeDir: home}, problems.logger)
		if err == nil {
			cfg = loaded
		}
		return err
	})
	for _, name := range []string{"DISPATCH_SERVER_URL", "NATS_URLS"} {
		problems.judge(env, name, "invalid", func(env settingValues) error {
			lookup := func(candidate string) (string, bool) {
				if candidate == name {
					return env.lookup(candidate)
				}
				return "", false
			}
			parsed := &config.EnvoyConfig{}
			err := config.ApplyEnvironmentOverrides(parsed, lookup)
			if err != nil {
				return err
			}
			if _, set := env.lookup(name); !set {
				return nil
			}
			if name == "DISPATCH_SERVER_URL" {
				cfg.Dispatch = parsed.Dispatch
			} else {
				cfg.Envoy.NatsURLs = parsed.Envoy.NatsURLs
			}
			return nil
		})
	}
	problems.config = cfg
	return cfg
}

func (p *settingProblems) serverURL(env settingValues) string {
	if _, set := env.lookup("DISPATCH_SERVER_URL"); !set {
		env.get("XDG_CONFIG_HOME")
		env.get("HOME")
	}
	if p.config != nil && p.config.Dispatch != nil {
		return p.config.Dispatch.ServerURL
	}
	return ""
}

func (p *settingProblems) natsURLs(env settingValues) []string {
	if _, set := env.lookup("NATS_URLS"); !set {
		env.get("XDG_CONFIG_HOME")
		env.get("HOME")
	}
	if p.config != nil {
		return p.config.Envoy.NatsURLs
	}
	return nil
}

func collectAppCredentials(env settingValues, problems *settingProblems) {
	problems.dataDir = dispatchDataDir(env)
	problems.judge(env, "HOME", "invalid", func(env settingValues) error {
		if env.get("HOME") == "" {
			return errors.New("$HOME is not defined")
		}
		return nil
	})
	clientID := env.get("DISPATCH_APP_CLIENT_ID")
	app := &auth.AppConfig{ClientID: clientID}
	problems.judge(env, "DISPATCH_APP_PEM_B64", "invalid", func(env settingValues) error {
		raw := env.get("DISPATCH_APP_PEM_B64")
		if raw == "" {
			return nil
		}
		var err error
		if app.PEM, err = auth.AppKey("DISPATCH_APP_PEM_B64", raw); err == nil || env.get("DISPATCH_APP_CLIENT_ID") == "" {
			return nil
		}
		return err
	})
	problems.judge(env, "DISPATCH_APP_ID", "invalid", func(env settingValues) error {
		raw := env.get("DISPATCH_APP_ID")
		if raw == "" {
			return nil
		}
		id, err := strconv.ParseInt(raw, 10, 64)
		if err == nil {
			app.ID = id
			return nil
		}
		if env.get("DISPATCH_APP_CLIENT_ID") == "" {
			return nil
		}
		return fmt.Errorf("DISPATCH_APP_ID: %w", err)
	})
	if clientID != "" {
		app.Slug, app.Name = env.get("DISPATCH_APP_SLUG"), env.get("DISPATCH_APP_NAME")
		problems.app = app
	} else {
		problems.judge(env, "DISPATCH_APP_CLIENT_ID", "invalid", func(env settingValues) error {
			if env.get("DISPATCH_APP_CLIENT_ID") != "" {
				return nil
			}
			dir := dispatchDataDir(env)
			if dir == "" {
				return nil
			}
			path := filepath.Join(dir, "app.json")
			var err error
			problems.app, err = auth.ReadApp(path)
			if problems.app != nil {
				problems.appSource.Path = path
			}
			return err
		})
	}
	keyName := "DISPATCH_APP_PEM_B64"
	if clientID == "" {
		keyName = "DISPATCH_APP_CLIENT_ID"
	}
	key := func(env settingValues) bool {
		if env.get("DISPATCH_APP_CLIENT_ID") != "" {
			return env.get("DISPATCH_APP_PEM_B64") != ""
		}
		env.get("HOME")
		return problems.app != nil && problems.app.PEM != ""
	}
	problems.judge(env, keyName, "conflict", func(env settingValues) error {
		if !key(env) || env.get("DISPATCH_DEV_SIGNIN") != "1" {
			return nil
		}
		return devSignInAppFence(func() string { return strings.TrimSpace(env.get("DISPATCH_GITHUB_API_BASE")) }, problems.app, problems.appSource)
	})
	problems.judge(env, keyName, "conflict", func(env settingValues) error {
		if key(env) && gitHubReadRequested(env) {
			return errors.New("DISPATCH_GITHUB_READ_BROKER_PROFILE cannot be used with a GitHub App private key")
		}
		return nil
	})
}

func dispatchDataDir(env settingValues) string {
	if home := env.get("HOME"); home != "" {
		return dataDirIn(home)
	}
	return ""
}

func dataDirIn(home string) string {
	return filepath.Join(home, ".local", "share", "dispatch")
}

func collectNATSSettings(env settingValues, problems *settingProblems) {
	disabled := func(env settingValues) bool { return env.get("DISPATCH_NATS_DISABLED") == "1" }
	problems.judge(env, natscred.SOCKS5ProxyEnvVar, "invalid", func(env settingValues) error {
		proxy, set := env.lookup(natscred.SOCKS5ProxyEnvVar)
		if !set {
			return nil
		}
		if err := natscred.CheckSOCKS5Proxy(proxy); err != nil && !disabled(env) {
			return err
		}
		return nil
	})
	problems.judge(env, natscred.SOCKS5ProxyEnvVar, "conflict", func(env settingValues) error {
		if _, set := env.lookup(natscred.SOCKS5ProxyEnvVar); !set || disabled(env) || env.get(natsurl.AllowRemoteEnvVar) == "1" {
			return nil
		}
		return natsurl.ErrRemoteNATS
	})
	problems.judge(env, "NATS_URLS", "invalid", func(env settingValues) error {
		_, set := env.lookup("NATS_URLS")
		if !set && disabled(env) {
			return nil
		}
		_, _, why := natsurl.Check(problems.natsURLs(env))
		if why == "" || set && disabled(env) {
			return nil
		}
		return errors.New(why)
	})
	problems.judge(env, "NATS_URLS", "conflict", func(env settingValues) error {
		_, set := env.lookup("NATS_URLS")
		if !set && disabled(env) {
			return nil
		}
		remote := slices.ContainsFunc(problems.natsURLs(env), func(server string) bool { return !natsurl.LocalNATSURL(server) })
		if !remote || set && disabled(env) || env.get(natsurl.AllowRemoteEnvVar) == "1" {
			return nil
		}
		return natsurl.ErrRemoteNATS
	})
	problems.judge(env, natscred.NkeySeedFileEnvVar, "invalid", func(env settingValues) error {
		if strings.TrimSpace(env.get(natscred.NkeySeedFileEnvVar)) == "" || !disabled(env) {
			return nil
		}
		if _, err := fileSetting(env, natscred.NkeySeedEnvVar); err != nil {
			return err
		}
		return nil
	})
	type readCredential struct {
		credential natscred.Credential
		reads      []string
	}
	read := func(name string) *readCredential {
		view := &judgmentView{set: problems.judgments}
		scoped := env
		scoped.view = view
		if scoped.get("DISPATCH_NATS_DISABLED") == "1" {
			return nil
		}
		values := natscred.Credentials(func(candidate string) (string, bool) {
			if candidate == name {
				return scoped.lookup(candidate)
			}
			return "", false
		})
		if len(values) == 0 {
			return nil
		}
		return &readCredential{values[0], view.reads}
	}
	token, audience := read(natscred.ServiceTokenFileEnvVar), read(natscred.ServiceGoogleAudienceEnvVar)
	file, seed := read(natscred.NkeySeedFileEnvVar), read(natscred.NkeySeedEnvVar)
	for _, credential := range []*readCredential{token, audience, file, seed} {
		if credential == nil {
			continue
		}
		name := credential.credential.Variables[0]
		class := "invalid"
		var unread *fs.PathError
		if name == natscred.NkeySeedFileEnvVar && errors.As(credential.credential.Err, &unread) {
			class = fileerr.Class(credential.credential.Err)
		} else if name == natscred.NkeySeedFileEnvVar && errors.Is(credential.credential.Err, natscred.ErrEmptyFile) {
			class = "empty"
		}
		if credential == seed && credential.credential.Err != nil {
			problems.judge(env, name, class, func(env settingValues) error {
				env.lookup(name)
				if _, set := env.lookup(natscred.NkeySeedFileEnvVar); set {
					return nil
				}
				return credential.credential.Err
			})
		} else {
			problems.judgments.checks = append(problems.judgments.checks, settingJudgment{
				name: name, class: class, err: credential.credential.Err,
				reads: credential.reads, dependencies: credential.reads,
			})
		}
	}
	var taken []natscred.Credential
	for _, credential := range []*readCredential{token, audience} {
		if credential != nil && credential.credential.Err == nil {
			taken = append(taken, credential.credential)
		}
	}
	if file != nil && file.credential.Err == nil {
		effective := file.credential
		if seed != nil {
			effective.Variables = append(slices.Clone(effective.Variables), natscred.NkeySeedEnvVar)
		}
		taken = append(taken, effective)
	} else if seed != nil && seed.credential.Err == nil {
		taken = append(taken, seed.credential)
	}
	if len(taken) > 1 {
		var names []string
		for _, credential := range taken {
			names = append(names, credential.Variables...)
		}
		for _, name := range names {
			problems.judge(env, name, "conflict", func(env settingValues) error {
				for _, other := range names {
					env.lookup(other)
				}
				return fmt.Errorf("%s are mutually exclusive NATS credentials", strings.Join(names, " and "))
			})
		}
	}
}
