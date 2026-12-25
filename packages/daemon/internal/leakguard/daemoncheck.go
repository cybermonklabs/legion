package leakguard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// ServedSource answers the shared check at a tag, as Source reads it from GitHub.
type ServedSource interface {
	Get(ctx context.Context, tag string) (Served, error)
}

const (
	servedCheckDir      = "leak-check"
	servedCheckBuildDir = "leak-check-build"
)

// InstallServedCheck installs the check source serves at tag under stateDir, refused unless its manifest digest is manifest, and answers the installed check and the bytecode setting its runs take.
func InstallServedCheck(ctx context.Context, source ServedSource, tag, manifest, stateDir string, logf func(format string, args ...any)) (path, bytecodeEnv string, err error) {
	served, err := source.Get(ctx, tag)
	if err != nil {
		return "", "", err
	}
	if served.ManifestSHA256 != manifest {
		return "", "", errors.New(Cause(fmt.Sprintf("the check the daemon read at %s has the manifest digest %s, not the deployment's %s (%s or leak_check.manifest_sha256)",
			tag, served.ManifestSHA256, manifest, ManifestVar), nil))
	}
	build := filepath.Join(stateDir, servedCheckBuildDir)
	if err := os.MkdirAll(build, 0o700); err != nil {
		return "", "", errors.New(Cause("the directory to build the check's bytecode in could not be made", err))
	}
	dir := filepath.Join(stateDir, servedCheckDir)
	bytecode, err := InstallServed(ctx, ServedInstall{Dir: dir, BuildDir: build, Tag: tag, Body: served.Body, Start: procgroup.NoReaper, Log: logf})
	if err != nil {
		return "", "", errors.New(Cause(err.Error(), nil))
	}
	env := append(make([]string, 0, 3), TagVariable+"="+tag, CheckerVar+"="+manifest)
	if bytecode != "" {
		bytecodeEnv = BytecodeCheckerVar + "=" + bytecode
		env = append(env, bytecodeEnv)
	}
	path, err = Installed(env, dir)
	if err != nil {
		return "", "", err
	}
	return path, bytecodeEnv, nil
}

const daemonTextRetry = time.Minute

const gitleaksVar = "PUBLIC_LEAK_CHECK_GITLEAKS"

// DaemonText runs, over a text the daemon is about to post, the text check of the shared check the daemon installs for itself from the source it serves its pods, as `legion leak-check text` runs it in a pod.
type DaemonText struct {
	Source        ServedSource
	Tag, Manifest string
	Dir           string
	Environ       []string
	Logf          func(format string, args ...any)

	mu                sync.Mutex
	path, bytecodeEnv string
	failed            error
	failedAt          time.Time
}

// Prepare installs the check ahead of the first text, so that text need not wait for the install.
func (d *DaemonText) Prepare(ctx context.Context) {
	_, _, _ = d.install(ctx)
}

// Text answers nil for a clean text, a *Refusal for a finding, and any other error for a check that did not finish.
func (d *DaemonText) Text(ctx context.Context, text string) error {
	const what = "the text"
	path, bytecodeEnv, err := d.install(ctx)
	if err != nil {
		return &SetupFailure{What: what, Why: fmt.Sprintf("the daemon's own install of the shared public leak check at %s failed", shown(d.Tag)), Err: err}
	}
	home, copies := filepath.Join(d.Dir, "home"), filepath.Join(d.Dir, "copies")
	env := []string{
		"PATH=" + value(d.Environ, "PATH"), "HOME=" + home, "TMPDIR=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"), "XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		TagVariable + "=" + d.Tag, CheckerVar + "=" + d.Manifest,
	}
	if gitleaks := value(d.Environ, gitleaksVar); gitleaks != "" {
		env = append(env, gitleaksVar+"="+gitleaks)
	}
	if bytecodeEnv != "" {
		env = append(env, bytecodeEnv)
	}
	return New(Options{Check: path, Env: env, PrivateCopyBase: copies}).Text(ctx, TextRequest{Text: text})
}

func (d *DaemonText) install(ctx context.Context) (string, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.path != "" {
		return d.path, d.bytecodeEnv, nil
	}
	if d.failed != nil && time.Since(d.failedAt) < daemonTextRetry {
		return "", "", d.failed
	}
	logf := d.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	err := os.MkdirAll(filepath.Join(d.Dir, "home"), 0o700)
	if err == nil {
		err = os.MkdirAll(filepath.Join(d.Dir, "copies"), 0o700)
	}
	if err == nil {
		d.path, d.bytecodeEnv, err = InstallServedCheck(ctx, d.Source, d.Tag, d.Manifest, d.Dir, logf)
	}
	if err != nil {
		if ctx.Err() == nil {
			d.failed, d.failedAt = err, time.Now()
		}
		return "", "", err
	}
	return d.path, d.bytecodeEnv, nil
}
