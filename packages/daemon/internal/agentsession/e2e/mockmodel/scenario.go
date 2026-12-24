package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// Scenario is what the mock model answers. Each request is judged by its prompt, the text of the
// newest user message that holds text, and its step, the number of assistant messages after that
// message: the first rule whose Match the prompt contains answers with its step of that number.
// So the answer depends on the request alone, and a driver that calls again after a crash or a
// restart gets the same answer.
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
type Rule struct {
	Name  string `yaml:"name"`
	Match string `yaml:"match"`
	Model string `yaml:"model"`
	Steps []Step `yaml:"steps"`
}

// Step is one reply: Text, then a call of each tool in Calls. A step with no calls ends the turn.
// Repeat stands for that many copies of the step. DelayMS holds the reply back. Fail answers with
// a provider failure instead: overloaded (529), rate_limit (429), server (500),
// history_refused (400), or cut, a stream that breaks after part of its text. Stop sets the
// stop reason of a step with no calls, such as
// refusal or max_tokens; end_turn when empty.
type Step struct {
	Text    string `yaml:"text"`
	Calls   []Call `yaml:"calls"`
	Repeat  int    `yaml:"repeat"`
	DelayMS int    `yaml:"delay_ms"`
	Fail    string `yaml:"fail"`
	Stop    string `yaml:"stop"`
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
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		return Scenario{}, fmt.Errorf("scenario %s: %w", path, err)
	}
	for i, r := range s.Rules {
		if err := checkSteps(r.Steps); err != nil {
			return Scenario{}, fmt.Errorf("scenario %s: rule %d (%s): %w", path, i, r.Name, err)
		}
	}
	if err := checkSteps(s.Default); err != nil {
		return Scenario{}, fmt.Errorf("scenario %s: default: %w", path, err)
	}
	return s, nil
}

func checkSteps(steps []Step) error {
	for i, st := range steps {
		switch st.Fail {
		case "", "overloaded", "rate_limit", "server", "history_refused", "cut":
		default:
			return fmt.Errorf("step %d: fail %q is none of overloaded, rate_limit, server, history_refused, cut", i, st.Fail)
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
func (s Scenario) answer(model, prompt string, step int) Answer {
	for i, r := range s.Rules {
		if strings.Contains(prompt, r.Match) && (r.Model == "" || r.Model == model) {
			name := r.Name
			if name == "" {
				name = fmt.Sprintf("rule %d", i)
			}
			return Answer{Rule: name, Step: step, Do: stepAt(r.Steps, step)}
		}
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
