package ghtool

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

type LeakCheckSource interface {
	Get(ctx context.Context, tag string) (leakguard.Served, error)
}

const leakCheckDir = "leak-check"

const leakCheckBuildDir = "leak-check-build"

func installLeakCheck(ctx context.Context, source LeakCheckSource, tag, manifest, stateDir string, log *slog.Logger) (path, bytecodeEnv string, err error) {
	return leakguard.InstallServedCheck(ctx, source, tag, manifest, stateDir, func(format string, args ...any) { log.Info("answers: " + fmt.Sprintf(format, args...)) })
}

type LeakChecker interface {
	Check() (path, bytecodeEnv string, err error)
}

type LeakCheck struct {
	tag, manifest string

	mu          sync.Mutex
	installed   string
	bytecodeEnv string
	failure     error
	stopped     bool
}

func NewLeakCheck(tag, manifest string) *LeakCheck { return &LeakCheck{tag: tag, manifest: manifest} }

func (c *LeakCheck) Install(ctx context.Context, source LeakCheckSource, stateDir string, log *slog.Logger) error {
	check, bytecodeEnv, err := installLeakCheck(ctx, source, c.tag, c.manifest, stateDir, log)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.failure = err
		return err
	}
	c.installed, c.bytecodeEnv, c.failure = check, bytecodeEnv, nil
	log.Info("answers: installed the shared public leak check the gh tool's leak guard runs", "tag", c.tag, "check", check)
	return nil
}

func (c *LeakCheck) Stop(cause error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failure, c.stopped = cause, true
}

func (c *LeakCheck) Check() (path, bytecodeEnv string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.installed != "" {
		return c.installed, c.bytecodeEnv, nil
	}
	state := "is not installed yet, and the daemon tries the install again until it is"
	if c.stopped {
		state = "could not be installed, and the daemon tries the install again only at its next boot"
	}
	return "", "", &leakguard.SetupFailure{
		What: leakguard.WhatGhCall,
		Why:  fmt.Sprintf("the shared public leak check at %s, the pin %s names, %s", c.tag, leakguard.TagVariable, state),
		Err:  c.failure,
	}
}

type MachineLeakCheck struct {
	Environ []string
}

func (m MachineLeakCheck) Check() (path, bytecodeEnv string, err error) {
	check, err := leakguard.New(leakguard.Options{Env: m.Environ}).Resolve()
	if err != nil {
		return "", "", &leakguard.SetupFailure{What: leakguard.WhatGhCall, Why: leakguard.WhyNoCheck, Err: err}
	}
	return check, "", nil
}
