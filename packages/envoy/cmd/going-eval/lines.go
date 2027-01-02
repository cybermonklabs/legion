package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/eval"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

const lineBound = 500 * time.Millisecond

type lineRun struct {
	model   agentloop.Model
	extra   map[string]agentloop.Question
	limit   time.Duration
	tries   int
	workers int
	now     time.Time
	allAsk  bool
}

func lines(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("lines", flag.ContinueOnError)
	modelID := flags.String("model", "jev-latest", "the typed decision model")
	endpoint := flags.String("endpoint", "https://api.typesafe.ai", "the decision model's endpoint")
	keyFile := flags.String("key-file", "", "a file that holds the decision model's key; TYPESAFE_API_KEY when empty")
	sets := flags.String("sets", eval.LineSetDev+","+eval.LineSetSeen, "the case sets to read, comma separated")
	tries := flags.Int("tries", 3, "how many times each case is read")
	workers := flags.Int("parallel", 6, "how many cases are read at once")
	limit := flags.Duration("limit", 20*time.Second, "how long one reading may take")
	extraPath := flags.String("extra", "", "a JSON object of questions to add to the asks batch, by id: the words of a noul, or a whole question")
	out := flags.String("out", "", "the JSON lines file that gets each try")
	control := flags.String("control", "", controlAllAsk+" gives every reading the line ask without the model, so the run shows the floor failing")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("lines needs --out")
	}
	if *control != "" && *control != controlAllAsk {
		return fmt.Errorf("lines takes --control %s or none, not %q", controlAllAsk, *control)
	}
	key := ""
	if *control == "" {
		var err error
		if key, err = lineKey(*keyFile); err != nil {
			return err
		}
	}
	cases, err := eval.LoadLineCases()
	if err != nil {
		return err
	}
	seed, err := eval.LoadSeed(eval.Files)
	if err != nil {
		return err
	}
	run := lineRun{tries: *tries, workers: max(*workers, 1), limit: *limit, extra: map[string]agentloop.Question{}, now: seed.Now, allAsk: *control != "",
		model: agentloop.Model{ID: *modelID, Endpoint: agentloop.Endpoint{Kind: agentloop.SystemOne, BaseURL: *endpoint,
			Token: func(context.Context) (string, error) { return key, nil }}}}
	if *extraPath != "" {
		raw, err := os.ReadFile(*extraPath)
		if err != nil {
			return err
		}
		var asked map[string]json.RawMessage
		if err := json.Unmarshal(raw, &asked); err != nil {
			return fmt.Errorf("%s: %w", *extraPath, err)
		}
		for id, each := range asked {
			var instructions string
			if json.Unmarshal(each, &instructions) == nil {
				run.extra[id] = agentloop.Question{Type: "noul", Instructions: instructions}
				continue
			}
			var q agentloop.Question
			if err := json.Unmarshal(each, &q); err != nil {
				return fmt.Errorf("%s: the question %s: %w", *extraPath, id, err)
			}
			run.extra[id] = q
		}
	}
	wanted := strings.Split(*sets, ",")
	var chosen []int
	for i, c := range cases {
		if slices.Contains(wanted, c.Set) {
			chosen = append(chosen, i)
		}
	}
	file, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer file.Close()
	tried := run.all(ctx, cases, chosen, json.NewEncoder(file))
	report := eval.ReportLines(cases, tried, eval.LineMillisFloor)
	writeLineReport(stdout, report)
	if misses := report.Misses(); len(misses) > 0 {
		return fmt.Errorf("the run misses the line floors: %s", strings.Join(misses, "; "))
	}
	return nil
}

func lineKey(keyFile string) (string, error) {
	if keyFile == "" {
		key := strings.TrimSpace(os.Getenv("TYPESAFE_API_KEY"))
		if key == "" {
			return "", errors.New("lines needs --key-file or TYPESAFE_API_KEY")
		}
		return key, nil
	}
	raw, err := os.ReadFile(keyFile)
	return strings.TrimSpace(string(raw)), err
}

func (r lineRun) all(ctx context.Context, cases []eval.LineCase, chosen []int, out *json.Encoder) []eval.LineTry {
	var mu sync.Mutex
	var tried []eval.LineTry
	slots := make(chan struct{}, r.workers)
	var wg sync.WaitGroup
	for _, i := range chosen {
		for try := range r.tries {
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				got := eval.LineTry{Line: "ask", Served: "ask", Decided: true}
				if !r.allAsk {
					got = r.read(ctx, cases[i])
				}
				got.Case, got.Try = i, try
				mu.Lock()
				defer mu.Unlock()
				tried = append(tried, got)
				_ = out.Encode(got)
			})
		}
	}
	wg.Wait()
	return tried
}

func (r lineRun) read(ctx context.Context, c eval.LineCase) eval.LineTry {
	var mu sync.Mutex
	got := eval.LineTry{Nouls: map[string]float64{}}
	var took time.Duration
	var faults []string
	asks := question.AsksQuestions()
	decide := func(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
		questions = withExtra(questions, r.extra)
		started := time.Now()
		result, err := agentloop.Decide(ctx, agentloop.DecideRequest{Model: r.model, State: state, Questions: questions, Bounds: agentloop.Bounds{Time: r.limit}})
		mu.Lock()
		defer mu.Unlock()
		took = time.Since(started)
		if err == nil && result.Fault != "" {
			err = fmt.Errorf("the decision model answered with the fault %s", result.Fault)
		}
		if err != nil {
			faults = append(faults, err.Error())
			return nil, err
		}
		for id, decision := range result.Answers {
			_, asked := asks[id]
			_, extra := r.extra[id]
			for batch, held := range map[string]bool{"a.": asked || extra, "w.": !asked && !extra || id == question.Drafts} {
				if !held {
					continue
				}
				got.Nouls[batch+id] = decision.Noul
				for option, probability := range decision.Probabilities {
					got.Nouls[batch+id+"="+option] = probability
				}
			}
		}
		return result.Answers, nil
	}
	request := changeplan.Request{Words: c.Words, Person: "robin@example.com", Now: r.now, Page: going.Page{Issue: c.Page.Issue, Project: c.Page.Project, Path: c.Page.Path}}
	reading, _ := changeplan.ReadLine(ctx, decide, request, func(doing, _ string, then func()) {
		if recovered := recover(); recovered != nil {
			mu.Lock()
			faults = append(faults, fmt.Sprintf("%s panicked: %v", doing, recovered))
			mu.Unlock()
			then()
		}
	})
	got.Line, got.Decided = question.FirstLine(reading)
	if reading.Writes != nil {
		got.Create, got.Change = reading.Writes.Create, reading.Writes.Change
	}
	served := reading
	if took > lineBound {
		served.Writes, served.Asked = nil, nil
	}
	got.Served, _ = question.FirstLine(served)
	got.Millis = float64(took.Microseconds()) / 1000
	got.Err = strings.Join(faults, "; ")
	return got
}

func withExtra(questions, extra map[string]agentloop.Question) map[string]agentloop.Question {
	if len(extra) == 0 {
		return questions
	}
	joined := make(map[string]agentloop.Question, len(questions)+len(extra))
	for id, q := range questions {
		joined[id] = q
	}
	for id, q := range extra {
		joined[id] = q
	}
	return joined
}

func writeLineReport(w io.Writer, report eval.LineReport) {
	fmt.Fprintf(w, "%-6s %-20s %6s %6s %12s %12s %12s %6s\n", "set", "kind", "cases", "tries", "right tries", "right cases", "served right", "file!")
	for _, row := range report.Rows {
		fmt.Fprintf(w, "%-6s %-20s %6d %6d %12d %12d %12d %6d\n", row.Set, row.Kind, row.Cases, row.Tries, row.Right, row.CasesRight, row.ServedRight, row.WrongFiles)
	}
	fmt.Fprintf(w, "latency of %d tries: p50 %.0f ms, p95 %.0f ms, %d over %d ms\n", report.Tries, report.Millis50, report.Millis95, report.Over, lineBound.Milliseconds())
	for _, words := range report.WrongFiles {
		fmt.Fprintf(w, "wrong File: %s\n", words)
	}
}
