//go:build twobuild

package main

import (
	"bufio"
	"context"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func commentSteps() []oneSourceStep {
	comments := func(w *oneSourceWorld) string { return "/api/v1/issues/" + w.issue + "/comments" }
	toTheCommenter := func(w *oneSourceWorld) string {
		return "/api/v1/agents/" + w.session("commenter")["id"] + "/messages"
	}
	return []oneSourceStep{
		{name: "write a comment", do: func(w *oneSourceWorld, p *dispatchProcess) error {
			return w.create(p, "comment", "comment", w.person("asker"), comments(w),
				map[string]any{"body": "For [@Reader](dispatch://person/" + w.login("reader") + ")."})
		}},
		{name: "reply as an agent", crosses: true, do: func(w *oneSourceWorld, p *dispatchProcess) error {
			return w.create(p, "comment", "agent reply", w.agent(), comments(w),
				map[string]any{"body": "The agent replies.", "reply_to": w.ids["comment"], "actor": w.session("commenter")})
		}},
		{name: "reply as a person", do: func(w *oneSourceWorld, p *dispatchProcess) error {
			return w.create(p, "comment", "person reply", w.person("replier"), comments(w),
				map[string]any{"body": "A person replies.", "reply_to": w.ids["comment"]})
		}},
		{name: "name a person in a message", do: func(w *oneSourceWorld, p *dispatchProcess) error {
			return w.create(p, "comment", "message", w.person("asker"), "/api/v1/issues/"+w.issue+"/messages",
				map[string]any{"body": "For " + w.link("reader") + "."})
		}},
		{name: "post to a session", do: func(w *oneSourceWorld, p *dispatchProcess) error {
			return w.create(p, "comment", "session post", w.person("asker"), toTheCommenter(w),
				map[string]any{"body": "For the agent alone.", "delivery": "steer"})
		}},
		{name: "reply in the conversation with the session", crosses: true, do: func(w *oneSourceWorld, p *dispatchProcess) error {
			return w.create(p, "comment", "session reply", w.person("asker"), toTheCommenter(w),
				map[string]any{"body": "One more line for the agent.", "delivery": "steer", "in_reply_to": w.ids["session post"]})
		}},
		{name: "comment on a quoted sentence", do: func(w *oneSourceWorld, p *dispatchProcess) error {
			return w.create(p, "comment", "quoting comment", w.agent(), comments(w), map[string]any{
				"body": "What stands here?", "anchor": map[string]string{"artifact": "spec", "quote": oneSourceQuote}, "actor": w.session("commenter"),
			})
		}},
		{name: "reply to the quoted sentence", crosses: true, do: func(w *oneSourceWorld, p *dispatchProcess) error {
			return w.create(p, "comment", "quote reply", w.person("reader"), comments(w),
				map[string]any{"body": "The sentence stands.", "reply_to": w.ids["quoting comment"]})
		}},
		{name: "comment on a document of the project", do: func(w *oneSourceWorld, p *dispatchProcess) error {
			return w.create(p, "comment", "document comment", w.person("replier"), "/api/v1/artifacts/"+w.notes+"/comments",
				map[string]any{"body": "A comment on the document."})
		}},
		{name: "reply on the document as a person's agent", crosses: true, do: func(w *oneSourceWorld, p *dispatchProcess) error {
			return w.create(p, "comment", "document reply", w.agentForPerson(), "/api/v1/artifacts/"+w.notes+"/comments",
				map[string]any{"body": "A person's agent replies.", "reply_to": w.ids["document comment"], "actor": w.session("commenter")})
		}},
	}
}

func (w *oneSourceWorld) link(role string) string {
	return "[@Person](dispatch://person/" + w.login(role) + ")"
}

func (w *oneSourceWorld) ask(p *dispatchProcess, label string, header http.Header, owner string, more map[string]any) error {
	body := map[string]any{
		"question": "Which one, [@Reader](dispatch://person/" + w.login("reader") + ")?",
		"options":  []map[string]string{{"label": "First"}, {"label": "Second"}},
	}
	maps.Copy(body, more)
	return w.create(p, "question", label, header, "/api/v1/"+owner+"/asks", body)
}

func (w *oneSourceWorld) answer(p *dispatchProcess, label, selected string, asAgent bool) error {
	held, err := w.question(p, w.ids[label])
	if err != nil {
		return err
	}
	header := w.person("answerer")
	text := "The answer for " + w.link("asker") + " is " + selected + "."
	body := map[string]any{"selected": []string{selected}, "expected_edited_at": held.EditedAt}
	if held.Answer != nil {
		text += " It is new for " + w.link("replier") + "."
		body["expected_answer_at"] = held.Answer.At
	}
	body["text"] = text
	if asAgent {
		header, body["actor"] = w.agentForPerson(), w.session("answering")
	}
	_, err = w.send(p, header, http.MethodPost, "/api/v1/asks/"+held.ID+"/answer", body, http.StatusOK)
	return err
}

func answering(label, selected string, asAgent bool) func(*oneSourceWorld, *dispatchProcess) error {
	return func(w *oneSourceWorld, p *dispatchProcess) error { return w.answer(p, label, selected, asAgent) }
}

func (w *oneSourceWorld) followAs(p *dispatchProcess, method, label, role string) error {
	session := w.session(role)
	_, err := w.send(p, w.agent(), method, "/api/v1/asks/"+w.ids[label]+"/followers/"+session["id"],
		map[string]any{"actor": session}, http.StatusNoContent)
	return err
}

func following(method string) func(*oneSourceWorld, *dispatchProcess) error {
	return func(w *oneSourceWorld, p *dispatchProcess) error {
		return w.followAs(p, method, "quoting question", "follower")
	}
}

func movingTheIssue(status string) func(*oneSourceWorld, *dispatchProcess) error {
	return func(w *oneSourceWorld, p *dispatchProcess) error {
		_, err := w.send(p, w.person("asker"), http.MethodPatch, "/api/v1/issues/"+w.issue, map[string]string{"status": status}, http.StatusOK)
		return err
	}
}

func (w *oneSourceWorld) findBlockQuestion(t *testing.T) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	question := testwait.Until(t, "the spec's block to have its question", func() (string, bool) {
		held, err := tryQueryRows(reading, w.servers.builds, "read the spec's question",
			`select id::text from asks where block_artifact_id = $1::uuid`, w.spec)
		if err != nil {
			t.Fatal(err)
		}
		if len(held) != 1 {
			return fmt.Sprintf("%d questions", len(held)), false
		}
		return held[0], true
	})
	w.add("question", "block question", question)
}

func questionSteps() []oneSourceStep {
	return []oneSourceStep{
		{name: "ask as an agent", do: func(w *oneSourceWorld, p *dispatchProcess) error {
			return w.ask(p, "question", w.agent(), "issues/"+w.issue, map[string]any{"actor": w.session("asking")})
		}},
		{name: "answer as a person", do: answering("question", "First", false)},
		{name: "change the person's answer as the person's agent", crosses: true, do: answering("question", "Second", true)},
		{name: "ask as a person on a document", do: func(w *oneSourceWorld, p *dispatchProcess) error {
			return w.ask(p, "document question", w.person("asker"), "artifacts/"+w.notes, nil)
		}},
		{name: "answer as a person's agent", do: answering("document question", "First", true)},
		{name: "change the agent's answer as the person", crosses: true, do: answering("document question", "Second", false)},
		{name: "ask about a quoted sentence", do: func(w *oneSourceWorld, p *dispatchProcess) error {
			return w.ask(p, "quoting question", w.agent(), "issues/"+w.issue, map[string]any{
				"anchor": map[string]string{"artifact": "spec", "quote": oneSourceQuote}, "actor": w.session("asking"),
			})
		}},
		{name: "name a person in a comment on the question", crosses: true, do: func(w *oneSourceWorld, p *dispatchProcess) error {
			return w.create(p, "comment", "question comment", w.person("asker"), "/api/v1/issues/"+w.issue+"/comments",
				map[string]any{"body": "What does " + w.link("replier") + " say?", "ask_id": w.ids["quoting question"]})
		}},
		{name: "follow", do: following(http.MethodPut)},
		{name: "close the issue", do: movingTheIssue("done")},
		{name: "reopen the issue", crosses: true, do: movingTheIssue("todo")},
		{name: "unfollow", do: following(http.MethodDelete)},
		{name: "follow again", crosses: true, do: following(http.MethodPut)},
		{name: "answer the reopened question as a person's agent", do: answering("quoting question", "First", true)},
		{name: "change that answer as the person", crosses: true, do: answering("quoting question", "Second", false)},
		{name: "answer the question in the spec", do: answering("block question", "REST", false)},
		{name: "change that answer as the person's agent", crosses: true, do: answering("block question", "gRPC", true)},
	}
}

type oneSourceStream struct {
	running, ended chan struct{}
	frames         []string
	err            error
}

func (s *oneSourceServers) follow(p *dispatchProcess, header http.Header, id string) *oneSourceStream {
	stream := &oneSourceStream{running: make(chan struct{}), ended: make(chan struct{})}
	go func() {
		defer close(stream.ended)
		stream.err = stream.copy(s.ctx, p.url("/api/v2/going-requests/"+id+"/stream"), header)
	}()
	return stream
}

func (stream *oneSourceStream) copy(ctx context.Context, address string, header http.Header) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	request.Header = header
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: status %d, want 200", address, response.StatusCode)
	}
	shown := sync.OnceFunc(func() { close(stream.running) })
	lines, frame := bufio.NewScanner(response.Body), []string(nil)
	for lines.Scan() {
		if line := lines.Text(); line != "" {
			frame = append(frame, line)
			continue
		}
		stream.frames = append(stream.frames, strings.Join(frame, " "))
		if slices.Contains(frame, "event: text") {
			shown()
		}
		frame = nil
	}
	return lines.Err()
}

func (stream *oneSourceStream) whole(ctx context.Context) ([]string, error) {
	select {
	case <-stream.ended:
		return stream.frames, stream.err
	case <-ctx.Done():
		return nil, fmt.Errorf("a short answer's stream did not end: %w", ctx.Err())
	}
}

func (stream *oneSourceStream) awaitRunning(ctx context.Context) error {
	select {
	case <-stream.running:
	case <-stream.ended:
		return fmt.Errorf("a short answer's stream ended before its model did: %q, %v", stream.frames, stream.err)
	case <-ctx.Done():
		return fmt.Errorf("a short answer's stream showed no text while its model ran: %w", ctx.Err())
	}
	return nil
}

var oneSourceGiven = regexp.MustCompile(`"given":\d+,`)

func asTheOlderBuildEnds(frames []string) []string {
	older := slices.Clone(frames)
	for i, frame := range older {
		if strings.Contains(frame, " event: end ") {
			older[i] = oneSourceGiven.ReplaceAllString(frame, "")
		}
	}
	return older
}

func oneTerminalFrame(frames []string) error {
	ends := 0
	for i, frame := range frames {
		if !strings.HasPrefix(frame, fmt.Sprintf("id: %d event: ", i+1)) {
			return fmt.Errorf("frame %d of a short answer is %q", i+1, frame)
		}
		if strings.Contains(frame, " event: end ") || strings.Contains(frame, " event: error ") {
			ends++
		}
	}
	if ends != 1 {
		return fmt.Errorf("a short answer has %d endings, want 1: %q", ends, frames)
	}
	return nil
}

type oneSourceRunningAnswer struct {
	id      string
	streams []*oneSourceStream
	release func()
}

func (w *oneSourceWorld) startShortAnswer(p *dispatchProcess, label string) (*oneSourceRunningAnswer, error) {
	words := "Where is the handover of " + strings.ToLower(w.project) + " " + label + "?"
	answer := &oneSourceRunningAnswer{release: w.servers.model.hold(words)}
	if err := w.create(p, "short answer", label, w.person("asker"), "/api/v2/going-requests",
		map[string]any{"words": words, "project": w.project}); err != nil {
		return nil, err
	}
	answer.id = w.ids[label]
	for _, server := range w.servers.running() {
		answer.streams = append(answer.streams, w.servers.follow(server, w.person("asker"), answer.id))
	}
	for _, stream := range answer.streams {
		if err := stream.awaitRunning(w.servers.ctx); err != nil {
			return nil, err
		}
	}
	return answer, nil
}

func (w *oneSourceWorld) endOf(answer *oneSourceRunningAnswer) ([]string, error) {
	var frames []string
	for i, stream := range answer.streams {
		read, err := stream.whole(w.servers.ctx)
		if err != nil {
			return nil, err
		}
		if err := oneTerminalFrame(read); err != nil {
			return nil, err
		}
		if at, differs := firstDifference(read, frames); i > 0 && differs {
			return nil, fmt.Errorf("the builds' streams of one short answer differ: %q and %q", lineAt(frames, at), lineAt(read, at))
		}
		frames = read
	}
	return frames, nil
}

func (w *oneSourceWorld) cancel(p *dispatchProcess, id, reason string) error {
	_, err := w.send(p, w.person("asker"), http.MethodPut, "/api/v2/going-requests/"+id+"/cancellation", map[string]string{"reason": reason}, http.StatusOK)
	return err
}

func commandBarSteps() []oneSourceStep {
	queue := func(label, continues string) func(*oneSourceWorld, *dispatchProcess) error {
		return func(w *oneSourceWorld, p *dispatchProcess) error {
			return w.create(p, "queued run", label, w.person("asker"), "/api/v2/going-runs", map[string]any{
				"words": "Sort the board.", "context": map[string]string{"project": w.project}, "continues": w.ids[continues],
			})
		}
	}
	return []oneSourceStep{
		{name: "ask for a short answer", do: func(w *oneSourceWorld, p *dispatchProcess) error {
			answer, err := w.startShortAnswer(p, "short answer")
			if err != nil {
				return err
			}
			answer.release()
			frames, err := w.endOf(answer)
			w.note(asTheOlderBuildEnds(frames)...)
			return err
		}},
		{name: "stop a short answer through the other build", do: func(w *oneSourceWorld, p *dispatchProcess) error {
			answer, err := w.startShortAnswer(p, "stopped answer")
			if err != nil {
				return err
			}
			defer answer.release()
			if err := w.cancel(w.servers.other(p), answer.id, "stopped"); err != nil {
				return err
			}
			frames, err := w.endOf(answer)
			w.note(asTheOlderBuildEnds(frames)...)
			return err
		}},
		{name: "queue a run", do: queue("queued run", "")},
		{name: "stop the queued run", crosses: true, do: func(w *oneSourceWorld, p *dispatchProcess) error {
			_, err := w.send(p, w.person("asker"), http.MethodPut, "/api/v2/going-runs/"+w.ids["queued run"]+"/state", map[string]string{"state": "stopped"}, http.StatusOK)
			return err
		}},
		{name: "queue a run that continues it", do: queue("continuing run", "queued run")},
	}
}
