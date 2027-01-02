package beside

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/legionacp"
)

const (
	modeSideQuestion = "btw"

	updateMessageChunk = "agent_message_chunk"
	updateToolCall     = "tool_call"

	// questionMost is how long a side question may take, as in the plugin for Codex.
	questionMost = 5 * time.Minute
	// faultMost is the longest reason that Dispatch takes for a failed delivery.
	faultMost = 500

	sideNote = "This is a side question. Answer it in one message from what you know already. Use no tools and change nothing: your work goes on elsewhere.\n\n"
)

// Errand is what a sender asks beside the conversation: a side question, or a person's shell command. Command is empty
// for a side question, and the launcher runs each ID once. Post is the address in Dispatch of the person's message or
// comment that asks it. Reply is the route of Dispatch that takes the answer to this Attempt, for the mention Target of
// a comment.
type Errand struct {
	Text    string
	Writer  string
	Command string
	ID      string
	Post    string
	Reply   string
	Attempt int
	Target  string
}

func (e dispatchEvent) sideQuestion() bool {
	return e.Delivery != nil && e.Delivery.Mode == modeSideQuestion && (e.Payload.ID != "" || e.Delivery.Comment != "")
}

func (e dispatchEvent) errand() Errand {
	errand := Errand{Text: e.text(), Attempt: e.Delivery.Attempt}
	if e.Delivery.Comment == "" {
		errand.Post = "messages/" + url.PathEscape(e.Payload.ID)
		errand.Reply = errand.Post + "/replies"
		return errand
	}
	errand.Post = "comments/" + url.PathEscape(e.Delivery.Comment)
	if e.Payload.Direct != "" && e.IssueKey == nil && e.Payload.Artifact == nil {
		errand.Reply = errand.Post + "/direct-replies"
		return errand
	}
	errand.Reply, errand.Target = errand.Post+"/replies", e.Delivery.Target
	return errand
}

// commandOf is shellCommandFrom of packages/contracts/src/agent-stream.ts.
func commandOf(body string) string {
	command, typed := strings.CutPrefix(body, "!")
	if !typed {
		return ""
	}
	return strings.TrimSpace(command)
}

// errAgain is no answer of the agent, so the errand is asked again.
var errAgain = errors.New("the agent did not answer")

// run does an errand and tells Dispatch the result. It answers false when ctx ends before that: the next program asks
// a side question again, and the launcher does not run a command again.
func (l *link) run(ctx context.Context, errand Errand) bool {
	do, most := l.command, ctx
	if errand.Command == "" {
		var stop context.CancelFunc
		most, stop = context.WithTimeout(ctx, questionMost)
		defer stop()
		do = l.sideQuestion
	}
	var answer string
	var err error
	for wait := time.Second; ; wait = min(2*wait, longestWait) {
		if answer, err = do(most, errand); err != nil && ctx.Err() != nil {
			return false
		}
		if !errors.Is(err, errAgain) {
			break
		}
		l.Log.Warn("a side question or a command is asked again", "reply", errand.Reply, "error", err)
		select {
		case <-most.Done():
		case <-time.After(wait):
		}
	}
	if err == nil && errand.Command != "" && !l.reported(ctx, errand, "") {
		return false
	}
	reply := map[string]any{"actor": map[string]string{"kind": "session", "id": l.session}, "attempt": errand.Attempt}
	if errand.Target != "" {
		reply["target"] = errand.Target
	}
	address := l.DispatchURL + "/api/v2/" + errand.Reply
	if err == nil {
		reply["body"] = answer
		told, refused := l.tell(ctx, http.MethodPost, address, reply)
		if refused == nil {
			return told
		}
		delete(reply, "body")
		err = fmt.Errorf("Dispatch does not take the answer: %w", refused)
	}
	reason := []rune(err.Error())
	reply["error"] = string(reason[:min(len(reason), faultMost)])
	told, _ := l.tell(ctx, http.MethodPost, address, reply)
	return told
}

type lines struct {
	refusing
	take func(acpclient.Update)
}

func (l lines) Update(u acpclient.Update) { l.take(u) }

// beside opens a connection of its own, on which the launcher sends what is for its asker alone.
func (l *link) beside(ctx context.Context, take func(acpclient.Update)) (*acpclient.Conn, *acpclient.Session, error) {
	conn, joined, err := attach(ctx, l.dial, lines{take: take}, l.Log)
	switch {
	case err != nil:
		return nil, nil, errors.Join(errAgain, err)
	case joined.SessionID != l.session:
		return nil, nil, errors.Join(errAgain, ErrSessionEnded, conn.Close())
	}
	return conn, conn.Session(acp.SessionId(joined.SessionID)), nil
}

// answered collects the text that a copy of the conversation writes. The lines of the conversation and of its subagents
// come on the same connection.
type answered struct {
	mu    sync.Mutex
	copy  acp.SessionId
	text  strings.Builder
	apart bool
}

func (a *answered) take(u acpclient.Update) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.copy == "" || u.SessionID != a.copy {
		return
	}
	switch u.Kind {
	case updateToolCall:
		a.apart = a.text.Len() > 0
	case updateMessageChunk:
		var line struct {
			Update struct {
				Content struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"update"`
		}
		if json.Unmarshal(u.Raw, &line) != nil || line.Update.Content.Text == "" {
			return
		}
		if a.apart {
			a.text.WriteString("\n\n")
			a.apart = false
		}
		a.text.WriteString(line.Update.Content.Text)
	}
}

func (a *answered) of(session acp.SessionId) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.copy = session
}

func (a *answered) String() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.text.String()
}

// sideQuestion asks a copy of the conversation. The end of ctx is the end of the question's time.
func (l *link) sideQuestion(ctx context.Context, errand Errand) (string, error) {
	tooLate := fmt.Errorf("the side question had no answer after %s", questionMost)
	answer := &answered{}
	conn, session, err := l.beside(ctx, answer.take)
	switch {
	case ctx.Err() != nil:
		if err == nil {
			_ = conn.Close()
		}
		return "", tooLate
	case err != nil:
		return "", err
	}
	// The launcher deletes the copy when this connection ends.
	defer func() { _ = conn.Close() }()
	side, _, err := session.Fork(ctx, acp.UnstableForkSessionRequest{Cwd: l.Dir})
	if err == nil {
		answer.of(side.ID())
		_, err = side.Prompt(ctx, acp.PromptRequest{Prompt: textBlocks(sideNote + errand.Text)})
	}
	switch {
	case ctx.Err() != nil:
		return "", tooLate
	case later(err):
		return "", errors.Join(errAgain, err)
	case err != nil:
		return "", fmt.Errorf("the side question failed: %w", err)
	case strings.TrimSpace(answer.String()) == "":
		return "", errors.New("the agent gave no answer to the side question")
	}
	return answer.String(), nil
}

// later reports whether the launcher may take the errand when it is asked again.
func later(err error) bool {
	reason := acpclient.Reason(err)
	return errors.Is(err, acpclient.ErrLost) || reason == legionacp.ReasonShellBusy || reason == legionacp.ReasonAdmissionClosed
}

func (l *link) command(ctx context.Context, errand Errand) (string, error) {
	conn, session, err := l.beside(ctx, func(acpclient.Update) {})
	if err != nil {
		return "", err
	}
	// The end of the program closes the connection and cancels nothing: the command goes on, and the next program
	// gets its answer.
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	defer func() { _ = conn.Close() }()
	meta, err := acp.NewMeta(map[string]any{legionacp.KeyDeliveryID: errand.ID, legionacp.KeyActingFor: errand.Writer})
	if err != nil {
		return "", err
	}
	raw, err := conn.Call(context.WithoutCancel(ctx), legionacp.MethodShell, legionacp.ShellParams{SessionID: string(session.ID()), Command: errand.Command, Meta: meta})
	switch {
	case later(err):
		return "", errors.Join(errAgain, err)
	case err != nil:
		return "", fmt.Errorf("the command did not run: %w", err)
	}
	var result legionacp.ShellResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", fmt.Errorf("the launcher's answer to the command cannot be read: %w", err)
	}
	if result.Ended == legionacp.ShellUnknown {
		return "", errors.New("it is not known how the command ended, and it did not run again")
	}
	return result.Report(errand.Text), nil
}
