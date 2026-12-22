package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Scenario is what the mock model answers. Each request is judged by its prompt, the text of the
// newest user message that holds text, and its step, the number of assistant turns after that
// message. Matching native compaction rules take precedence over general rules; ties use file
// order. The answer depends on the request alone, so a restarted driver can replay it.
type Scenario struct {
	Rules []Rule `yaml:"rules"`
	// ImageLimits makes the mock enforce request-wide image limits for the named models.
	ImageLimits    map[string]int `yaml:"image_limits"`
	ContextWindows map[string]int `yaml:"context_windows"`
	RequestBytes   map[string]int `yaml:"request_bytes"`
	// Default answers a prompt no rule matches; with none, the mock answers with one line of text
	// that quotes the prompt.
	Default []Step `yaml:"default"`
}

// Rule answers each prompt that contains Match (every prompt when Match is empty) with Steps. A rule
// that names a Model answers only requests for that model, so a scenario can fail one model and
// answer its fallback.
// Compact true answers only native compaction requests (Anthropic's compaction member or a
// Responses compaction_trigger item), false only other requests, and unset both.
type Rule struct {
	Name    string `yaml:"name"`
	Match   string `yaml:"match"`
	Model   string `yaml:"model"`
	Compact *bool  `yaml:"compact"`
	Steps   []Step `yaml:"steps"`
}

// Step is one reply: Text, then a call of each tool in Calls, or SSEFile, a recorded stream sent
// as it is. A step with no calls ends the turn. Repeat stands for that many copies of the step.
// DelayMS holds the reply back. Fail answers with a provider failure instead: overloaded (529),
// rate_limit (429), server (500), bad_request (400), unavailable (503), or cut, a stream that
// breaks after part of its text. Stop sets the stop reason of a step with no calls, such as
// refusal or max_tokens; end_turn when empty. File paths are relative to the scenario. SignalFile
// is created when the request arrives; WaitFile holds the reply until that file exists.
type Step struct {
	Text       string `yaml:"text"`
	Calls      []Call `yaml:"calls"`
	Repeat     int    `yaml:"repeat"`
	DelayMS    int    `yaml:"delay_ms"`
	Fail       string `yaml:"fail"`
	Stop       string `yaml:"stop"`
	SSEFile    string `yaml:"sse_file"`
	SignalFile string `yaml:"signal_file"`
	WaitFile   string `yaml:"wait_file"`

	sse []byte
}

// Call is one tool call: the tool's name and its input object, where {{step}} in a string stands
// for the step number, so repeated steps make calls that differ.
type Call struct {
	Name  string         `yaml:"name"`
	Input map[string]any `yaml:"input"`
}

// loadScenario reads a scenario file, YAML or JSON. An empty path is the empty scenario, which
// quotes every prompt.
func loadScenario(path string) (Scenario, error) {
	if path == "" {
		return Scenario{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Scenario{}, err
	}
	var s Scenario
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		return Scenario{}, fmt.Errorf("scenario %s: %w", path, err)
	}
	dir := filepath.Dir(path)
	for i, r := range s.Rules {
		if err := prepareSteps(dir, r.Steps); err != nil {
			return Scenario{}, fmt.Errorf("scenario %s: rule %d (%s): %w", path, i, r.Name, err)
		}
	}
	if err := prepareSteps(dir, s.Default); err != nil {
		return Scenario{}, fmt.Errorf("scenario %s: default: %w", path, err)
	}
	return s, nil
}

func prepareSteps(dir string, steps []Step) error {
	for i := range steps {
		st := &steps[i]
		switch st.Fail {
		case "", "overloaded", "rate_limit", "server", "cut", "bad_request", "unavailable":
		default:
			return fmt.Errorf("step %d: fail %q is none of overloaded, rate_limit, server, bad_request, unavailable, cut", i, st.Fail)
		}
		if st.Repeat < 0 {
			return fmt.Errorf("step %d: repeat %d is negative", i, st.Repeat)
		}
		for j, c := range st.Calls {
			if c.Name == "" {
				return fmt.Errorf("step %d: call %d names no tool", i, j)
			}
			if _, err := json.Marshal(c.Input); err != nil {
				return fmt.Errorf("step %d: call %d (%s): its input is no JSON object: %w", i, j, c.Name, err)
			}
		}
		for _, f := range []struct {
			key  string
			path *string
		}{{"sse_file", &st.SSEFile}, {"signal_file", &st.SignalFile}, {"wait_file", &st.WaitFile}} {
			if *f.path == "" {
				continue
			}
			if filepath.IsAbs(*f.path) {
				return fmt.Errorf("step %d: %s must be relative to the scenario", i, f.key)
			}
			*f.path = filepath.Join(dir, *f.path)
		}
		if st.SSEFile != "" {
			data, err := os.ReadFile(st.SSEFile)
			if err != nil {
				return fmt.Errorf("step %d: sse_file: %w", i, err)
			}
			st.sse = data
		}
	}
	return nil
}

// Answer is the scenario's reply to one request: the rule that chose it ("default" for the
// default and "quote" for a prompt nothing answers), the step number, and the step.
type Answer struct {
	Rule string
	Step int
	Do   Step
}

// answer picks the reply to a request for model whose prompt is prompt, at step number step.
func (s Scenario) answer(model, prompt string, step int, compact bool) Answer {
	matched := -1
	for i, r := range s.Rules {
		if r.Compact != nil && *r.Compact != compact ||
			!strings.Contains(prompt, r.Match) || (r.Model != "" && r.Model != model) {
			continue
		}
		if compact && r.Compact != nil {
			matched = i
			break
		}
		if matched < 0 {
			matched = i
		}
		if !compact {
			break
		}
	}
	if matched >= 0 {
		r := s.Rules[matched]
		name := r.Name
		if name == "" {
			name = fmt.Sprintf("rule %d", matched)
		}
		return Answer{Rule: name, Step: step, Do: stepAt(r.Steps, step)}
	}
	if len(s.Default) > 0 {
		return Answer{Rule: "default", Step: step, Do: stepAt(s.Default, step)}
	}
	quoted := prompt
	if len(quoted) > 200 {
		quoted = quoted[:200] + "…"
	}
	return Answer{Rule: "quote", Step: step, Do: Step{Text: "The mock model read: " + quoted}}
}

// stepAt is step n of steps with each step's repeats laid out. Past the last step, a turn whose
// last step called tools ends with a line saying the scenario has no more steps, and one whose last
// step ended the turn answers that step again.
func stepAt(steps []Step, n int) Step {
	for _, st := range steps {
		count := max(st.Repeat, 1)
		if n < count {
			return st
		}
		n -= count
	}
	if len(steps) > 0 && len(steps[len(steps)-1].Calls) == 0 {
		return steps[len(steps)-1]
	}
	return Step{Text: "The mock model's scenario has no more steps for this prompt."}
}
