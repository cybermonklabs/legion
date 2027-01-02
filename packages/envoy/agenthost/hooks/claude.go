package hooks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agenthost/title"
	"github.com/sjawhar/envoy/agentsession"
)

type titleInput struct {
	event
	Title *string `json:"session_title"`
}

type claudeStartInput struct {
	titleInput
	Source     string `json:"source"`
	Transcript string `json:"transcript_path"`
}

func (h hook) claudeOpenAsks(ctx context.Context) error {
	input, err := decodeInput[claudeStartInput](h.in)
	if err != nil {
		return err
	}
	if err := requireSession(input.Session); err != nil {
		return err
	}
	previous, err := h.claudeHandoff(ctx, input)
	if err != nil {
		h.warn("could not record the session id — %v", err)
	}
	if input.Transcript != "" {
		if err := h.claudeSources(ctx, input, previous); err != nil {
			h.warn("could not record from which sessions this transcript comes — %v", err)
		}
	}
	if file := h.env("CLAUDE_ENV_FILE"); file != "" {
		if err := h.claudeExport(ctx, file, input.Session); err != nil {
			return err
		}
	}
	if err := h.recordTitle(input.titleInput); err != nil {
		h.warn("could not record the session title — %v", err)
	}
	return h.printOpenAsks(ctx, input.Session, h.directory(input.Cwd), false)
}

func handoffFile(data string, pid int) string {
	return filepath.Join(data, "sessions", strconv.Itoa(pid), "session-id")
}

func readHandoff(path string) string {
	data, _ := readLimited(path)
	return strings.TrimSpace(string(data))
}

func writeHandoff(path, session, prior string, fork bool) error {
	if session != prior {
		ancestry := filepath.Join(filepath.Dir(path), "forked-from")
		if fork && prior != "" {
			existing, _ := readLimited(ancestry)
			parents := []string{session, prior}
			head, tail, found := strings.Cut(strings.TrimSpace(string(existing)), "\n")
			if found && head == prior {
				parents = append(parents, tail)
			}
			if err := writeAtomic(ancestry, []byte(strings.Join(parents, "\n")+"\n")); err != nil {
				return err
			}
		} else if err := removeFile(ancestry); err != nil {
			return err
		}
	}
	return writeAtomic(path, []byte(strings.TrimSpace(session)+"\n"))
}

func markLeft(data, session, prior string) error {
	return writeAtomic(filepath.Join(data, "roles", encodedSegment(session)+".left"), []byte(prior+"\n"))
}

func (h hook) claudeHandoff(ctx context.Context, input claudeStartInput) (string, error) {
	data := h.pluginData()
	if data == "" {
		return "", nil
	}
	file := handoffFile(data, h.harnessPID(ctx))
	unlock, err := lockFile(ctx, file+".lock")
	if err != nil {
		return "", err
	}
	defer unlock()
	prior := readHandoff(file)
	switch input.Source {
	case "clear":
		if prior != "" && prior != input.Session {
			if err := markLeft(data, input.Session, prior); err != nil {
				h.warn("could not record which session replaces which — %v", err)
			}
		}
	case "resume":
		roles := filepath.Join(data, "roles")
		notes, _ := os.ReadDir(roles)
		for _, note := range notes {
			if ctx.Err() != nil {
				break
			}
			if !strings.HasSuffix(note.Name(), ".left") {
				continue
			}
			path := filepath.Join(roles, note.Name())
			if readHandoff(path) == input.Session {
				_ = removeFile(path)
			}
		}
	}
	return prior, writeHandoff(file, input.Session, prior, input.Source == "fork")
}

func (h hook) claudeExport(ctx context.Context, path, session string) error {
	unlock, err := lockFile(ctx, path+".envoy.lock")
	if err != nil {
		return err
	}
	defer unlock()
	data, err := readLimited(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	original := string(data)
	text := original
	pathSetting, err := h.configFile()
	if err != nil {
		pathSetting = ""
	}
	appendLine := func(line string) {
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		text += line + "\n"
	}
	appendOnce := func(line string) {
		for field := range strings.SplitSeq(text, "\n") {
			if field == line {
				return
			}
		}
		appendLine(line)
	}
	appendOnce("export DISPATCH_HOST=claude")
	if pathSetting != "" {
		appendOnce("export ENVOY_CONFIG_FILE=" + shellQuote(pathSetting))
	}
	if state := h.env("LEGION_STATE_DIR"); state != "" {
		if chain := h.jjAttribution(ctx, session, state); chain != "" {
			line := "export JJ_CONFIG=" + shellQuote(chain)
			current := strings.Split(text, "\n")
			found := false
			for i, existing := range current {
				if strings.HasPrefix(existing, "export JJ_CONFIG=") {
					current[i] = line
					found = true
					break
				}
			}
			if found {
				text = strings.Join(current, "\n")
			} else {
				appendLine(line)
			}
		}
	}
	if text == original {
		return nil
	}
	return writeAtomic(path, []byte(text))
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }

func (h hook) recordTitle(input titleInput) error {
	base := h.pluginData()
	if base == "" {
		return nil
	}
	path := title.ChosenFile(base, input.Session)
	if input.Title == nil || strings.TrimSpace(*input.Title) == "" {
		return removeFile(path)
	}
	return writeAtomic(path, []byte(*input.Title+"\n"))
}

func (h hook) sessionTitle(context.Context) error {
	input, err := decodeInput[titleInput](h.in)
	if err != nil {
		return err
	}
	if err := requireSession(input.Session); err != nil {
		return err
	}
	return h.recordTitle(input)
}

func (h hook) promptNotice(context.Context) error {
	input, err := decodeInput[event](h.in)
	if err != nil {
		return err
	}
	if err := requireSession(input.Session); err != nil {
		return err
	}
	if input.Name != "UserPromptSubmit" {
		return errors.New("invalid hook input: hook_event_name must be UserPromptSubmit")
	}
	base := h.pluginData()
	if base == "" {
		return nil
	}
	path := filepath.Join(base, "notices", encodedSegment(input.Session)+".txt")
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var retries, pending []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, filepath.Base(path)+"=") {
			continue
		}
		switch {
		case strings.HasSuffix(name, ".retry"):
			retries = append(retries, filepath.Join(filepath.Dir(path), name))
		case strings.HasSuffix(name, ".pending"):
			pending = append(pending, filepath.Join(filepath.Dir(path), name))
		}
	}
	for _, source := range append(append(retries, pending...), path) {
		suffix := "=" + strconv.Itoa(os.Getpid()) + "." + uuid.NewString()
		claim := path + suffix + ".claimed"
		if err := os.Rename(source, claim); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		body, err := readLimited(claim)
		if err == nil && len(body) != 0 {
			err = writeJSON(h.out, struct {
				Message string        `json:"systemMessage"`
				Output  scopedContext `json:"hookSpecificOutput"`
			}{string(body), scopedContext{Event: input.Name, Context: string(body)}})
		}
		if err != nil {
			return errors.Join(err, os.Rename(claim, path+suffix+".retry"))
		}
		if err := removeFile(claim); err != nil {
			return err
		}
		if len(body) > 0 {
			return nil
		}
	}
	return nil
}

func (h hook) dispatchFirst(ctx context.Context) error {
	input, err := decodeInput[event](h.in)
	if err != nil {
		return err
	}
	if input.Name != "SessionStart" && input.Name != "SubagentStart" {
		return errors.New("invalid hook input: hook_event_name must be SessionStart or SubagentStart")
	}
	d, err := h.dispatchSettings(h.directory(input.Cwd), input.Session)
	if err != nil || !d.enabled() {
		return nil
	}
	if _, err := d.resolveCommand(ctx); err != nil {
		return nil
	}
	root := h.env("CLAUDE_PLUGIN_ROOT")
	if h.host == agentsession.Codex {
		root = first(h.env("PLUGIN_ROOT"), root)
	}
	if root == "" {
		return errors.New("plugin root is unset; the host provides it to each plugin hook")
	}
	file := filepath.Join(root, "skills", "dispatch-first", "SKILL.md")
	data, err := readLimited(file)
	if err != nil {
		return fmt.Errorf("the dispatch-first skill %s could not be read: %w", file, err)
	}
	text := string(data)
	if rest, ok := strings.CutPrefix(text, "---\n"); ok {
		if _, body, ok := strings.Cut(rest, "\n---\n"); ok {
			text = body
		}
	}
	text = "<dispatch-first-skill>\nThis session has Dispatch, so the dispatch-first skill is loaded for it. Follow it.\n\n" + strings.TrimSpace(text) + "\n</dispatch-first-skill>"
	return h.context(input.Name, text)
}

func (h hook) noNativeAsk(ctx context.Context) error {
	input, err := decodeInput[struct {
		event
		Tool *string `json:"tool_name"`
	}](h.in)
	if err != nil {
		return err
	}
	if input.Tool == nil {
		return errors.New("invalid hook input: tool_name must be a string")
	}
	tool := *input.Tool
	if h.host == agentsession.ClaudeCode {
		if tool != "AskUserQuestion" {
			return nil
		}
	} else {
		switch tool {
		case "request_user_input", "request_user_input_async", "send_message_to_user_async":
		default:
			return nil
		}
		var ok bool
		h, ok = h.codexToolSettings(ctx)
		if !ok {
			return nil
		}
	}
	d, err := h.dispatchSettings(h.directory(input.Cwd), input.Session)
	if err != nil || !d.enabled() {
		return nil
	}
	d, err = d.resolveCommand(ctx)
	if err != nil {
		return nil
	}
	if h.host == agentsession.Codex && d.credential != nil {
		if _, err := d.request(ctx, "/api/v1/whoami", nil); err != nil {
			return nil
		}
	}
	instead := "ask the person with `dispatch ask` instead. If that cannot post the question, ask the person in your reply."
	if tool == "send_message_to_user_async" {
		instead = "ask the person with `dispatch ask` instead, and give an update with `dispatch comment`. If that cannot post it, write to the person in your reply."
	}
	type permission struct {
		Event    string `json:"hookEventName"`
		Decision string `json:"permissionDecision"`
		Reason   string `json:"permissionDecisionReason"`
	}
	return writeJSON(h.out, struct {
		Output permission `json:"hookSpecificOutput"`
	}{permission{"PreToolUse", "deny", tool + " is off because Dispatch is on in this directory: " + instead}})
}

func writeText(w io.Writer, text string) error {
	n, err := io.WriteString(w, text)
	if err == nil && n != len(text) {
		return io.ErrShortWrite
	}
	return err
}
