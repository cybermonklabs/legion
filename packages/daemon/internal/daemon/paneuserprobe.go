package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
)

type paneUserHost struct {
	account    func(name string) (paneuser.Account, error)
	sudo       func(lookupEnv func(string) (string, bool), stateDir, paneUser string) (string, error)
	inGroup    func(account paneuser.Account) error
	deployment func(cfg config.Config, environ []string, lookup func(string) (string, bool), account paneuser.Account, sudo, legion string) (paneUserRead, error)
}

func thisHost() paneUserHost {
	return paneUserHost{account: paneuser.Lookup, sudo: resolveSudo, inGroup: refuseOutsideThePaneUsersGroup, deployment: readPaneUser}
}

type paneUserRead struct {
	pane     *paneuser.Deployment
	unproven *launchProbe
}

func readPaneUser(cfg config.Config, environ []string, lookup func(string) (string, bool), account paneuser.Account, sudo, legion string) (paneUserRead, error) {
	paneUserEnv, err := paneUserHelperEnvironment(cfg, environ, account)
	if err != nil {
		return paneUserRead{}, fmt.Errorf("runtime.tmux.pane_user is %s: %w", account.Name, err)
	}
	host, err := paneuser.NewSwitch(account, environPairs(paneUserEnv), sudo, legion)
	if err != nil {
		return paneUserRead{}, fmt.Errorf("runtime.tmux.pane_user is %s: %w", account.Name, err)
	}
	pane, err := paneuser.NewDeployment(account, host, sudo)
	if err != nil {
		return paneUserRead{}, fmt.Errorf("runtime.tmux.pane_user is %s: %w", account.Name, err)
	}
	return probedPaneUser(pane, newPaneUserProbe(host, account, cfg, paneUserEnv, lookup))
}

func paneUserHelperEnvironment(cfg config.Config, environ []string, account paneuser.Account) (map[string]string, error) {
	return gateEnvironment(environ, "", cfg.Runtime.Tmux, account)
}

func probedPaneUser(pane *paneuser.Deployment, probe paneUserProbe) (paneUserRead, error) {
	err := probe.run(context.Background())
	var unanswered *unansweredProbe
	switch {
	case err == nil:
		return paneUserRead{pane: pane}, nil
	case errors.As(err, &unanswered):
		return paneUserRead{pane: pane, unproven: newLaunchProbe(probe, err)}, nil
	}
	return paneUserRead{}, err
}

type unansweredProbe struct{ err error }

func (e *unansweredProbe) Error() string { return e.err.Error() }

func (e *unansweredProbe) Unwrap() error { return e.err }

type launchProbe struct {
	probe  paneUserProbe
	why    error
	proven atomic.Bool
	runs   sharedGate
}

func newLaunchProbe(probe paneUserProbe, why error) *launchProbe {
	l := &launchProbe{probe: probe, why: why}
	l.runs.gate = func(ctx context.Context) error {
		if l.proven.Load() {
			return nil
		}
		if err := l.probe.run(ctx); err != nil {
			return err
		}
		l.proven.Store(true)
		return nil
	}
	return l
}

func (l *launchProbe) beforeLaunch(ctx context.Context) error {
	if l.proven.Load() {
		return nil
	}
	if err := l.runs.run(ctx); err != nil {
		return fmt.Errorf("no run of the boot probe of the pane user %s has answered with no fault, finished and read its self-test helper's /proc entry, so each launch runs it again before its pane starts and is refused until one does: %w", l.probe.account.Name, err)
	}
	return nil
}

func (l *launchProbe) warning() string {
	return "legion daemon: the boot probe of the pane user ended before it answered or finished, or this daemon could not read its self-test helper's /proc entry while that helper ran, either of which a pane can make happen, so it proves no fault and the boot goes on; each launch under that user runs the probe again before its pane starts, and is refused with the probe's reason until a run answers with no fault, finishes and reads that entry (docs/deployment.md, \"Running panes as their own user\"): " + l.why.Error()
}

const defaultPaneProbeBound = 30 * time.Second

const paneUserSudoRule = "give the daemon's own user the sudo rule docs/deployment.md gives in \"The `runtime.tmux` block\" — NOPASSWD and SETENV on `legion worker-shim` as that user, and nothing else"

type paneUserProbe struct {
	host     paneuser.Switch
	account  paneuser.Account
	cfg      config.Config
	paneEnv  map[string]string
	lookup   func(string) (string, bool)
	readProc func(string) ([]byte, error)
	groups   func() []int
}

func newPaneUserProbe(host paneuser.Switch, account paneuser.Account, cfg config.Config, paneEnv map[string]string, lookup func(string) (string, bool)) paneUserProbe {
	return paneUserProbe{host: host, account: account, cfg: cfg, paneEnv: paneEnv, lookup: lookup, readProc: os.ReadFile, groups: daemonGroups}
}

func daemonGroups() []int {
	groups, _ := os.Getgroups()
	return append(groups, os.Getegid())
}

func (p paneUserProbe) run(ctx context.Context) error {
	if err := p.refuseHiddenProcesses(); err != nil {
		return err
	}
	if err := p.selfTest(ctx); err != nil {
		return err
	}
	return p.keys(ctx)
}

func (p paneUserProbe) opBound(ctx context.Context, op string) (context.Context, context.CancelFunc) {
	bound := p.cfg.SlowCommandTimeout
	if bound <= 0 {
		bound = defaultPaneProbeBound
	}
	return paneuser.WithBoundOf(ctx, op, bound)
}

func (p paneUserProbe) selfTest(ctx context.Context) error {
	ctx, done := p.opBound(ctx, paneuser.OpSelfTest)
	defer done()
	var read error
	answer, err := paneuser.HostOneHeld(ctx, p.host, paneuser.OpSelfTest, nil, func(answered selfTestLine) {
		_, read = p.readProc(fmt.Sprintf("/proc/%d/stat", answered.PID))
	})
	if err != nil && !paneuser.Unanswered(err) {
		switch {
		case errors.Is(err, paneuser.ErrNoAnswer):
			return fmt.Errorf("runtime.tmux.pane_user is %s, and the self-test of `legion worker-shim host` answered no line, want one: %s", p.account.Name, paneUserSudoRule)
		case errors.Is(err, paneuser.ErrSecondAnswer):
			return fmt.Errorf("runtime.tmux.pane_user is %s, and the self-test of `legion worker-shim host` answered more than one line, want one: %s", p.account.Name, paneUserSudoRule)
		default:
			return fmt.Errorf("runtime.tmux.pane_user is %s, and this daemon could not run `legion worker-shim host` as that user: %w; %s", p.account.Name, err, paneUserSudoRule)
		}
	}
	if answer.whole {
		if fault := p.refuseSelfTestFault(answer.SelfTestAnswer); fault != nil {
			return fault
		}
	}
	if err != nil {
		if answer.whole {
			return &unansweredProbe{fmt.Errorf("runtime.tmux.pane_user is %s, and the self-test of `legion worker-shim host` as that user answered with no fault and then ended before it finished: %w", p.account.Name, err)}
		}
		return &unansweredProbe{fmt.Errorf("runtime.tmux.pane_user is %s, and the self-test of `legion worker-shim host` as that user ended before it answered: %w", p.account.Name, err)}
	}
	if read != nil {
		return &unansweredProbe{fmt.Errorf("runtime.tmux.pane_user is %s, and the self-test of `legion worker-shim host` as that user answered with no fault and finished, and this daemon could not read /proc/%d/stat, the entry of that helper's own pid, while the helper ran: %w. A pane can make that read fail by ending the helper before it; so can a host that hides the pane user's processes from the daemon with no `hidepid` option, such as a Linux security module that refuses the read. Supervision reads /proc/<pid>/stat of every pane it watches: on such a host it would read a pane whose entry the daemon cannot see as gone and relaunch its claim over a running agent, and would fail every check of a pane whose read is refused",
			p.account.Name, answer.PID, read)}
	}
	return nil
}

type selfTestLine struct {
	paneuser.SelfTestAnswer
	whole bool
}

func (l *selfTestLine) UnmarshalJSON(line []byte) error {
	if err := json.Unmarshal(line, &l.SelfTestAnswer); err != nil {
		return err
	}
	l.whole = true
	return nil
}

func (p paneUserProbe) refuseSelfTestFault(answer paneuser.SelfTestAnswer) error {
	switch {
	case answer.UID == 0:
		return fmt.Errorf("runtime.tmux.pane_user is %s, and `legion worker-shim host` ran as root (uid 0): the sudo rule must name that user and no other, so that a pane reads no more of this host than it does; %s", p.account.Name, paneUserSudoRule)
	case answer.UID == os.Getuid():
		return fmt.Errorf("runtime.tmux.pane_user is %s, and `legion worker-shim host` ran as this daemon's own user (uid %d): a pane under it reads every key the daemon reads, which is what a user of the panes' own is for; %s", p.account.Name, answer.UID, paneUserSudoRule)
	case answer.UID != p.account.UID:
		return fmt.Errorf("runtime.tmux.pane_user is %s (uid %d), and `legion worker-shim host` ran as uid %d: %s", p.account.Name, p.account.UID, answer.UID, paneUserSudoRule)
	}
	return p.refuseDroppedNames(answer.Names)
}

func (p paneUserProbe) refuseHiddenProcesses() error {
	hidden := func(how, remedy string) error {
		return fmt.Errorf("runtime.tmux.pane_user is %s, and this host's /proc hides that user's processes from the daemon (%s): supervision reads /proc/<pid>/stat of every pane it watches, so it would read a pane whose entry the daemon cannot see as gone and relaunch its claim over a running agent, and would fail every check of a pane whose read is refused. %s",
			p.account.Name, how, remedy)
	}
	const remedy = "Mount /proc with hidepid=0, or with a `gid=` naming a group the daemon's own user is in"
	mountinfo, err := p.readProc("/proc/self/mountinfo")
	if err != nil {
		return nil
	}
	hidepid, gid := hidepidOptions(string(mountinfo))
	switch hidepid {
	case "", "0", "off":
		return nil
	case "ptraceable":
		return hidden("/proc is mounted hidepid=ptraceable",
			"Mount /proc with hidepid=0: under hidepid=ptraceable the kernel shows the daemon only the processes it may trace, whatever groups it is in")
	}
	admitted := gid
	if admitted == "" {
		admitted = "0"
	}
	for _, group := range p.groups() {
		if strconv.Itoa(group) == admitted {
			return nil
		}
	}
	if gid == "" {
		return hidden("/proc is mounted hidepid="+hidepid+" and no gid=", remedy)
	}
	return hidden("/proc is mounted hidepid="+hidepid+",gid="+gid+", a group this daemon is not a member of", remedy)
}

func hidepidOptions(mountinfo string) (hidepid, gid string) {
	for line := range strings.SplitSeq(mountinfo, "\n") {
		before, after, found := strings.Cut(line, " - ")
		fields, options := strings.Fields(before), strings.Fields(after)
		if !found || len(fields) < 5 || fields[4] != "/proc" || len(options) < 3 || options[0] != "proc" {
			continue
		}
		hidepid, gid = "", ""
		for option := range strings.SplitSeq(options[2], ",") {
			name, value, _ := strings.Cut(option, "=")
			switch name {
			case "hidepid":
				hidepid = value
			case "gid":
				gid = value
			}
		}
		if hidepid != "" {
			return hidepid, gid
		}
	}
	return "", ""
}

func (p paneUserProbe) refuseDroppedNames(arrived []string) error {
	held := make(map[string]bool, len(arrived))
	for _, name := range arrived {
		held[name] = true
	}
	var dropped []string
	for _, name := range slices.Sorted(maps.Keys(p.paneEnv)) {
		if name != "PATH" && !strings.HasPrefix(name, "SUDO_") && !held[name] {
			dropped = append(dropped, name)
		}
	}
	if len(dropped) == 0 {
		return nil
	}
	return fmt.Errorf("runtime.tmux.pane_user is %s, and sudo dropped %s from the environment a pane of this deployment runs under: where an env_delete list dropped them, sudo's built-in one among them, which holds PYTHONPATH, TERMINFO and other names no rule need name, let them through with `Defaults:<daemon user> env_delete -= \"%s\"`, or take them out of the daemon's own environment or runtime.tmux.pane_env, which works whatever dropped them, the dynamic linker's TMPDIR and LD_LIBRARY_PATH among them (docs/deployment.md, \"Running panes as their own user\", names what else drops a name)",
		p.account.Name, strings.Join(dropped, ", "), strings.Join(dropped, " "))
}

func (p paneUserProbe) keys(ctx context.Context) error {
	keys, overlays := config.DaemonKeyFiles(p.cfg, p.lookup), paneOverlays(p.cfg)
	paths := make([]string, 0, len(keys)+len(overlays))
	seen := map[string]bool{}
	for _, asked := range slices.Concat(keys, overlays) {
		if seen[asked.Path] {
			continue
		}
		seen[asked.Path] = true
		paths = append(paths, asked.Path)
	}
	tokenFile := codexGatewayTokenFile(p.cfg)
	if tokenFile != "" && !seen[tokenFile] {
		seen[tokenFile] = true
		paths = append(paths, tokenFile)
	}
	if len(paths) == 0 {
		return nil
	}
	ctx, done := p.opBound(ctx, paneuser.OpCanRead)
	defer done()
	answers := make(map[string]paneuser.CanReadAnswer, len(paths))
	err := p.host.Host(ctx, paneuser.OpCanRead, paneuser.CanReadRequest{Paths: paths}, func(line []byte) error {
		var answer paneuser.CanReadAnswer
		if err := json.Unmarshal(line, &answer); err != nil {
			return fmt.Errorf("read what the pane user %s answered of a file it was asked about: %w", p.account.Name, paneuser.CutError(err.Error()))
		}
		switch _, again := answers[answer.Path]; {
		case !seen[answer.Path]:
			return fmt.Errorf("the pane user %s answered of %s, which it was not asked about", p.account.Name, paneuser.CutText(answer.Path))
		case again:
			return fmt.Errorf("the pane user %s answered of %s a second time, and the can-read op answers once for each file it is asked about", p.account.Name, answer.Path)
		}
		answers[answer.Path] = answer
		return nil
	})
	if err != nil && !paneuser.Unanswered(err) {
		return fmt.Errorf("runtime.tmux.pane_user is %s, and this daemon could not ask that user which of its files it reads: %w; %s", p.account.Name, err, paneUserSudoRule)
	}
	for _, key := range keys {
		if answer, ok := answers[key.Path]; ok && answer.Readable {
			return fmt.Errorf("runtime.tmux.pane_user is %s, and that user can read %s (%s), which is a key of this daemon's own: every pane would read it. Make it unreadable to that user — `chmod o-rwx,g-rwx %s` as its owner, or move it under a directory only the daemon's user may enter — and start the daemon again",
				p.account.Name, key.Setting, key.Path, key.Path)
		}
	}
	for _, overlay := range overlays {
		if answer, ok := answers[overlay.Path]; ok && !answer.Readable {
			return fmt.Errorf("%s names %s, which the pane user %s could not read (%s): a pane's Oh My Pi refuses to start on an overlay it cannot read, and every pane runs as that user",
				overlay.Setting, overlay.Path, p.account.Name, paneuser.CutText(answer.Why))
		}
	}
	if answer, ok := answers[tokenFile]; ok && !answer.Readable {
		return fmt.Errorf("%s names %s, which the pane user %s could not read (%s)",
			codexGatewayTokenSetting, tokenFile, p.account.Name, paneuser.CutText(answer.Why))
	}
	if err != nil {
		if len(answers) == len(paths) {
			return &unansweredProbe{fmt.Errorf("runtime.tmux.pane_user is %s, and the can-read of `legion worker-shim host` as that user answered for every file with no fault and then ended before it finished: %w", p.account.Name, err)}
		}
		return &unansweredProbe{fmt.Errorf("runtime.tmux.pane_user is %s, and the can-read of `legion worker-shim host` as that user ended before it answered which of this daemon's files that user reads: %w", p.account.Name, err)}
	}
	if len(answers) != len(paths) {
		return fmt.Errorf("runtime.tmux.pane_user is %s, and `legion worker-shim host can-read` answered for %d of the %d files it was asked about: %s", p.account.Name, len(answers), len(paths), paneUserSudoRule)
	}
	return nil
}

func paneOverlays(cfg config.Config) []config.KeyFile {
	var overlays []config.KeyFile
	if block := cfg.Runtime.Tmux; block != nil {
		for _, file := range block.PiConfigFiles {
			overlays = append(overlays, config.KeyFile{Setting: "runtime.tmux.pi_config_files", Path: file})
		}
	}
	for _, overlay := range roleOverlays(cfg) {
		overlays = append(overlays, overlay.KeyFile)
	}
	return overlays
}

func refuseOutsideThePaneUsersGroup(account paneuser.Account) error {
	groups, err := os.Getgroups()
	if err != nil {
		return fmt.Errorf("read the groups this daemon is a member of: %w", err)
	}
	if os.Getegid() == account.GID || slices.Contains(groups, account.GID) {
		return nil
	}
	gid := strconv.Itoa(account.GID)
	group := gid
	if found, err := user.LookupGroupId(gid); err == nil {
		group = found.Name
	}
	return fmt.Errorf("runtime.tmux.pane_user is %s, and this daemon is not a member of that user's group %s (gid %s): run `usermod -aG %s <the daemon's user>` as root and start the daemon again, since a process keeps the groups it was started with", account.Name, group, gid, group)
}
