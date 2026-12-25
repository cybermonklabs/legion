package main

import (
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
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

const ghUsage = "usage: legion gh [gh args…]  (the gh first on a Legion pane's or pod's PATH: runs LEGION_GH_PATH through a private relay with the token of the owner the command names, under LEGION_GH_OWNERS_DIR; run watch polls at intervals of at least 60 seconds)"

func runGh(ctx context.Context, args []string, stdout, stderr io.Writer) (status int) {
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
		return answerVisibilityRead(beforeGh, environ, read, stdout, stderr, call)
	}
	if real := env[leakguard.RunByRealGhVar]; real != "" {
		ghroute.PrintRefusal(stderr, ghroute.ReentryRefusal(real))
		return 2
	}
	gh, wrapper, err := ghRunnable(env)
	if err != nil {
		ghroute.PrintRefusal(stderr, err)
		return 2
	}
	if lookup, ok := sharedCheckParentLookup(args, env); ok {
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
		help := newGhHelpKeep(beforeGh, gh, ghRoleStateBase, env, helpEnv).read
		expanded, expandErr := expandGhPrivateNamesAlias(args, env["GH_CONFIG_DIR"], help)
		if status, ok := signalled(beforeGh); ok {
			return status
		}
		if expandErr != nil {
			ghroute.PrintRefusal(stderr, expandErr)
			return 2
		}
		target, err = ghroute.TargetOf(expanded, env, help, remotes,
			func(owner, name string) (string, error) { return ghroute.DirFor(ownersDir, owner, name) }, ghroute.TargetOptions{
				PrivateNames: true,
				ReadBranch: func() (string, error) {
					return ghroute.ReadGitBranch(beforeGh, ghChildEnviron(environ, nil))
				},
			})
		if err == nil && !slices.Equal(args, expanded) && !target.PrivateNames && !target.PrivateNamesGraphQL {
			err = errors.New("the command is a gh alias that does not expand to a guarded write. Run the command it names instead")
		}
		args = expanded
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
	if err := ghConfigShape(ghCallDir(env, target)); err != nil {
		ghroute.PrintRefusal(stderr, err)
		return 2
	}
	call.command = strings.Join(target.Command, " ")
	if target.Owner != "" && target.Repo != "" {
		call.repository = target.Owner + "/" + target.Repo
	}
	call.owner = ghCallOwner(env, ghCallDir(env, target), target.Owner)
	relays := call.relays
	var buffered []byte
	var bufferedRest bool
	read := leakguard.GhReadWhole
	mode := ghCallModeOf(rateLimitRead, isVisibilityRead, target.WritesNothing)
	var checkedFiles []*os.File
	switch mode {
	case ghRateLimitCall:
	case ghVisibilityCall:
	case ghReadCall, ghGuardedCall:
		guardEnv := call.openGuardFile(environ)
		if guardEnv == nil {
			guardEnv = environ
		}
		guard := leakguard.New(leakguardOptions(leakguard.Options{
			OnVisibility: call.guardAnswered,
			OnCurl:       call.curlRead(ghKindGuardRead),
			OnStep:       steps.write,
			OnTLSTimeout: guardTLS.told,
			RoleState:    ghRoleStateBase,
			GhRead:       ghGuardRead(env, relays, nil),
			Env:          guardEnv,
		}))
		bounded, cancelBound := boundLeakCheck(beforeGh, leakguard.Deadline(func(name string) string { return env[name] }))
		defer cancelBound()
		guardCtx := bounded.ctx
		if deadline, ok := ghCallerDeadline(env, time.Now()); ok {
			var cancel context.CancelFunc
			guardCtx, cancel = context.WithDeadline(guardCtx, deadline)
			defer cancel()
		}
		var privateNodes func(context.Context, []byte) ([]byte, error)
		if target.PrivateNamesGraphQL {
			privateNodes = ghPrivateNodes(gh, ghCallDir(env, target), environ, relays)
		}
		answer, err := guard.GhCall(guardCtx, leakguard.GhRequest{
			Args:                args,
			Stdin:               os.Stdin,
			Repo:                call.repository,
			Sent:                target.Sent,
			WritesNothing:       mode == ghReadCall,
			PrivateNames:        target.PrivateNames,
			PrivateNamesGraphQL: target.PrivateNamesGraphQL,
			QueryPrivateNodes:   privateNodes,
			ProvenCheck:         ghProvenCheckSHA256,
		})
		call.readGuardFile()
		call.guardRan(answer.Read, err)
		if status, ok := signalled(beforeGh); ok {
			return status
		}
		miss := leakguard.GhMiss(call.repository)
		lookup := func(name string) string { return env[name] }
		switch {
		case errors.As(err, new(*leakguard.Refusal)):
			ghroute.PrintRefusal(stderr, err)
			return 2
		case err != nil:
			call.guardUnchecked(miss.Report(stderr, lookup, time.Now(), bounded.answer(leakguard.WhatGhCall, err)))
			buffered, bufferedRest = answer.Stdin, answer.StdinRest
		default:
			buffered, read = answer.Stdin, answer.Read
			if len(target.FileArguments) != 0 {
				kept, files, err := keepGhFiles(args, target.FileArguments, answer.Files)
				if err != nil {
					call.guardUnchecked(miss.Report(stderr, lookup, time.Now(), &leakguard.SetupFailure{What: leakguard.WhatGhCall, Why: "could not keep the checked file for gh", Err: err}))
					break
				}
				args, checkedFiles = kept, files
				defer closeGhFiles(checkedFiles)
			}
		}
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
		if err := ghConfigShape(dir); err != nil {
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
	if call.command == "run watch" && !target.PrintsOnly {
		var raised bool
		if args, raised = ghRunWatchArgs(args); raised {
			fmt.Fprintln(stderr, ghRunWatchNotice)
		}
	}
	steps.write(ghStepGh)
	status = runGhChild(ctx, gh, args, childEnv, ghChildStdin(buffered, bufferedRest), checkedFiles, stderr, call)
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
)

func ghCallModeOf(rateLimitRead, visibilityRead, writesNothing bool) ghCallMode {
	switch {
	case rateLimitRead:
		return ghRateLimitCall
	case visibilityRead:
		return ghVisibilityCall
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

func ghRunnable(env map[string]string) (gh, wrapper string, err error) {
	gh = env["LEGION_GH_PATH"]
	if wrapper, err = ghWrapperPath(); err != nil {
		return "", "", err
	}
	if err := refuseLegionGhAsRealGh(gh); err != nil {
		return "", "", err
	}
	if err := ghConfigShape(env["GH_CONFIG_DIR"]); err != nil {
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

func ghConfigShape(dir string) error {
	for _, name := range []string{ghconfig.HostsFile, ghconfig.ConfigFile} {
		path := filepath.Join(dir, name)
		data, err := ghconfig.ReadRegular(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case errors.Is(err, ghconfig.ErrNotRegular):
			return fmt.Errorf("%s is no regular file, so it is not read, and gh is not run with it; it sends nothing; the daemon rewrites it within a minute", path)
		case errors.Is(err, ghconfig.ErrTooLarge):
			return fmt.Errorf("%s is larger than any file the daemon writes, so it is not read, and gh is not run with it; it sends nothing; the daemon rewrites it within a minute", path)
		case err != nil:
			return fmt.Errorf("cannot read %s: %w; it sends nothing", path, err)
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return fmt.Errorf("%s does not parse as YAML, so it cannot be read for a key that sends gh's requests elsewhere; it sends nothing", path)
		}
		if key := ghRoutingKeyIn(&doc); key != "" {
			return fmt.Errorf("%s sets %s, which sends gh's requests with this directory's token somewhere other than github.com, so it sends nothing; the daemon rewrites this file within a minute", path, key)
		}
		if name != ghconfig.ConfigFile {
			continue
		}
		var config struct {
			Hosts   yaml.Node         `yaml:"hosts"`
			Aliases map[string]string `yaml:"aliases"`
		}
		if err := doc.Decode(&config); err != nil {
			return fmt.Errorf("%s does not parse as gh's configuration, so it cannot be read for what it changes of gh; it sends nothing", path)
		}
		if config.Hosts.Kind != 0 {
			return fmt.Errorf("%s holds a hosts block, settings gh reads per host that the daemon never writes, so it sends nothing; the daemon rewrites this file within a minute", path)
		}
		if _, ok := config.Aliases["help"]; ok {
			return fmt.Errorf("%s names an alias `help`, which gh would run on `legion gh help` in place of its help, so it sends nothing; the daemon rewrites this file within a minute", path)
		}
	}
	return nil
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
