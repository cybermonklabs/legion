// Command omp-standin stands in for `omp --mode rpc` in the tmux runtime's real-tmux tests.
//
// It does, at boot, what the Legion plugin's Go-daemon client does: it reads its boot token from
// the file LEGION_BOOT_TOKEN_FILE names, registers with the daemon at LEGION_DAEMON_URL as the
// session it became (resuming the one --resume names, when given), and declares itself ready —
// with the request and response shapes of internal/claim, the ones the real daemon routes serve.
// Then it speaks OMP's RPC frames on stdin and stdout: negotiate_protocol, get_state, and a
// prompt, acknowledged and followed by one turn (agent_start, agent_end).
//
// It records what it was started with — its argv, the session, whether it resumed, and each
// --append-system-prompt value with the text Oh My Pi takes from it (systemPromptText) — in
// <cwd>/standin-<pid>.json once registered, renamed into place whole, for the test to read. A
// prompt whose message is "ignore SIGTERM" makes it ignore SIGTERM from then on: a process that
// will not end itself, so a stop has to fall back to killing its pane.
//
// Where LEGION_STANDIN_GATE_ARTIFACTS names a JSON object from issue key to its primary document's
// id, a root architect whose issue it names registers that document at version 1 in its first
// turn, as the Legion plugin's register_gate does: with a grant minted by its own registration's
// session and secret. Every other launch, and every launch with the variable unset, registers
// nothing.
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// gateArtifactsEnv names the optional issue-to-document file a root architect registers from.
const gateArtifactsEnv = "LEGION_STANDIN_GATE_ARTIFACTS"

// grantRequest, grantResponse and gateRegisterRequest are the daemon API's wire shapes
// (api.GrantRequest, api.GrantResponse and api.GateRegisterRequest), written out so this small
// stand-in does not link the whole API package.
type grantRequest struct {
	SessionID string `json:"sessionId"`
	Secret    string `json:"secret"`
	Tree      string `json:"tree"`
	Issue     string `json:"issue"`
}

type grantResponse struct {
	GrantID string `json:"grantId"`
}

type gateRegisterRequest struct {
	GrantID    string `json:"grantId"`
	Issue      string `json:"issue"`
	ArtifactID string `json:"artifactId"`
	Version    int    `json:"version"`
}

// Report is what the stand-in writes once registered. SystemPromptArgs are the
// --append-system-prompt values as its argv holds them, SystemPrompt the text it took from each,
// in the same order. Secret is the secret the daemon answered the registration with, which a
// driver presents beside SessionID to act as this session (a grant, a completion).
type Report struct {
	Pid              int      `json:"pid"`
	Argv             []string `json:"argv"`
	Mode             string   `json:"mode"`
	SystemPromptArgs []string `json:"systemPromptArgs"`
	SystemPrompt     []string `json:"systemPrompt"`
	Resumed          bool     `json:"resumed"`
	SessionID        string   `json:"sessionId"`
	SessionFile      string   `json:"sessionFile"`
	ClaimToken       string   `json:"claimToken"`
	Secret           string   `json:"secret"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "omp-standin:", err)
		os.Exit(1)
	}
}

func run() error {
	report := Report{Pid: os.Getpid(), Argv: os.Args}
	resume := ""
	for i := 1; i < len(os.Args); i++ {
		switch arg := os.Args[i]; {
		case strings.HasPrefix(arg, "--resume="):
			resume = strings.TrimPrefix(arg, "--resume=")
		case arg == "--mode" && i+1 < len(os.Args):
			i++
			report.Mode = os.Args[i]
		case arg == "--append-system-prompt" && i+1 < len(os.Args):
			i++
			report.SystemPromptArgs = append(report.SystemPromptArgs, os.Args[i])
			report.SystemPrompt = append(report.SystemPrompt, systemPromptText(os.Args[i]))
		}
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if resume != "" {
		id, err := os.ReadFile(resume)
		if err != nil {
			return fmt.Errorf("resume: %w", err)
		}
		report.Resumed, report.SessionID, report.SessionFile = true, strings.TrimSpace(string(id)), resume
	} else {
		raw := make([]byte, 8)
		if _, err := rand.Read(raw); err != nil {
			return err
		}
		report.SessionID = hex.EncodeToString(raw)
		report.SessionFile = filepath.Join(cwd, ".omp", "session-"+report.SessionID+".jsonl")
		if err := os.MkdirAll(filepath.Dir(report.SessionFile), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(report.SessionFile, []byte(report.SessionID+"\n"), 0o600); err != nil {
			return err
		}
	}

	token, err := os.ReadFile(os.Getenv("LEGION_BOOT_TOKEN_FILE"))
	if err != nil {
		return fmt.Errorf("read the boot token: %w", err)
	}
	daemon := os.Getenv("LEGION_DAEMON_URL")
	var registered claim.RegisterResponse
	pluginContract := 1
	if raw := os.Getenv("LEGION_STANDIN_PLUGIN_CONTRACT"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			return fmt.Errorf("parse LEGION_STANDIN_PLUGIN_CONTRACT: %w", err)
		}
		pluginContract = parsed
	}
	if err := post(daemon+"/legion/v1/claims/register", claim.RegisterRequest{
		BootToken:      strings.TrimSpace(string(token)),
		SessionID:      report.SessionID,
		OmpSessionFile: report.SessionFile,
		AgentID:        "omp-standin",
		PluginContract: pluginContract,
	}, &registered); err != nil {
		return err
	}
	report.ClaimToken, report.Secret = string(registered.ClaimToken), registered.Secret
	encoded, err := json.Marshal(report)
	if err != nil {
		return err
	}
	if err := writeWhole(filepath.Join(cwd, fmt.Sprintf("standin-%d.json", report.Pid)), encoded); err != nil {
		return err
	}
	if err := post(daemon+"/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: registered.ClaimToken,
		SessionID:  report.SessionID,
		Secret:     registered.Secret,
		Generation: registered.Generation,
	}, nil); err != nil {
		return err
	}
	var firstTurn func() error
	if path := os.Getenv(gateArtifactsEnv); path != "" && registered.Role == claim.RoleArchitect && registered.Issue == registered.Tree {
		firstTurn = func() error { return registerGate(daemon, path, report.SessionID, registered) }
	}
	return serve(os.Stdin, os.Stdout, firstTurn)
}

// registerGate registers registered's issue's document, when path names one, through the same
// grant and gate routes the plugin calls. The file is read at the turn, after the caller wrote it.
func registerGate(daemon, path, session string, registered claim.RegisterResponse) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", gateArtifactsEnv, err)
	}
	var documents map[string]string
	if err := json.Unmarshal(raw, &documents); err != nil {
		return fmt.Errorf("decode %s: %w", gateArtifactsEnv, err)
	}
	artifact := documents[registered.Issue]
	if artifact == "" {
		return nil
	}
	var grant grantResponse
	if err := post(daemon+"/legion/v1/grants", grantRequest{
		SessionID: session, Secret: registered.Secret, Tree: registered.Tree, Issue: registered.Issue,
	}, &grant); err != nil {
		return err
	}
	return post(daemon+"/legion/v1/gates/register", gateRegisterRequest{
		GrantID: grant.GrantID, Issue: registered.Issue, ArtifactID: artifact, Version: 1,
	}, nil)
}

// writeWhole writes data to a temporary file in path's directory and renames it over path, so a
// reader sees no file or the whole of it. os.WriteFile creates path before it writes a byte, and
// the test reads the report as soon as it exists: a read between the two parsed an empty or
// part-written report. The report is 0644, readable by every user: under a pane user the
// stand-in is that user and the test that reads the report is the daemon's. The temporary file
// is removed when any step fails.
func writeWhole(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	return nil
}

// systemPromptText is the text Oh My Pi 18.16.0 takes from one --append-system-prompt value: a
// value holding no newline names a file, whose contents are the text when it opens; a value it
// cannot open, and one holding a newline, is the text itself.
func systemPromptText(value string) string {
	if strings.Contains(value, "\n") {
		return value
	}
	if text, err := os.ReadFile(value); err == nil {
		return string(text)
	}
	return value
}

// post sends body as JSON and decodes a 2xx answer into out; any other status ends the process,
// as the plugin ends it on a refused registration.
func post(url string, body, out any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	resp, err := http.Post(url, "application/json", bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		text, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("POST %s: %s: %s", url, resp.Status, text)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// serve answers OMP's RPC frames until stdin ends. firstTurn, when set, runs inside the first
// prompt's turn, between its agent_start and agent_end.
func serve(in io.Reader, out io.Writer, firstTurn func() error) error {
	reader, writer := shimwire.NewReader(in), shimwire.NewWriter(out)
	for {
		line, err := reader.ReadLine()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return err
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			err = writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			err = writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: json.RawMessage(`{"isStreaming":false}`)})
		case shimwire.Prompt:
			if f.Message == "ignore SIGTERM" {
				signal.Ignore(syscall.SIGTERM)
			}
			// OMP acknowledges before the turn starts, which is why the ack is not a delivery.
			if err = writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true}); err == nil {
				if err = writer.WriteFrame(shimwire.AgentStart{}); err == nil && firstTurn != nil {
					err, firstTurn = firstTurn(), nil
				}
				if err == nil {
					err = writer.WriteFrame(shimwire.AgentEnd{})
				}
			}
		default:
			err = writer.WriteLine([]byte(fmt.Sprintf(`{"type":"response","command":%q,"success":false,"error":"unsupported"}`, frame.FrameType())))
		}
		if err != nil {
			return err
		}
	}
}
