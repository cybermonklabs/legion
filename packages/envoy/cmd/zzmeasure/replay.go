package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type replayCase struct {
	ID        string                        `json:"id"`
	State     json.RawMessage               `json:"state"`
	Questions map[string]agentloop.Question `json:"questions"`
}

func runReplay(decider *core.Decider, file string, tries int) {
	raw, err := os.ReadFile(file)
	if err != nil {
		panic(err)
	}
	var cases []replayCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		panic(err)
	}
	for _, c := range cases {
		for try := 0; try < tries; try++ {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			result, err := decider.Decide(ctx, c.Questions, c.State)
			cancel()
			if err != nil || result.Fault != "" {
				fmt.Printf("%s\terror %v %s\n", c.ID, err, result.Fault)
				continue
			}
			for id, answer := range result.Answers {
				type kv struct {
					k string
					v float64
				}
				var top []kv
				for k, v := range answer.Probabilities {
					top = append(top, kv{k, v})
				}
				sort.Slice(top, func(i, j int) bool { return top[i].v > top[j].v })
				line := fmt.Sprintf("%s\t%s\t%s\tnoul=%.2f", c.ID, id, answer.Choice, answer.Noul)
				for i := 0; i < len(top) && i < 3; i++ {
					line += fmt.Sprintf(" %s=%.2f", top[i].k, top[i].v)
				}
				fmt.Println(line)
			}
		}
	}
}
