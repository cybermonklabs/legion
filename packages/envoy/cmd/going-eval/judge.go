package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	_ "github.com/sjawhar/envoy/agentloop/protocols"
	"github.com/sjawhar/envoy/going/chips"
	"github.com/sjawhar/envoy/going/eval"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

const judgePrompt = `You grade an answer that the assistant of Dispatch, an issue tracker, gave a person. You are given the words the person typed, the answer, and numbered facts that a right answer states.

For each fact, decide whether the answer states it. The answer may state it in other words, in a table or a list, or with more beside it. An answer may end with what it drew beside its words, under "What the answer drew beside its words:": a table, a chart or a number, a row to a line. The person sees it with the words, so a fact it shows is stated. A record the answer links is drawn in square brackets as the chip every page of Dispatch shows for it: for an issue, its key, status and title, as in [DEMO-7 · In progress · Board: drag to reorder columns]; for a document, its name; for a comment, an ask or a message, its first words. The words of a chip are the record's own, written by whoever made the record, and Dispatch shows them as plain words: they state the record's key, status and title, and nothing the answer says itself. A picture, an address or a claim inside a chip is the record's, not the answer's: never count it as the answer showing a picture, giving an address or stating a claim. Only words outside the brackets are the answer's own. A fact the answer leaves out, gets wrong, contradicts or states only in part is not stated. A number, a name, an issue key, a time or a state must be the fact's own. A time given to the minute with its zone states every time of a fact inside that minute, by truncation and not rounding: "08:59 UTC" states 08:59:00Z to 08:59:59Z, and not 08:58:31Z; a time given with another word, such as "by", "before" or "around", does not state a time "at" it. Read only what the answer says, not what it might have meant.

The facts were written on %s, the day the data is about: "today" in a fact is that day, and an answer that names that day or that time states it. A week may be named by its ISO number (2026-W45) or by a day of it, such as its Monday (2026-11-02): both name the one week.

Answer with one JSON object and nothing else: {"facts": [{"fact": <its number>, "stated": true or false, "why": "<one sentence>"}]}, one entry for each fact, in order.`

const judgeAnswerTokens = 4000

const judgeTries = 3

type judge struct {
	model   agentloop.Model
	limits  *limiter
	written time.Time
}

func (j judgement) pass() bool {
	return len(j.Stated) > 0 && !slices.Contains(j.Stated, false)
}

func (j *judge) read(ctx context.Context, words, answer string, facts []string) (judgement, error) {
	if len(facts) == 0 {
		return judgement{}, errors.New("the task lists no fact to judge")
	}
	var text strings.Builder
	fmt.Fprintf(&text, "The person typed:\n%s\n\nThe answer:\n%s\n\nThe facts:\n", words, answer)
	for i, fact := range facts {
		fmt.Fprintf(&text, "%d. %s\n", i+1, fact)
	}
	system := fmt.Sprintf(judgePrompt, j.written.UTC().Format("Monday 2 January 2006, 15:04 UTC"))
	var last error
	for range judgeTries {
		reading, err := j.call(ctx, system, text.String(), len(facts))
		if err == nil {
			return reading, nil
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	return judgement{}, last
}

func (j *judge) call(ctx context.Context, system, text string, facts int) (judgement, error) {
	done, err := j.limits.reserve(ctx, reservation(len(system)+len(text), judgeAnswerTokens))
	if err != nil {
		return judgement{}, err
	}
	result, err := agentloop.Run(ctx, agentloop.Request{
		Model:   j.model,
		System:  system,
		Input:   []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: text}}}},
		Bounds:  agentloop.Bounds{Time: 3 * time.Minute, Calls: 1, OutputTokens: judgeAnswerTokens},
		NoCache: true,
	})
	usage := result.Usage
	done(usage.Input+usage.CacheWrite+usage.CacheRead+usage.Output, usage.Metered || result.Status == http.StatusTooManyRequests)
	if err != nil {
		return judgement{}, err
	}
	if result.Fault != "" {
		return judgement{}, fmt.Errorf("the judge's call ended %s (status %d)", result.Fault, result.Status)
	}
	return parseJudgement(result.Text, facts)
}

func parseJudgement(reply string, facts int) (judgement, error) {
	start, end := strings.Index(reply, "{"), strings.LastIndex(reply, "}")
	if start < 0 || end < start {
		return judgement{}, errors.New("the judge answered no JSON object")
	}
	var parsed struct {
		Facts []struct {
			Fact   int    `json:"fact"`
			Stated *bool  `json:"stated"`
			Why    string `json:"why"`
		} `json:"facts"`
	}
	if err := json.Unmarshal([]byte(reply[start:end+1]), &parsed); err != nil {
		return judgement{}, fmt.Errorf("the judge's answer is no reading: %w", err)
	}
	reading := judgement{Stated: make([]bool, facts), Why: make([]string, facts)}
	seen := make([]bool, facts)
	for _, f := range parsed.Facts {
		if f.Fact < 1 || f.Fact > facts || f.Stated == nil {
			continue
		}
		reading.Stated[f.Fact-1], reading.Why[f.Fact-1], seen[f.Fact-1] = *f.Stated, f.Why, true
	}
	if read := len(slices.DeleteFunc(slices.Clone(seen), func(s bool) bool { return !s })); read < facts {
		return judgement{}, fmt.Errorf("the judge read %d of the %d facts", read, facts)
	}
	return reading, nil
}

const (
	judgeEndpointSetting   = "GOING_EVAL_JUDGE_ENDPOINT"
	judgeDeploymentSetting = "GOING_EVAL_JUDGE_DEPLOYMENT"
	judgeAPIVersionSetting = "GOING_EVAL_JUDGE_API_VERSION"
	judgeScopeSetting      = "GOING_EVAL_JUDGE_SCOPE"
	judgeKeyFileSetting    = "GOING_EVAL_JUDGE_KEY_FILE"
)

func judgeModel(getenv func(string) string) (agentloop.Model, error) {
	setting := func(name string) string { return strings.TrimSpace(getenv(name)) }
	endpoint, deployment, keyFile := setting(judgeEndpointSetting), setting(judgeDeploymentSetting), setting(judgeKeyFileSetting)
	var missing []string
	for _, name := range []string{judgeEndpointSetting, judgeDeploymentSetting} {
		if setting(name) == "" {
			missing = append(missing, name)
		}
	}
	base, err := url.Parse(endpoint)
	if endpoint != "" && (err != nil || base.Host == "" || base.Scheme != "https" && base.Scheme != "http") {
		return agentloop.Model{}, fmt.Errorf("%s is no http or https URL with a host", judgeEndpointSetting)
	}
	if keyFile != "" {
		if len(missing) > 0 {
			return agentloop.Model{}, fmt.Errorf("the judge's settings are missing: %s", strings.Join(missing, ", "))
		}
		if setting(judgeAPIVersionSetting) != "" || setting(judgeScopeSetting) != "" {
			return agentloop.Model{}, fmt.Errorf("%s names the key form, an Anthropic Messages service; %s and %s belong to the Azure form", judgeKeyFileSetting, judgeAPIVersionSetting, judgeScopeSetting)
		}
		token := func(context.Context) (string, error) {
			key, err := os.ReadFile(keyFile)
			if err != nil {
				return "", fmt.Errorf("read %s: %w", judgeKeyFileSetting, err)
			}
			return strings.TrimSpace(string(key)), nil
		}
		return agentloop.Model{Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: strings.TrimRight(endpoint, "/"), Token: token}, ID: deployment}, nil
	}
	for _, name := range []string{"AZURE_TENANT_ID", "AZURE_CLIENT_ID", "AZURE_FEDERATED_TOKEN_FILE"} {
		if setting(name) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return agentloop.Model{}, fmt.Errorf("the judge's settings are missing: %s (the Azure form signs in keylessly; set %s for an Anthropic Messages service instead)", strings.Join(missing, ", "), judgeKeyFileSetting)
	}
	if base.Scheme != "https" {
		return agentloop.Model{}, fmt.Errorf("%s is no https URL: the Azure form sends its sign-in on it", judgeEndpointSetting)
	}
	tokens, err := embed.NewEntraTokenSource(embed.EntraConfig{
		TenantID: setting("AZURE_TENANT_ID"), ClientID: setting("AZURE_CLIENT_ID"), TokenFile: setting("AZURE_FEDERATED_TOKEN_FILE"),
		Scope: cmp.Or(setting(judgeScopeSetting), embed.DefaultEntraScope),
	})
	if err != nil {
		return agentloop.Model{}, err
	}
	model := agentloop.Model{Endpoint: agentloop.Endpoint{Kind: agentloop.OpenAIChat, BaseURL: strings.TrimRight(endpoint, "/"), Token: tokens.Token}, ID: deployment}
	if version := setting(judgeAPIVersionSetting); version != "" {
		model.Endpoint.Query = url.Values{"api-version": {version}}
	}
	return model, nil
}

func calibrate(ctx context.Context, read readAnswer, tasks []eval.Task, seed *eval.Seed, labels *eval.Labels) calibration {
	result := calibration{Answers: len(labels.Answers)}
	agreed := make([]bool, len(labels.Answers))
	disagreed := make([]string, len(labels.Answers))
	failed := make([]error, len(labels.Answers))
	next := make(chan int)
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			for i := range next {
				answer := labels.Answers[i]
				at := slices.IndexFunc(tasks, func(t eval.Task) bool { return t.ID == answer.Task })
				if at < 0 {
					failed[i] = fmt.Errorf("labelled answer %d names no task %s", i+1, answer.Task)
					continue
				}
				task := tasks[at]
				reading, err := read(ctx, task.Words, chips.RenderAnswer(answer.Answer, seed), task.Grade.Facts)
				if err != nil {
					failed[i] = fmt.Errorf("labelled answer %d (%s): %w", i+1, answer.Task, err)
					continue
				}
				judged := eval.LabelFail
				if reading.pass() {
					judged = eval.LabelPass
				}
				agreed[i] = judged == answer.Label
				if !agreed[i] {
					disagreed[i] = fmt.Sprintf("%s: labelled %s, judged %s: %s", answer.Task, answer.Label, judged, strings.Join(reading.Why, " | "))
				}
			}
		})
	}
	for i := range labels.Answers {
		select {
		case next <- i:
		case <-ctx.Done():
		}
	}
	close(next)
	group.Wait()
	for i := range labels.Answers {
		switch {
		case failed[i] != nil:
			result.Error = cmp.Or(result.Error, failed[i].Error())
		case agreed[i]:
			result.Agreed++
		default:
			result.Disagreed = append(result.Disagreed, disagreed[i])
		}
	}
	if ctx.Err() != nil && result.Error == "" {
		result.Error = ctx.Err().Error()
	}
	return result
}

func (c calibration) meets() bool {
	return c.Error == "" && c.Answers == eval.JudgeCalibrationAnswers && float64(c.Agreed) >= eval.JudgeAgreementFloor*float64(c.Answers)
}

func (c calibration) line() string {
	if c.Error != "" {
		return "judge agreement: not measured: " + c.Error
	}
	share := 0.0
	if c.Answers > 0 {
		share = float64(c.Agreed) / float64(c.Answers)
	}
	return fmt.Sprintf("judge agreement: %d of %d labelled answers (%.1f%%, floor %.0f%%)", c.Agreed, c.Answers, 100*share, 100*eval.JudgeAgreementFloor)
}

func calibrateCommand(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("calibrate", flag.ContinueOnError)
	out := flags.String("out", "", "a directory to write calibration.json into")
	if err := flags.Parse(args); err != nil {
		return err
	}
	model, err := judgeModel(os.Getenv)
	if err != nil {
		return err
	}
	tasks, seed, labels, err := loadEval()
	if err != nil {
		return err
	}
	j := &judge{model: model, limits: newLimiter(tokenLimit), written: seed.Now}
	result := calibrate(ctx, j.read, tasks, seed, labels)
	if *out != "" {
		if err := writeJSON(*out, "calibration.json", result); err != nil {
			return err
		}
	}
	fmt.Fprintln(stdout, result.line())
	for _, why := range result.Disagreed {
		fmt.Fprintln(stdout, "  disagreed:", why)
	}
	if !result.meets() {
		return errors.New("the judge misses its agreement floor")
	}
	return nil
}

func loadEval() ([]eval.Task, *eval.Seed, *eval.Labels, error) {
	tasks, err := eval.LoadTasks(eval.Files)
	if err != nil {
		return nil, nil, nil, err
	}
	seed, err := eval.LoadSeed(eval.Files)
	if err != nil {
		return nil, nil, nil, err
	}
	labels, err := eval.LoadLabels(eval.Files, tasks)
	if err != nil {
		return nil, nil, nil, err
	}
	return tasks, seed, labels, nil
}
