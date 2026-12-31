package launcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Bootstrap is what the installed agent-start handed the launcher, and the Pod that the Downward
// API names. The launcher reads it at entry, before anything merges a start's environment.
type Bootstrap struct {
	// SessionID is the session ID the Sessions recorder bound to this Pod. Start is the selector
	// agent-start chose for it at boot: it says only that agent-start's first read ended.
	SessionID, Start string
	// PodUID, PodName and PodNamespace name this Pod.
	PodUID, PodName, PodNamespace string
}

const (
	podUIDVariable       = "AGENT_SESSION_POD_UID"
	podNameVariable      = "AGENT_SESSION_POD_NAME"
	podNamespaceVariable = "AGENT_SESSION_POD_NAMESPACE"
)

// CaptureBootstrap reads the hand-off from env.
func CaptureBootstrap(env []string) Bootstrap {
	return Bootstrap{
		SessionID: shimwire.EnvValue(env, shimwire.RecordedIDVariable), Start: shimwire.EnvValue(env, shimwire.RecordedStartVariable),
		PodUID: shimwire.EnvValue(env, podUIDVariable), PodName: shimwire.EnvValue(env, podNameVariable),
		PodNamespace: shimwire.EnvValue(env, podNamespaceVariable),
	}
}

// TakeBootstrap reads the hand-off from this process's environment and then removes the reserved
// launch names from it, so that no process the launcher starts inherits one. Without a hand-off it
// removes only the launch envelope's own names: an operator's ordinary setting of a recorded or Pod
// name reaches the role as it always has.
func TakeBootstrap() (Bootstrap, error) {
	boot := CaptureBootstrap(os.Environ())
	names := launchChainNames()
	if boot.handedOff() {
		names = shimwire.ReservedLaunchNames
	}
	for _, name := range names {
		if err := os.Unsetenv(name); err != nil {
			return Bootstrap{}, fmt.Errorf("remove %s from the launcher's environment: %w", name, err)
		}
	}
	return boot, nil
}

// handedOff says that agent-start handed the launcher a recorded session: it sets both names.
func (b Bootstrap) handedOff() bool { return b.SessionID != "" && b.Start != "" }

const (
	// RecordedReaderDir is the directory below the roles directory that holds the configuration of
	// the recorded-start reader. Only the launcher reads it; the role cover hides it from the role.
	RecordedReaderDir = "recorded-reader"
	// RecordedReaderDSN is the reader's configuration file in that directory.
	RecordedReaderDSN = "store.dsn"

	recordedFlagCommand = "agent-flag"
	// recordedLookupOutput bounds what the launcher keeps of the helper's output.
	recordedLookupOutput = 4 << 10
	recordedLookupDrain  = 2 * time.Second
)

var (
	// errRecordedStoredElsewhere is the helper's refusal for a session the store holds only at
	// another place.
	errRecordedStoredElsewhere = errors.New("the session store holds the recorded session only at another place")
	// errRecordedUnknown is a lookup that did not say whether the store holds the session. It is
	// never read as absent.
	errRecordedUnknown = errors.New("whether the session store holds the recorded session is unknown")
	errRecordedRefused = errors.New("recorded start refused")
)

func (c Config) recordedReaderDSN() string {
	if c.recordedReaderPath != "" {
		return c.recordedReaderPath
	}
	return filepath.Join(c.RolesDir, RecordedReaderDir, RecordedReaderDSN)
}

// launchPlan is one start's launch mode, which the launcher decides before it sets up the writer or
// starts the shim. A reporting start hands the shim its report endpoint; a recorded one also its
// verdict on the recorded session.
type launchPlan struct {
	reporting bool
	// entry is the agent entry that the trusted vector starts with; outer the verified outer wrapper.
	entry, outer string
	recorded     *recordedVerdict
	// agent is the identity input of the generation's peer and guards for this mode.
	agent    string
	agentErr error
}

// recordedVerdict is the launcher's verdict on a recorded start: the selector that the installed
// outer wrapper inserts, which is empty where the start names the recorded session itself, and the
// session ID bound to the generation.
type recordedVerdict struct {
	selector, session string
	generation        uint64
}

// shimFlags are the private worker-shim flags of a reporting start, without the report descriptor,
// which only the process that hands the shim its descriptor names.
func (p launchPlan) shimFlags(generation uint64) []string {
	if !p.reporting {
		return nil
	}
	flags := []string{
		"--" + shimwire.LaunchEntryFlag + "=" + p.entry,
		"--" + shimwire.LaunchExecFlag + "=" + p.outer,
		"--" + shimwire.LaunchGenerationFlag + "=" + strconv.FormatUint(generation, 10),
	}
	if p.recorded != nil {
		if p.recorded.selector != "" {
			flags = append(flags, "--"+shimwire.LaunchSelectorFlag+"="+p.recorded.selector)
		}
		flags = append(flags, "--"+shimwire.LaunchSessionFlag+"="+p.recorded.session)
	}
	return flags
}

// launchReportFlag names the descriptor fd of the report endpoint on a worker-shim command line.
func launchReportFlag(fd int) string {
	return "--" + shimwire.LaunchReportFlag + "=" + strconv.Itoa(fd)
}

// withShimFlags puts flags right after the worker-shim word of argv, as shimFlagged puts one.
func withShimFlags(argv []string, flags ...string) []string {
	if len(flags) == 0 || len(argv) < 2 || argv[1] != shimArgument {
		return argv
	}
	return slices.Concat(argv[:2], flags, argv[2:])
}

var launchShimFlags = []string{
	shimwire.LaunchReportFlag, shimwire.LaunchEntryFlag, shimwire.LaunchExecFlag,
	shimwire.LaunchSelectorFlag, shimwire.LaunchSessionFlag, shimwire.LaunchGenerationFlag,
}

// namesLaunchFlag reports a launch flag among the worker-shim flags of argv. Only the launcher and
// role-init set one, so a start that names one is refused.
func namesLaunchFlag(argv []string) (string, bool) {
	if len(argv) < 2 || argv[1] != shimArgument {
		return "", false
	}
	for _, arg := range argv[2:] {
		if arg == "--" {
			break
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
		if strings.HasPrefix(arg, "--") && slices.Contains(launchShimFlags, name) {
			return arg, true
		}
	}
	return "", false
}

// shimVector is the wrapped command after the worker-shim separator.
func shimVector(argv []string) ([]string, bool) {
	if len(argv) < 2 || argv[1] != shimArgument {
		return nil, false
	}
	at := slices.Index(argv[2:], "--")
	if at < 0 {
		return nil, false
	}
	return argv[2+at+1:], true
}

// launchChainNames are the reserved names that no ordinary start keeps: the launch envelope's own.
// An ordinary start keeps the recorded and Pod names as it always has.
func launchChainNames() []string {
	var names []string
	for _, name := range shimwire.ReservedLaunchNames {
		if strings.HasPrefix(name, "LEGION_LAUNCH") {
			names = append(names, name)
		}
	}
	return names
}

func installedLaunchReporter(entry string) (string, bool, error) {
	outer, err := filepath.EvalSymlinks(entry)
	if err != nil {
		return "", false, nil
	}
	ok, err := detectLaunchReporter(outer)
	return outer, ok, err
}

func (c Config) launchReporter(entry string) (string, bool, error) {
	if c.reporter != nil {
		return c.reporter(entry)
	}
	return installedLaunchReporter(entry)
}

// resolveAgentLaunch is the mode-aware identity input: a reporting start's fixed compiled executable,
// or the merge-base launch resolver's choice for a legacy one.
func resolveAgentLaunch(command shimwire.LauncherStart, env []string, reporting bool) (string, error) {
	if !reporting {
		return resolveAgentExecutable(command, env)
	}
	agent, err := lookpath.ResolveSessionAgent(command.AgentExecutable)
	if err != nil {
		return "", fmt.Errorf("resolve the agent's executable: %v", err)
	}
	return agent, nil
}

// planLaunch decides the start's launch mode. A refusal comes before the writer, the report socket
// or the shim exists.
func (m *manager) planLaunch(ctx context.Context, command shimwire.LauncherStart, env []string, mark startMark) (launchPlan, error) {
	if flag, named := namesLaunchFlag(command.Argv); named {
		return launchPlan{}, fmt.Errorf("the start names %s, a launch flag that only the launcher sets", flag)
	}
	recorded := command.Recorded
	if recorded == nil && m.cfg.Bootstrap.handedOff() {
		return launchPlan{}, fmt.Errorf("%w: agent-start handed this launcher a recorded session, and the start names no recorded expectation to compare it with", errRecordedRefused)
	}
	legacy := func() (launchPlan, error) {
		agent, err := resolveAgentExecutable(command, env)
		return launchPlan{agent: agent, agentErr: err}, nil
	}
	if command.Agent != nil || command.AgentExecutable == "" || shimwire.EnvValue(env, claudelaunch.SessionVariable) != "" {
		if recorded != nil {
			return launchPlan{}, fmt.Errorf("%w: a recorded start runs Oh My Pi through the worker shim", errRecordedRefused)
		}
		return legacy()
	}
	vector, shimmed := shimVector(command.Argv)
	_, words, shaped := shimwire.SplitAgentStart(vector, command.AgentExecutable)
	outer, capable, capErr := m.cfg.launchReporter(command.AgentExecutable)
	if capErr != nil {
		m.logf("launcher: generation %d of role %s: the installed launch reporting files are not usable, so it starts without reporting: %v",
			command.Generation, m.role, capErr)
	}
	if !shimmed || !shaped || !capable || capErr != nil {
		if recorded != nil {
			why := "the installed launch reporting files are not there or not usable"
			if !shimmed || !shaped {
				why = "its command is neither of the worker shim's production start shapes"
			}
			return launchPlan{}, fmt.Errorf("%w: %s", errRecordedRefused, why)
		}
		return legacy()
	}
	plan := launchPlan{reporting: true, entry: command.AgentExecutable, outer: outer}
	plan.agent, plan.agentErr = resolveAgentLaunch(command, env, true)
	if recorded == nil {
		return plan, nil
	}
	verdict, err := m.recordedVerdict(ctx, command, words[1:], mark)
	if err != nil {
		return launchPlan{}, err
	}
	plan.recorded = &verdict
	return plan, nil
}

// recordedVerdict compares the agent-start hand-off with the daemon's authenticated expectation,
// then reads the selector the recorded session takes: from the start's own matching selector, or
// from the installed helper's look-up in the session store.
func (m *manager) recordedVerdict(ctx context.Context, command shimwire.LauncherStart, words []string, mark startMark) (recordedVerdict, error) {
	want, boot := command.Recorded, m.cfg.Bootstrap
	refuse := func(format string, args ...any) (recordedVerdict, error) {
		return recordedVerdict{}, fmt.Errorf("%w: "+format, append([]any{errRecordedRefused}, args...)...)
	}
	switch {
	case !m.namespaced:
		return refuse("only a launcher with a roles directory starts a recorded role")
	case want.Role != m.role:
		return refuse("the expectation names role %s, and this launcher serves %s", want.Role, m.role)
	case m.cfg.PodUID == "" || want.PodUID != m.cfg.PodUID:
		return refuse("the expectation names Pod UID %s, and this launcher runs in Pod UID %s", want.PodUID, m.cfg.PodUID)
	case boot.PodUID != "" && boot.PodUID != want.PodUID:
		return refuse("the Downward API names Pod UID %s, and the expectation %s", boot.PodUID, want.PodUID)
	case boot.SessionID == "":
		return refuse("agent-start handed this launcher no recorded session")
	case boot.Start != shimwire.SelectorSessionID && boot.Start != shimwire.SelectorResume:
		return refuse("agent-start's first read did not end with a selector")
	case !recordedID(boot.SessionID):
		return refuse("the recorded session ID is not letters, digits and hyphens")
	case boot.SessionID != want.SessionID:
		return refuse("agent-start handed this launcher the session %s, and the daemon expects %s", boot.SessionID, want.SessionID)
	}
	verdict := recordedVerdict{session: want.SessionID, generation: command.Generation}
	switch use, err := recordedSelector(words, want.SessionID); {
	case err != nil:
		return recordedVerdict{}, fmt.Errorf("%w: %w", errRecordedRefused, err)
	case use != recordedLooksUp:
		return verdict, nil
	}
	selector, err := m.lookUpRecorded(ctx, command.Generation, want.SessionID, mark)
	if err != nil {
		return recordedVerdict{}, err
	}
	verdict.selector = selector
	return verdict, nil
}

func recordedID(id string) bool {
	return id != "" && !strings.ContainsFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-')
	})
}

type recordedUse int

const (
	// recordedLooksUp is an agent start that names no session: the launcher looks the session up.
	recordedLooksUp recordedUse = iota
	// recordedNamed names the recorded session itself and keeps its selector.
	recordedNamed
	// recordedNonAgent starts no session, and execs as it came.
	recordedNonAgent
)

// ompNonSessionCommands are the first words of an omp command that starts no session, as the
// installed outer wrapper reads them.
var ompNonSessionCommands = []string{
	"acp", "auth", "auth-broker", "auth-gateway", "agents", "anonymize", "bench", "browser-relay", "cleanse", "collab",
	"commit", "completions", "compress", "config", "dry-balance", "find", "gc", "grep", "gallery", "git", "grievances",
	"images", "img", "if-bench", "install", "join", "login", "models", "plugin", "plugins", "predict", "ps", "say", "clip",
	"play", "share", "session", "setup", "shell", "zsh", "bash", "sh", "read", "render", "skill", "skills", "ssh", "stats",
	"stream", "update", "usage", "tiny-models", "token", "toks", "ttsr", "worktree", "wt", "search", "q", "web-search",
	"help", "--license", "--smoke-test",
}

// ompOtherSelectors choose a session by other means than an ID, and a recorded start refuses each.
var ompOtherSelectors = []string{"-r", "--session", "--continue", "-c", "--fork", "--restore", "--no-session", "--session-dir"}

var errRecordedSelector = errors.New("the start chooses another session than the recorded one")

// recordedSelector reads the selectors of an omp command's words, after its entry, as the installed
// outer wrapper reads them: none after the first "--", in the "--flag value" and "--flag=value" forms.
func recordedSelector(words []string, id string) (recordedUse, error) {
	if len(words) > 0 && (slices.Contains(ompNonSessionCommands, words[0]) || strings.HasPrefix(words[0], "__")) {
		return recordedNonAgent, nil
	}
	for _, word := range words {
		if word == "--" {
			break
		}
		if slices.Contains([]string{"--help", "-h", "--version", "-v"}, word) {
			return recordedNonAgent, nil
		}
	}
	use, pending := recordedLooksUp, ""
	for _, word := range words {
		if pending != "" {
			if word != id {
				return 0, fmt.Errorf("%w: %s names another session", errRecordedSelector, pending)
			}
			use, pending = recordedNamed, ""
			continue
		}
		if word == "--" {
			break
		}
		flag, value, valued := strings.Cut(word, "=")
		switch {
		case flag == shimwire.SelectorSessionID || flag == shimwire.SelectorResume:
			if !valued {
				pending = flag
				continue
			}
			if value != id {
				return 0, fmt.Errorf("%w: %s names another session", errRecordedSelector, flag)
			}
			use = recordedNamed
		case slices.Contains(ompOtherSelectors, flag):
			return 0, fmt.Errorf("%w: %s", errRecordedSelector, flag)
		}
	}
	if pending != "" {
		return 0, fmt.Errorf("%w: %s names no session", errRecordedSelector, pending)
	}
	return use, nil
}

// recordedEnded is the stop or the end of the daemon connection that ends a recorded look-up.
func (m *manager) recordedEnded(ctx context.Context, generation uint64, mark startMark) error {
	select {
	case <-mark.stopped:
		return fmt.Errorf("a stop of generation %d ended the look-up of its recorded session", generation)
	default:
	}
	m.mu.Lock()
	stopped := generation <= m.lastStop
	m.mu.Unlock()
	if stopped {
		return fmt.Errorf("a stop of generation %d ended the look-up of its recorded session", generation)
	}
	select {
	case <-mark.connectionEnded:
		return errConnectionEnded
	default:
	}
	if ctx.Err() != nil {
		return errors.New("the launcher's container is stopping; no generation starts")
	}
	return nil
}

// lookUpRecorded runs the installed helper's look-up of id with its reader configuration and a clean
// environment. It owns the helper: a stop, the end of the daemon connection or the container's own
// end cancels it, and every return comes after its one wait.
func (m *manager) lookUpRecorded(ctx context.Context, generation uint64, id string, mark startMark) (string, error) {
	if err := m.recordedEnded(ctx, generation, mark); err != nil {
		return "", err
	}
	helper := m.cfg.recordedHelper()
	if helper == "" {
		return "", fmt.Errorf("%w: this system has no installed session helper", errRecordedUnknown)
	}
	lookup, cancel := context.WithCancel(ctx)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-lookup.Done():
		case <-mark.stopped:
		case <-mark.connectionEnded:
		}
		cancel()
	}()
	defer func() {
		cancel()
		<-watched
	}()
	cmd := exec.Command(helper, recordedFlagCommand, "--store-dsn-file", m.cfg.recordedReaderDSN(), "--", id)
	cmd.Env = []string{"PATH=" + shimwire.LaunchStartupPath}
	cmd.Dir = "/"
	var stdout, stderr boundedBuffer
	stdout.limit, stderr.limit = recordedLookupOutput, recordedLookupOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = recordedLookupDrain
	start := cmd.Start
	if m.guard != nil {
		start = func() error {
			_, err := m.guard.start(cmd)
			return err
		}
	}
	if m.recordedLookupStarting != nil {
		m.recordedLookupStarting()
	}
	if err := start(); err != nil {
		return "", fmt.Errorf("%w: start the installed session helper: %v", errRecordedUnknown, err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-exited:
	case <-lookup.Done():
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		waitErr = <-exited
	}
	if m.guard != nil {
		m.guard.done(cmd.Process.Pid)
	}
	if err := m.recordedEnded(ctx, generation, mark); err != nil {
		return "", err
	}
	return recordedFlag(id, stdout.Bytes(), stderr.Bytes(), waitErr)
}

// recordedFlag reads the helper's answer: one selector line, or its refusal for a session the store
// holds only elsewhere. Anything else is unknown. Its diagnostics stay here.
func recordedFlag(id string, stdout, stderr []byte, waitErr error) (string, error) {
	elsewhere := []byte("the session store holds the omp session " + id + " only at ")
	if bytes.Contains(stderr, elsewhere) || bytes.Contains(stdout, elsewhere) {
		return "", errRecordedStoredElsewhere
	}
	if waitErr != nil {
		var exit *exec.ExitError
		if errors.As(waitErr, &exit) {
			return "", fmt.Errorf("%w: the installed session helper's %s exited with status %d", errRecordedUnknown, recordedFlagCommand, exit.ExitCode())
		}
		return "", fmt.Errorf("%w: wait for the installed session helper: %v", errRecordedUnknown, waitErr)
	}
	switch line := string(stdout); line {
	case shimwire.SelectorResume + "\n", shimwire.SelectorSessionID + "\n", shimwire.SelectorResume, shimwire.SelectorSessionID:
		return strings.TrimSuffix(line, "\n"), nil
	}
	return "", fmt.Errorf("%w: the installed session helper's %s printed no single selector", errRecordedUnknown, recordedFlagCommand)
}

// boundedBuffer keeps the first limit bytes written to it and drops the rest.
type boundedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}
