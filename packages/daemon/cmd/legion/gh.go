package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

const ghUsage = "usage: legion gh [gh args…]  (the gh first on a Legion pane's or pod's PATH: runs LEGION_GH_PATH through a private relay with the token of the owner the command names, under LEGION_GH_OWNERS_DIR; refuses gh run watch and gh pr checks --watch, whose end Envoy's GitHub topics announce)"

func runGh(ctx context.Context, args []string, stdout, stderr io.Writer) (status int) {
	return runGhWithPolicy(ctx, args, stdout, stderr, nil)
}

type ghCallPolicy struct {
	checkOwner  func(string) error
	mayHaveSent bool
}

func (p *ghCallPolicy) maySend() {
	if p != nil {
		p.mayHaveSent = true
	}
}

func runGhWithPolicy(ctx context.Context, args []string, stdout, stderr io.Writer, policy *ghCallPolicy) (status int) {
	started := time.Now()
	environ := ghRoutedEnviron(os.Environ())
	env := clicmd.EnvironmentOf(environ)
	steps := openGhSteps(env[ghStepFileVar], started)
	defer steps.close()
	_ = os.Unsetenv(ghStepFileVar)
	environ = slices.DeleteFunc(environ, func(pair string) bool {
		return strings.HasPrefix(pair, ghStepFileVar+"=")
	})
	steps.write(ghStepConfig)
	call := newGhCall(env, stderr)
	defer func() { call.end(status) }()
	if env["LEGION_GH_PATH"] == "" && len(args) == 1 && helpRequested(args[0]) {
		fmt.Fprintln(stderr, ghUsage)
		return 0
	}
	if err := ghUnsetRefusal(env); err != nil {
		ghroute.PrintRefusal(stderr, err)
		fmt.Fprintln(stderr, ghUsage)
		return 2
	}
	if len(args) >= 2 && args[0] == "auth" && args[1] == "git-credential" {
		call.kind, call.command = ghKindCredential, "auth git-credential"
		if _, err := call.relays.configs.judged(env["GH_CONFIG_DIR"]); err != nil {
			ghroute.PrintRefusal(stderr, err)
			return 2
		}
		policy.maySend()
		return runGitCredential(call.forkReads(ctx), args[2:], stdout, stderr)
	}
	beforeGh, stopHangup := hangupCancels(ctx)
	defer stopHangup()
	var guardTLS guardTLSTimeout
	defer func() {
		if signal, ok := recordGuardTLSTimeout(ctx, guardTLS, stderr, beforeGh); ok {
			status = signal
		}
	}()
	if read, ok := sharedCheckVisibilityRead(args, env); ok {
		policy.maySend()
		return answerVisibilityRead(beforeGh, environ, read, stdout, stderr, call)
	}
	if real := env[leakguard.RunByRealGhVar]; real != "" {
		ghroute.PrintRefusal(stderr, ghroute.ReentryRefusal(real))
		return 2
	}
	gh, wrapper, err := ghRunnable(env, &call.relays.configs)
	if err != nil {
		ghroute.PrintRefusal(stderr, err)
		return 2
	}
	if policy != nil {
		if _, err := exec.LookPath(gh); err != nil {
			ghroute.PrintRefusal(stderr, ghRunError(gh, err))
			return 2
		}
	}
	if lookup, ok := sharedCheckParentLookup(args, env); ok {
		policy.maySend()
		return answerParentLookup(beforeGh, started, environ, wrapper, args, lookup, os.Stdout, os.Stderr, call)
	}
	helpEnv := ghChildEnviron(environ, map[string]string{"GH_CONFIG_DIR": env["GH_CONFIG_DIR"]})
	rateLimitRead := ghRateLimitRead(args)
	visibilityRead, isVisibilityRead := ghVisibilityRead(args, env)
	if !rateLimitRead && !isVisibilityRead {
		err := ghRepoGitConfigRefusal(beforeGh, helpEnv)
		if status, ok := signalled(beforeGh); ok {
			return status
		}
		if err != nil {
			ghroute.PrintRefusal(stderr, err)
			return 2
		}
	}
	var target ghroute.Target
	switch {
	case rateLimitRead:
		target.Command = []string{"api"}
	case isVisibilityRead:
		call.kind = ghKindGuardRead
		target.Command = []string{"api"}
	default:
		ownersDir := env["LEGION_GH_OWNERS_DIR"]
		remotes := func() ([]ghroute.Remote, error) {
			return ghroute.ReadGitRemotes(beforeGh, ghChildEnviron(environ, nil))
		}
		steps.write(ghStepHelp)
		help := newGhHelpKeep(func(path []string) (string, error) {
			probeEnv, err := call.relays.helpEnviron(helpEnv)
			if err != nil {
				return "", err
			}
			return ghroute.ReadHelp(beforeGh, gh, probeEnv, path)
		}, gh, ghRoleStateBase, env, helpEnv).read
		target, err = ghroute.TargetOf(args, env, help, remotes,
			func(owner, name string) (string, error) { return ghroute.DirFor(ownersDir, owner, name) }, ghroute.TargetOptions{
				PrivateNames: true,
				ReadBranch: func() (string, error) {
					return ghroute.ReadGitBranch(beforeGh, ghChildEnviron(environ, nil))
				},
			})
		if err == nil && target.Watches {
			err = ghroute.WatchRefusal(target.Command)
		}
		if target.RewrittenArgs != nil {
			args = target.RewrittenArgs
		}
		if status, ok := signalled(beforeGh); ok {
			return status
		}
	}
	if err != nil {
		ghroute.PrintRefusal(stderr, err)
		return 2
	}
	if _, err := call.relays.configs.judged(ghCallDir(env, target)); err != nil {
		ghroute.PrintRefusal(stderr, err)
		return 2
	}
	call.command = strings.Join(target.Command, " ")
	if target.Owner != "" && target.Repo != "" {
		call.repository = target.Owner + "/" + target.Repo
	}
	call.owner = ghCallOwner(env, ghCallDir(env, target), target.Owner)
	if policy != nil {
		if err := policy.checkOwner(call.owner); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	relays := call.relays
	var buffered []byte
	read := leakguard.GhReadWhole
	mode := ghCallModeOf(rateLimitRead, isVisibilityRead, ghVersionRead(args), target.WritesNothing)
	if mode != ghVersionCall {
		go ghRelayRoots()
	}
	var checkedFiles []*os.File
	switch mode {
	case ghRateLimitCall:
	case ghVisibilityCall:
	case ghVersionCall:
		err := leakguard.New(leakguardOptions(leakguard.Options{RoleState: ghRoleStateBase, Env: environ})).Verify(leakguard.WhatGhCall)
		if err != nil {
			call.guardRan(read, err)
			ghroute.PrintRefusal(stderr, err)
			return 2
		}
	case ghReadCall, ghGuardedCall:
		guardEnv := call.openGuardFile(environ)
		if guardEnv == nil {
			guardEnv = environ
		}
		guard := leakguard.New(leakguardOptions(leakguard.Options{
			OnVisibility:            call.guardAnswered,
			OnCurl:                  call.curlRead(ghKindGuardRead),
			OnStep:                  steps.write,
			OnTLSTimeout:            guardTLS.told,
			OnPossibleGitHubRequest: policy.maySend,
			RoleState:               ghRoleStateBase,
			GhRead:                  ghGuardRead(env, relays, nil),
			Env:                     guardEnv,
		}))
		guardCtx := beforeGh
		if deadline, ok := ghCallerDeadline(env, time.Now()); ok {
			var cancel context.CancelFunc
			guardCtx, cancel = context.WithDeadline(beforeGh, deadline)
			defer cancel()
		}
		var privateNodes func(context.Context, []byte) ([]byte, error)
		if target.PrivateNamesGraphQL {
			query := ghPrivateNodes(gh, ghCallDir(env, target), environ, relays)
			privateNodes = func(ctx context.Context, payload []byte) ([]byte, error) {
				policy.maySend()
				return query(ctx, payload)
			}
		}
		answer, err := guard.GhCall(guardCtx, leakguard.GhRequest{
			Args:                args,
			FileArguments:       target.FileArguments,
			Stdin:               os.Stdin,
			Repo:                call.repository,
			Sent:                target.Sent,
			WritesNothing:       mode == ghReadCall,
			PrivateNames:        target.PrivateNames,
			PrivateNamesGraphQL: target.PrivateNamesGraphQL,
			QueryPrivateNodes:   privateNodes,
			ProvenCheck:         ghProvenCheckSHA256,
		})
		defer answer.Close()
		call.readGuardFile()
		call.guardRan(answer.Read, err)
		if status, ok := signalled(beforeGh); ok {
			return status
		}
		if err != nil {
			ghroute.PrintRefusal(stderr, err)
			return 2
		}
		buffered, read = answer.Stdin, answer.Read
		if answer.Args != nil {
			args = answer.Args
		}
		checkedFiles = answer.Files
	}
	var childEnv []string
	if mode == ghVisibilityCall {
		readChild, err := ghVisibilityReadChild(environ, wrapper, visibilityRead, relays)
		if err != nil {
			ghroute.PrintRefusal(stderr, err)
			return 2
		}
		call.guardReads(visibilityRead, readChild.Env)
		gh, childEnv = readChild.Program, readChild.Env
	} else {
		dir := env["GH_CONFIG_DIR"]
		if target.Dir != "" {
			dir = target.Dir
		}
		if _, err := relays.configs.judged(dir); err != nil {
			ghroute.PrintRefusal(stderr, err)
			return 2
		}
		set := map[string]string{"GH_CONFIG_DIR": dir, "GH_PATH": wrapper, leakguard.RunByRealGhVar: gh}
		if mode == ghRateLimitCall || read == leakguard.GhReadCheckedOnly {
			set["GH_PAGER"] = "cat"
		}
		if childEnv, err = withGitHubUseHTTPPath(ghChildEnviron(environ, set)); err != nil {
			ghroute.PrintRefusal(stderr, err)
			return 2
		}
		childEnv, err = relays.child(childEnv, ghKindRun)
		if err != nil {
			ghroute.PrintRefusal(stderr, err)
			return 2
		}
	}
	stopHangup()
	if status, ok := signalled(beforeGh); ok {
		return status
	}
	steps.write(ghStepGh)
	status = runGhChild(ctx, gh, args, childEnv, buffered, checkedFiles, stdout, stderr, call, policy)
	relays.close()
	if status != 0 {
		relays.reportFailures()
	}
	return status
}

type ghCallMode int

const (
	ghGuardedCall ghCallMode = iota
	ghReadCall
	ghRateLimitCall
	ghVisibilityCall
	ghVersionCall
)

func ghCallModeOf(rateLimitRead, visibilityRead, versionRead, writesNothing bool) ghCallMode {
	switch {
	case rateLimitRead:
		return ghRateLimitCall
	case visibilityRead:
		return ghVisibilityCall
	case versionRead:
		return ghVersionCall
	case writesNothing:
		return ghReadCall
	}
	return ghGuardedCall
}

func ghVisibilityRead(argv []string, env map[string]string) (ghrepo.Repository, bool) {
	repo, ok := visibilityReadRepository(env)
	if !ok {
		return ghrepo.Repository{}, false
	}
	slug := env[leakguard.VisibilityReadVar]
	if slices.Equal(argv, leakguard.VisibilityReadWithHeadersArgs(slug)) || slices.Equal(argv, leakguard.VisibilityGraphQLArgs(slug)) {
		return repo, true
	}
	return ghrepo.Repository{}, false
}

var ghRequiredVariables = []string{"LEGION_GH_PATH", "GH_CONFIG_DIR", "LEGION_GH_OWNERS_DIR"}

func ghUnsetRefusal(env map[string]string) error {
	for _, name := range ghRequiredVariables {
		if env[name] == "" {
			return fmt.Errorf("%s is unset: a Legion pane or pod sets it, and nothing else runs this gh", name)
		}
	}
	return nil
}

func ghRunnable(env map[string]string, configs *ghConfigs) (gh, wrapper string, err error) {
	gh = env["LEGION_GH_PATH"]
	if wrapper, err = ghWrapperPath(); err != nil {
		return "", "", err
	}
	if err := refuseLegionGhAsRealGh(gh); err != nil {
		return "", "", err
	}
	if _, err := configs.judged(env["GH_CONFIG_DIR"]); err != nil {
		return "", "", err
	}
	return gh, wrapper, nil
}

var ghWrapperScript = regexp.MustCompile(`^#!/bin/sh\nexec ('/(?:[^']|'\\'')*'|"/[^"$` + "`" + `\\]*"|/[A-Za-z0-9_./:-]*) gh "\$@"\n?$`)

const ghWrapperMaxBytes = 4096

func ghWrapperPath() (string, error) {
	wrapper, err := exec.LookPath("gh")
	if err == nil {
		wrapper, err = filepath.Abs(wrapper)
	}
	if err != nil {
		return "", fmt.Errorf("no gh on PATH runs `legion gh` (%v), so the git gh runs would not authenticate through it; run it as a Legion pane's gh", err)
	}
	ok, err := ghWrapperFile(wrapper)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", wrapper, err)
	}
	if !ok {
		return "", fmt.Errorf("the first gh on PATH, %s, is not the wrapper that runs `legion gh`, so the git gh runs would not authenticate through it; run it as a Legion pane's gh", wrapper)
	}
	return wrapper, nil
}

func isGhWrapper(r io.Reader) (bool, error) {
	script, err := io.ReadAll(io.LimitReader(r, ghWrapperMaxBytes+1))
	if err != nil {
		return false, err
	}
	return len(script) <= ghWrapperMaxBytes && ghWrapperScript.Match(script), nil
}

func ghWrapperFile(path string) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer file.Close()
	return isGhWrapper(file)
}

func refuseLegionGhAsRealGh(gh string) error {
	if !filepath.IsAbs(gh) {
		return fmt.Errorf("LEGION_GH_PATH is not an absolute path: %q; set LEGION_GH_PATH to the real gh's install path", gh)
	}
	if wrapped, err := ghWrapperFile(gh); err == nil && wrapped {
		return fmt.Errorf("LEGION_GH_PATH %s is a wrapper that runs `legion gh`, not the real gh; set LEGION_GH_PATH to the real gh's install path", gh)
	}
	return nil
}

var ghRoutingKeys = []string{"api_host", "http_unix_socket"}

func ghCallDir(env map[string]string, target ghroute.Target) string {
	if target.Dir != "" {
		return target.Dir
	}
	return env["GH_CONFIG_DIR"]
}

var ghReadConfig = ghconfig.ReadRegular

type ghConfigs struct {
	mu   sync.Mutex
	read map[string]ghConfig
}

type ghConfig struct {
	data []byte
	err  error
}

func (c *ghConfigs) judged(dir string) ([]byte, error) {
	if _, err := ghFileShape(filepath.Join(dir, ghconfig.HostsFile)); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	path := filepath.Join(dir, ghconfig.ConfigFile)
	config, read := c.read[path]
	if !read {
		config.data, config.err = ghFileShape(path)
		if c.read == nil {
			c.read = make(map[string]ghConfig)
		}
		c.read[path] = config
	}
	return config.data, config.err
}

func ghFileShape(path string) ([]byte, error) {
	data, err := ghReadConfig(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case errors.Is(err, ghconfig.ErrNotRegular):
		return nil, fmt.Errorf("%s is no regular file, so it is not read, and gh is not run with it; it sends nothing; the daemon rewrites it within a minute", path)
	case errors.Is(err, ghconfig.ErrTooLarge):
		return nil, fmt.Errorf("%s is larger than any file the daemon writes, so it is not read, and gh is not run with it; it sends nothing; the daemon rewrites it within a minute", path)
	case err != nil:
		return nil, fmt.Errorf("cannot read %s: %w; it sends nothing", path, err)
	}
	documents := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := documents.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s does not parse as YAML, so it cannot be read for a key that sends gh's requests elsewhere; it sends nothing", path)
	}
	if key := ghRoutingKeyIn(&doc); key != "" {
		return nil, fmt.Errorf("%s sets %s, which sends gh's requests with this directory's token somewhere other than github.com, so it sends nothing; the daemon rewrites this file within a minute", path, key)
	}
	if filepath.Base(path) == ghconfig.ConfigFile {
		if fault, remedy := ghConfigFault(&doc, documents.Decode(new(yaml.Node))); fault != "" {
			return nil, fmt.Errorf("%s %s, so it sends nothing; %s, or wait for the daemon, which rewrites this file within a minute", path, fault, remedy)
		}
	}
	return data, nil
}

const ghConfigRestored = "leave in it only the line the daemon writes, `version: \"1\"`"

func ghConfigFault(doc *yaml.Node, next error) (fault, remedy string) {
	if doc.Kind != yaml.DocumentNode || !errors.Is(next, io.EOF) {
		return "does not hold exactly one YAML document", ghConfigRestored
	}
	top := doc.Content[0]
	if top.Kind != yaml.MappingNode {
		return "holds no YAML mapping of gh's settings", ghConfigRestored
	}
	if form := ghConfigForm(top); form != "" {
		return "holds " + form + ", which gh does not read as YAML defines it", "remove it"
	}
	for i := 0; i < len(top.Content); i += 2 {
		switch top.Content[i].Value {
		case "hosts":
			return "holds a hosts block, settings gh reads per host that the daemon never writes", "remove that block"
		case "aliases":
			if !ghDefaultAliases(top.Content[i+1]) {
				return "sets a gh alias other than gh's own default, `co: pr checkout`, and gh can run an alias in place of one of its commands", "remove its aliases block, and run the gh command each alias stands for"
			}
		}
	}
	return "", ""
}

func ghConfigForm(node *yaml.Node) string {
	switch {
	case node.Anchor != "":
		return "a YAML anchor"
	case node.Kind == yaml.AliasNode:
		return "a YAML alias of an anchor"
	case node.Style&yaml.TaggedStyle != 0:
		return "a YAML tag"
	}
	for _, child := range node.Content {
		if form := ghConfigForm(child); form != "" {
			return form
		}
	}
	if node.Kind != yaml.MappingNode {
		return ""
	}
	keys := make(map[string]bool, len(node.Content)/2)
	for i := 0; i < len(node.Content); i += 2 {
		switch key := node.Content[i]; {
		case key.Kind != yaml.ScalarNode:
			return "a key that is a mapping or a list"
		case key.Tag == "!!merge":
			return "a YAML merge key"
		case keys[key.Value]:
			return "one key twice"
		default:
			keys[key.Value] = true
		}
	}
	return ""
}

func ghDefaultAliases(aliases *yaml.Node) bool {
	switch {
	case aliases.Kind == yaml.ScalarNode:
		return aliases.Tag == "!!null"
	case aliases.Kind != yaml.MappingNode:
		return false
	case len(aliases.Content) == 0:
		return true
	}
	return len(aliases.Content) == 2 && aliases.Content[0].Value == "co" && aliases.Content[1].Value == "pr checkout"
}

func ghRoutingKeyIn(node *yaml.Node) string {
	for i := 0; i < len(node.Content); i += 2 {
		if slices.Contains(ghRoutingKeys, node.Content[i].Value) {
			return node.Content[i].Value
		}
	}
	for _, child := range node.Content {
		if key := ghRoutingKeyIn(child); key != "" {
			return key
		}
	}
	return ""
}
