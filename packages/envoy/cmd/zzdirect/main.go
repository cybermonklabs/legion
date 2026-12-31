package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/sjawhar/envoy/agentloop"
)

const asked = "`request` was typed by a person in Dispatch's command bar on `page`. "

var variants = map[string]struct {
	question string
	options  map[string]string
}{
	"old": {
		"The person changes the text of the spec of DEMO-7. How do the words ask for the change to be made? A change of a document " +
			"is a suggestion that its author accepts or rejects, unless the words explicitly ask for it to be made in the text directly.",
		map[string]string{
			"direct": "Directly: the words explicitly ask to change the document's own text at once and not as a suggestion, such as to " +
				"edit it directly, to change the text now, or to make no suggestion.",
			"suggest": "As a suggestion: the words ask to suggest, propose or recommend the change.",
			"none": "Unsaid: the words say what to add, replace, remove or move, or how the text should read, and do not say whether to " +
				"change the text directly or to suggest it.",
		},
	},
	"new": {os.Getenv("ZZ_QUESTION"), nil},
}

func main() {
	var options map[string]string
	if err := json.Unmarshal([]byte(os.Getenv("ZZ_OPTIONS")), &options); err != nil {
		panic(err)
	}
	v := variants["new"]
	v.options = options
	variants["new"] = v
	document := "# Drag to reorder columns\n\n## Summary\n\nA person drags a column header to move the column, and the new order is saved.\n\n" +
		"## Open question\n\nWhether the order is saved for each person or for everyone waits on the ask on this issue.\n"
	words := []string{
		"In the spec of DEMO-7, add this sentence at its end: \u201cColumn order is saved for each person.\u201d",
		"In the spec of DEMO-7, add this sentence under the Summary heading: \u201cColumn order is saved for each person.\u201d",
		"In the spec of DEMO-7, replace \u201cA person drags a column header to move the column, and the new order is saved.\u201d with \u201cA person drags a column header to move the column, and the new order is saved for each person.\u201d",
		"in the spec, add that the column order is saved for each person",
		"step 4 of the cert runbook has the old path, it should be /etc/certs/current/server.pem",
		"move the changelog step before the version bump",
		"suggest in the spec that the column order is saved for each person",
		"edit this spec directly: requirements are numbered from 1, like the ask answered",
		"Change the text now: in the spec of DEMO-7, add this sentence at its end: \u201cColumn order is saved for each person.\u201d",
		"Edit the spec of DEMO-7 directly, no suggestion: add this sentence at its end: \u201cColumn order is saved for each person.\u201d",
		"edit the spec directly: add a step to run the export smoke test before tagging",
		"make the change in the spec itself, don't suggest it: the limit is 500 rows",
		"write it straight into the spec now: the limit is 500 rows",
		"put a note at the end of the spec that exports run weekly",
		"change the limit in the spec to 500 rows",
		"the spec should say the limit is 500 rows",
		"remove the open question from the spec",
		"fix the typo colum in the spec",
		"rename the Summary heading of the spec to Overview",
	}
	model := agentloop.Model{Endpoint: agentloop.Endpoint{Kind: agentloop.SystemOne, BaseURL: "https://api.typesafe.ai",
		Token: func(context.Context) (string, error) { return os.Getenv("TYPESAFE_API_KEY"), nil }}, ID: "jev-latest"}
	for _, said := range words {
		state, _ := json.Marshal(map[string]any{"request": said, "page": "the spec of DEMO-7", "document": document})
		line := fmt.Sprintf("%-50.50q", said)
		for _, name := range []string{"old", "new"} {
			v := variants[name]
			criteria, _ := json.Marshal(v.options)
			questions := map[string]agentloop.Question{"edit:direct": {Type: "choice", Instructions: asked + v.question, Criteria: criteria}}
			result, err := agentloop.Decide(context.Background(), agentloop.DecideRequest{Model: model, State: state, Questions: questions,
				Bounds: agentloop.Bounds{Time: 90 * time.Second}})
			if err != nil {
				line += " " + name + ":err"
				continue
			}
			answer := result.Answers["edit:direct"]
			line += fmt.Sprintf(" %s:%s %.2f", name, answer.Choice, answer.Probabilities["direct"])
		}
		fmt.Println(line)
	}
}
