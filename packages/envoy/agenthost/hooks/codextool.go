package hooks

import (
	"context"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

func init() {
	register(Duty{
		Name:  "tool",
		Short: "Give a Codex session the messages that wait for it after a tool step (PostToolUse)",
		Hosts: []Host{Codex},
		Run:   runCodexTool,
	})
}

func runCodexTool(ctx context.Context, run *Invocation) int {
	code, err := run.postToolUse(ctx)
	if err != nil {
		run.Err("envoy: codex-tool-hook: " + err.Error() + "\n")
	}
	return code
}

type toolUse struct {
	pluginData string
	session    string
	turn       *string
	toolUse    *string
}

func (r *Invocation) toolUseInput() (*toolUse, error) {
	value, err := r.ParseInput()
	if err != nil {
		return nil, err
	}
	input, ok := value.(kit.Object)
	if !ok {
		return nil, nil
	}
	sessionValue, present := input.Get("session_id")
	if !present {
		return nil, nil
	}
	session, isString := sessionValue.(string)
	pluginData, configured := r.PluginDataDirectory(Codex)
	if !isString || session == "" || !configured {
		return nil, nil
	}
	rollout, isRollout := jsGet(input, "transcript_path").(string)
	if !isRollout || !isRootsHook(session, rollout, jsGet(input, "agent_id")) {
		return nil, nil
	}
	use := &toolUse{pluginData: pluginData, session: session}
	if turn, ok := jsGet(input, "turn_id").(string); ok {
		use.turn = &turn
	}
	if id, ok := jsGet(input, "tool_use_id").(string); ok {
		use.toolUse = &id
	}
	return use, nil
}

func (r *Invocation) postToolUse(ctx context.Context) (int, error) {
	use, err := r.toolUseInput()
	if err != nil || use == nil {
		return 0, err
	}
	session := use.session
	parent, err := r.managedParent(session)
	if err != nil {
		return 0, err
	}
	inbox := codexInboxDirectory(use.pluginData, session)
	reservation := kit.RandomUUID()
	isAccepted := func(item inboxItem) bool {
		id := item.field("dispatchMessageId")
		take := item.field("take")
		return id != kit.Undefined && jsStrictEqual(jsGet(take, "sessionId"), session) && jsStrictEqual(jsGet(take, "messageId"), id)
	}
	managed := func(item inboxItem) bool { return parent != nil && isAccepted(item) }
	returnTake := func(name string, item inboxItem) error {
		if managed(item) {
			return r.returnCodexHookTake(parent, inbox, name, reservation)
		}
		return retryHookTake(inbox, name)
	}
	var processes hookProcessIdentities
	var processesErr error
	loaded := false
	prepare := func(name string, item inboxItem) (takeRelease, bool, error) {
		release := func() error { return nil }
		if managed(item) {
			if use.turn == nil || *use.turn == "" {
				return nil, true, nil
			}
			reserved, err := r.prepareCodexHookNews(parent, inbox, name, jsString(item.field("dispatchMessageId")), *use.turn, reservation)
			if err != nil {
				return nil, false, err
			}
			if !reserved {
				return nil, true, nil
			}
			release = func() error { return r.releaseCodexHookTake(parent, inbox, name, reservation) }
		}
		if !loaded {
			processes, processesErr = r.hookProcesses(ctx, use.pluginData, session)
			loaded = true
		}
		if processesErr != nil {
			if err := release(); err != nil {
				return nil, false, err
			}
			return nil, false, processesErr
		}
		forget, err := noteHookTake(inbox, name, reservation, processes, use.turn, use.toolUse)
		if err != nil {
			if releaseErr := release(); releaseErr != nil {
				return nil, false, releaseErr
			}
			return nil, false, err
		}
		return func() error {
			if err := forget(); err != nil {
				return err
			}
			return release()
		}, false, nil
	}
	taken, err := r.takeInbox(ctx, inbox, false, hookContextMaxBytes, prepare, returnTake)
	if err != nil || len(taken) == 0 {
		return 0, err
	}
	requeue := func() {
		failed := false
		for _, each := range taken {
			if returnTake(each.name, each.item) != nil {
				failed = true
			}
		}
		if failed {
			r.Err("envoy: could not requeue or release the full Codex hook batch\n")
		}
	}
	additionalContext := inboxContext(takenItems(taken))
	var updateMark *string
	if parent != nil {
		if updateMark, err = readUpdateAnsweredMark(parent.UpdateDirectory); err != nil {
			requeue()
			return 0, err
		}
	}
	if err := r.writeHookContext("PostToolUse", additionalContext); err != nil {
		requeue()
		return 0, err
	}
	forgetShownLines(r, inbox, taken)
	if parent != nil {
		var entries []string
		for _, each := range taken {
			if isAccepted(each.item) {
				entries = append(entries, each.name)
			}
		}
		if len(entries) > 0 {
			if err := r.completeCodexHookOutput(parent, inbox, entries, codexHookContextDigest(additionalContext), reservation, updateMark); err != nil {
				requeue()
				return 1, err
			}
		}
	}
	takeSession := session
	if pod, ok := r.podSession(); ok {
		takeSession = pod
	}
	allStatus := true
	for _, each := range taken {
		if !each.item.isStatus() {
			allStatus = false
		}
		if managed(each.item) {
			continue
		}
		take := each.item.field("take")
		if jsNullish(take) {
			id := each.item.field("dispatchMessageId")
			if id == kit.Undefined {
				continue
			}
			take = kit.Object{{Key: "sessionId", Value: takeSession}, {Key: "messageId", Value: id}}
		}
		if err := recordCodexTake(use.pluginData, take); err != nil {
			r.Err("envoy: could not record a Codex hook take — Error: " + err.Error() + "\n")
		}
	}
	if allStatus {
		return 0, nil
	}
	if err := noteHookFinished(inbox, reservation, r.Now().UnixMilli()); err != nil {
		return 1, err
	}
	return 0, nil
}
