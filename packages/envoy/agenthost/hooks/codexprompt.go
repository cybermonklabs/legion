package hooks

import (
	"context"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

func init() {
	register(Duty{
		Name:  "prompt",
		Short: "Record a Codex session's return to its thread and show its waiting status lines (UserPromptSubmit)",
		Hosts: []Host{Codex},
		Run:   runCodexPrompt,
	})
}

var codexPromptInputSchema = []zodField{
	{Key: "session_id", Min: 1},
	{Key: "turn_id", Min: 1},
	{Key: "transcript_path", Nullable: true},
	{Key: "cwd", Min: 1},
	{Key: "agent_id", Optional: true},
}

type codexPrompt struct {
	cwd, pluginData, session, transcript, turn string
}

func runCodexPrompt(ctx context.Context, run *Invocation) int {
	prompt, err := run.ownPrompt()
	if err != nil {
		run.couldNot("read what Codex says about this prompt", err)
		return 0
	}
	if prompt == nil {
		return 0
	}
	if err := run.returnToThread(ctx, prompt); err != nil {
		run.couldNot("record that this Codex went back to the session", err)
	}
	if err := run.showStatusLines(ctx, prompt); err != nil {
		run.couldNot("show the session its waiting status lines", err)
	}
	return 0
}

func (r *Invocation) couldNot(what string, err error) {
	r.Err("envoy: could not " + what + " — " + r.Held.MessageFor(err) + "\n")
}

func (r *Invocation) ownPrompt() (*codexPrompt, error) {
	value, err := r.ParseInput()
	if err != nil {
		return nil, err
	}
	input, err := parseZodObject(value, codexPromptInputSchema)
	if err != nil {
		return nil, err
	}
	pluginData, ok := r.PluginDataDirectory(Codex)
	transcript, isString := optionalString(input, "transcript_path")
	if !ok || !isString {
		return nil, nil
	}
	session, _ := optionalString(input, "session_id")
	agentID, _ := input.Get("agent_id")
	if !isRootsHook(session, transcript, agentID) {
		return nil, nil
	}
	cwd, _ := optionalString(input, "cwd")
	turn, _ := optionalString(input, "turn_id")
	return &codexPrompt{cwd: cwd, pluginData: pluginData, session: session, transcript: transcript, turn: turn}, nil
}

func (r *Invocation) returnToThread(ctx context.Context, prompt *codexPrompt) error {
	pid := r.CodexProcessID()
	served, err := r.readServedCodexSession(prompt.pluginData, pid)
	if err != nil || served == nil {
		return err
	}
	record := served.Record
	hasBegun := record.SessionID == prompt.session
	if hasBegun && served.IsMoveOver {
		return nil
	}
	codex, err := r.processIdentity(ctx, pid)
	if err != nil {
		return err
	}
	if !recordOfProcess(record, codex.Started) {
		return nil
	}
	if !hasBegun {
		persons, err := r.isPersonsTurn(ctx, prompt.transcript, prompt.turn)
		if err != nil || !persons {
			return err
		}
		moved := *record
		resume := "resume"
		moved.Cwd = prompt.cwd
		moved.SessionID = prompt.session
		moved.Source = &resume
		moved.TranscriptPath = prompt.transcript
		record = &moved
	}
	return r.serveCodexSession(ctx, prompt.pluginData, pid, record)
}

func (r *Invocation) showStatusLines(ctx context.Context, prompt *codexPrompt) error {
	inbox := codexInboxDirectory(prompt.pluginData, prompt.session)
	id := kit.RandomUUID()
	var processes hookProcessIdentities
	var processesErr error
	loaded := false
	turn := prompt.turn
	taken, err := r.takeInbox(ctx, inbox, true, hookContextMaxBytes, func(name string, _ inboxItem) (takeRelease, bool, error) {
		if !loaded {
			processes, processesErr = r.hookProcesses(ctx, prompt.pluginData, prompt.session)
			loaded = true
		}
		if processesErr != nil {
			return nil, false, processesErr
		}
		forget, err := noteHookTake(inbox, name, id, processes, &turn, nil)
		return forget, false, err
	}, nil)
	if err != nil || len(taken) == 0 {
		return err
	}
	if err := r.writeHookContext("UserPromptSubmit", inboxContext(takenItems(taken))); err != nil {
		for _, each := range taken {
			if retryErr := retryHookTake(inbox, each.name); retryErr != nil {
				r.couldNot("put a status line back", retryErr)
			}
		}
		return err
	}
	forgetShownLines(r, inbox, taken)
	return nil
}
