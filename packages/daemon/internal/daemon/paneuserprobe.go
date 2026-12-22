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

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// paneUserHost is the four steps readTmux asks this host about the pane user through, each of
// which needs what a test's host cannot give: that user's account (paneuser.Lookup), which must be
// a second Unix user's; the sudo its helpers run through (resolveSudo); this daemon's membership
// of that user's group (refuseOutsideThePaneUsersGroup); and the pane user whole, whose switch
// runs through the operator's sudo rule and whose probe runs through that switch
// (readPaneUser). Every boot and every `legion config check` runs thisHost's. A boot's test
// stands in for all four (overrides.paneUser) and names its stand-in account in
// runtime.tmux.pane_user as an operator names one, so every other step of readTmux reads the
// pane user as it does in production.
type paneUserHost struct {
	account    func(name string) (paneuser.Account, error)
	sudo       func(lookupEnv func(string) (string, bool), stateDir, paneUser string) (string, error)
	inGroup    func(account paneuser.Account) error
	deployment func(cfg config.Config, environ []string, lookup func(string) (string, bool), account paneuser.Account, sudo string) (paneUserRead, error)
}

// thisHost is the four steps of paneUserHost as the host this daemon runs on answers them.
func thisHost() paneUserHost {
	return paneUserHost{account: paneuser.Lookup, sudo: resolveSudo, inGroup: refuseOutsideThePaneUsersGroup, deployment: readPaneUser}
}

// paneUserRead is the pane user whole as readTmux reads it (paneUserHost.deployment): the
// deployment, and unproven, the probe each launch under that user runs again before its pane
// starts, where the boot's own ended or was stopped before it answered or finished, or could not
// read its self-test helper's /proc entry while that helper ran (probedPaneUser); nil where the
// boot's probe answered with no fault, finished and read that entry.
type paneUserRead struct {
	pane     *paneuser.Deployment
	unproven *launchProbe
}

// readPaneUser is the pane user whole as readTmux builds it for runtime.tmux.pane_user, over the
// account and the sudo readTmux read: the switch, built over the environment that user's helpers
// run under (paneUserHelperEnvironment) and this daemon's own binary, which the operator's sudo
// rule names, and the probe run through it (probedPaneUser), which holds sudo to that same
// environment.
func readPaneUser(cfg config.Config, environ []string, lookup func(string) (string, bool), account paneuser.Account, sudo string) (paneUserRead, error) {
	legion, err := os.Executable()
	if err != nil {
		return paneUserRead{}, fmt.Errorf("runtime.tmux.pane_user is %s: resolve this daemon's own binary, which that user's sudo rule names: %w", account.Name, err)
	}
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

// paneUserHelperEnvironment is the environment every helper the daemon runs as the pane user is
// given (paneuser.NewSwitch), and so the PATH each request tells it (paneuser.Request.Path): the
// one a pane of that user's Oh My Pi starts with, as the boot gate builds it (gateEnvironment) —
// the daemon's own less what Legion owns and less the daemon account's names, with the pane
// user's HOME, USER and LOGNAME (tmux.PaneUserEnvironment), and then the operator's
// `runtime.tmux.pane_env` over it, its PATH among them, the overlays as PI_CONFIG_FILES and the
// spend attributes. A pane gets `pane_env` on tmux's command line before its own `sudo -E`, so a
// helper that ran without it would find another omp, mise or codegraph than a pane finds, and the
// probe, which holds sudo to every name of this environment (refuseDroppedNames), would miss a
// `pane_env` name that sudo or the dynamic linker drops. No provider key is read here: the helpers
// run before the daemon has written any, and a key reaches a pane through its shim alone.
func paneUserHelperEnvironment(cfg config.Config, environ []string, account paneuser.Account) (map[string]string, error) {
	return gateEnvironment(environ, "", cfg.Runtime.Tmux, account)
}

// probedPaneUser is pane once the boot's probe has run through its switch (paneUserProbe). Where
// the probe answered with no fault, finished and read its self-test helper's /proc entry it is
// pane alone. Where this host's /proc is mounted to hide that user's processes from the daemon,
// which run judges from the daemon's own mount before any helper runs (paneUserProbe.run), where
// sudo refused the rule, or where the probe answered a fault — another user, a variable sudo
// dropped, a key of the daemon's that user reads — it is the probe's refusal, which stops the
// boot and fails `legion config check`. Where a helper of the probe ended or was stopped before it
// answered or finished, or the daemon could not read the self-test helper's /proc entry while it
// ran (unansweredProbe), which a pane running as that user can make happen and which so proves no
// fault, it is pane with the probe each launch runs again before its pane starts (launchProbe):
// the boot goes on, logging that end as one warning, and no pane starts on a setup no probe has
// proven. Which of the two a failed run is, is read first from the daemon's own mount, which run
// judges before any helper runs and no pane can change, so it refuses whatever a helper then does,
// one a pane kills before it answers among them; then from what its helper answered, since a
// fault it answered refuses however it then ended; and otherwise from how it ended
// (paneuser.Unanswered), which says why no pane can make a clean rule read as refused, nor a
// refused one read as ended.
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

// unansweredProbe is the probe's error where a helper of its ended or was stopped before it
// answered, or answered with no fault and then ended before it finished (paneuser.Unanswered):
// the op's bound passed, a signal ended it, or it exited with a status of its own that no refusal
// of sudo's is; and where the self-test's helper answered with no fault and finished, and the
// daemon could not read that helper's /proc/<pid>/stat while it ran (selfTest). A pane runs as
// the pane user and can end or stop that user's helper at any moment, so such an end, or a read
// it made fail, proves no fault of the setup.
type unansweredProbe struct{ err error }

func (e *unansweredProbe) Error() string { return e.err.Error() }

func (e *unansweredProbe) Unwrap() error { return e.err }

// launchProbe is the boot probe as each launch under the pane user runs it again, where the boot's
// own ended or was stopped before it answered or finished, or could not read its self-test
// helper's /proc entry while that helper ran (probedPaneUser). A launch runs it before its pane
// starts and is refused with its reason — an end or a read that failed, as at the boot, or the
// fault it answered, as the boot would have been refused — until a run answers with no fault,
// finishes and reads that entry. From then on no launch runs it again: what it proves is the
// operator's setup, the sudo rule, this host's /proc and the modes of the daemon's own keys, none
// of which a pane can change.
//
// Launches that ask while a run is in flight wait together for the one run that starts once it
// ends, as launches share the runs of the boot gate (sharedGate). Each run holds each of its two
// ops to the probe's own bound (paneUserProbe.opBound), whatever launch asked, and a run nobody
// waits on any longer ends.
type launchProbe struct {
	probe paneUserProbe
	// why is how the boot's own run ended, which the boot logs as one warning and `legion config
	// check` prints (warning).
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

// beforeLaunch is nil once a run of the probe has answered with no fault, finished and read its
// self-test helper's /proc entry, and otherwise the refusal of the launch that asked, with the
// reason the run it waited on gave.
func (l *launchProbe) beforeLaunch(ctx context.Context) error {
	if l.proven.Load() {
		return nil
	}
	if err := l.runs.run(ctx); err != nil {
		return fmt.Errorf("no run of the boot probe of the pane user %s has answered with no fault, finished and read its self-test helper's /proc entry, so each launch runs it again before its pane starts and is refused until one does: %w", l.probe.account.Name, err)
	}
	return nil
}

// warning is the one line the boot logs, and `legion config check` prints, of a boot probe that
// ended or was stopped before it answered or finished, or whose self-test helper's /proc entry
// the daemon could not read while that helper ran: what ended which op, or which read failed, and
// that each launch runs the probe again.
func (l *launchProbe) warning() string {
	return "legion daemon: the boot probe of the pane user ended before it answered or finished, or this daemon could not read its self-test helper's /proc entry while that helper ran, either of which a pane can make happen, so it proves no fault and the boot goes on; each launch under that user runs the probe again before its pane starts, and is refused with the probe's reason until a run answers with no fault, finishes and reads that entry (docs/deployment.md, \"Running panes as their own user\"): " + l.why.Error()
}

// defaultPaneProbeBound bounds a helper run of the probe where the configuration names no
// slow_command_timeout_seconds, which is a test's configuration: a boot's own always names one.
const defaultPaneProbeBound = 30 * time.Second

// paneUserSudoRule is what every refusal of the probe's first run tells the operator to write.
// It is the rule docs/deployment.md gives, named rather than quoted here: the file is where the
// whole of it, with the daemon's own user and binary filled in, belongs.
const paneUserSudoRule = "give the daemon's own user the sudo rule docs/deployment.md gives in \"The `runtime.tmux` block\" — NOPASSWD and SETENV on `legion worker-shim` as that user, and nothing else"

// paneUserProbe is the boot's one read through the pane user's own switch, which both boot and
// `legion config check` make (readTmux): one `self-test`, which proves the operator's sudo rule
// works, that sudo dropped none of the pane environment and that this host shows the daemon that
// user's processes, and one `can-read`, which proves that the pane user reads none of the
// daemon's own keys and every overlay a pane names. Before any helper runs, run judges the
// daemon's own /proc mount (refuseHiddenProcesses).
//
// It runs before the daemon has written anything, so an operator learns of a rule that is not
// there, of a key the pane user can read, and of an overlay it cannot, from `legion config
// check` rather than from a pane that will not start. Where a pane ended or stopped a run of it
// before it answered or finished, or the daemon could not read the self-test helper's /proc
// entry while it ran, each launch runs it again before its pane starts (launchProbe).
//
// readProc reads a file of /proc: os.ReadFile at boot, and a test's own for the rows that stand
// in for a /proc mount and for a kernel that refuses the daemon a read of the helper's own
// /proc/<pid>/stat. groups answers the groups the kernel counts this daemon a member of:
// daemonGroups at boot, and a test's own for the rows that stand in for a /proc mount whose
// `gid=` names one group or another.
type paneUserProbe struct {
	host     paneuser.Switch
	account  paneuser.Account
	cfg      config.Config
	paneEnv  map[string]string
	lookup   func(string) (string, bool)
	readProc func(string) ([]byte, error)
	groups   func() []int
}

// newPaneUserProbe is the probe boot and `legion config check` run through host, the switch of
// account, over paneEnv, the environment that user's helpers run under
// (paneUserHelperEnvironment), and lookup, the daemon's own environment: it reads this host's own
// /proc (os.ReadFile) and the groups the kernel counts this daemon a member of (daemonGroups).
func newPaneUserProbe(host paneuser.Switch, account paneuser.Account, cfg config.Config, paneEnv map[string]string, lookup func(string) (string, bool)) paneUserProbe {
	return paneUserProbe{host: host, account: account, cfg: cfg, paneEnv: paneEnv, lookup: lookup, readProc: os.ReadFile, groups: daemonGroups}
}

// daemonGroups is every group the kernel counts this process a member of where /proc's `gid=`
// lets a group see every process: its effective gid, which its filesystem gid follows, and its
// supplementary groups. Where the supplementary groups cannot be read it is the effective gid
// alone, which can refuse a host where the daemon is a member but never passes one where it is
// not.
func daemonGroups() []int {
	groups, _ := os.Getgroups()
	return append(groups, os.Getegid())
}

// run judges the daemon's own /proc mount first (refuseHiddenProcesses), before any helper runs:
// it is the daemon's own /proc/self/mountinfo and groups, which no pane can change, so it refuses
// however a helper would then answer or end, a helper a pane kills before it answers among them,
// at the boot, in `legion config check` and at each launch's run alike. It then makes both reads,
// the self-test first: what the second asks about is only worth asking once the daemon knows the
// helper is the pane user at all.
func (p paneUserProbe) run(ctx context.Context) error {
	if err := p.refuseHiddenProcesses(); err != nil {
		return err
	}
	if err := p.selfTest(ctx); err != nil {
		return err
	}
	return p.keys(ctx)
}

// opBound is ctx ended at the probe's own bound for op, one of its two ops:
// slow_command_timeout_seconds, or defaultPaneProbeBound where the configuration names none, with
// a paneuser.BoundError naming op and that bound as its cause. The switch holds op to its own
// bound too (paneuser.Bounds, a minute each), and the first of the two to pass ends the helper,
// so each op of a run, the boot's as each launch's, waits on a helper the pane user stopped no
// longer than that, and fails naming the op and the bound.
func (p paneUserProbe) opBound(ctx context.Context, op string) (context.Context, context.CancelFunc) {
	bound := p.cfg.SlowCommandTimeout
	if bound <= 0 {
		bound = defaultPaneProbeBound
	}
	return paneuser.WithBoundOf(ctx, op, bound)
}

// selfTest refuses a sudo rule that does not work, a helper that turned out to be the wrong user,
// and a pane-environment name that did not survive sudo; run has judged the daemon's own /proc
// mount before it (refuseHiddenProcesses).
// A helper that answered no line, or more than one, is refused too. A line it cannot read is cut
// where it is read (paneuser.HostOne): the decode's error quotes a number the helper wrote whole,
// as long as the helper wrote it. A helper that ended or was stopped before it answered
// (paneuser.Unanswered) proves none of what the helper answers for, and is an unansweredProbe.
//
// The helper holds after its answer until the daemon replies (paneuser.HostOneHeld), and in that
// time the daemon reads the helper's own /proc/<pid>/stat, the read supervision makes of every
// pane it watches. A read that fails is an unansweredProbe too, and refuses no boot: a pane can
// make it fail by ending the helper before it, and a host that hides the pane user's processes
// from the daemon while /proc/self/mountinfo shows no hidepid option, such as one whose Linux
// security module refuses the read, makes it fail as well, so each launch then runs the probe
// again and is refused until a read succeeds (launchProbe).
//
// A fault the helper answered refuses whatever the helper did after its line: a pane can stop
// or kill the helper once it has answered, which makes how the helper ended read as unanswered,
// and takes back nothing the helper answered. An answer with no fault whose helper did not then
// finish is a run that did not finish all the same, and an unansweredProbe, judged before the
// read: the boot proves the setup only by a run whose every op answered whole with no fault and
// finished, and whose read of the self-test helper's stat succeeded.
func (p paneUserProbe) selfTest(ctx context.Context) error {
	ctx, done := p.opBound(ctx, paneuser.OpSelfTest)
	defer done()
	// read is the error of the read of the helper's own /proc/<pid>/stat, which the held answer
	// makes while the helper still runs. HostOneHeld runs held on the answer it returns, and an
	// op that ended with no error answered one line that decoded, so held ran wherever err is nil.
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

// selfTestLine is the self-test's one answer as the probe reads it (paneuser.HostOneHeld): the
// answer, and whether the helper's line decoded into it whole, which is what the probe judges for
// a fault however the helper ended after it (selfTest). A line that does not decode leaves whole
// false, whatever part of the answer the decode filled before it failed.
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

// refuseSelfTestFault refuses what answer, a self-test answer the helper wrote whole, says is at
// fault: a helper that ran as root, as the daemon's own user or as another user than the pane
// user, and a name of the pane environment that did not arrive (refuseDroppedNames). A /proc
// mounted to hide that user's processes is no part of the answer: run refuses it before any
// helper runs (refuseHiddenProcesses).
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

// refuseHiddenProcesses refuses a host whose /proc is mounted to hide a pane user's processes
// from the daemon. Supervision reads /proc/<pid>/stat and /proc/<pid>/cmdline of every pane it
// watches (the tmux runtime's verify), and counts only a read that answers no such file or no
// such process as a pane that is gone (processGone): under `hidepid` a daemon would read a pane
// whose entry it cannot see as gone and relaunch its claim over a process that is still running,
// and would fail every check of a pane whose read is refused.
//
// It reads the setting alone, from the options the daemon's own /proc is mounted with
// (hidepidOptions), beside the groups the kernel counts the daemon a member of, and reads no
// process of the pane user's: no pane can change the daemon's own mount or its groups, and a
// pane can make a read of its user's processes fail by ending the process whose entry the daemon
// reads. So run makes it before it runs any helper, and it refuses the boot, `legion config
// check` and each launch's run whatever the helper then does: a pane that kills the helper before
// it answers makes no warning of it (unansweredProbe). It judges the setting as the kernel judges
// a read of another user's process (proc(5)): every `hidepid` but `0` (`off`) hides it, unless
// the daemon is a member of the group `gid=` names, which is group 0 where the mount prints no
// `gid=`; under `hidepid=ptraceable` no group does, since the kernel then shows a process only to
// a caller that may trace it. A mountinfo this host does not answer refuses nothing: a read the
// daemon cannot make is no proof of anything, and a refusal here stops a deployment that may be
// perfectly good. A host that hides that user's processes with no `hidepid` option is met by the
// read of the self-test helper's own stat instead (selfTest).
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

// hidepidOptions is the `hidepid` the /proc this daemon reads is mounted with, as
// /proc/self/mountinfo prints it, and the `gid=` beside it, each "" where /proc names none: the
// kernel prints `gid=` only for a group other than 0, its default. Each line ends with ` - <fs
// type> <source> <super options>` (proc(5), /proc/<pid>/mountinfo), and the mount point is the
// fifth field of what stands before that separator.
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

// refuseDroppedNames refuses a sudo rule under which a name of the pane environment did not
// reach the helper: a pane that is missing a name the daemon's own environment or the operator's
// `runtime.tmux.pane_env` gave it runs under an environment nobody configured. sudo applies its
// env_delete and env_check lists to what `-E` keeps (sudoers(5)), its built-in lists among them,
// so it drops a name no rule of the operator's names, and the dynamic linker drops TMPDIR,
// LD_LIBRARY_PATH and the rest of glibc's unsecure list from the environment of every set-user-ID
// program, sudo's own, before sudo reads any rule. The refusal names the names and never a value,
// since the pane environment holds the operator's own variables, and the two remedies:
// `env_delete -=`, for a name an env_delete list dropped, and taking the name out of the daemon's
// own environment or out of `pane_env`, which works whatever dropped it.
//
// PATH is exempt: sudo replaces it with its `secure_path`, which is why every request carries
// the PATH a pane gets and the helper sets it first. The SUDO_* names are sudo's own additions,
// never the daemon's to send.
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

// keys refuses a deployment whose pane user reads a key of the daemon's own
// (config.DaemonKeyFiles) and one whose pane user cannot read an overlay a pane names
// (paneOverlays). Both are one `can-read` run, since both are the same question asked of the
// same user, and only of paths the daemon has already read as regular files itself.
//
// Each path is asked about once, as DaemonKeyFiles names each of its own once: a deployment that
// names one overlay for several roles — the shape docs/kubernetes/operator-configuration.md and the running-legion guide
// write, where the implementer, the tester and the merger share one file — names that path as
// many times as it has roles, and the answers, which are one per path, would then be fewer than
// the paths asked about. The answers are the helper's, so a line that names a path the request
// did not ask about, or a second line for one it did, is refused as a line that does not decode
// is: what the probe reads is one answer for each path it asked about, and nothing else. Why an
// overlay could not be read is the helper's own words, which the refusal quotes cut
// (paneuser.CutText). A helper that ended or was stopped before it answered
// (paneuser.Unanswered) proves nothing of either, and is an unansweredProbe. A fault the helper
// already answered — a key of the daemon's that user can read, or an overlay it cannot — refuses
// whatever the helper did after that line, as selfTest's does; a run that answered for every path
// with no fault and whose helper did not then finish is still an unansweredProbe.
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
	// Every fault an answer named refuses however the helper ended after writing it: a pane that
	// stops or kills the helper after its line cannot turn a readable key or an unreadable overlay
	// into an unanswered probe.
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

// paneOverlays is every Oh My Pi settings overlay a pane of this deployment names in its
// PI_CONFIG_FILES, with the key the operator wrote each under: the operator's own
// (`runtime.tmux.pi_config_files`), which every pane names, and each role's (roleOverlays).
// Legion names no overlay of its own, so these are the whole of it.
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

// refuseOutsideThePaneUsersGroup refuses a daemon that is not a member of the pane user's own
// group — neither its effective gid nor one of its supplementary groups, as daemonGroups counts
// membership — which is the group every file and directory the panes read is given
// (paneuser.Modes): a process may give a file away only to a group it is itself in, so such a
// daemon would write the launch secrets, the provider keys and the worker stream socket where no
// pane could read them, and every launch would fail. The refusal names the group and says to
// restart the daemon, because a process keeps the groups it started with: an operator who runs
// the usermod while the daemon runs sees nothing change until it is started again.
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
