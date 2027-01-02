package hooks

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentsession"
)

const codexDispatchNote = "This Codex session reaches Dispatch through the `dispatch` tool of the `envoy` MCP server, not a shell command: Codex puts no plugin command on the shell's PATH, and its sandbox keeps shell commands off the network. Wherever a skill shows `dispatch <command> <flags>`, call the `dispatch` tool with `args` set to the words after `dispatch`, as a list, and `stdin` set to what the command would read on standard input (a here-document's text). It runs the same command, as this session, and answers with what the command prints and its exit code."
const noTranscriptNote = "This Codex session keeps no transcript (a fork such as /side or /btw, or an ephemeral session), so the Envoy plugin does not register it with Envoy: it receives no Envoy messages and does not show on Dispatch's Agents page. Its `dispatch` tool works, acting as this session."

const uuidShape = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`

var rolloutName = regexp.MustCompile(`^rollout-(\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2})-(` + uuidShape + `)(?:_` + uuidShape + `)?\.jsonl(?:\.zst)?$`)
var threadSegment = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

type codexStart struct {
	event
	Transcript *string `json:"transcript_path"`
	Source     *string `json:"source"`
}

type codexTurn struct {
	event
	Transcript *string `json:"transcript_path"`
	Turn       string  `json:"turn_id"`
	ToolUse    *string `json:"tool_use_id"`
	Agent      string  `json:"agent_id"`
}

type codexRecord struct {
	Executable *string `json:"codex_executable"`
	Home       string  `json:"codex_home"`
	Started    *string `json:"codex_started"`
	Cwd        string  `json:"cwd"`
	Session    string  `json:"session_id"`
	Source     *string `json:"source"`
	Transcript string  `json:"transcript_path"`
	Generation string  `json:"generation,omitempty"`
}

func codexRecordFile(base string, pid int) string {
	return filepath.Join(base, "codex-sessions", strconv.Itoa(pid)+".json")
}

func sharedCodexRecord(base string, pid int, thread string) string {
	if !threadSegment.MatchString(thread) {
		return ""
	}
	return filepath.Join(base, "codex-sessions", strconv.Itoa(pid), thread+".json")
}

func codexEnded(base string, pid int, session string) string {
	return filepath.Join(base, "codex-sessions", strconv.Itoa(pid)+"."+encodedSegment(session)+".ended")
}
func generationEnded(file, generation string) string {
	return file + "." + hex.EncodeToString([]byte(generation)) + ".ended"
}
func codexHostRecords(base, session string) string {
	return filepath.Join(base, "codex-host-records", session+".jsonl")
}

func readCodexRecord(file string) codexRecord {
	var record codexRecord
	if file == "" || readJSON(file, &record) != nil || record.Session == "" || record.Home == "" || record.Cwd == "" {
		return codexRecord{}
	}
	return record
}

func (h hook) codexSessionStart(ctx context.Context) error {
	input, err := decodeInput[codexStart](h.in)
	if err != nil {
		return err
	}
	if err := requireSession(input.Session); err != nil {
		return err
	}
	if input.Cwd == "" {
		return errors.New("invalid hook input: cwd must be a non-empty string")
	}
	base := h.pluginData()
	if base == "" {
		h.warn("PLUGIN_DATA is unset, so this session's id was not recorded")
	} else if input.Transcript == nil {
		if err := writeText(h.out, noTranscriptNote+"\n\n"); err != nil {
			return err
		}
	} else if err := h.recordCodexStart(ctx, base, input); err != nil {
		h.warn("could not record the session id — %v", err)
	}
	return h.printOpenAsks(ctx, h.resolvedSession(input.Session), input.Cwd, true)
}

func (h hook) recordCodexStart(ctx context.Context, base string, input codexStart) error {
	pid := h.harnessPID(ctx)
	started := processStarted(ctx, pid)
	if started == "" {
		return fmt.Errorf("the start of codex process %d cannot be read", pid)
	}
	home := first(h.env("CODEX_HOME"), filepath.Join(h.home(), ".codex"))
	exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	args := processArguments(ctx, pid)
	if len(args) == 0 {
		return fmt.Errorf("the arguments of codex process %d cannot be read", pid)
	}
	if exe == "" && filepath.IsAbs(args[0]) {
		exe = args[0]
	}
	record := codexRecord{Session: input.Session, Transcript: *input.Transcript, Home: home, Cwd: input.Cwd, Source: input.Source, Executable: nullable(exe), Started: &started}
	if err := h.codexSources(ctx, record); err != nil {
		h.warn("could not record from which sessions this transcript comes — %v", err)
	}
	if err := pruneCodex(ctx, base); err != nil {
		h.warn("could not prune old session records — %v", err)
	}
	subcommand := codexSubcommand(args[1:])
	if subcommand != "app-server" && subcommand != "agents" {
		return h.serveCodexRecord(ctx, base, pid, record)
	}
	file := sharedCodexRecord(base, pid, record.Session)
	if file == "" {
		return errors.New("Codex supplied an invalid thread id")
	}
	unlock, err := lockFile(ctx, file+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	if record.Source != nil && *record.Source == "compact" {
		prior := readCodexRecord(file)
		if prior.Started != nil && *prior.Started == started && prior.Generation != "" {
			if _, err := os.Stat(generationEnded(file, prior.Generation)); errors.Is(err, os.ErrNotExist) {
				record.Generation = prior.Generation
			}
		}
	}
	if record.Generation == "" {
		if err := h.discardOldStatuses(ctx, base, record.Session); err != nil {
			return err
		}
		record.Generation = uuid.NewString()
	}
	return writeState(file, record)
}

func (h hook) serveCodexRecord(ctx context.Context, base string, pid int, record codexRecord) error {
	path := codexRecordFile(base, pid)
	unlock, err := lockFile(ctx, path+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	return h.writeCodexRecord(ctx, base, pid, record)
}

func (h hook) writeCodexRecord(ctx context.Context, base string, pid int, record codexRecord) error {
	file := codexRecordFile(base, pid)
	handoff := handoffFile(base, pid)
	previous := readCodexRecord(file)
	prior := readHandoff(handoff)
	if previous.Session != record.Session {
		if err := h.discardOldStatuses(ctx, base, record.Session); err != nil {
			return err
		}
		if previous.Session != "" && previous.Started != nil && record.Started != nil && *previous.Started == *record.Started {
			if err := markLeft(base, record.Session, previous.Session); err != nil {
				return err
			}
		}
	}
	if err := removeFile(codexEnded(base, pid, record.Session)); err != nil {
		return err
	}
	if err := writeState(file, record); err != nil {
		return err
	}
	fork := record.Source != nil && *record.Source == "fork" && prior != "" && findCodexAncestor(ctx, record.Home, record.Transcript, prior)
	return writeHandoff(handoff, record.Session, prior, fork)
}

func (h hook) codexSessionEnd(ctx context.Context) error {
	input, err := decodeInput[event](h.in)
	if err != nil {
		return err
	}
	if err := requireSession(input.Session); err != nil {
		return err
	}
	base := h.pluginData()
	if base == "" {
		return nil
	}
	pid := h.harnessPID(ctx)
	own := codexRecordFile(base, pid)
	shared := sharedCodexRecord(base, pid, input.Session)
	for _, file := range []string{own, shared} {
		if readCodexRecord(file).Session == "" {
			continue
		}
		unlock, err := lockFile(ctx, file+".lock")
		if err != nil {
			return err
		}
		record := readCodexRecord(file)
		started := processStarted(ctx, pid)
		if started != "" && record.Started != nil && *record.Started == started {
			if file == own {
				if err = createMarker(codexEnded(base, pid, input.Session)); err == nil {
					now := time.Now()
					err = os.Chtimes(own, now, now)
				}
			} else if record.Session == input.Session && record.Generation != "" {
				err = createMarker(generationEnded(file, record.Generation))
			}
		}
		unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

func rootCodexEvent(input codexTurn) bool {
	if input.Agent != "" || input.Transcript == nil {
		return false
	}
	parts := rolloutName.FindStringSubmatch(filepath.Base(*input.Transcript))
	if len(parts) != 3 || !strings.EqualFold(parts[2], input.Session) {
		return false
	}
	_, err := time.Parse("2006-01-02T15-04-05", parts[1])
	return err == nil
}

func (h hook) codexPrompt(ctx context.Context) error {
	input, err := decodeInput[codexTurn](h.in)
	if err != nil {
		return err
	}
	if err := requireSession(input.Session); err != nil {
		return err
	}
	if input.Turn == "" || input.Cwd == "" {
		return errors.New("invalid hook input: cwd and turn_id are required")
	}
	base := h.pluginData()
	if base == "" || !rootCodexEvent(input) {
		return nil
	}
	if err := h.returnToCodexThread(ctx, base, input); err != nil {
		h.warn("could not record that this Codex went back to the session — %v", err)
	}
	return h.drainCodexInbox(ctx, base, input, true)
}

func (h hook) returnToCodexThread(ctx context.Context, base string, input codexTurn) error {
	pid := h.harnessPID(ctx)
	file := codexRecordFile(base, pid)
	record := readCodexRecord(file)
	if record.Session == "" || record.Started == nil {
		return nil
	}
	if record.Session == input.Session && readHandoff(handoffFile(base, pid)) == record.Session {
		return nil
	}
	if *record.Started != processStarted(ctx, pid) {
		return nil
	}
	if record.Session != input.Session && !codexPersonTurn(ctx, *input.Transcript, input.Turn) {
		return nil
	}
	unlock, err := lockFile(ctx, file+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	current := readCodexRecord(file)
	if current.Session != record.Session || current.Started == nil || *current.Started != *record.Started {
		return nil
	}
	if record.Session != input.Session {
		resume := "resume"
		record.Cwd, record.Session, record.Transcript, record.Source = input.Cwd, input.Session, *input.Transcript, &resume
	}
	return h.writeCodexRecord(ctx, base, pid, record)
}

func (h hook) codexTool(ctx context.Context) error {
	input, err := decodeInput[codexTurn](h.in)
	if err != nil {
		return err
	}
	if err := requireSession(input.Session); err != nil {
		return err
	}
	base := h.pluginData()
	if base == "" || !rootCodexEvent(input) {
		return nil
	}
	if h.env("CODEX_HOME") != "" && h.env("LEGION_CODEX_THREAD_FILE") != "" {
		return nil
	}
	return h.drainCodexInbox(ctx, base, input, false)
}

func processArguments(ctx context.Context, pid int) []string {
	if bytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil && len(bytes) > 0 {
		return strings.Split(strings.TrimRight(string(bytes), "\x00"), "\x00")
	}
	if data, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "args=").Output(); err == nil {
		return strings.Fields(string(data))
	}
	return nil
}

func codexSubcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		}
		if !strings.HasPrefix(arg, "-") {
			return arg
		}
		switch arg {
		case "-c", "--config", "--enable", "--disable", "--remote", "--remote-auth-token-env", "-i", "--image", "-m", "--model", "--local-provider", "-p", "--profile", "-s", "--sandbox", "-a", "--ask-for-approval", "-C", "--cd", "--add-dir":
			i++
		}
	}
	return ""
}

func pruneCodex(ctx context.Context, base string) error {
	for _, name := range []string{"codex-sessions", "codex-servers"} {
		dir := filepath.Join(base, name)
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			prefix, _, _ := strings.Cut(entry.Name(), ".")
			pid, err := strconv.Atoi(prefix)
			if err != nil || pid <= 0 || processExists(pid) {
				continue
			}
			if entry.Name() != prefix && !strings.HasSuffix(entry.Name(), ".json") && !strings.HasSuffix(entry.Name(), ".ended") {
				continue
			}
			if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

var ownerJSON = regexp.MustCompile(`^\d+\.json$`)

func (h hook) codexToolSettings(ctx context.Context) (hook, bool) {
	base, root := h.pluginData(), h.env("PLUGIN_ROOT")
	if base == "" || root == "" {
		return h, false
	}
	var manifest struct {
		Servers map[string]struct {
			Env []string `json:"env_vars"`
		} `json:"mcpServers"`
	}
	if readJSON(filepath.Join(root, ".codex-plugin", "plugin.json"), &manifest) != nil || manifest.Servers["envoy"].Env == nil {
		return h, false
	}
	keys := append([]string{"HOME"}, manifest.Servers["envoy"].Env...)
	settings := make([]*string, 0, len(keys))
	env := make(map[string]string, len(keys))
	for _, key := range keys {
		value, ok := h.lookup(key)
		if !ok {
			settings = append(settings, nil)
			continue
		}
		settings = append(settings, &value)
		env[key] = value
	}
	encoded, err := jsonBytes(settings)
	if err != nil {
		return h, false
	}
	wanted := digest(string(encoded))
	pid := h.harnessPID(ctx)
	dir := filepath.Join(base, "codex-servers", strconv.Itoa(pid))
	for _, name := range listInbox(dir) {
		if !ownerJSON.MatchString(name) {
			continue
		}
		var row struct {
			PID      int     `json:"pid"`
			Started  *string `json:"started"`
			Standby  bool    `json:"standby"`
			Received struct {
				Settings string            `json:"settings"`
				Defaults map[string]string `json:"defaults"`
			} `json:"received"`
		}
		if readJSON(filepath.Join(dir, name), &row) != nil || row.Standby || row.Received.Settings != wanted || !processExists(row.PID) {
			continue
		}
		if row.Started != nil && notedProcessEnded(ctx, hookProcess{PID: row.PID, Started: *row.Started}) {
			continue
		}
		for _, key := range []string{"PATH", "USER", "TMPDIR", "TEMP", "TMP", "LANG", "LC_ALL"} {
			if value, ok := row.Received.Defaults[key]; ok {
				env[key] = value
			}
		}
		for _, key := range []string{"AGENT_SECRETS_DEVICE_LOGIN_FILE", "AGENT_SECRETS_KEY_DIR", "AGENT_SECRETS_MACHINE_TOKEN_FILE", "AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE", "AGENT_SECRETS_SIGNIN_DIR", "CIPHER_TOKEN_FILE", "DISPATCH_BROKER_DPOP_KEY_FILE", "DISPATCH_BROKER_TOKEN_FILE", "DISPATCH_STATE_DIR", "DISPATCH_TOKEN_FILE", "ENVOY_TOKEN_FILE", "HOME", "NODE_EXTRA_CA_CERTS", "SSL_CERT_DIR", "SSL_CERT_FILE", "XDG_STATE_HOME"} {
			if value := strings.TrimSpace(env[key]); value != "" && !filepath.IsAbs(value) {
				return h, false
			}
		}
		h.lookup = func(key string) (string, bool) { value, ok := env[key]; return value, ok }
		return h, true
	}
	return h, false
}

func threadUUID(value string) bool { _, ok := agentsession.SessionID(value); return ok }
