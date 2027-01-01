//go:build e2e && linux

package daemon

import (
	"bufio"
	"bytes"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

const killWorldSharedVariable = "LEGION_KILL_WORLD_SHARED"

const (
	killWorldBeforeShow  = "before-show"
	killWorldBeforeWork  = "before-work"
	killWorldAfterReport = "after-report"

	killWorldEarlierReport = "It is in the file `"

	killWorldBeforeOpen = "before-open"
	killWorldOpened     = "opened"
	killWorldSaved      = "saved"
	killWorldLose       = "lose"
	killWorldLost       = "lost"
	killWorldEarlier    = "This came before the pod was lost."
	killWorldLater      = "This came after the pod was lost."
)

func init() {
	killWorldRoles["agent"] = killWorldAgentMain
	killWorldRoles["keygen"] = killWorldKeygen
}

func killWorldKeygen() int {
	key, err := ciphertest.NewKey()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 1
	}
	thumbprint, failed := ciphertest.Thumbprint(&key.PublicKey)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	err = errors.Join(failed, err, os.WriteFile(filepath.Join(os.Args[len(os.Args)-1], "key.pem"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600))
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_, _ = fmt.Println(thumbprint)
	return 0
}

type killWorldAgentRun struct {
	Generation uint64
	State      string
	Session    string
	Started    time.Time
}

type killWorldCommand struct {
	Command, Output, Failure string
	Exit                     int
	At                       time.Time
}

type killWorldMessage struct {
	Session string `json:"session"`
	ID      string `json:"id"`
	Text    string `json:"text"`
	Turn    string `json:"turn,omitempty"`
	Proof   string `json:"proof,omitempty"`
	Refused string `json:"refused,omitempty"`
}

type killWorldScript struct{ shared, lost string }

func killWorldAgentMain() int {
	s := killWorldScript{shared: os.Getenv(killWorldSharedVariable)}
	began := fmt.Sprintf(`{"role":%q,"generation":%s}`, os.Getenv("LEGION_ROLE"), os.Getenv("LEGION_GENERATION"))
	answer, err := http.Post(os.Getenv(idleRigURLVariable)+killWorldBegan, "application/json", strings.NewReader(began))
	if err != nil {
		s.say("%v", err)
		return 1
	}
	_ = answer.Body.Close()
	s = s.inTheLostPod()
	s.waitForTheLoss(killWorldBeforeOpen)
	directory, err := os.Getwd()
	if err != nil {
		s.say("%v", err)
		return 1
	}
	agent := &agentruntest.Agent{ConfigDir: os.Getenv("CLAUDE_CONFIG_DIR"), Play: s.play,
		Project: regexp.MustCompile("[^a-zA-Z0-9]").ReplaceAllString(directory, "-")}
	go func() {
		if err := s.plugin(); err != nil {
			s.say("the plugin ended: %v", err)
		}
	}()
	if err := agent.Serve(struct {
		io.Reader
		io.Writer
	}{os.Stdin, os.Stdout}); err != nil {
		s.say("the agent ended: %v", err)
		return 1
	}
	return 0
}

func (s killWorldScript) inTheLostPod() killWorldScript {
	lost := killWorldScript{shared: filepath.Join(s.shared, killWorldLost)}
	taken := filepath.Join(lost.shared, killWorldLose)
	if err := os.Rename(filepath.Join(s.shared, killWorldLose), taken); err != nil {
		return s
	}
	at, err := os.ReadFile(taken)
	if err != nil {
		s.say("%v", err)
	}
	lost.lost = string(at)
	return lost
}

func (s killWorldScript) waitForTheLoss(at string) {
	if s.lost != at {
		return
	}
	s.keep("reached", at)
	for {
		if _, err := os.Stat(filepath.Join(s.shared, "release")); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (s killWorldScript) goOnInTheLostPod(session string) {
	s.waitForTheLoss(killWorldOpened)
	if s.lost == killWorldSaved {
		s.deliver(killWorldMessage{Session: session, ID: uuid.NewString(), Text: killWorldEarlier})
		s.waitForTheLoss(killWorldSaved)
	}
	s.deliver(killWorldMessage{Session: session, ID: uuid.NewString(), Text: killWorldLater})
}

func (s killWorldScript) say(format string, args ...any) {
	_, _ = fmt.Fprintf(os.Stderr, "scripted agent: "+format+"\n", args...)
}

func (s killWorldScript) keep(name string, record any) {
	line, err := json.Marshal(record)
	if err != nil {
		s.say("%v", err)
		return
	}
	file, err := os.OpenFile(filepath.Join(s.shared, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		s.say("%v", err)
		return
	}
	if _, err := file.Write(append(line, '\n')); err != nil {
		s.say("%v", err)
	}
	_ = file.Close()
}

func (s killWorldScript) point(turn *agentruntest.Turn, name string) bool {
	hold := filepath.Join(s.shared, name+".hold")
	if _, err := os.Stat(hold); err != nil {
		return true
	}
	_ = os.WriteFile(filepath.Join(s.shared, name+".reached"), nil, 0o600)
	for {
		if _, err := os.Stat(hold); err != nil {
			return true
		}
		select {
		case <-turn.Done():
			return false
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (s killWorldScript) play(turn *agentruntest.Turn) agentruntest.Outcome {
	if s.lost != "" {
		return turn.Reply("I go on in the lost pod.")
	}
	stopped := agentruntest.Outcome{Stop: acp.StopReasonCancelled}
	if !s.point(turn, killWorldBeforeShow) {
		return stopped
	}
	turn.Show()
	text, err := s.command(turn, "start-task")
	if err != nil {
		turn.Say("I have no task to start: " + err.Error())
		return agentruntest.Outcome{}
	}
	turn.Say("My task is: " + text)
	if !s.point(turn, killWorldBeforeWork) {
		return stopped
	}
	if err := s.work(turn, text); err != nil {
		turn.Say("This failed: " + err.Error())
		return agentruntest.Outcome{}
	}
	if !s.point(turn, killWorldAfterReport) {
		return stopped
	}
	turn.Say("The task is done.")
	return agentruntest.Outcome{}
}

func (s killWorldScript) command(turn *agentruntest.Turn, args ...string) (string, error) {
	call := turn.Call("dispatch " + strings.Join(args, " "))
	defer turn.Answer(call)
	var output, failure bytes.Buffer
	run := exec.Command(filepath.Join(s.shared, "dispatch"), args...)
	run.Stdout, run.Stderr = &output, &failure
	err := run.Run()
	s.keep("commands.jsonl", killWorldCommand{Command: args[0], Output: output.String(), Failure: failure.String(), Exit: run.ProcessState.ExitCode(), At: time.Now().UTC()})
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, failure.String())
	}
	return output.String(), nil
}

func earlierReport(task string) (report launcherwire.SavedReport, late bool, err error) {
	_, named, late := strings.Cut(task, killWorldEarlierReport)
	if !late {
		return report, false, nil
	}
	path, _, _ := strings.Cut(named, "`")
	body, err := os.ReadFile(path)
	if err != nil {
		return report, true, err
	}
	return report, true, json.Unmarshal(body, &report)
}

func (s killWorldScript) work(turn *agentruntest.Turn, task string) error {
	earlier, late, err := earlierReport(task)
	if err != nil {
		return err
	}
	said, err := s.command(turn, "agent")
	if err != nil {
		return err
	}
	var identity struct {
		Attempt string `json:"attempt"`
		Launch  uint64 `json:"launch"`
	}
	if err := json.Unmarshal([]byte(said), &identity); err != nil {
		return err
	}
	switch {
	case !late:
		s.keep("work.jsonl", identity)
	case earlier.Attempt != identity.Attempt || earlier.Launch >= identity.Launch:
		return fmt.Errorf("the earlier report is %+v, and this is launch %d of the attempt %s", earlier, identity.Launch, identity.Attempt)
	}
	body, err := json.Marshal(map[string]any{"summary": "The line of work is written.", "commit": strings.Repeat("a", 40), "body": "{}"})
	if err != nil {
		return err
	}
	_, err = s.command(turn, "report", "--body", string(body))
	return err
}

func (s killWorldScript) ask(request any) ([]byte, error) {
	conn, err := net.Dial("unix", os.Getenv("ENVOY_LAUNCHER_SOCKET"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	line, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return nil, err
	}
	return bufio.NewReader(conn).ReadBytes('\n')
}

func (s killWorldScript) session() string {
	for {
		if line, err := s.ask(launcherwire.AgentRequest{ID: uuid.NewString()}); err == nil {
			if answer, err := launcherwire.DecodeAgentAnswer(line); err == nil {
				if identity, ok := answer.(launcherwire.AgentIdentity); ok && identity.Session != "" {
					return identity.Session
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (s killWorldScript) plugin() error {
	generation, err := strconv.ParseUint(os.Getenv("LEGION_GENERATION"), 10, 64)
	if err != nil {
		return err
	}
	run := killWorldAgentRun{Generation: generation, State: os.Getenv("XDG_STATE_HOME"), Started: time.Now().UTC()}
	boot, err := os.ReadFile(os.Getenv("LEGION_BOOT_TOKEN_FILE"))
	if err != nil {
		return err
	}
	run.Session = s.session()
	s.keep("agents.jsonl", run)
	if s.lost != "" {
		s.goOnInTheLostPod(run.Session)
		return nil
	}
	p := &idleRigRoleProcess{client: &http.Client{}, pod: os.Getenv("LEGION_ISSUE"), role: os.Getenv("LEGION_ROLE"), generation: generation,
		daemon: os.Getenv("LEGION_DAEMON_URL"), envoy: os.Getenv("ENVOY_URL"), natsURLs: os.Getenv("ENVOY_NATS_URL"),
		session: run.Session, epoch: "kill-world-" + uuid.NewString()}
	if p.bus, err = nats.Connect(p.natsURLs, nats.Name("kill-world-"+p.session), nats.MaxReconnects(-1)); err != nil {
		return err
	}
	if _, err := p.bus.Subscribe(idleRigDeliverSubjectPrefix+p.session, func(msg *nats.Msg) { s.relayed(p, msg) }); err != nil {
		return err
	}
	if err := p.bus.Flush(); err != nil {
		return err
	}
	var answer claim.RegisterResponse
	if err := p.postDaemon(p.daemon+"/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: strings.TrimSpace(string(boot)), SessionID: p.session, AgentID: p.session, PluginContract: api.DaemonAPIVersion(),
	}, &answer); err != nil {
		return fmt.Errorf("register: %w", err)
	}
	p.claimToken, p.secret = answer.ClaimToken, answer.Secret
	s.say("registered the session %s for %s, generation %d", p.session, p.claimToken, generation)
	if err := p.subscribe(nil); err != nil {
		return err
	}
	if err := p.claimRole(); err != nil {
		return err
	}
	if err := p.ready(); err != nil {
		return err
	}
	s.say("ready")
	for _, message := range s.unanswered() {
		go s.deliver(message)
	}
	s.stops()
	return nil
}

func (s killWorldScript) stops() {
	for ; ; time.Sleep(50 * time.Millisecond) {
		asked := filepath.Join(s.shared, "stop.json")
		body, err := os.ReadFile(asked)
		if err != nil {
			continue
		}
		var stop launcherwire.StopRequest
		if err := errors.Join(json.Unmarshal(body, &stop), os.Remove(asked)); err != nil {
			s.say("%v", err)
			continue
		}
		answer, err := s.ask(stop)
		s.say("the launcher answers the person's stop: %s %v", answer, err)
	}
}

func (s killWorldScript) relayed(p *idleRigRoleProcess, msg *nats.Msg) {
	if msg.Reply == "" {
		return
	}
	if msg.Header.Get(idleRigProbeHeader) == "1" {
		p.reply(msg, idleRigRelayDone)
		return
	}
	var item struct {
		EventID        string `json:"event_id"`
		PayloadSummary string `json:"payload_summary"`
	}
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		s.say("a message cannot be read: %v", err)
		return
	}
	p.reply(msg, idleRigRelayReceived)
	go func() {
		s.deliver(killWorldMessage{Session: p.session, ID: item.EventID, Text: fmt.Sprintf("<message id=%q>\n%s\n</message>", item.EventID, item.PayloadSummary)})
		p.reply(msg, idleRigRelayDone)
	}()
}

func (s killWorldScript) unanswered() (open []killWorldMessage) {
	body, err := os.ReadFile(filepath.Join(s.shared, "messages.jsonl"))
	if err != nil {
		return nil
	}
	for line := range bytes.Lines(body) {
		var message killWorldMessage
		if err := json.Unmarshal(line, &message); err != nil {
			s.say("%v", err)
			continue
		}
		open = slices.DeleteFunc(open, func(held killWorldMessage) bool { return held.ID == message.ID })
		if message.Turn == "" && message.Refused == "" {
			open = append(open, message)
		}
	}
	return open
}

func (s killWorldScript) deliver(message killWorldMessage) {
	s.keep("messages.jsonl", message)
	for ; message.Turn == "" && message.Refused == ""; time.Sleep(200 * time.Millisecond) {
		line, err := s.ask(launcherwire.TurnRequest{ID: uuid.NewString(), Conversation: message.Session, Message: message.ID, Blocks: []acp.ContentBlock{acp.TextBlock(message.Text)}})
		if err != nil {
			s.say("the launcher did not answer for the message %s: %v", message.ID, err)
			continue
		}
		answer, err := launcherwire.DecodeTurnAnswer(line)
		if err != nil {
			s.say("the launcher's answer for the message %s: %v", message.ID, err)
			continue
		}
		switch answer := answer.(type) {
		case launcherwire.TurnStarted:
			message.Turn, message.Proof = answer.Turn, string(answer.Proof)
		case launcherwire.TurnRefused:
			if answer.Code == "stopped" || answer.Code == "other-conversation" {
				message.Refused = string(answer.Code)
			}
			s.say("the launcher refused the message %s: %s", message.ID, answer.Code)
		}
	}
	s.keep("messages.jsonl", message)
}
