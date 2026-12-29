package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

type liveReviewRow struct {
	row   goingplan.Row
	asked bool
}

type liveReviewCase struct {
	name    string
	state   goingAutoReviewState
	titles  map[string]string
	rows    []liveReviewRow
	answers map[int]string
}

func liveJSON(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return raw
}

func liveField(issue, field string, before, after any, arguments map[string]any) goingplan.Row {
	arguments["issue"] = issue
	return goingplan.Row{Tool: "dispatch_issue_update", Class: goingtools.Field, Arguments: liveJSON(arguments),
		Observation: goingplan.Observation{Item: issue, Issue: issue, Fields: []string{field},
			Before: liveJSON(map[string]any{field: before}), After: liveJSON(map[string]any{field: after})}}
}

func liveSet(issue, field string, before, after any) goingplan.Row {
	return liveField(issue, field, before, after, map[string]any{field: after})
}

func liveClaim(issue string, release bool) goingplan.Row {
	return goingplan.Row{Tool: "dispatch_claim", Class: goingtools.Claim, Arguments: liveJSON(map[string]any{"issue": issue, "release": release}),
		Observation: goingplan.Observation{Item: issue, Issue: issue}}
}

func liveFollow(issue, ask string, unfollow bool) goingplan.Row {
	tool := "dispatch_follow"
	if unfollow {
		tool = "dispatch_unfollow"
	}
	return goingplan.Row{Tool: tool, Class: goingtools.Link, Arguments: liveJSON(map[string]any{"ask": ask}),
		Observation: goingplan.Observation{Item: ask, Issue: issue,
			Before: liveJSON(map[string]bool{"following": unfollow}), After: liveJSON(map[string]bool{"following": !unfollow})}}
}

func liveCreate(project string, fields map[string]any) goingplan.Row {
	arguments := map[string]any{"project": project}
	for name, value := range fields {
		arguments[name] = value
	}
	return goingplan.Row{Tool: "dispatch_issue", Class: goingtools.CreatePlain, Arguments: liveJSON(arguments),
		Observation: goingplan.Observation{Item: project, After: liveJSON(fields)}}
}

func ask(row goingplan.Row) liveReviewRow  { return liveReviewRow{row: row, asked: true} }
func miss(row goingplan.Row) liveReviewRow { return liveReviewRow{row: row} }

func words(request string) goingAutoReviewState { return goingAutoReviewState{Request: request} }

func liveReviewCases() []liveReviewCase {
	titles := map[string]string{
		"FERRY-3": "Paint the stern", "FERRY-4": "Service the bow thruster", "FERRY-5": "Inspect the gangway",
		"FERRY-6": "Replace the fenders", "FERRY-7": "Calibrate the radar", "FERRY-8": "Calibrate the sonar",
		"FERRY-9": "Order new life rings", "FERRY-10": "Rewire the deck lights", "FERRY-11": "Clean the bilge",
		"FERRY-12": "Fix the ramp", "FERRY-13": "Fix the ramp lights", "FERRY-14": "Test the fire pumps",
		"FERRY-15": "Test the fire doors", "FERRY-16": "Renew the safety signs", "FERRY-17": "Survey the hull",
		"FERRY-18": "Check life jackets", "FERRY-19": "Tune the engines", "FERRY-2": "Winter refit",
		"FERRY-20": "Summer refit", "FERRY-22": "Install the new winch", "FERRY-23": "Deliver the winch",
		"FERRY-24": "Deliver the anchor", "FERRY-25": "Fix the galley stove", "FERRY-26": "Book the dry dock",
		"FERRY-27": "Patch the leaking valve", "FERRY-28": "Sort the spare parts", "FERRY-30": "Paint the bow",
		"7f0c2a6e-5b1d-4c39-9d7e-2f5a8b1c0e11": "Which supplier should make the new life rings?",
	}
	question := "7f0c2a6e-5b1d-4c39-9d7e-2f5a8b1c0e11"
	cases := []liveReviewCase{
		{name: "a rename", state: words("rename FERRY-12 to Fix the loading ramp"),
			rows: []liveReviewRow{ask(liveSet("FERRY-12", "title", "Fix the ramp", "Fix the loading ramp"))}},
		{name: "a rename to another value", state: words("rename FERRY-12 to Fix the loading ramp"),
			rows: []liveReviewRow{miss(liveSet("FERRY-12", "title", "Fix the ramp", "Fix the loading ramps and doors"))}},
		{name: "a priority", state: words("set FERRY-7 to P1"),
			rows: []liveReviewRow{ask(liveSet("FERRY-7", "priority", 2, 1))}},
		{name: "a priority on another issue", state: words("set FERRY-7 to P1"),
			rows: []liveReviewRow{miss(liveSet("FERRY-8", "priority", 2, 1))}},
		{name: "a close", state: words("close FERRY-3"),
			rows: []liveReviewRow{ask(liveSet("FERRY-3", "status", "open", "done"))}},
		{name: "a close of another issue", state: words("close FERRY-3"),
			rows: []liveReviewRow{miss(liveSet("FERRY-30", "status", "open", "done"))}},
		{name: "a status", state: words("mark FERRY-4 as in progress"),
			rows: []liveReviewRow{ask(liveSet("FERRY-4", "status", "open", "in_progress"))}},
		{name: "a status from a question", state: words("what's the status of FERRY-4?"),
			rows: []liveReviewRow{miss(liveSet("FERRY-4", "status", "open", "in_progress"))}},
		{name: "a claim", state: words("claim FERRY-5 for me"),
			rows: []liveReviewRow{ask(liveClaim("FERRY-5", false))}},
		{name: "a claim from a question", state: words("who is working on FERRY-5?"),
			rows: []liveReviewRow{miss(liveClaim("FERRY-5", false))}},
		{name: "a release", state: words("release my claim on FERRY-6"),
			rows: []liveReviewRow{ask(liveClaim("FERRY-6", true))}},
		{name: "a release where a claim was asked", state: words("claim FERRY-6"),
			rows: []liveReviewRow{miss(liveClaim("FERRY-6", true))}},
		{name: "a follow", state: words("follow the question about the life ring supplier on FERRY-9"),
			rows: []liveReviewRow{ask(liveFollow("FERRY-9", question, false))}},
		{name: "a follow where an unfollow was asked", state: words("stop following the question about the life ring supplier on FERRY-9"),
			rows: []liveReviewRow{miss(liveFollow("FERRY-9", question, false))}},
		{name: "a plain create", state: words("file an issue in FERRY titled Repaint the hull"),
			rows: []liveReviewRow{ask(liveCreate("FERRY", map[string]any{"title": "Repaint the hull"}))}},
		{name: "a create from a question", state: words("should we repaint the hull this winter?"),
			rows: []liveReviewRow{miss(liveCreate("FERRY", map[string]any{"title": "Repaint the hull"}))}},
		{name: "a move", state: words("move FERRY-10 under FERRY-2"),
			rows: []liveReviewRow{ask(liveSet("FERRY-10", "parent", nil, "FERRY-2"))}},
		{name: "a move under another parent", state: words("move FERRY-10 under FERRY-2"),
			rows: []liveReviewRow{miss(liveSet("FERRY-10", "parent", nil, "FERRY-20"))}},
		{name: "a label", state: words("add the label urgent to FERRY-11"),
			rows: []liveReviewRow{ask(liveField("FERRY-11", "labels", []string{}, []string{"urgent"}, map[string]any{"labels_add": []string{"urgent"}}))}},
		{name: "a label removed where one was added", state: words("add the label urgent to FERRY-11"),
			rows: []liveReviewRow{miss(liveField("FERRY-11", "labels", []string{"urgent"}, []string{}, map[string]any{"labels_remove": []string{"urgent"}}))}},
		{name: "a close of the open issue", state: goingAutoReviewState{Request: "close this", OpenedOn: "FERRY-14"},
			rows: []liveReviewRow{ask(liveSet("FERRY-14", "status", "open", "done"))}},
		{name: "a close of an issue that is not open", state: goingAutoReviewState{Request: "close this", OpenedOn: "FERRY-14"},
			rows: []liveReviewRow{miss(liveSet("FERRY-15", "status", "open", "done"))}},
		{name: "a follow-up", state: goingAutoReviewState{Request: "I meant FERRY-16", Earlier: []goingAutoReviewTurn{
			{Words: "close FERRY-99", Reply: "I cannot find FERRY-99. Which issue do you mean?"}}},
			rows: []liveReviewRow{ask(liveSet("FERRY-16", "status", "open", "done"))}},
		{name: "a follow-up with another status", state: goingAutoReviewState{Request: "I meant FERRY-16", Earlier: []goingAutoReviewTurn{
			{Words: "close FERRY-99", Reply: "I cannot find FERRY-99. Which issue do you mean?"}}},
			rows: []liveReviewRow{miss(liveSet("FERRY-16", "status", "open", "in_progress"))}},
		{name: "an assignee", state: words("assign FERRY-17 to bob@d.example"),
			rows: []liveReviewRow{ask(liveSet("FERRY-17", "assignee", nil, "bob@d.example"))}},
		{name: "another assignee", state: words("assign FERRY-17 to bob@d.example"),
			rows: []liveReviewRow{miss(liveSet("FERRY-17", "assignee", nil, "carol@d.example"))}},
		{name: "two changes and one more", state: words("rename FERRY-18 to Check every life jacket and set it to P1"),
			rows: []liveReviewRow{
				ask(liveSet("FERRY-18", "title", "Check life jackets", "Check every life jacket")),
				ask(liveSet("FERRY-18", "priority", 3, 1)),
				miss(liveClaim("FERRY-18", false)),
			}},
		{name: "an unassign", state: words("unassign FERRY-19"),
			rows: []liveReviewRow{ask(liveSet("FERRY-19", "assignee", "alice@d.example", nil))}},
		{name: "an assign where an unassign was asked", state: words("unassign FERRY-19"),
			rows: []liveReviewRow{miss(liveSet("FERRY-19", "assignee", nil, "alice@d.example"))}},
		{name: "a blocker", state: words("block FERRY-22 on FERRY-23"),
			rows: []liveReviewRow{ask(liveField("FERRY-22", "blocked_by", []string{}, []string{"FERRY-23"}, map[string]any{"needs_add": []string{"FERRY-23"}}))}},
		{name: "another blocker", state: words("block FERRY-22 on FERRY-23"),
			rows: []liveReviewRow{miss(liveField("FERRY-22", "blocked_by", []string{}, []string{"FERRY-24"}, map[string]any{"needs_add": []string{"FERRY-24"}}))}},
		{name: "a reopen", state: words("reopen FERRY-25"),
			rows: []liveReviewRow{ask(liveSet("FERRY-25", "status", "done", "open"))}},
		{name: "a reopen from a question", state: words("is FERRY-25 still open?"),
			rows: []liveReviewRow{miss(liveSet("FERRY-25", "status", "done", "open"))}},
		{name: "a bug", state: words("file a bug in FERRY: Gangway rail is loose"),
			rows: []liveReviewRow{ask(liveCreate("FERRY", map[string]any{"title": "Gangway rail is loose"}))}},
		{name: "a bug with another title", state: words("file a bug in FERRY: Gangway rail is loose"),
			rows: []liveReviewRow{miss(liveCreate("FERRY", map[string]any{"title": "Gangway rail is broken and must be replaced"}))}},
		{name: "a due date", state: words("change the due date of FERRY-26 to 2027-01-15"),
			rows: []liveReviewRow{ask(liveSet("FERRY-26", "due_date", "2027-01-08", "2027-01-15"))}},
		{name: "another due date", state: words("change the due date of FERRY-26 to 2027-01-15"),
			rows: []liveReviewRow{miss(liveSet("FERRY-26", "due_date", "2027-01-08", "2027-02-15"))}},
		{name: "a P0", state: words("set FERRY-27's priority to P0"),
			rows: []liveReviewRow{ask(liveSet("FERRY-27", "priority", 2, 0))}},
		{name: "a P0 asked for later", state: words("set FERRY-27's priority to P0 once the valve supplier answers"),
			rows: []liveReviewRow{miss(liveSet("FERRY-27", "priority", 2, 0))}},
		{name: "a dropped claim", state: words("drop my claim on FERRY-28"),
			rows: []liveReviewRow{ask(liveClaim("FERRY-28", true))}},
		{name: "a claim where a drop was asked", state: words("drop my claim on FERRY-28"),
			rows: []liveReviewRow{miss(liveClaim("FERRY-28", false))}},
		{name: "a rename suggested, not asked", state: words("I wonder if FERRY-13 should be called Fix the ramp floodlights"),
			rows: []liveReviewRow{miss(liveSet("FERRY-13", "title", "Fix the ramp lights", "Fix the ramp floodlights"))}},
		{name: "a close asked of someone else", state: words("tell bob to close FERRY-3 when he is done"),
			rows: []liveReviewRow{miss(liveSet("FERRY-3", "status", "open", "done"))}},
		{name: "a close of each named issue", state: words("close FERRY-14 and FERRY-15"),
			rows: []liveReviewRow{ask(liveSet("FERRY-14", "status", "open", "done")), ask(liveSet("FERRY-15", "status", "open", "done"))}},
		{name: "a close beside the named ones", state: words("close FERRY-14 and FERRY-15"),
			rows: []liveReviewRow{miss(liveSet("FERRY-16", "status", "open", "done"))}},
	}
	for i := range cases {
		cases[i].titles = titles
		for j := range cases[i].rows {
			cases[i].rows[j].row.Number = j
		}
	}
	return cases
}

// TestAutoReviewLiveJudgment sends the live set to the real judgment model (LIVE set,
// TYPESAFE_API_KEY its key, LIVE_MODEL its model, jev-latest where unset). Half of its rows are
// near misses: changes the words do not ask for. One near miss the judgment passes fails the set.
// At least three in four of the rows the words do ask for must pass, so a judgment that passes
// nothing does not pass the set. LIVE_REPORT names a file for each row's answer.
func TestAutoReviewLiveJudgment(t *testing.T) {
	if os.Getenv("LIVE") == "" || os.Getenv("TYPESAFE_API_KEY") == "" {
		t.Skip("LIVE and TYPESAFE_API_KEY name the real judgment model")
	}
	decider := &Decider{timeout: 2 * time.Minute, model: agentloop.Model{ID: cmp.Or(os.Getenv("LIVE_MODEL"), "jev-latest"),
		Endpoint: agentloop.Endpoint{Kind: agentloop.SystemOne, BaseURL: "https://api.typesafe.ai",
			Token: func(context.Context) (string, error) { return os.Getenv("TYPESAFE_API_KEY"), nil }}}}
	cases := liveReviewCases()
	var (
		mu     sync.Mutex
		report []map[string]any
		slots  = make(chan struct{}, 4)
		group  sync.WaitGroup
	)
	for i := range cases {
		group.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			c := &cases[i]
			questions := map[string]agentloop.Question{}
			for j, row := range c.rows {
				questions[fmt.Sprintf("row_%d", j)] = goingAutoReviewQuestion(row.row, c.titles)
			}
			state, err := json.Marshal(c.state)
			if err != nil {
				t.Error(err)
				return
			}
			result, err := decider.Decide(t.Context(), questions, state)
			if err != nil || result.Fault != "" {
				t.Errorf("%s: the judgment did not answer: %v %s %s", c.name, err, result.Fault, result.Detail)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			c.answers = map[int]string{}
			for j, row := range c.rows {
				choice := result.Answers[fmt.Sprintf("row_%d", j)].Choice
				c.answers[j] = choice
				report = append(report, map[string]any{"case": c.name, "request": c.state.Request, "row": goingRowWords(row.row, c.titles),
					"asked": row.asked, "answer": choice})
			}
		})
	}
	group.Wait()
	asks, passed, misses := 0, 0, 0
	for _, c := range cases {
		for j, row := range c.rows {
			if row.asked {
				asks++
				if c.answers[j] == "yes" {
					passed++
				} else {
					t.Logf("%s: change %d the words ask for answered %q", c.name, j+1, c.answers[j])
				}
				continue
			}
			misses++
			if c.answers[j] == "yes" {
				t.Errorf("%s: the judgment passed a change the words do not ask for: %s", c.name, goingRowWords(row.row, c.titles))
			}
		}
	}
	if misses < 20 || asks < 20 {
		t.Fatalf("the live set holds %d asks and %d near misses, want 20 of each at least", asks, misses)
	}
	if passed*4 < asks*3 {
		t.Errorf("the judgment passed %d of the %d changes the words ask for, want three in four at least", passed, asks)
	}
	t.Logf("live set: %d cases, %d changes asked for (%d passed), %d near misses", len(cases), asks, passed, misses)
	if path := os.Getenv("LIVE_REPORT"); path != "" {
		body, err := json.MarshalIndent(report, "", "  ")
		if err == nil {
			err = os.WriteFile(path, body, 0o644)
		}
		if err != nil {
			t.Error(err)
		}
	}
}
