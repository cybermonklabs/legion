package question

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
)

const (
	liveBefore = "Which words, searched on the web, best find what `request` needs from the web? Choose the shortest that still say what to find."
	liveStrict = liveBefore + " Choose words that hold an `earlier` question only when `request` cannot be understood without that question."
)

type liveRun struct {
	*fakeRun
	model   agentloop.Model
	variant string
	log     []map[string]any
}

func (r *liveRun) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	if q, held := questions[pickSearch]; held {
		switch r.variant {
		case "before":
			q.Instructions = liveBefore
		case "strict":
			q.Instructions = liveStrict
		}
		questions[pickSearch] = q
	}
	started := time.Now()
	res, err := agentloop.Decide(ctx, agentloop.DecideRequest{Model: r.model, State: state, Questions: questions, Bounds: agentloop.Bounds{Time: time.Second}})
	entry := map[string]any{"ms": time.Since(started).Milliseconds(), "asked": questions[pickSearch].Instructions, "options": json.RawMessage(questions[pickSearch].Criteria), "state": state}
	if err != nil {
		entry["err"] = err.Error()
		r.log = append(r.log, entry)
		return nil, err
	}
	entry["answers"], entry["fault"], entry["detail"] = res.Answers, res.Fault, res.Detail
	r.log = append(r.log, entry)
	return res.Answers, nil
}

type liveCase struct {
	name, kind, earlier, earlierAnswer, words string
	demo                                      bool
}

const (
	demoEarlier = "Who is working on DEMO-7, and what does its open ask say about the column order?"
	demoAnswer  = "The planner session session-planner-01 holds DEMO-7 (Board: drag to reorder columns). Its open ask: is the column order saved for each person, or is it the same for everyone on the board?"
	followUp    = "and what do others say about that? search the web"
)

var liveCases = []liveCase{
	{name: "own-1", kind: "own", earlier: demoEarlier, earlierAnswer: demoAnswer, demo: true, words: "does DEMO-7 still fit what the latest PostgreSQL release says about column order? search the web"},
	{name: "own-2", kind: "own", earlier: demoEarlier, earlierAnswer: demoAnswer, demo: true, words: "search the web: does the latest React release change how drag and drop should work, and does DEMO-7's plan still hold?"},
	{name: "own-3", kind: "own", earlier: demoEarlier, earlierAnswer: demoAnswer, demo: true, words: "search the web for what WCAG 2.2 says about drag and drop, and tell me whether DEMO-7's drag handle meets it"},
	{name: "own-4", kind: "own", earlier: demoEarlier, earlierAnswer: demoAnswer, demo: true, words: "does the way DEMO-7 saves the column order match what the PostgreSQL documentation recommends for storing ordered lists? search the web"},
	{name: "own-5", kind: "own", earlier: demoEarlier, earlierAnswer: demoAnswer, demo: true, words: "search the web: is the dnd-kit library still maintained, and would it suit the drag handle in DEMO-7's plan?"},
	{name: "own-6", kind: "own", earlier: demoEarlier, earlierAnswer: demoAnswer, demo: true, words: "what does MDN say about the HTML drag and drop API on touch screens, and does DEMO-7's plan cover touch? search the web"},
	{name: "follow-1", kind: "follow", earlier: "search the web: what is the latest major release of PostgreSQL", earlierAnswer: "PostgreSQL 18 is the newest major release, per its announcement.", words: followUp},
	{name: "follow-2", kind: "follow", earlier: "does DEMO-7 still fit what the latest PostgreSQL release says about column order? search the web", earlierAnswer: "DEMO-7 saves one column order for each board; the PostgreSQL 18 release notes say nothing about column order.", demo: true, words: followUp},
	{name: "follow-3", kind: "follow", earlier: "search the web: what does WCAG 2.2 say about drag and drop", earlierAnswer: "WCAG 2.2 success criterion 2.5.7 asks for a way to do each drag with single pointer moves.", words: followUp},
}

func liveItems() []citation {
	return []citation{
		{ref: "1", text: "DEMO-7 Board: drag to reorder columns. In progress, priority P1, claimed by session-planner-01. Open ask a02: Is the column order saved for each person, or is it the same for everyone on the board?"},
		{ref: "2", text: "Comment on DEMO-7: The column order must survive a page reload."},
		{ref: "3", text: "Message on DEMO-7: Plan draft: 1) a drag handle on each column header, 2) save the order, 3) tests. Waiting on the ask about saving the order for each person."},
	}
}

func TestLiveOutsideSearchWords(t *testing.T) {
	endpoint, tokenFile, out := os.Getenv("LIVE_DECISION_ENDPOINT"), os.Getenv("LIVE_DECISION_TOKEN_FILE"), os.Getenv("LIVE_OUT")
	if endpoint == "" || out == "" {
		t.Skip("no live decision model")
	}
	tries, _ := strconv.Atoi(os.Getenv("LIVE_TRIES"))
	model := agentloop.Model{Endpoint: agentloop.Endpoint{Kind: agentloop.SystemOne, BaseURL: endpoint, Token: func(context.Context) (string, error) {
		held, err := os.ReadFile(tokenFile)
		return strings.TrimSpace(string(held)), err
	}}, ID: os.Getenv("LIVE_DECISION_MODEL")}
	file, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	encoder := json.NewEncoder(file)
	for _, variant := range strings.Split(os.Getenv("LIVE_VARIANTS"), ",") {
		for _, c := range liveCases {
			for try := 1; try <= tries; try++ {
				run := &liveRun{fakeRun: &fakeRun{}, model: model, variant: variant}
				request := Request{Words: c.words, Project: "DEMO", Path: "/projects/DEMO", Earlier: []Turn{{Words: c.earlier, Answer: c.earlierAnswer}}, Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC), Level: "fast"}
				a := newAnswer(run, request)
				a.projects = []projectRead{{Key: "DEMO", Name: "Demo"}, {Key: "OPS", Name: "Ops"}}
				if c.demo {
					a.cites = liveItems()
				}
				a.look.web = true
				readErr := a.readOutside(t.Context())
				var sent []string
				for _, went := range run.went {
					if went.Kind == OutsideWebSearch {
						sent = append(sent, went.Query)
					}
				}
				line := map[string]any{"at": time.Now().UTC().Format(time.RFC3339Nano), "variant": variant, "case": c.name, "kind": c.kind, "try": try, "earlier": c.earlier, "words": c.words, "sent": sent, "decisions": run.log}
				if readErr != nil {
					line["err"] = readErr.Error()
				}
				if err := encoder.Encode(line); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}
