package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

type person struct {
	origin string
	login  string
	client *http.Client
}

type driven struct {
	Line        string
	Late        bool
	LineAnswers []lineAnswer
	Run         string
	State       string
	Answer      string
	Blocks      []json.RawMessage
	Reviews     []string
	Rows        []int
	Planned     [][]string
	Tokens      int
	Outcome     string
	Error       string
	Frames      []runFrame
}

type runView struct {
	goingrun.Run
	Plan *goingplan.Plan `json:"plan"`
}

const (
	pollEvery       = 500 * time.Millisecond
	waitWithoutPlan = time.Minute
	mostReviews     = 5
)

func (p person) call(ctx context.Context, method, path string, body any, into any) (int, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		reader = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, p.origin+path, reader)
	if err != nil {
		return 0, err
	}
	request.Header.Set(personHeader, p.login)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := p.client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 32<<20))
	if err != nil {
		return response.StatusCode, err
	}
	if into != nil && response.StatusCode/100 == 2 {
		if err := json.Unmarshal(data, into); err != nil {
			return response.StatusCode, fmt.Errorf("read the answer of %s %s: %w", method, path, err)
		}
	}
	return response.StatusCode, nil
}

type firstLine struct {
	Line    string `json:"line"`
	Decided bool   `json:"decided"`
}

func (p person) line(ctx context.Context, words string, page map[string]string) (firstLine, error) {
	var answer firstLine
	status, err := p.call(ctx, http.MethodPost, "/api/v2/going-lines", map[string]any{"words": words, "context": page}, &answer)
	if err != nil {
		return answer, err
	}
	if status != http.StatusOK {
		return answer, fmt.Errorf("the line route answered HTTP %d", status)
	}
	return answer, nil
}

func (p person) can(ctx context.Context, path string) (bool, error) {
	status, err := p.call(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return false, err
	}
	switch {
	case status == http.StatusOK:
		return true, nil
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return false, nil
	}
	return false, fmt.Errorf("GET %s answered HTTP %d", path, status)
}

func (p person) files(ctx context.Context, words, page string, timeout time.Duration) (bool, string, error) {
	start := map[string]any{"words": words, "context": pageContext(page), "kind": newIssueKind, "line": "file", "mode": "ask"}
	var run goingrun.Run
	status, err := p.call(ctx, http.MethodPost, "/api/v2/going-runs", start, &run)
	if err != nil {
		return false, "", err
	}
	if status != http.StatusCreated {
		return false, fmt.Sprintf("POST /api/v2/going-runs answered HTTP %d to a new-issue run", status), nil
	}
	deadline := time.Now().Add(timeout)
	for {
		var view runView
		status, err := p.call(ctx, http.MethodGet, "/api/v2/going-runs/"+run.ID, nil, &view)
		if err != nil {
			return false, "", err
		}
		if status != http.StatusOK {
			return false, "", fmt.Errorf("read the new-issue run: HTTP %d", status)
		}
		switch {
		case view.Plan != nil || view.Used.Tokens > 0:
			return true, "", nil
		case goingrun.Ended(view.State):
			return false, fmt.Sprintf("a new-issue run ended %s with no plan and no model call", view.State), nil
		case time.Now().After(deadline):
			p.stopRun(ctx, run.ID, view.State)
			return true, "", nil
		}
		select {
		case <-ctx.Done():
			return false, "", ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

const newIssueKind = "new_issue"

func (p person) plansDocument(ctx context.Context, asked runRequest) (bool, string, error) {
	shown, _, err := p.lineOf(ctx, asked.words, pageContext(asked.page))
	if err != nil {
		return false, "", fmt.Errorf("read the line: %w", err)
	}
	run, status, err := p.start(ctx, asked, shown)
	if err != nil {
		return false, "", err
	}
	if status != http.StatusCreated {
		return false, fmt.Sprintf("POST /api/v2/going-runs answered HTTP %d to a document request", status), nil
	}
	deadline := time.Now().Add(asked.timeout)
	for {
		var view runView
		status, err := p.call(ctx, http.MethodGet, "/api/v2/going-runs/"+run, nil, &view)
		if err != nil {
			return false, "", err
		}
		if status != http.StatusOK {
			return false, "", fmt.Errorf("read the document request's run: HTTP %d", status)
		}
		switch {
		case view.Plan != nil:
			p.stopRun(ctx, run, view.State)
			var tools []string
			for _, row := range view.Plan.Rows {
				if row.Class == goingtools.DocumentEdit {
					return true, "", nil
				}
				tools = append(tools, row.Tool)
			}
			return false, fmt.Sprintf("its plan holds no document row (%s)", strings.Join(tools, ", ")), nil
		case goingrun.Ended(view.State):
			return false, fmt.Sprintf("it ended %s with no plan", view.State), nil
		case time.Now().After(deadline):
			p.stopRun(ctx, run, view.State)
			return true, "", nil
		}
		select {
		case <-ctx.Done():
			return false, "", ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

type lineAnswer struct {
	At      time.Time `json:"at"`
	RouteMS int64     `json:"route_ms"`
	Line    string    `json:"line"`
	Decided bool      `json:"decided"`
	ModelMS []int64   `json:"model_ms,omitempty"`
}

const lineAsks = 3

func (p person) lineOf(ctx context.Context, words string, page map[string]string) (firstLine, []lineAnswer, error) {
	var shown firstLine
	var answers []lineAnswer
	for range lineAsks {
		at := time.Now()
		answer, err := p.line(ctx, words, page)
		if err != nil {
			return answer, answers, err
		}
		answers = append(answers, lineAnswer{At: at.UTC(), RouteMS: time.Since(at).Milliseconds(), Line: answer.Line, Decided: answer.Decided})
		shown = answer
		if answer.Decided {
			break
		}
	}
	return shown, answers, nil
}

func (p person) start(ctx context.Context, asked runRequest, shown firstLine) (string, int, error) {
	start := map[string]any{"words": asked.words, "context": pageContext(asked.page), "level": asked.level, "mode": asked.mode}
	if asked.continues != "" {
		start["continues"] = asked.continues
	}
	taken := shown.Line
	if taken == "search" {
		taken = "ask"
	}
	start["line"] = taken
	if taken == "file" {
		start["kind"], start["level"] = newIssueKind, "fast"
	}
	var run goingrun.Run
	status, err := p.call(ctx, http.MethodPost, "/api/v2/going-runs", start, &run)
	if err != nil {
		return "", status, fmt.Errorf("start the run: %w", err)
	}
	return run.ID, status, nil
}

// runRequest is what the person asks and how they review its plan. A follow-up continues the run
// continues, on the line that the bar gives it (line), and asks for no first line. Leave stops
// following the run once its plan waits, and reviews nothing.
type runRequest struct {
	words, page, level, mode string
	continues, line          string
	approve, leave           bool
	timeout                  time.Duration
}

func (p person) drive(ctx context.Context, asked runRequest) driven {
	var d driven
	shown, lines, err := p.lineOf(ctx, asked.words, pageContext(asked.page))
	if asked.continues != "" {
		shown, lines, err = firstLine{Line: asked.line, Decided: true}, nil, nil
	}
	d.Line, d.Late, d.LineAnswers = shown.Line, !shown.Decided, lines
	if err != nil {
		d.Error = "read the line: " + err.Error()
		return d
	}
	if d.Late {
		d.Outcome = fmt.Sprintf("the line route chose no line in time %d times, so the person started no run", len(lines))
		return d
	}
	run, status, err := p.start(ctx, asked, shown)
	if err != nil {
		d.Error = err.Error()
		return d
	}
	if status != http.StatusCreated {
		d.Error = fmt.Sprintf("start the run: HTTP %d", status)
		return d
	}
	d.Run = run
	deadline := time.Now().Add(asked.timeout)
	var waitingSince time.Time
	for {
		var view runView
		status, err := p.call(ctx, http.MethodGet, "/api/v2/going-runs/"+run, nil, &view)
		if err != nil || status != http.StatusOK {
			d.Error = fmt.Sprintf("read the run: HTTP %d %v", status, err)
			return d
		}
		d.State, d.Tokens = view.State, view.Used.Tokens
		if goingrun.Ended(view.State) {
			break
		}
		waiting := view.State == "waiting" && view.Plan != nil && view.Plan.State == "waiting"
		switch {
		case waiting && asked.leave:
			// The run's events go on while its plan waits, so a turn that leaves the plan waiting
			// reads none of them.
			d.Rows, d.Planned = append(d.Rows, len(view.Plan.Rows)), append(d.Planned, plannedOf(*view.Plan))
			return d
		case waiting && len(d.Reviews) < mostReviews:
			d.Reviews, d.Rows = append(d.Reviews, p.review(ctx, run, *view.Plan, asked.approve)), append(d.Rows, len(view.Plan.Rows))
			d.Planned = append(d.Planned, plannedOf(*view.Plan))
			waitingSince = time.Time{}
		case view.State == "waiting":
			if waitingSince.IsZero() {
				waitingSince = time.Now()
			}
			if time.Since(waitingSince) > waitWithoutPlan {
				d.Outcome = "the run waited with no plan the person could review"
				d.State = p.stopRun(ctx, run, d.State)
				return p.finish(ctx, d)
			}
		}
		if time.Now().After(deadline) {
			d.Outcome = fmt.Sprintf("the run did not end within %s", asked.timeout)
			d.State = p.stopRun(ctx, run, d.State)
			return p.finish(ctx, d)
		}
		select {
		case <-ctx.Done():
			d.Error = ctx.Err().Error()
			return d
		case <-time.After(pollEvery):
		}
	}
	return p.finish(ctx, d)
}

// plannedOf is each row of plan as a try records it: its number, tool, state and arguments.
func plannedOf(plan goingplan.Plan) []string {
	rows := make([]string, 0, len(plan.Rows))
	for _, row := range plan.Rows {
		arguments := strings.Join(strings.Fields(string(row.Arguments)), " ")
		if runes := []rune(arguments); len(runes) > plannedArgumentsMost {
			arguments = string(runes[:plannedArgumentsMost]) + "…"
		}
		rows = append(rows, fmt.Sprintf("row %d %s %s %s", row.Number, row.Tool, row.State, arguments))
	}
	return rows
}

// plannedArgumentsMost is how many characters of a row's arguments a try records.
const plannedArgumentsMost = 400

func (p person) review(ctx context.Context, run string, plan goingplan.Plan, approve bool) string {
	decision := "reject"
	review := map[string]any{"plan": plan.Number, "version": plan.Version}
	if approve {
		decision = "approve"
		var rows []map[string]any
		for _, row := range plan.Rows {
			if row.State == "waiting" {
				rows = append(rows, map[string]any{"row": row.Number, "tick": true})
			}
		}
		review["rows"] = rows
	}
	review["decision"] = decision
	status, err := p.call(ctx, http.MethodPut, "/api/v2/going-runs/"+run+"/plan-review", review, nil)
	said := fmt.Sprintf("%s plan %d (%d rows)", decision, plan.Number, len(plan.Rows))
	if err != nil || status != http.StatusOK {
		said += fmt.Sprintf(": refused, HTTP %d %v", status, err)
	}
	return said
}

func (p person) stopRun(ctx context.Context, run, state string) string {
	var stopped goingrun.Run
	if status, err := p.call(ctx, http.MethodPut, "/api/v2/going-runs/"+run+"/state", map[string]string{"state": "stopped"}, &stopped); err == nil && status == http.StatusOK {
		return stopped.State
	}
	return state
}

// supersede ends run as the bar does before it sends the person's next words, under a plan that
// waits: a run may be followed up only once it has ended, and its plan stays as it was.
func (p person) supersede(ctx context.Context, run string) error {
	var stopped goingrun.Run
	status, err := p.call(ctx, http.MethodPut, "/api/v2/going-runs/"+run+"/state", map[string]string{"state": "stopped", "reason": "superseded"}, &stopped)
	switch {
	case err != nil:
		return err
	case status != http.StatusOK:
		return fmt.Errorf("end the run before its follow-up: HTTP %d", status)
	case stopped.State != "stopped":
		return fmt.Errorf("end the run before its follow-up: it is %s", stopped.State)
	}
	return nil
}

func (p person) finish(ctx context.Context, d driven) driven {
	answer, blocks, frames, err := p.events(ctx, d.Run)
	d.Frames = frames
	if err != nil {
		d.Error = "read the run's events: " + err.Error()
		return d
	}
	d.Answer, d.Blocks = answer, blocks
	return d
}

type runFrame struct {
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data"`
}

func (p person) events(ctx context.Context, run string) (string, []json.RawMessage, []runFrame, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.origin+"/api/v2/going-runs/"+run+"/events", nil)
	if err != nil {
		return "", nil, nil, err
	}
	request.Header.Set(personHeader, p.login)
	request.Header.Set("Accept", "text/event-stream")
	response, err := p.client.Do(request)
	if err != nil {
		return "", nil, nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", nil, nil, fmt.Errorf("HTTP %d", response.StatusCode)
	}
	var answer string
	var blocks []json.RawMessage
	var frames []runFrame
	lines := bufio.NewScanner(response.Body)
	lines.Buffer(make([]byte, 0, 1<<20), 16<<20)
	name := ""
	for lines.Scan() {
		line := lines.Text()
		if event, found := strings.CutPrefix(line, "event:"); found {
			name = strings.TrimSpace(event)
			continue
		}
		data, found := strings.CutPrefix(line, "data:")
		if !found {
			continue
		}
		data = strings.TrimSpace(data)
		frame := runFrame{Event: name, Data: json.RawMessage(data)}
		if !json.Valid(frame.Data) {
			frame.Data, _ = json.Marshal(data)
		}
		frames = append(frames, frame)
		switch name {
		case "reply":
			var reply struct {
				Text string `json:"text"`
			}
			if json.Unmarshal([]byte(data), &reply) == nil && reply.Text != "" {
				answer = reply.Text
			}
		case "block":
			blocks = append(blocks, json.RawMessage(data))
		case "end":
			return answer, blocks, frames, nil
		}
	}
	if err := lines.Err(); err != nil {
		return answer, blocks, frames, err
	}
	return answer, blocks, frames, nil
}
