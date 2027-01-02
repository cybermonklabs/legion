package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/going/eval"
)

//go:embed checks.json
var checksJSON []byte

type answerCheck struct {
	Words   string   `json:"words,omitempty"`
	Person  string   `json:"person,omitempty"`
	Must    []string `json:"must,omitempty"`
	MustNot []string `json:"must_not,omitempty"`
	Only    []string `json:"only,omitempty"`
}

type answerRun struct {
	Task      string            `json:"task"`
	Kind      eval.Kind         `json:"kind"`
	Words     string            `json:"words"`
	Person    string            `json:"person,omitempty"`
	Page      string            `json:"page"`
	Run       string            `json:"run"`
	State     string            `json:"state"`
	Answer    string            `json:"answer"`
	Blocks    []json.RawMessage `json:"blocks,omitempty"`
	FirstText float64           `json:"first_text_s"`
	End       float64           `json:"end_s"`
	Failures  []string          `json:"failures,omitempty"`
}

type answerClient struct {
	server, person, header string
	http                   *http.Client
	timeout                time.Duration
}

func answers(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("answers", flag.ContinueOnError)
	server := flags.String("server", "", "the Dispatch server that holds the seed")
	person := flags.String("person", "ana@example.com", "the person who asks")
	header := flags.String("identity-header", "X-Dispatch-User", "the header that names the person to a server with header identity")
	only := flags.String("tasks", "", "the task ids to run, separated by commas; empty runs every question task")
	out := flags.String("out", "", "a directory for answers.jsonl")
	parallel := flags.Int("parallel", 2, "how many questions run at once")
	from := flags.String("from", "", "an answers.jsonl to grade again instead of asking a server")
	timeout := flags.Duration("timeout", 20*time.Minute, "the longest one question's run may take before it counts as not ended")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *timeout <= 0 {
		return errors.New("answers needs a --timeout above zero")
	}
	if *server == "" && *from == "" {
		return errors.New("answers needs --server or --from")
	}
	tasks, err := eval.LoadTasks(eval.Files)
	if err != nil {
		return err
	}
	checks := map[string]answerCheck{}
	if err := json.Unmarshal(checksJSON, &checks); err != nil {
		return fmt.Errorf("read checks.json: %w", err)
	}
	wanted := strings.FieldsFunc(*only, func(r rune) bool { return r == ',' })
	tasks = slices.DeleteFunc(tasks, func(task eval.Task) bool {
		question := task.Kind == "find" || task.Kind == "answer" || task.Kind == "status" || task.Kind == "chart"
		return !question || len(wanted) > 0 && !slices.Contains(wanted, task.ID)
	})
	if len(tasks) == 0 {
		return errors.New("no question task matches --tasks")
	}
	var runs []answerRun
	if *from != "" {
		runs, err = regrade(*from, tasks, checks)
		if err != nil {
			return err
		}
	} else {
		client := answerClient{server: strings.TrimRight(*server, "/"), person: *person, header: *header, http: &http.Client{}, timeout: *timeout}
		runs = make([]answerRun, len(tasks))
		next := make(chan int)
		var group sync.WaitGroup
		for range max(1, *parallel) {
			group.Go(func() {
				for at := range next {
					runs[at] = client.ask(ctx, tasks[at], checks[tasks[at].ID])
				}
			})
		}
		for at := range tasks {
			next <- at
		}
		close(next)
		group.Wait()
	}
	if *out != "" {
		if err := writeRuns(filepath.Join(*out, "answers.jsonl"), runs); err != nil {
			return err
		}
	}
	report(stdout, runs)
	return nil
}

func regrade(path string, tasks []eval.Task, checks map[string]answerCheck) ([]answerRun, error) {
	saved, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	byID := map[string]answerRun{}
	for line := range bytes.Lines(saved) {
		var run answerRun
		if err := json.Unmarshal(line, &run); err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		byID[run.Task] = run
	}
	var runs []answerRun
	for _, task := range tasks {
		run, held := byID[task.ID]
		if !held {
			continue
		}
		run.Failures = slices.DeleteFunc(run.Failures, func(failure string) bool {
			return !strings.HasPrefix(failure, "the run ")
		})
		run.Failures = append(run.Failures, grade(task, checks[task.ID], run.Answer, run.Blocks)...)
		runs = append(runs, run)
	}
	if len(runs) == 0 {
		return nil, fmt.Errorf("%s holds no answer to the chosen tasks", path)
	}
	return runs, nil
}

func (c answerClient) ask(ctx context.Context, task eval.Task, check answerCheck) answerRun {
	words := task.Words
	if check.Words != "" {
		words = check.Words
	}
	run := answerRun{Task: task.ID, Kind: task.Kind, Words: words, Page: task.Page}
	if check.Person != "" && check.Person != c.person {
		run.Person = check.Person
		c.person = check.Person
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	if err := c.stream(ctx, &run, started); err != nil {
		run.Failures = append(run.Failures, "the run did not end: "+err.Error())
		return run
	}
	run.End = time.Since(started).Seconds()
	if run.State != "done" {
		run.Failures = append(run.Failures, "the run ended "+run.State)
	}
	run.Failures = append(run.Failures, grade(task, check, run.Answer, run.Blocks)...)
	return run
}

func (c answerClient) stream(ctx context.Context, run *answerRun, started time.Time) error {
	body, _ := json.Marshal(map[string]any{"words": run.Words, "line": "ask", "context": pageContext(run.Page)})
	made, err := c.do(ctx, http.MethodPost, "/api/v2/going-runs", body)
	if err != nil {
		return err
	}
	defer made.Body.Close()
	var created struct {
		ID string `json:"id"`
	}
	if made.StatusCode != http.StatusCreated || json.NewDecoder(made.Body).Decode(&created) != nil {
		return fmt.Errorf("start the run: HTTP %d", made.StatusCode)
	}
	run.Run = created.ID
	events, err := c.do(ctx, http.MethodGet, "/api/v2/going-runs/"+created.ID+"/events", nil)
	if err != nil {
		return err
	}
	defer events.Body.Close()
	lines := bufio.NewScanner(events.Body)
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
		switch name {
		case "text", "reply":
			if run.FirstText == 0 {
				run.FirstText = time.Since(started).Seconds()
			}
			if name == "reply" {
				var reply struct {
					Text string `json:"text"`
				}
				_ = json.Unmarshal([]byte(data), &reply)
				run.Answer = reply.Text
			}
		case "block":
			run.Blocks = append(run.Blocks, json.RawMessage(data))
		case "end":
			var end struct {
				State string `json:"state"`
			}
			_ = json.Unmarshal([]byte(data), &end)
			run.State = end.State
			return nil
		}
	}
	if err := lines.Err(); err != nil {
		return err
	}
	return errors.New("the event stream closed before the end frame")
}

func (c answerClient) do(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, c.server+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set(c.header, c.person)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	} else {
		request.Header.Set("Accept", "text/event-stream")
	}
	return c.http.Do(request)
}

func pageContext(page string) map[string]string {
	context := map[string]string{"path": cmpOr(page, "/")}
	parts := strings.Split(strings.Trim(page, "/"), "/")
	switch {
	case len(parts) >= 2 && parts[0] == "issues":
		context["issue"], context["project"] = parts[1], strings.SplitN(parts[1], "-", 2)[0]
	case len(parts) >= 2 && parts[0] == "projects":
		context["project"] = parts[1]
	}
	return context
}

func cmpOr(value, otherwise string) string {
	if value == "" {
		return otherwise
	}
	return value
}

var answerLink = regexp.MustCompile(`!?\[([^\[\]\n]*)\]\([^()\s]*\)`)

func grade(task eval.Task, check answerCheck, answer string, blocks []json.RawMessage) []string {
	var failures []string
	if answer == "" {
		failures = append(failures, "no answer")
	}
	for _, link := range eval.MissingLinks(task.Grade.Links, answer, blocks) {
		failures = append(failures, "no link to "+link)
	}
	if task.Grade.Chart != nil {
		for _, row := range eval.MissingChartRows(task.Grade.Chart.Rows, answer, blocks) {
			failures = append(failures, "no row "+row)
		}
		for _, row := range eval.ExtraChartRows(task.Grade.Chart.Rows, blocks) {
			failures = append(failures, "draws the row "+row+", which the task's rows do not hold")
		}
	}
	for _, row := range eval.RepeatedRows(answer, blocks) {
		failures = append(failures, "writes the row "+row+" of its table or chart again")
	}
	failures = append(failures, outsideThings(answer, blocks)...)
	plain := strings.ToLower(strings.ReplaceAll(answerLink.ReplaceAllString(answer, "$1"), "*", ""))
	text := plain + "\n" + strings.ToLower(eval.TableText(blocks))
	for _, must := range check.Must {
		if !said(must, text) {
			failures = append(failures, fmt.Sprintf("says nothing of %q", must))
		}
	}
	for _, mustNot := range check.MustNot {
		if said(mustNot, plain) {
			failures = append(failures, fmt.Sprintf("says %q", mustNot))
		}
	}
	for _, key := range otherKeys(check.Only, text) {
		failures = append(failures, "names "+key+", which is not one of "+strings.Join(check.Only, ", "))
	}
	return failures
}

func writeRuns(path string, runs []answerRun) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var b bytes.Buffer
	for _, run := range runs {
		line, err := json.Marshal(run)
		if err != nil {
			return err
		}
		b.Write(append(line, '\n'))
	}
	return os.WriteFile(path, b.Bytes(), 0o644)
}

func report(out io.Writer, runs []answerRun) {
	kinds := map[eval.Kind][2]int{}
	var firsts, ends []float64
	for _, run := range runs {
		count := kinds[run.Kind]
		count[1]++
		if len(run.Failures) == 0 {
			count[0]++
		}
		kinds[run.Kind] = count
		if run.FirstText > 0 {
			firsts = append(firsts, run.FirstText)
		}
		if run.End > 0 {
			ends = append(ends, run.End)
		}
	}
	passed := 0
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		fmt.Fprintf(out, "%s: %d of %d pass\n", kind, kinds[kind][0], kinds[kind][1])
		passed += kinds[kind][0]
	}
	fmt.Fprintf(out, "all: %d of %d pass\n", passed, len(runs))
	fmt.Fprintf(out, "time to first text: median %.1f s, p95 %.1f s; time to the end: median %.1f s, p95 %.1f s\n",
		quantile(firsts, 0.5), quantile(firsts, 0.95), quantile(ends, 0.5), quantile(ends, 0.95))
	for _, run := range runs {
		if len(run.Failures) == 0 {
			continue
		}
		fmt.Fprintf(out, "\n%s (%s) %q on %s: %s\n%s\n", run.Task, run.Kind, run.Words, run.Page, strings.Join(run.Failures, "; "), run.Answer)
	}
}

func quantile(values []float64, at float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Sorted(slices.Values(values))
	return sorted[min(len(sorted)-1, int(at*float64(len(sorted))))]
}
