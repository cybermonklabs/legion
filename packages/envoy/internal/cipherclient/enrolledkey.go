package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/redact"
)

// EnrollWaitVar bounds how long the client waits for a launcher's pending enrollment.
const EnrollWaitVar = "AGENT_SECRETS_ENROLL_WAIT"

const (
	pendingEnrollmentFile = "enrollment.pending"
	boxEnrollmentFile     = "enrollment"
	pendingEnrollmentLife = 160 * time.Second
	defaultEnrollWait     = 20 * time.Second
	enrollmentPoll        = 100 * time.Millisecond
	roleKeyNamed          = "this role's agent-secrets key in the directory " + KeyDirVar + " names"
)

func enrolledBoxKey(ctx context.Context, getenv func(string) string, allowPending bool) (*ecdsa.PrivateKey, bool, error) {
	dir := strings.TrimSpace(getenv(KeyDirVar))
	if dir == "" || strings.TrimSpace(getenv(IdentityVar)) != IdentityMetadata {
		return nil, false, nil
	}
	wait := defaultEnrollWait
	if raw := strings.TrimSpace(getenv(EnrollWaitVar)); raw != "" {
		var err error
		wait, err = time.ParseDuration(raw)
		if err != nil || wait < 0 {
			return nil, false, fmt.Errorf("%s is not a Go duration of zero or more, such as 20s", EnrollWaitVar)
		}
	}
	sawPending, pending, err := waitForLauncherFiles(ctx, dir, wait, allowPending)
	if err != nil {
		return nil, false, err
	}
	key, err := readRoleKey(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	enrollment, err := os.ReadFile(filepath.Join(dir, boxEnrollmentFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("read the %s in the directory %s names: %w", boxEnrollmentFile, KeyDirVar, redact.File(err))
	}
	hasEnrollment := strings.TrimSpace(string(enrollment)) != ""
	if key != nil && hasEnrollment {
		return key, false, nil
	}
	if pending && (err != nil || hasEnrollment) {
		return key, true, nil
	}
	if key == nil && err != nil && !sawPending && !holdsLauncherFile(dir) {
		return nil, false, nil
	}
	var missing []string
	if key == nil {
		missing = append(missing, "no "+RoleKeyFile)
	}
	if err != nil {
		missing = append(missing, "no "+boxEnrollmentFile)
	} else if !hasEnrollment {
		missing = append(missing, "an empty "+boxEnrollmentFile)
	}
	return nil, false, fmt.Errorf("%s is not enrolled: the directory holds %s, so this box proves no key of its own in its place and trades nothing until its launcher enrolls it",
		roleKeyNamed, strings.Join(missing, " and "))
}

func waitForLauncherFiles(ctx context.Context, dir string, wait time.Duration, allowPending bool) (sawPending, pending bool, err error) {
	deadline := time.Now().Add(wait)
	for {
		if err := ctx.Err(); err != nil {
			return sawPending, false, err
		}
		var missing []string
		if marker, err := os.Stat(filepath.Join(dir, pendingEnrollmentFile)); err == nil && time.Since(marker.ModTime()) < pendingEnrollmentLife {
			sawPending = true
			for _, name := range []string{RoleKeyFile, boxEnrollmentFile} {
				if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
					missing = append(missing, name)
				}
			}
		}
		if len(missing) == 0 || allowPending {
			return sawPending, len(missing) != 0, nil
		}
		left := time.Until(deadline)
		if left <= 0 {
			return sawPending, false, fmt.Errorf("wait for %s: its launcher's %s is still there and no %s within %s; try again once the launcher has enrolled this box",
				roleKeyNamed, pendingEnrollmentFile, strings.Join(missing, " and "), EnrollWaitVar)
		}
		timer := time.NewTimer(min(left, enrollmentPoll))
		select {
		case <-ctx.Done():
			timer.Stop()
			return sawPending, false, ctx.Err()
		case <-timer.C:
		}
	}
}

func holdsLauncherFile(dir string) bool {
	for _, name := range []string{pendingEnrollmentFile, "enrollment.error", RoleKeyFile, boxEnrollmentFile, "enrollment.wait"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}
