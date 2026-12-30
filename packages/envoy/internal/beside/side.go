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
	"unicode/utf8"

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
	// outputMost is where the launcher cuts the output of a command, and commandMost when it ends one.
	outputMost  = 8000
	commandMost = 120 * time.Second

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
	errand := Errand{Text: e.Payload.Body, Reply: "messages/" + url.PathEscape(e.Payload.ID) + "/replies", Attempt: e.Delivery.Attempt}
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
	do := l.sideQuestion
	if errand.Command != "" {
		do = l.command
	}
	var answer string
	var err error
	for wait := time.Second; ; wait = min(2*wait, longestAsk) {
		if answer, err = do(ctx, errand); ctx.Err() != nil {
			return false
		}
		if !errors.Is(err, errAgain) {
			break
		}
		l.Log.Warn("a side question or a command is asked again", "reply", errand.Reply, "error", err)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
		}
	}
	reply := map[string]any{"actor": map[string]string{"kind": "session", "id": l.session}, "attempt": errand.Attempt}
	if errand.Target != "" {
		reply["target"] = errand.Target
	}
	if err != nil {
		reason := []rune(err.Error())
		reply["error"] = string(reason[:min(len(reason), faultMost)])
	} else {
		reply["body"] = answer
	}
	return l.sent(ctx, http.MethodPost, l.DispatchURL+"/api/v2/"+errand.Reply, reply)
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

func (l *link) sideQuestion(ctx context.Context, errand Errand) (string, error) {
	ctx, stop := context.WithTimeout(ctx, questionMost)
	defer stop()
	var mu sync.Mutex
	var answer strings.Builder
	apart := false
	conn, session, err := l.join(ctx, func(u acpclient.Update) {
		if string(u.SessionID) == l.session {
			return
		}
		mu.Lock()
		defer mu.Unlock()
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
	if err != nil {
		return "", err
	}
	// Its end frees the copy at the launcher.
	defer func() { _ = conn.Close() }()
	side, err := session.Fork(ctx, l.Dir)
	if err == nil {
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
		return "", fmt.Errorf("the side question had no answer after %s", questionMost)
	case errors.Is(err, acpclient.ErrNotOffered):
		return "", errors.New("this agent cannot answer a side question")
	case errors.Is(err, acpclient.ErrLost):
		return "", errors.Join(errAgain, err)
	case err != nil:
		return "", fmt.Errorf("the side question failed: %w", err)
	case strings.TrimSpace(answer.String()) == "":
		return "", errors.New("the agent gave no answer to the side question")
	}
	return answer.String(), nil
}

func (l *link) command(ctx context.Context, errand Errand) (string, error) {
	// Dispatch hears once that the launcher has the command, and always before the reply.
	var saved sync.Once
	report := func() {
		message, _, _ := strings.Cut(errand.ID, "@")
		l.reported(ctx, message, errand.Attempt, "")
	}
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
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	defer func() { _ = conn.Close() }()
	raw, err := conn.Call(context.WithoutCancel(ctx), methodShell, map[string]any{
		"sessionId": l.session, "command": errand.Command,
		"_meta": map[string]string{legionacp.KeyDeliveryID: errand.ID, legionacp.KeyActingFor: errand.Writer},
	})
	switch {
	case errors.Is(err, acpclient.ErrLost), acpclient.Reason(err) == "shell_busy":
		return "", errors.Join(errAgain, err)
	case err != nil:
		return "", fmt.Errorf("the command did not run: %w", err)
	}
	var result shellResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", fmt.Errorf("the launcher's answer to the command cannot be read: %w", err)
	}
	saved.Do(report)
	if result.Ended == "unknown" {
		return "", errors.New("it is not known how the command ended, and it did not run again")
	}
	return result.report(errand.Text), nil
}

type shellResult struct {
	Output   string `json:"output"`
	ExitCode *int   `json:"exitCode"`
	Ended    string `json:"ended"`
}

// report has the form of SHELL_COMMAND_REPORT_TEXT in packages/contracts/src/agent-stream.ts, by which
// Dispatch knows the output of a command.
func (r shellResult) report(body string) string {
	parts := []string{body, "The command printed nothing."}
	if output := strings.TrimRight(r.Output, "\n"); output != "" {
		fence := "```"
		for strings.Contains(output, fence) {
			fence += "`"
		}
		parts[1] = fence + "\n" + output + "\n" + fence
	}
	if utf8.RuneCountInString(r.Output) >= outputMost {
		parts = append(parts, fmt.Sprintf("The output was cut at %d characters.", outputMost))
	}
	switch {
	case r.Ended == "limit":
		parts = append(parts, fmt.Sprintf("The command was stopped after %d ms.", commandMost.Milliseconds()))
	case r.Ended != "exit":
		parts = append(parts, "The command was stopped.")
	case r.ExitCode != nil && *r.ExitCode != 0:
		parts = append(parts, fmt.Sprintf("The command ended with exit status %d.", *r.ExitCode))
	}
	return strings.Join(parts, "\n\n")
}
