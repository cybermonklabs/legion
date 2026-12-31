package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

func main() {
	cases := []changeplan.Request{
		{Words: "make highlights cover titles too, not just the body", Path: "/issues/DEMO-9/spec", Issue: "DEMO-9"},
		{Words: "make highlights cover titles too, not just the body", Path: "/issues/DEMO-9", Issue: "DEMO-9"},
		{Words: "make highlights cover titles too, not just the body", Path: "/projects/DEMO", Project: "DEMO"},
		{Words: "in the spec, add that the column order is saved for each person", Path: "/issues/DEMO-7/spec", Issue: "DEMO-7"},
		{Words: "add to the api guidelines that every 429 carries a Retry-After header", Path: "/projects/DEMO/documents/api-guidelines", Project: "DEMO"},
		{Words: "Search: rank exact titles first", Path: "/issues/DEMO-9/spec", Issue: "DEMO-9"},
		{Words: "Bug: avatars blur when zoomed", Path: "/issues/DEMO-9", Issue: "DEMO-9"},
		{Words: "let people mute a thread", Path: "/projects/DEMO", Project: "DEMO"},
		{Words: "export should remember the last filter", Path: "/issues/DEMO-9/spec", Issue: "DEMO-9"},
	}
	model := agentloop.Model{Endpoint: agentloop.Endpoint{Kind: agentloop.SystemOne, BaseURL: "https://api.typesafe.ai",
		Token: func(context.Context) (string, error) { return os.Getenv("TYPESAFE_API_KEY"), nil }}, ID: "jev-latest"}
	for _, request := range cases {
		line := fmt.Sprintf("%-45.45q %-28s", request.Words, request.Path)
		for range 2 {
			ask := changeplan.AskLine(request)
			state, _ := jsonOf(ask.State)
			result, err := agentloop.Decide(context.Background(), agentloop.DecideRequest{Model: model, State: state, Questions: ask.Questions,
				Bounds: agentloop.Bounds{Time: 90 * time.Second}})
			if err != nil {
				line += " err"
				continue
			}
			chosen, _ := question.FirstLine(ask.Read(result.Answers))
			wants := result.Answers["wants"]
			line += fmt.Sprintf(" %s(do %.2f file %.2f)", chosen, wants.Probabilities["do"], wants.Probabilities["file"])
		}
		fmt.Println(line)
	}
}
