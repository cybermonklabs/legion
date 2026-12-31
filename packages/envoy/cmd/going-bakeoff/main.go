// Command going-bakeoff measures the command bar's decision model on the decision cases of R13
// (going/bakeoff/cases.json), with two numbers, each with a floor of 95% of the answers.
//
// The right line is the right kind of write (none, new issues, or a change, from the case's
// action) and the right line on top (R2), with 95% of the answers in under 500 ms. It reads each
// case through the server's own function, api.ReadGoingLine with the case's page as the bar sends
// it, and names the line with question.FirstLine, one case at a time, so each time is one case's
// own, and a do line's time holds its wait for the changes it names. An answer the server would
// give with decided false, because no decision came back in its 500 ms, counts as unanswered,
// which is a wrong line. One read of other words, which is not scored, opens the connection first,
// as a running server's connection is already open.
//
// The right action is the write operations of the server's catalogue (api.BuildGoingAPI) that
// changeplan.ChooseOperations chooses for the same words and page, with the same decision model:
// one operation of each change the case asks for and no other, and nothing for a case whose action
// is none. A choice that goes to the planner's full run, as the words ask for more writes than it
// chose, is right only when the case asks for more changes than were chosen and every chosen write
// is one of them (bakeoff.Case.RightHandoff). No plan is built and nothing is written. An action
// whose choice failed is unanswered, which is a wrong action. Beside the floors, the report gives
// the do lines that name their changes, and the answers to cases of three or more changes that
// chose every one of them.
//
// Usage:
//
//	go run ./cmd/going-bakeoff --key-file <file> [--endpoint <url>] [--model <id>] [--repeats <n>] [--cases <file>] [--out <file>]
//	go run ./cmd/going-bakeoff --score <file> [--cases <file>] [--moved]
//
// --out keeps every answer as JSON. --score calls no model: it scores the answers a run kept against
// the cases of --cases, which is how a change of the labels is shown to move the score. --moved
// scores against the same cases with every change moved to operations that none of its case's
// changes names (bakeoff.MovedChanges), the control of the right action, which must then read
// under its floor with the right line unchanged; it fails when a case's changes cannot all move.
// The command exits 0 when both floors and the time floor are met, in each repeat on its own as
// well, 1 when they are not or the run fails, and 2 on a usage error.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/bakeoff"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

const (
	coldWords = "close DEMO-1, it shipped"
	warmUp    = "open the connection to the decision model"
)

type savedRun struct {
	Model    string           `json:"model"`
	Endpoint string           `json:"endpoint"`
	Started  time.Time        `json:"started"`
	Repeats  int              `json:"repeats"`
	Cold     *coldLine        `json:"cold,omitempty"`
	Answers  []bakeoff.Answer `json:"answers"`
}

type coldLine struct {
	Words    string  `json:"words"`
	Millis   float64 `json:"ms"`
	Answered bool    `json:"answered"`
}

func firstLine(ctx context.Context, decider *api.Decider, catalogue goingapi.Catalogue) *coldLine {
	started := time.Now()
	reading, _ := api.ReadGoingLine(ctx, decider, catalogue, coldWords, nil)
	_, decided := question.FirstLine(reading)
	return &coldLine{Words: coldWords, Millis: float64(time.Since(started).Microseconds()) / 1000, Answered: decided}
}

func warm(ctx context.Context, choices decisions, catalogue goingapi.Catalogue) {
	var both sync.WaitGroup
	for range 2 {
		both.Go(func() { _, _ = choices.choose(ctx, bakeoff.Case{Words: warmUp}, catalogue) })
	}
	both.Wait()
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("going-bakeoff", flag.ContinueOnError)
	flags.SetOutput(stderr)
	endpoint := flags.String("endpoint", "https://api.typesafe.ai", "the decision model's base URL")
	model := flags.String("model", "jev-latest", "the decision model, one going/decision_models.json holds")
	keyFile := flags.String("key-file", "", "the file holding the decision model's key")
	casesPath := flags.String("cases", "", "a cases file to use in place of going/bakeoff/cases.json")
	repeats := flags.Int("repeats", 1, "how many times every case is asked")
	out := flags.String("out", "", "a file to keep every answer in, as JSON")
	score := flags.String("score", "", "a file of kept answers to score again, calling no model")
	moved := flags.Bool("moved", false, "score against the cases with every change moved to other operations, the control of the right action")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *score == "" && strings.TrimSpace(*keyFile) == "" || *moved && *score == "" || *repeats < 1 || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "going-bakeoff: give --key-file <file> to measure, or --score <file> to score kept answers, with --moved only beside --score")
		return 2
	}
	cases, err := loadCases(*casesPath)
	if err != nil {
		fmt.Fprintln(stderr, "going-bakeoff:", err)
		return 1
	}
	var measured savedRun
	if *score != "" {
		measured, err = readRun(*score)
	} else {
		measured, err = measure(ctx, cases, *endpoint, *model, *keyFile, *repeats, stderr)
		if err == nil && *out != "" {
			err = writeRun(*out, measured)
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "going-bakeoff:", err)
		return 1
	}
	if *moved {
		if cases, err = bakeoff.MovedChanges(cases); err != nil {
			fmt.Fprintln(stderr, "going-bakeoff:", err)
			return 1
		}
	}
	report, err := bakeoff.Score(cases, measured.Answers)
	if err != nil {
		fmt.Fprintln(stderr, "going-bakeoff:", err)
		return 1
	}
	printReport(stdout, measured, report)
	if !report.Meets() {
		return 1
	}
	return 0
}

func loadCases(path string) ([]bakeoff.Case, error) {
	if path == "" {
		return bakeoff.Load(bakeoff.Files)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return bakeoff.Parse(data)
}

func measure(ctx context.Context, cases []bakeoff.Case, endpoint, model, keyFile string, repeats int, stderr io.Writer) (savedRun, error) {
	decider, measured := api.NewDecider(agentloop.Model{ID: model, Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: strings.TrimRight(endpoint, "/"), Token: going.FileTokenSource{Path: keyFile}.Token,
	}})
	if !measured {
		return savedRun{}, fmt.Errorf("%s is not a model going/decision_models.json holds, so the server would not use it", model)
	}
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		return savedRun{}, err
	}
	choices := decisions{decider: decider}
	cold := firstLine(ctx, decider, catalogue)
	warm(ctx, choices, catalogue)
	saved := savedRun{Model: model, Endpoint: endpoint, Started: time.Now().UTC(), Repeats: repeats, Cold: cold}
	for repeat := 1; repeat <= repeats; repeat++ {
		for i, c := range cases {
			if ctx.Err() != nil {
				return savedRun{}, ctx.Err()
			}
			page := &goingrun.Context{Path: c.Context.Path, Project: c.Context.Project, Issue: c.Context.Issue, Block: c.Context.Block}
			started := time.Now()
			reading, named := api.ReadGoingLine(ctx, decider, catalogue, c.Words, page)
			answer := bakeoff.Answer{Case: i, Repeat: repeat, Words: c.Words, Millis: float64(time.Since(started).Microseconds()) / 1000}
			answer.Line, answer.Decided = question.FirstLine(reading)
			answer.Asks = reading.Asks
			if named != nil {
				answer.Named, answer.NamedPlanner, answer.NamedAsked = named.Operations, named.Planner, named.Asked
			}
			switch {
			case !answer.Decided:
				answer.Error, answer.Line = "no decision came back in the server's 500 ms", ""
			case reading.Writes.Change:
				answer.Writes = bakeoff.WritesChange
			case reading.Writes.Create:
				answer.Writes = bakeoff.WritesCreate
			default:
				answer.Writes = bakeoff.WritesNone
			}
			started = time.Now()
			chosen, err := choices.choose(ctx, c, catalogue)
			answer.ActionMillis = float64(time.Since(started).Microseconds()) / 1000
			answer.Operations, answer.Planner, answer.Asked = chosen.Operations, chosen.Planner, chosen.Asked
			answer.Chose = err == nil
			if err != nil {
				answer.ActionError = err.Error()
			}
			saved.Answers = append(saved.Answers, answer)
		}
		fmt.Fprintf(stderr, "going-bakeoff: repeat %d of %d asked\n", repeat, repeats)
	}
	return saved, nil
}

func printReport(w io.Writer, run savedRun, r bakeoff.Report) {
	share := func(n int) string {
		return fmt.Sprintf("%d of %d (%.1f%%)", n, r.Answers, 100*r.Share(n))
	}
	fmt.Fprintf(w, "going-bakeoff: %s at %s, %d cases asked %d times\n", run.Model, run.Endpoint, r.Cases, run.Repeats)
	fmt.Fprintf(w, "right line, kind of write: %s\n", share(r.RightWrites))
	fmt.Fprintf(w, "right line, line on top: %s\n", share(r.RightLineOnTop))
	fmt.Fprintf(w, "right line: %s, floor %.0f%%\n", share(r.RightLine), 100*bakeoff.RightFloor)
	fmt.Fprintf(w, "right line in under 500 ms: %s, floor %.0f%%; p50 %.0f ms, p95 %.0f ms\n", share(r.InTime), 100*bakeoff.InTimeFloor, r.P50, r.P95)
	fmt.Fprintf(w, "do lines, with their wait for the changes they name: p50 %.0f ms, p95 %.0f ms\n", r.DoP50, r.DoP95)
	switch {
	case run.Cold == nil:
		fmt.Fprintln(w, "first line on a cold server: not measured in this run")
	case run.Cold.Answered:
		fmt.Fprintf(w, "first line on a cold server: %.0f ms, answered (measured on its own, outside the score)\n", run.Cold.Millis)
	default:
		fmt.Fprintf(w, "first line on a cold server: %.0f ms, not answered (measured on its own, outside the score)\n", run.Cold.Millis)
	}
	fmt.Fprintf(w, "right line unanswered: %d, each a wrong line\n", r.Unanswered)
	fmt.Fprintf(w, "right action: %s, floor %.0f%%\n", share(r.RightAction), 100*bakeoff.RightFloor)
	fmt.Fprintf(w, "right action handed to the planner: %d of %d handed, each right only with more changes asked than chosen and every chosen write right\n", r.RightPlanner, r.Planner)
	fmt.Fprintf(w, "right action unanswered: %d, each a wrong action; p50 %.0f ms, p95 %.0f ms, no time floor\n", r.ActionUnanswered, r.ActionP50, r.ActionP95)
	fmt.Fprintf(w, "do lines that name their changes: %d of %d, %d of them the action's own writes in its order\n", r.NamedLines, r.DoLines, r.NamedAsChosen)
	if r.Many == 0 {
		fmt.Fprintf(w, "right action, %d or more changes: no such case, so not measured\n", bakeoff.ManyChanges)
	} else {
		fmt.Fprintf(w, "right action, %d or more changes: a do line that says nothing wrong %d of %d (%.1f%%), floor %.0f%%; %d of them name every change, %d name some and the planner; writes named %d of %d, no floor\n",
			bakeoff.ManyChanges, r.RightMany, r.Many, 100*float64(r.RightMany)/float64(r.Many), 100*bakeoff.RightFloor, r.EveryNamed, r.HandedMany, r.WritesNamed, r.ManyWrites)
	}
	for _, each := range r.Repeats {
		fmt.Fprintf(w, "repeat %d: right line %d and right action %d of %d, in under 500 ms %d, unanswered %d and %d, p95 %.0f ms, do lines p95 %.0f ms, meets %t\n",
			each.Repeat, each.RightLine, each.RightAction, each.Answers, each.InTime, each.Unanswered, each.ActionUnanswered, each.P95, each.DoP95, each.Meets())
	}
	for _, m := range r.Misses {
		if !m.RightLine {
			got := m.GotWrites + "/" + m.GotLine
			if m.Error != "" {
				got = m.Error
			}
			fmt.Fprintf(w, "  line miss: case %d, repeat %d, %q: want %s/%s, got %s\n", m.Case, m.Repeat, m.Words, m.WantWrites, m.WantLine, got)
		}
		if !m.RightAction {
			got := "[" + strings.Join(m.GotOperations, "; ") + "]"
			if m.GotPlanner {
				got += " and the planner"
			}
			if m.Stated {
				got = "the " + m.GotLine + " line names " + got
			}
			if m.ActionError != "" {
				got = m.ActionError
			}
			fmt.Fprintf(w, "  action miss: case %d, repeat %d, %q: want %s, got %s\n", m.Case, m.Repeat, m.Words, wanted(m.Changes), got)
		}
	}
	if r.Meets() {
		fmt.Fprintln(w, "RESULT: meets the floors of R13")
		return
	}
	fmt.Fprintln(w, "RESULT: misses a floor of R13")
}

func wanted(changes []bakeoff.Action) string {
	said := make([]string, len(changes))
	for i, change := range changes {
		said[i] = change.String()
	}
	return "[" + strings.Join(said, "; ") + "]"
}

type decisions struct {
	changeplan.Source
	decider *api.Decider
}

func (d decisions) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	result, err := d.decider.Decide(ctx, questions, state)
	if err != nil {
		return nil, err
	}
	if result.Fault != "" {
		return nil, changeplan.ModelFault{Fault: result.Fault, Detail: result.Detail}
	}
	return result.Answers, nil
}

func (d decisions) choose(ctx context.Context, c bakeoff.Case, catalogue goingapi.Catalogue) (changeplan.Choice, error) {
	return changeplan.ChooseOperations(ctx, d, changeplan.Request{Words: c.Words, Issue: c.Context.Issue, Project: c.Context.Project,
		Path: c.Context.Path, Block: c.Context.Block}, catalogue)
}

func writeRun(path string, run savedRun) error {
	data, err := json.MarshalIndent(run, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

func readRun(path string) (savedRun, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return savedRun{}, err
	}
	var saved savedRun
	if err := json.Unmarshal(data, &saved); err != nil {
		return savedRun{}, fmt.Errorf("read %s: %w", path, err)
	}
	if len(saved.Answers) == 0 {
		return savedRun{}, errors.New(path + " holds no answer")
	}
	return saved, nil
}
