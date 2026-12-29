// Command going-bakeoff measures the command bar's decision model on the decision cases of R13
// (going/bakeoff/cases.json): for each case, the right action and the right line on top (R2) on at
// least 95% of the answers, and 95% of the answers in under 500 ms. It reads each case with the
// server's own code (api.ReadLine through api.Decider, then question.FirstLine), one case at a
// time, so each time is one case's own.
//
// Usage:
//
//	go run ./cmd/going-bakeoff --key-file <file> [--endpoint <url>] [--model <id>] [--repeats <n>] [--cases <file>] [--out <file>]
//	go run ./cmd/going-bakeoff --score <file> [--cases <file>]
//
// --out keeps every answer as JSON. --score calls no model: it scores the answers a run kept against
// the cases of --cases, which is how a change of the labels is shown to move the score. The command
// exits 0 when both floors are met, 1 when one is missed or the run fails, and 2 on a usage error.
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
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/bakeoff"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

const asker = "ana@example.com"

type savedRun struct {
	Model    string           `json:"model"`
	Endpoint string           `json:"endpoint"`
	Started  time.Time        `json:"started"`
	Repeats  int              `json:"repeats"`
	Answers  []bakeoff.Answer `json:"answers"`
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
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *score == "" && strings.TrimSpace(*keyFile) == "" || *repeats < 1 || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "going-bakeoff: give --key-file <file> to measure, or --score <file> to score kept answers")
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
	decide := func(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
		result, err := decider.Decide(ctx, questions, state)
		if err != nil {
			return nil, err
		}
		if result.Fault != "" {
			return nil, fmt.Errorf("the decision model answered with the fault %s", result.Fault)
		}
		return result.Answers, nil
	}
	saved := savedRun{Model: model, Endpoint: endpoint, Started: time.Now().UTC(), Repeats: repeats}
	for repeat := 1; repeat <= repeats; repeat++ {
		for i, c := range cases {
			if ctx.Err() != nil {
				return savedRun{}, ctx.Err()
			}
			request := changeplan.Request{Words: c.Words, Person: asker, Now: time.Now(), Issue: c.Context.Issue, Project: c.Context.Project}
			started := time.Now()
			reading := api.ReadLine(ctx, decide, request)
			answer := bakeoff.Answer{Case: i, Repeat: repeat, Words: c.Words, Millis: float64(time.Since(started).Microseconds()) / 1000}
			answer.Line, answer.Decided = question.FirstLine(reading)
			answer.Asks = reading.Asks
			switch {
			case reading.Writes == nil || reading.Asks == nil:
				answer.Error, answer.Line = "the decision model gave no reading", ""
			case reading.Writes.Change:
				answer.Writes = bakeoff.WritesChange
			case reading.Writes.Create:
				answer.Writes = bakeoff.WritesCreate
			default:
				answer.Writes = bakeoff.WritesNone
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
	fmt.Fprintf(w, "right action: %s\n", share(r.RightWrites))
	fmt.Fprintf(w, "right line on top: %s\n", share(r.RightLine))
	fmt.Fprintf(w, "right action and line: %s, floor %.0f%%\n", share(r.Right), 100*bakeoff.RightFloor)
	fmt.Fprintf(w, "in under 500 ms: %s, floor %.0f%%; p50 %.0f ms, p95 %.0f ms\n", share(r.InTime), 100*bakeoff.InTimeFloor, r.P50, r.P95)
	fmt.Fprintf(w, "unanswered: %d\n", r.Unanswered)
	for _, m := range r.Misses {
		got := m.GotWrites + "/" + m.GotLine
		if m.Error != "" {
			got = m.Error
		}
		fmt.Fprintf(w, "  miss: case %d, repeat %d, %q: want %s/%s, got %s\n", m.Case, m.Repeat, m.Words, m.WantWrites, m.WantLine, got)
	}
	if r.Meets() {
		fmt.Fprintln(w, "RESULT: meets both floors of R13")
		return
	}
	fmt.Fprintln(w, "RESULT: misses a floor of R13")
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
