package beside

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/legionacp"
)

const (
	modeSideQuestion = "btw"

	methodShell        = "_session/shell"
	updateShellStarted = "_shell_started"
	updateMessageChunk = "agent_message_chunk"
	updateToolCall     = "tool_call"

	// questionMost is how long a side question may take, as in the plugin for Codex.
	questionMost = 5 * time.Minute
	// faultMost is the longest reason that Dispatch takes for a failed delivery.
	faultMost = 500

	sideNote = "This is a side question. Answer it in one message from what you know already. Use no tools and change nothing: your work goes on elsewhere.\n\n"
)

// Errand is what a sender asks beside the conversation: a side question, or a person's shell command.
type Errand struct {
	Text   string
	Writer string
	// Command is empty for a side question. The launcher runs each ID once.
	Command, ID string
	// Reply is the route of Dispatch that takes the answer to this Attempt, for the mention Target of a
	// comment.
	Reply   string
	Attempt int
	Target  string
}

func (e dispatchEvent) sideQuestion() bool {
	return e.Delivery != nil && e.Delivery.Mode == modeSideQuestion && (e.Payload.ID != "" || e.Delivery.Comment != "")
}

func (e dispatchEvent) errand() Errand {
	errand := Errand{Text: e.text(), Reply: "messages/" + url.PathEscape(e.Payload.ID) + "/replies", Attempt: e.Delivery.Attempt}
	if e.Delivery.Comment == "" {
		return errand
	}
	comment := "comments/" + url.PathEscape(e.Delivery.Comment)
	if e.Payload.Direct != nil && e.IssueKey == nil && e.Payload.Artifact == nil {
		errand.Reply = comment + "/direct-replies"
		return errand
	}
	errand.Reply, errand.Target = comment+"/replies", e.Delivery.Target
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

func (l *link) abilities() []string {
	if l.forks() {
		return append(slices.Clone(abilities), modeSideQuestion)
	}
	return abilities
}

// errAgain is no answer of the agent, so the errand is asked again.
var errAgain = errors.New("the agent did not answer")

// run does an errand and tells Dispatch the result. It answers false when the program ends before that:
// the next one asks a side question again, and the launcher does not run a command again.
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
	reply := map[string]any{"actor": l.self(), "attempt": errand.Attempt}
	if errand.Target != "" {
		reply["target"] = errand.Target
	}
	if err == nil {
		reply["body"] = answer
		told, refused := l.sent(http.MethodPost, l.DispatchURL+"/api/v2/"+errand.Reply, reply)
		if refused == nil {
			return told
		}
		delete(reply, "body")
		err = fmt.Errorf("Dispatch does not take the answer: %w", refused)
	}
	reason := []rune(err.Error())
	reply["error"] = string(reason[:min(len(reason), faultMost)])
	told, _ := l.sent(http.MethodPost, l.DispatchURL+"/api/v2/"+errand.Reply, reply)
	return told
}

// lines takes the lines of one connection.
type lines struct {
	refusing
	take func(acpclient.Update)
}

func (l lines) Update(u acpclient.Update) { l.take(u) }

// join opens a connection of its own, on which the launcher sends what is for its asker alone.
func (l *link) join(ctx context.Context, take func(acpclient.Update)) (*acpclient.Conn, *acpclient.Session, error) {
	conn, joined, err := attach(ctx, l.dial, lines{take: take}, l.Log)
	switch {
	case err != nil:
		return nil, nil, errors.Join(errAgain, err)
	case joined.SessionID != l.session:
		return nil, nil, errors.Join(errAgain, ErrSessionEnded, conn.Close())
	}
	return conn, conn.Session(acp.SessionId(joined.SessionID)), nil
}

// sideQuestion asks a copy of the conversation. The end of ctx is the end of the question's time.
func (l *link) sideQuestion(ctx context.Context, errand Errand) (string, error) {
	tooLate := fmt.Errorf("the side question had no answer after %s", questionMost)
	var mu sync.Mutex
	var answer strings.Builder
	var asked acp.SessionId
	apart := false
	conn, session, err := l.join(ctx, func(u acpclient.Update) {
		mu.Lock()
		defer mu.Unlock()
		// The lines of the conversation and of its subagents come here too.
		if asked == "" || u.SessionID != asked {
			return
		}
		switch u.Kind {
		case updateToolCall:
			apart = answer.Len() > 0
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
			if apart {
				answer.WriteString("\n\n")
				apart = false
			}
			answer.WriteString(line.Update.Content.Text)
		}
	})
	switch {
	case ctx.Err() != nil:
		if err == nil {
			_ = conn.Close()
		}
		return "", tooLate
	case err != nil:
		return "", err
	}
	// Its end frees the copy at the launcher.
	defer func() { _ = conn.Close() }()
	side, _, err := session.Fork(ctx, acp.UnstableForkSessionRequest{Cwd: l.Dir})
	if err == nil {
		mu.Lock()
		asked = side.ID()
		mu.Unlock()
		request := acp.PromptRequest{Prompt: textBlocks(sideNote + errand.Text)}
		if errand.Writer != "" {
			if request.Meta, err = acp.NewMeta(map[string]any{legionacp.KeyActingFor: errand.Writer}); err != nil {
				return "", err
			}
		}
		_, err = side.Prompt(ctx, request)
	}
	mu.Lock()
	defer mu.Unlock()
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
	return errors.Is(err, acpclient.ErrLost) || reason == "shell_busy" || reason == legionacp.ReasonAdmissionClosed
}

func (l *link) command(ctx context.Context, errand Errand) (string, error) {
	// Dispatch hears once that the launcher has the command, and always before the reply.
	var saved sync.Once
	report := func() {
		message, _, _ := strings.Cut(errand.ID, "@")
		l.reported(message, errand.Attempt, "")
	}
	defer saved.Do(func() {}) // waits for a report that is on its way
	conn, _, err := l.join(ctx, func(u acpclient.Update) {
		var line struct {
			Update struct {
				Message string `json:"messageId"`
			} `json:"update"`
		}
		if u.Kind == updateShellStarted && json.Unmarshal(u.Raw, &line) == nil && line.Update.Message == errand.ID {
			go saved.Do(report)
		}
	})
	if err != nil {
		return "", err
	}
	// The end of the program closes the connection and cancels nothing: the command goes on, and the
	// next program gets its answer.
	defer context.AfterFunc(l.last, func() { _ = conn.Close() })()
	defer func() { _ = conn.Close() }()
	raw, err := conn.Call(context.WithoutCancel(ctx), methodShell, map[string]any{
		"sessionId": l.session, "command": errand.Command,
		"_meta": map[string]string{legionacp.KeyDeliveryID: errand.ID, legionacp.KeyActingFor: errand.Writer},
	})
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
	saved.Do(report)
	if result.Ended == "unknown" {
		return "", errors.New("it is not known how the command ended, and it did not run again")
	}
	return result.Report(errand.Text), nil
}
