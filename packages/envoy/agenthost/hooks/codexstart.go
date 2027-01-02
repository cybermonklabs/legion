package hooks

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/agenthost/hooks/dispatchsettings"
	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

const (
	sessionStartHookTimeout = 20000 * time.Millisecond
	sessionEndHookTimeout   = 3000 * time.Millisecond
	hookStartMargin         = 1000 * time.Millisecond
	hookWrites              = 500 * time.Millisecond
	codexOpenAsksTimeout    = 3000 * time.Millisecond
	afterReads              = hookWrites + sharedRecordTimeout + codexOpenAsksTimeout
	codexHooksUserAgent     = "codex-envoy-hooks/1.0.0"
)

const codexDispatchNote = "This Codex session reaches Dispatch through the `dispatch` tool of the `envoy` MCP server, not a shell command: Codex puts no plugin command on the shell's PATH, and its sandbox keeps shell commands off the network. Wherever a skill shows `dispatch <command> <flags>`, call the `dispatch` tool with `args` set to the words after `dispatch`, as a list, and `stdin` set to what the command would read on standard input (a here-document's text). It runs the same command, as this session, and answers with what the command prints and its exit code."

const noTranscriptNote = "This Codex session keeps no transcript (a fork such as /side or /btw, or an ephemeral session), so the Envoy plugin does not register it with Envoy: it receives no Envoy messages and does not show on Dispatch's Agents page. Its `dispatch` tool works, acting as this session."

var codexStartInputSchema = []zodField{
	{Key: "session_id", Min: 1},
	{Key: "transcript_path", Optional: true, Nullable: true},
	{Key: "cwd", Min: 1},
	{Key: "source", Optional: true, Nullable: true},
}

type codexStartInput struct {
	SessionID      string
	TranscriptPath *string
	Cwd            string
	Source         *string
}

func optionalText(object kit.Object, key string) *string {
	if text, ok := optionalString(object, key); ok {
		return &text
	}
	return nil
}

func parseCodexStartInput(value any) (*codexStartInput, error) {
	object, err := parseZodObject(value, codexStartInputSchema)
	if err != nil {
		return nil, err
	}
	input := &codexStartInput{TranscriptPath: optionalText(object, "transcript_path"), Source: optionalText(object, "source")}
	input.SessionID, _ = optionalString(object, "session_id")
	input.Cwd, _ = optionalString(object, "cwd")
	return input, nil
}

func hookDeadline(timeout time.Duration) time.Duration { return timeout - hookStartMargin }

func (r *Invocation) timeLeft(deadline time.Duration) time.Duration {
	left := (deadline - r.SinceStart()).Truncate(time.Millisecond)
	if left < 0 {
		return 0
	}
	return left
}

func (r *Invocation) codexCrash(err error) int {
	r.ErrRaw("envoy: codex-hook: " + kit.MessageFor(err) + "\n")
	return 0
}

func codexSessionStart(ctx context.Context, run *Invocation) int {
	value, err := run.ParseInput()
	if err != nil {
		return run.codexCrash(err)
	}
	input, err := parseCodexStartInput(value)
	if err != nil {
		return run.codexCrash(err)
	}
	deadline := hookDeadline(sessionStartHookTimeout)
	if pd, ok := run.PluginDataDirectory(Codex); !ok {
		run.ErrRaw("envoy: PLUGIN_DATA is unset, so this session's id was not recorded\n")
	} else {
		pid := run.CodexProcessID()
		if err := pruneCodexSessionRecords(pd); err != nil {
			run.ErrRaw("envoy: could not prune old session records — " + kit.MessageFor(err) + "\n")
		}
		if err := run.recordCodexSession(ctx, pd, pid, input, deadline); err != nil {
			run.ErrRaw("envoy: could not record the session id — " + kit.MessageFor(err) + "\n")
		}
	}
	run.codexDispatchTail(ctx, input, deadline)
	return 0
}

func (r *Invocation) recordCodexSession(ctx context.Context, pd string, pid int, input *codexStartInput, deadline time.Duration) error {
	readMs := func() time.Duration { return r.timeLeft(deadline) - afterReads }
	started, failure := r.ProcessStarted(ctx, pid, readMs())
	if input.TranscriptPath == nil {
		r.OutRaw(noTranscriptNote + "\n\n")
		return nil
	}
	if started == "" {
		r.ErrRaw("envoy: this session was not recorded, because the start of codex process " + itoa(pid) + " cannot be read (" + failure + "); it gets no Envoy messages\n")
		return nil
	}
	home := r.codexHome()
	r.keepCodexSources(*input.TranscriptPath, input, home, readMs())
	record := &codexSessionRecord{
		CodexExecutable: codexExecutable(pid),
		CodexHome:       home,
		CodexStarted:    &started,
		Cwd:             input.Cwd,
		SessionID:       input.SessionID,
		Source:          input.Source,
		TranscriptPath:  *input.TranscriptPath,
	}
	shared, argsFailure := r.sharedAppServer(ctx, pid, readMs())
	if argsFailure != "" {
		r.ErrRaw("envoy: this session was not recorded, because the arguments of codex process " + itoa(pid) + " cannot be read (" + argsFailure + "); it gets no Envoy messages\n")
		return nil
	}
	if !shared {
		return r.serveCodexSession(ctx, pd, pid, record)
	}
	file, err := sharedCodexRecordFile(pd, pid, input.SessionID)
	if err != nil {
		return err
	}
	generation, loaded := "", false
	if input.Source != nil && *input.Source == "compact" {
		if generation, loaded, err = loadedSharedCodexGeneration(file, started); err != nil {
			return err
		}
	}
	if !loaded {
		if err := r.discardStatusLines(ctx, codexInboxDirectory(pd, input.SessionID)); err != nil {
			return err
		}
		generation = kit.RandomUUID()
	}
	record.Generation = &generation
	gate := time.Now().Add(sharedRecordTimeout)
	err = r.withSharedCodexMutation(ctx, sharedCodexMutationDirectory(pd, pid, started), gate, func() error {
		return writeCodexSessionRecord(file, record)
	})
	if errors.Is(err, errMutationGate) {
		r.ErrRaw("envoy: this thread was not recorded because the shared-record gate was not acquired within 3000 ms. It gets no Envoy messages.\n")
		return nil
	}
	if err != nil {
		return err
	}
	servers := codexServersDirectory(pd, pid)
	owner, err := acceptingCodexOwner(servers, r.deadlineProbe(ctx, readMs))
	if err != nil {
		return err
	}
	if owner != nil {
		return nil
	}
	if err := r.spawnCodexEnvoyStandby(pd, pid, started, codexStandbyLogFile(servers)); err != nil {
		var start *standbyStartError
		if !errors.As(err, &start) {
			return err
		}
		r.ErrRaw("envoy: could not start the Codex Envoy standby — " + start.message + "\n")
	}
	return nil
}

func (r *Invocation) codexDispatchTail(ctx context.Context, input *codexStartInput, deadline time.Duration) {
	chosen := dispatchsettings.SessionConfigFile(string(Codex), r.SettingsEnv())
	session := input.SessionID
	if pod, ok := r.podSession(); ok {
		session = pod
	}
	commandKept := false
	result := dispatchsettings.Resolve(ctx, chosen, r.SettingsEnv(), dispatchsettings.Options{
		Cwd:     input.Cwd,
		Session: session,
		Commands: func() dispatchsettings.CommandMode {
			if r.timeLeft(deadline) >= dispatchsettings.CommandTimeout(r.SettingsEnv())+codexOpenAsksTimeout {
				return dispatchsettings.RunCommands
			}
			commandKept = true
			return dispatchsettings.KeepCommands
		},
		Held:   &r.Held,
		Stderr: r.Stderr,
	})
	for _, warning := range result.Warnings {
		r.OutRaw("envoy: " + warning + "\n")
	}
	dispatch := result.Dispatch
	if !dispatch.Enabled {
		if dispatch.Error != nil {
			why := ""
			if commandKept {
				why = " (too little of this hook's time was left to run a command)"
			}
			r.OutRaw("Dispatch authored-ask summary unavailable" + why + ": " + *dispatch.Error + "\n")
		}
		return
	}
	r.OutRaw(codexDispatchNote + "\n\n")
	asksMs := min(codexOpenAsksTimeout, r.timeLeft(deadline))
	if asksMs == 0 {
		r.OutRaw("Dispatch authored-ask summary unavailable: this hook's time ran out before it could read the open asks\n")
		return
	}
	var read OpenAsksRead
	if dispatch.Broker != nil && dispatch.Broker.DeviceLogin {
		read = r.codexOpenAsksFromReader(ctx, session, input.Cwd, dispatch.URL, asksMs)
	} else {
		read = ReadOpenAsks(ctx, r, dispatch, session, asksMs, codexHooksUserAgent)
	}
	if read.Reason != "" {
		r.OutRaw("Dispatch authored-ask summary unavailable: " + read.Reason + "\n")
		return
	}
	base := dispatch.URL
	if dispatch.PublicURL != nil {
		base = *dispatch.PublicURL
	}
	summary, err := FormatOpenAsksSummary(read.Snapshot, base, read.AsOf)
	if err != nil {
		r.codexCrash(err)
		return
	}
	r.OutRaw("Dispatch authored-ask summary:\n" + summary + "\n")
}

func (r *Invocation) codexOpenAsksFromReader(ctx context.Context, session, cwd, dispatchURL string, wait time.Duration) OpenAsksRead {
	outcome, reason := AwaitReader(ctx, r, ReaderRequest{
		Session:     session,
		Cwd:         cwd,
		DispatchURL: dispatchURL,
		What:        DeviceLoginRead,
		DeviceLogin: true,
		By:          r.SinceStart() + wait,
		Since:       time.Now(),
		OpenAsks:    true,
	})
	if outcome == nil {
		return OpenAsksRead{Reason: reason}
	}
	read := outcome.OpenAsks
	if read == nil {
		return OpenAsksRead{Reason: "the process that reads with this machine's device login read no open asks"}
	}
	if read.Failure != nil {
		return OpenAsksRead{Reason: *read.Failure}
	}
	return OpenAsksRead{Snapshot: read.Snapshot, AsOf: read.AsOf}
}

func itoa(n int) string { return kit.FormatJSNumber(float64(n)) }
