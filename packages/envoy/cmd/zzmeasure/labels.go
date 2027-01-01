package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type labelCase struct {
	ID     string   `json:"id"`
	Words  string   `json:"words"`
	Want   []string `json:"want"`
	Used   []string `json:"used"`
	Labels []string `json:"labels"`
}

var (
	wordPattern = regexp.MustCompile(`[\p{L}\p{N}][\p{L}\p{N}_-]*`)
	keyWord     = regexp.MustCompile(`^[A-Z][A-Z0-9]+-[0-9]+$`)
)

func labelOptions() map[string]string {
	return map[string]string{
		"label":  "A label that `request` asks to add to an issue or to take off it.",
		"field":  "The name of a field or a value of one: a state such as todo or done, a priority such as P1, a due date, or the words label, tag, status or priority themselves.",
		"record": "An issue, a project, a person or an agent session, or the place where `request` sends the work.",
		"word":   "An ordinary word of the sentence, such as a verb, a pronoun or a word that joins others.",
	}
}

func runLabels(decider *core.Decider, file string, tries int) {
	raw, err := os.ReadFile(file)
	if err != nil {
		panic(err)
	}
	var cases []labelCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		panic(err)
	}
	passed, total := 0, 0
	for _, c := range cases {
		var words []string
		for _, word := range wordPattern.FindAllString(c.Words, -1) {
			if len(word) > 1 && !keyWord.MatchString(word) && !slices.Contains(words, word) {
				words = append(words, word)
			}
		}
		questions := map[string]agentloop.Question{}
		options, _ := json.Marshal(labelOptions())
		for _, word := range words {
			questions["what:"+word] = agentloop.Question{Type: "choice", Criteria: options,
				Instructions: fmt.Sprintf("`request` was typed by a person in Dispatch's command bar, an issue tracker. What is `%s` in `request`?", word)}
		}
		state, _ := json.Marshal(map[string]any{"request": c.Words, "project_labels": c.Labels})
		for range tries {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			result, err := decider.Decide(ctx, questions, state)
			cancel()
			total++
			if err != nil || result.Fault != "" {
				fmt.Printf("%s\terror %v %s\n", c.ID, err, result.Fault)
				continue
			}
			var got, shown []string
			for _, word := range words {
				answer := result.Answers["what:"+word]
				if answer.Choice == "label" && !slices.Contains(c.Used, strings.ToLower(word)) {
					got = append(got, strings.ToLower(word))
				}
				shown = append(shown, fmt.Sprintf("%s=%s %.2f", word, answer.Choice, answer.Probabilities[answer.Choice]))
			}
			ok := slices.Equal(got, c.Want)
			if ok {
				passed++
			}
			fmt.Printf("%s\t%v\t%v\t%s\n", c.ID, ok, got, strings.Join(shown, ", "))
		}
	}
	fmt.Printf("labels: %d/%d\n", passed, total)
}
