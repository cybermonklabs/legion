package shim

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/spf13/pflag"

	"github.com/sjawhar/legion/daemon/internal/launchreport"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// LaunchFlags are the private worker-shim flags of a reporting generation: shimwire.LaunchReportFlag
// and the launch entry, exec, selector, session and generation flags. Only the launcher sets them.
type LaunchFlags struct {
	reportFD   int
	entry      string
	exec       string
	selector   string
	session    string
	generation uint64
}

var launchFlagNames = []string{
	shimwire.LaunchReportFlag, shimwire.LaunchEntryFlag, shimwire.LaunchExecFlag,
	shimwire.LaunchSelectorFlag, shimwire.LaunchSessionFlag, shimwire.LaunchGenerationFlag,
}

func (l *LaunchFlags) register(flags *pflag.FlagSet) {
	flags.IntVar(&l.reportFD, shimwire.LaunchReportFlag, -1, "the inherited descriptor of this generation's launch report endpoint")
	flags.StringVar(&l.entry, shimwire.LaunchEntryFlag, "", "the verified agent entry that the wrapped command's agent words start with")
	flags.StringVar(&l.exec, shimwire.LaunchExecFlag, "", "the verified outer wrapper that the slot trampoline executes")
	flags.StringVar(&l.selector, shimwire.LaunchSelectorFlag, "", "the selector the outer wrapper inserts for the recorded session (--session-id or --resume), or empty when the command holds the matching selector")
	flags.StringVar(&l.session, shimwire.LaunchSessionFlag, "", "the recorded session ID the launcher bound to this generation")
	flags.Uint64Var(&l.generation, shimwire.LaunchGenerationFlag, 0, "the generation that the launch report and the recorded session belong to")
	for _, name := range launchFlagNames {
		_ = flags.MarkHidden(name)
	}
}

// BindLaunch takes ownership of the launch report endpoint that --launch-report-fd names and marks it
// close-on-exec, before it checks anything else. The worker shim calls it before it starts any
// process. It returns nil when the command line names no endpoint, and refuses any other launch
// flag without one. A refusal closes the endpoint.
func (f *Flags) BindLaunch(set map[string]bool) (*Launch, error) {
	l := &f.Launch
	if !set[shimwire.LaunchReportFlag] {
		for _, name := range launchFlagNames[1:] {
			if set[name] {
				return nil, fmt.Errorf("--%s needs --%s", name, shimwire.LaunchReportFlag)
			}
		}
		return nil, nil
	}
	endpoint, err := launchreport.WireSlot(l.reportFD)
	if err != nil {
		return nil, fmt.Errorf("--%s %d: %w", shimwire.LaunchReportFlag, l.reportFD, err)
	}
	refuse := func(format string, args ...any) (*Launch, error) {
		_ = endpoint.Close()
		return nil, fmt.Errorf(format, args...)
	}
	switch {
	case !cleanAbsolute(l.entry):
		return refuse("--%s %q is not a clean absolute path", shimwire.LaunchEntryFlag, l.entry)
	case !cleanAbsolute(l.exec):
		return refuse("--%s %q is not a clean absolute path", shimwire.LaunchExecFlag, l.exec)
	case !set[shimwire.LaunchGenerationFlag]:
		return refuse("--%s needs --%s", shimwire.LaunchReportFlag, shimwire.LaunchGenerationFlag)
	case l.selector != "" && l.selector != shimwire.SelectorSessionID && l.selector != shimwire.SelectorResume:
		return refuse("--%s %q is neither %s nor %s", shimwire.LaunchSelectorFlag, l.selector, shimwire.SelectorSessionID, shimwire.SelectorResume)
	case l.selector != "" && l.session == "":
		return refuse("--%s needs --%s", shimwire.LaunchSelectorFlag, shimwire.LaunchSessionFlag)
	case set[shimwire.LaunchSessionFlag] && (l.session == "" || strings.ContainsAny(l.session, "/\x00 \t\r\n=")):
		return refuse("--%s %q is not a single path element", shimwire.LaunchSessionFlag, l.session)
	}
	cli, err := os.Executable()
	if err != nil {
		return refuse("find the Legion CLI that runs the slot trampoline: %v", err)
	}
	return &Launch{
		Entry: l.entry, Exec: l.exec, Selector: l.selector, Session: l.session, Generation: l.generation,
		CLI: cli, endpoint: endpoint,
	}, nil
}

func cleanAbsolute(path string) bool { return filepath.IsAbs(path) && filepath.Clean(path) == path }

// Launch is a reporting generation's bound slot: the launch report endpoint that the worker shim
// owns from before it starts anything, and the launcher's inputs for the slot's trusted exec.
type Launch struct {
	// Entry is the verified agent entry; Exec the verified outer wrapper the trampoline executes.
	Entry, Exec string
	// Selector and Session are the launcher's verdict on the recorded session ID, if any.
	Selector, Session string
	Generation        uint64
	// CLI is the verified Legion CLI that runs the slot trampoline and the wrapper's helpers.
	CLI string

	mu       sync.Mutex
	endpoint *os.File
}

// take hands over the endpoint once. The first spawn consumes it; a later one gets nil.
func (l *Launch) take() *os.File {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	endpoint := l.endpoint
	l.endpoint = nil
	return endpoint
}

// close closes an endpoint that no spawn consumed.
func (l *Launch) close() {
	if endpoint := l.take(); endpoint != nil {
		_ = endpoint.Close()
	}
}

// callerEnv removes the names only the trusted launch chain sets from caller or provider input. Every
// start removes the launch envelope's own LEGION_LAUNCH* names. A reporting start also removes the
// recorded-start and Pod bootstrap names, which an ordinary start keeps as it always has.
func (l *Launch) callerEnv(env []string) []string {
	if env == nil {
		return nil
	}
	if l != nil {
		return shimwire.WithoutReserved(env)
	}
	return shimwire.WithoutEnv(env, launchChainNames...)
}

var launchChainNames = slices.DeleteFunc(slices.Clone(shimwire.ReservedLaunchNames), func(name string) bool {
	return !strings.HasPrefix(name, "LEGION_LAUNCH")
})

// errRecordedSession reports a wrapped command whose own selector conflicts with the launcher's
// verdict on the recorded session.
var errRecordedSession = errors.New("the recorded session conflicts with the wrapped command")

// recordedSession applies the launcher's verdict before the virtual-workspace branch of agentSession
// can choose an ID: it returns the command unchanged and the bound ID. A command that names its own
// selector must name the bound ID when the verdict holds no selector, and must name none when the
// outer wrapper inserts it. Only the agent words before their first "--" count.
func (l *Launch) recordedSession(argv []string, resumed string) ([]string, string, error) {
	_, agent, ok := shimwire.SplitAgentStart(argv, l.Entry)
	if !ok {
		return nil, "", fmt.Errorf("%w: it does not start the agent entry %s", errRecordedSession, l.Entry)
	}
	if resumed != "" && resumed != l.Session {
		return nil, "", fmt.Errorf("%w: --%s names %q, the launcher bound %q", errRecordedSession, shimwire.ResumedSessionFlag, resumed, l.Session)
	}
	flag, id := explicitSelector(agent[1:])
	switch {
	case l.Selector == "" && flag == "":
		return nil, "", fmt.Errorf("%w: the launcher bound %q and the command names no selector for it", errRecordedSession, l.Session)
	case l.Selector == "" && id != l.Session:
		return nil, "", fmt.Errorf("%w: %s names %q, the launcher bound %q", errRecordedSession, flag, id, l.Session)
	case l.Selector != "" && flag != "":
		return nil, "", fmt.Errorf("%w: the command names %s itself and the outer wrapper inserts %s", errRecordedSession, flag, l.Selector)
	}
	return argv, l.Session, nil
}

// explicitSelector returns the first session selector among words before "--" and the session ID
// it names.
func explicitSelector(words []string) (flag, id string) {
	for i, word := range words {
		if word == "--" {
			return "", ""
		}
		for _, name := range []string{shimwire.SelectorSessionID, shimwire.SelectorResume} {
			if value, joined := strings.CutPrefix(word, name+"="); joined {
				return name, selectorID(value)
			}
			if word == name {
				if i+1 < len(words) {
					return name, selectorID(words[i+1])
				}
				return name, ""
			}
		}
	}
	return "", ""
}

// ordinaryEnv completes a reporting start's ordinary application environment: it removes the
// reserved names again after the provider values merged and applies the recorded ID.
func (l *Launch) ordinaryEnv(env []string) []string {
	env = shimwire.WithoutReserved(env)
	if l.Session != "" {
		env = append(env, shimwire.RecordedIDVariable+"="+l.Session)
	}
	return env
}

// startupEnv is the environment of a holder of the report endpoint: the LaunchStartupNames and
// LaunchWrapperNames entries of the ordinary environment, the image-owned PATH and the launch
// variables, and nothing else.
func (l *Launch) startupEnv(ordinary []string) []string {
	env := []string{}
	for _, name := range slices.Concat(shimwire.LaunchStartupNames, shimwire.LaunchWrapperNames) {
		if value, ok := lookupEnv(ordinary, name); ok {
			env = append(env, name+"="+value)
		}
	}
	env = append(env,
		"PATH="+shimwire.LaunchStartupPath,
		shimwire.LaunchReportVariable+"="+strconv.Itoa(shimwire.LaunchReportFD),
		shimwire.LaunchDataVariable+"="+strconv.Itoa(shimwire.LaunchDataFD),
		shimwire.LaunchHelperVariable+"="+l.CLI,
		shimwire.LaunchGenerationVariable+"="+strconv.FormatUint(l.Generation, 10),
	)
	if l.Session != "" {
		if l.Selector != "" {
			env = append(env, shimwire.LaunchSelectorVariable+"="+l.Selector)
		}
		env = append(env, shimwire.LaunchSessionVariable+"="+l.Session)
	}
	return env
}

// startupNames are the names a holder of the report endpoint keeps from its own environment: those
// startupEnv sets.
func startupNames() []string {
	return slices.Concat(shimwire.LaunchStartupNames, shimwire.LaunchWrapperNames, []string{"PATH",
		shimwire.LaunchReportVariable, shimwire.LaunchDataVariable, shimwire.LaunchHelperVariable,
		shimwire.LaunchGenerationVariable, shimwire.LaunchSelectorVariable, shimwire.LaunchSessionVariable})
}

func lookupEnv(env []string, name string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return value, true
		}
	}
	return "", false
}

// slotArgv is the trampoline's command line: the hidden worker-shim subcommand, the entry and wrapper,
// and the wrapped command after the separator.
func (l *Launch) slotArgv(argv []string) []string {
	return append([]string{l.CLI, "worker-shim", shimwire.LaunchSlotSubcommand,
		"--" + shimwire.LaunchEntryFlag, l.Entry, "--" + shimwire.LaunchExecFlag, l.Exec, "--"}, argv...)
}

// launchReleaseFD is the trampoline's end of its one-shot release pipe.
const launchReleaseFD = 5

// selfExecutable names this process's own executable file.
const selfExecutable = "/proc/self/exe"

// slotSent, when set, sees each completed slot send and its result before the release, and says
// whether the shim may release the trampoline. Production leaves it nil.
var slotSent atomic.Pointer[func(pid int, err error) bool]

// slotStart is the shim's side of a reporting slot: its copy of the report endpoint, the read-only
// launch data, and both ends of the release pipe.
type slotStart struct {
	endpoint, data, held, release *os.File
}

// slotCommand prepares the compiled slot trampoline for a command of one of the two production start
// shapes. The trampoline holds the endpoint, the launch data and the release pipe's read end on
// shimwire.LaunchReportFD, shimwire.LaunchDataFD and launchReleaseFD, and starts in the startup
// environment. Any other command gets no report capability.
func (l *Launch) slotCommand(endpoint *os.File, argv, ordinary []string) (*exec.Cmd, *slotStart, error) {
	if _, _, ok := shimwire.SplitAgentStart(argv, l.Entry); !ok {
		return nil, nil, fmt.Errorf("the wrapped command starting %q is neither the agent entry %s nor the agent start script", argv[0], l.Entry)
	}
	data, err := launchDataFile(ordinary)
	if err != nil {
		return nil, nil, fmt.Errorf("write the launch data: %w", err)
	}
	held, release, err := os.Pipe()
	if err != nil {
		_ = data.Close()
		return nil, nil, fmt.Errorf("create the release pipe: %w", err)
	}
	// The trampoline is this very executable, which the launcher verified and started as the shim,
	// even if the file at its path changed since.
	cmd := &exec.Cmd{Path: selfExecutable, Args: l.slotArgv(argv)}
	cmd.Env = l.startupEnv(ordinary)
	cmd.ExtraFiles = []*os.File{endpoint, data, held}
	return cmd, &slotStart{endpoint: endpoint, data: data, held: held, release: release}, nil
}

// started closes the copies that only the trampoline needs once it runs.
func (p *slotStart) started() {
	_ = p.data.Close()
	_ = p.held.Close()
}

// abandon closes every copy when the trampoline did not start.
func (p *slotStart) abandon() {
	p.started()
	_ = p.endpoint.Close()
	_ = p.release.Close()
}

// publish sends slot for the trampoline's PID, closes the shim's copy of the endpoint, and releases
// the trampoline only after the send completed. A failed send closes the release pipe unwritten, so
// the trampoline starts the command ordinarily with no report descriptor or variable.
func (p *slotStart) publish(pid int) error {
	err := launchreport.SendSlot(p.endpoint, pid)
	_ = p.endpoint.Close()
	release := err == nil
	if hook := slotSent.Load(); hook != nil && !(*hook)(pid, err) {
		release = false
	}
	if release {
		if _, werr := p.release.Write([]byte{1}); werr != nil {
			err = fmt.Errorf("release the slot: %w", werr)
		}
	}
	_ = p.release.Close()
	return err
}
