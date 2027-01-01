//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/helper"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

var unitVariables = []struct {
	name string
	path bool
}{
	{name: "AGENT_SECRETS_HELPER_SOCK", path: true},
	{name: "AGENT_SECRETS_OPERATOR_FILE", path: true},
	{name: "AGENT_SECRETS_MACHINE_FILE", path: true},
	{name: "AGENT_SECRETS_KEY_DIR", path: true},
	{name: cipherclient.SignInDirVar, path: true},
	{name: cipherclient.IdentityVar},
	{name: cipherclient.MachineTokenFileVar, path: true},
	{name: cipherclient.MachineAudienceVar},
	{name: cipherclient.PoolAudienceVar},
	{name: cipherclient.PoolAccountVar},
	{name: cipherclient.SignInIssuerVar},
	{name: cipherclient.SignInClientIDVar},
	{name: cipherclient.SignInClientSecretFileVar, path: true},
	{name: cipherclient.PersonVar},
	{name: cipherclient.SessionVar},
}

func unitValue(name string, getenv func(string) string) string {
	if name == cipherclient.SignInDirVar {
		return cipherclient.SignIns(getenv).Dir
	}
	return getenv(name)
}

const unitEscapingRule = `a character a unit's Environment= line would need escaped (a space, a tab, a line break, ", ', \, %, $ or ;)`

const needsEscaping = " \t\r\n\"'\\%$;"

func parseInstallFlags(fs *flag.FlagSet, args []string) error {
	fs.SetOutput(io.Discard)
	var refused string
	fs.VisitAll(func(f *flag.Flag) { f.Value = failedSet{Value: f.Value, name: f.Name, refused: &refused} })
	err := fs.Parse(args)
	fs.VisitAll(func(f *flag.Flag) { f.Value = f.Value.(failedSet).Value })
	switch {
	case err == nil:
		return nil
	case errors.Is(err, flag.ErrHelp):
		fs.SetOutput(os.Stderr)
		fmt.Fprintln(os.Stderr, "Usage of install:")
		fs.PrintDefaults()
		return err
	case refused != "":
		return fmt.Errorf("install --%s was given a value it does not take (the argument is not printed)", refused)
	}
	if last := len(args) - 1; last >= 0 && fs.NArg() == 0 && strings.HasPrefix(args[last], "-") {
		name := strings.TrimPrefix(strings.TrimPrefix(args[last], "-"), "-")
		if f := fs.Lookup(name); f != nil && !isBoolFlag(f.Value) {
			return fmt.Errorf("install --%s needs a value (the argument is not printed)", name)
		}
	}
	return errors.New("install takes only --url URL and --restart-with-sessions, and an argument is neither (it is not printed)")
}

type failedSet struct {
	flag.Value
	name    string
	refused *string
}

func (f failedSet) Set(value string) error {
	err := f.Value.Set(value)
	if err != nil {
		*f.refused = f.name
	}
	return err
}

func (f failedSet) IsBoolFlag() bool { return isBoolFlag(f.Value) }

func (f failedSet) String() string {
	if f.Value == nil {
		return ""
	}
	return f.Value.String()
}

func isBoolFlag(value flag.Value) bool {
	b, ok := value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

func install(args []string, getenv func(string) string, exe string, stdout io.Writer) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	url := fs.String("url", "", "the broker's base URL (default $AGENT_SECRETS_URL)")
	restartWithSessions := fs.Bool("restart-with-sessions", false, "restart the helper even when sessions are registered")
	if err := parseInstallFlags(fs, args); err != nil {
		return err
	}
	urlSetting := "--url"
	if *url == "" {
		*url, urlSetting = getenv("AGENT_SECRETS_URL"), "AGENT_SECRETS_URL"
	}
	*url = cipherclient.WithoutTrailingSlashes(strings.TrimSpace(*url))
	if *url == "" {
		return errors.New("install needs the broker's URL: pass --url URL or set AGENT_SECRETS_URL")
	}
	if err := cipheraddr.New(*url).RefuseProxiedLocalhost(urlSetting); err != nil {
		return err
	}
	if strings.ContainsAny(*url, needsEscaping) {
		return fmt.Errorf("the broker URL holds %s (%s names %s)", unitEscapingRule, urlSetting, redact.URL(*url))
	}
	environment := "Environment=AGENT_SECRETS_URL=" + *url + "\n"
	for _, v := range unitVariables {
		value := strings.TrimSpace(unitValue(v.name, getenv))
		if value == "" {
			continue
		}
		if strings.ContainsAny(value, needsEscaping) {
			return fmt.Errorf("%s holds %s; its value is not printed", v.name, unitEscapingRule)
		}
		if v.path && !filepath.IsAbs(value) {
			return fmt.Errorf("%s is a relative path, which the unit's helper would resolve from another directory; set it to an absolute path (its value is not printed)", v.name)
		}
		environment += "Environment=" + v.name + "=" + value + "\n"
	}
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return fmt.Errorf("resolve this binary's path: %w", err)
	}
	if strings.ContainsAny(resolved, needsEscaping) {
		return fmt.Errorf("this binary's path %q holds characters ExecStart would split or expand; install it at a plain path", resolved)
	}
	unit := []byte(`[Unit]
Description=agent-secrets helper: pins agent sessions by pidfd and signs their secrets-broker proofs
[Service]
ExecStart=` + resolved + ` serve
` + environment + `# A SIGTERM from anything but systemd ends the helper with exit 0, so restart on any exit.
Restart=always
RestartSec=10
[Install]
WantedBy=default.target
`)

	cfg, err := loadConfig(getenv)
	if err != nil {
		return err
	}
	running, err := helper.Call(cfg.Socket, helper.Request{Op: "sessions"}, 2*time.Second)
	wasRunning := err == nil
	active := unitActive()
	if wasRunning && !active {
		for _, s := range running.Sessions {
			fmt.Fprintf(stdout, "%d\t%s\t%s\t%s\n", s.PID, s.RuntimeID, s.EnrollmentID, s.State)
		}
		return fmt.Errorf("an agent-secrets-helper not run by %s answers at %s (its sessions are listed above); stop it, then re-run install", helper.UnitName, cfg.Socket)
	}
	path := helper.UnitPath(getenv)
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	changed := !bytes.Equal(old, unit) || errors.Is(err, os.ErrNotExist)
	if changed {
		if err := writeFileAtomic(path, unit); err != nil {
			return err
		}
	} else if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	if changed || !active {
		if err := systemctl("daemon-reload"); err != nil {
			return err
		}
		if err := systemctl("enable", "--now", helper.UnitName); err != nil {
			return err
		}
	}
	if !wasRunning || (!changed && !*restartWithSessions) {
		return nil
	}
	drained := false
	if !*restartWithSessions {
		var sessions []helper.SessionInfo
		sessions, drained, err = drainHelper(cfg.Socket)
		if err != nil {
			return err
		}
		for _, s := range sessions {
			fmt.Fprintf(stdout, "%d\t%s\t%s\t%s\n", s.PID, s.RuntimeID, s.EnrollmentID, s.State)
		}
		if !drained {
			fmt.Fprintln(stdout, "not restarted: the running agent-secrets-helper predates drain, so a session could start between the check and the restart. Re-run with --restart-with-sessions at a quiet moment.")
			return nil
		}
		if n := len(sessions); n > 0 {
			fmt.Fprintf(stdout, "not restarted: %d sessions are registered; a restart ends their grants. Re-run with --restart-with-sessions.\n", n)
			return nil
		}
	}
	if !drained {
		return restartHelper()
	}
	before, beforeErr := mainPID()
	restartErr := restartHelper()
	after, afterErr := mainPID()
	var unread, notReplaced string
	switch {
	case beforeErr != nil:
		unread = "its main process could not be read before the restart: " + beforeErr.Error()
	case afterErr != nil:
		unread = "its main process could not be read after the restart: " + afterErr.Error()
	case after == 0:
		notReplaced = "the unit runs no main process after the restart"
	case after == before:
		notReplaced = fmt.Sprintf("the unit's main process is still %d", after)
	default:
		return restartErr
	}
	outcome := notReplaced
	if unread != "" {
		outcome = "install could not tell whether the restart replaced the helper it drained, since " + unread
	}
	var queued string
	switch job, err := queuedJob(); {
	case err != nil:
		queued = "whether a job for the unit is still queued could not be read: " + err.Error()
	case job != "":
		queued = "job " + job + " for the unit is still queued"
	}
	if queued != "" {
		fmt.Fprintf(stdout, "the helper is left draining (refusing new sessions): %s, and an undrain now would let a session register on the helper that job may stop; the drain ends with the restart, or by itself within %s of the drain\n", queued, helper.DefaultDrainBound)
		if restartErr != nil {
			return fmt.Errorf("%w; %s, so install did not undrain the helper", restartErr, queued)
		}
		return fmt.Errorf("systemctl --user restart %s answered success, but %s; %s, so install did not undrain the helper", helper.UnitName, outcome, queued)
	}
	undrained := "install sent it undrain"
	if resp, uerr := helper.Call(cfg.Socket, helper.Request{Op: "undrain"}, 2*time.Second); uerr != nil || !resp.OK {
		fmt.Fprintf(stdout, "the helper may still be draining (refusing new sessions): undrain failed: %v %s; it ends the drain itself within %s of the drain\n", uerr, resp.Error, helper.DefaultDrainBound)
		undrained = "install attempted undrain, which failed"
	}
	if restartErr != nil {
		return restartErr
	}
	if unread != "" {
		return fmt.Errorf("systemctl --user restart %s answered success, but %s; %s", helper.UnitName, outcome, undrained)
	}
	return fmt.Errorf("systemctl --user restart %s answered success, but %s, so the helper install drained was not restarted; %s", helper.UnitName, notReplaced, undrained)
}

const restartTimeout = helper.InstallRestartTimeout

var boundedContext = context.WithTimeout

func restartHelper() error {
	ctx, cancel := boundedContext(context.Background(), restartTimeout)
	defer cancel()
	err := systemctlContext(ctx, "restart", helper.UnitName)
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("systemctl --user restart %s did not finish within %s: %w", helper.UnitName, restartTimeout, context.Cause(ctx))
	}
	return err
}

const systemctlReadTimeout = 5 * time.Second

func unitProperty(property string) (string, error) {
	ctx, cancel := boundedContext(context.Background(), systemctlReadTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", "--user", "show", "--property="+property, "--value", helper.UnitName).Output()
	if err != nil && ctx.Err() != nil {
		return "", fmt.Errorf("systemctl --user show --property=%s %s did not answer within %s: %w", property, helper.UnitName, systemctlReadTimeout, context.Cause(ctx))
	}
	if err != nil {
		return "", fmt.Errorf("systemctl --user show --property=%s %s: %w", property, helper.UnitName, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func mainPID() (int, error) {
	value, err := unitProperty("MainPID")
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("systemctl --user show --property=MainPID %s answered %q, which is no process id", helper.UnitName, value)
	}
	return pid, nil
}

func queuedJob() (string, error) {
	value, err := unitProperty("Job")
	if err != nil {
		return "", err
	}
	if _, err := strconv.ParseUint(value, 10, 32); value != "" && err != nil {
		return "", fmt.Errorf("systemctl --user show --property=Job %s answered %q, which is no job id", helper.UnitName, value)
	}
	return value, nil
}

func unitActive() bool {
	out, err := exec.Command("systemctl", "--user", "is-active", helper.UnitName).Output()
	return err == nil && strings.TrimSpace(string(out)) == "active"
}

func drainHelper(sock string) (sessions []helper.SessionInfo, drained bool, err error) {
	resp, err := helper.Call(sock, helper.Request{Op: "drain"}, 2*time.Second)
	drained = true
	if err == nil && resp.Code == helper.CodeBadRequest && strings.HasPrefix(resp.Error, "unknown op") {
		drained = false
		resp, err = helper.Call(sock, helper.Request{Op: "sessions"}, 2*time.Second)
	}
	if err != nil {
		return nil, false, fmt.Errorf("agent-secrets-helper stopped answering at %s: %w", sock, err)
	}
	if !resp.OK {
		return nil, false, fmt.Errorf("agent-secrets-helper: %s: %s", resp.Code, resp.Error)
	}
	return resp.Sessions, drained, nil
}

func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func systemctl(args ...string) error {
	return systemctlContext(context.Background(), args...)
}

func systemctlContext(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("systemctl --user %s: %w", strings.Join(args, " "), err)
	}
	return nil
}
