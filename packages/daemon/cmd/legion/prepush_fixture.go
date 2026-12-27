//go:build legion_prepush_fixture

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/programbound"
)

func init() {
	const noState = "/nonexistent/legion-prepush-fixture"
	clicmd.TLSTimeoutCurl, clicmd.TLSTimeoutStampDir = leakguardtest.NoCurl, noState
	ghRoleStateBase = noState
	prepushRepositoriesFile, prepushCheckPath = noState, noState
	if filepath.Base(os.Args[0]) == leakguardtest.PrepushFixtureName {
		if err := configurePrepushFixture(os.Args[0]); err != nil {
			fmt.Fprintln(os.Stderr, "configure pre-push fixture:", err)
			os.Exit(2)
		}
	}
}

func configurePrepushFixture(invoked string) error {
	raw, err := os.ReadFile(invoked + ".json")
	if err != nil {
		return err
	}
	var config leakguardtest.PrepushFixture
	if err := json.Unmarshal(raw, &config); err != nil {
		return err
	}
	if !filepath.IsAbs(config.TrustedList) {
		return fmt.Errorf("the trusted list is not an absolute path: %q", config.TrustedList)
	}
	if config.Deadline != "" {
		deadline, err := time.Parse(time.RFC3339Nano, config.Deadline)
		if err != nil {
			return err
		}
		within, err := time.ParseDuration(config.Span)
		if err != nil || within <= 0 {
			return fmt.Errorf("the span %q beside the deadline %q is no positive duration", config.Span, config.Deadline)
		}
		reserve, err := time.ParseDuration(config.Reserve)
		if err != nil || reserve < 0 {
			return fmt.Errorf("the reserve %q beside the deadline %q is no nonnegative duration", config.Reserve, config.Deadline)
		}
		programbound.SetPrepushFixtureDeadline(deadline, within, reserve)
	} else if config.Span != "" {
		return fmt.Errorf("the span %q is given with no deadline", config.Span)
	} else if config.Reserve != "" {
		return fmt.Errorf("the reserve %q is given with no deadline", config.Reserve)
	}
	dir := filepath.Dir(invoked)
	ghRoleStateBase = filepath.Join(dir, "role-state")
	clicmd.TLSTimeoutStampDir = filepath.Join(dir, "tls-stamps")
	prepushRepositoriesFile = config.TrustedList
	prepushCheckPath = filepath.Join(dir, "hooks", "prepush-check")
	return nil
}
