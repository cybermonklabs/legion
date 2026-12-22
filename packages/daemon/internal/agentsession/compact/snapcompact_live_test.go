//go:build harnesslive

package compact

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
)

// TestSnapcompactReadBack requires a real vision model. Run with -tags=harnesslive.
func TestSnapcompactReadBack(t *testing.T) {
	const (
		tableEnv = "LEGION_LIVE_MODELS_FILE"
		baseEnv  = "AGENTLOOP_LIVE_BASE_URL"
		keyEnv   = "AGENTLOOP_LIVE_KEY_FILE"
	)
	path, base, key := os.Getenv(tableEnv), os.Getenv(baseEnv), os.Getenv(keyEnv)
	for _, tc := range []struct {
		env string
		api agentloop.Kind
	}{
		{"LEGION_LIVE_ANTHROPIC_MODEL", agentloop.AnthropicMessages},
		{"LEGION_LIVE_OPENAI_MODEL", agentloop.OpenAIResponses},
	} {
		t.Run(string(tc.api), func(t *testing.T) {
			id := os.Getenv(tc.env)
			if path == "" || base == "" || key == "" || id == "" {
				t.Skipf("set %s, %s, %s and %s to run the live image proof", tableEnv, baseEnv, keyEnv, tc.env)
			}
			table, err := agentdef.ReadModelTable(path)
			if err != nil {
				t.Fatal(err)
			}
			deployment, err := table.Deployment()
			if err != nil {
				t.Fatal(err)
			}
			var route agentdef.Route
			for provider, entry := range deployment.Providers {
				if _, found := entry.Models[id]; entry.API == tc.api && found {
					if route.Provider != "" {
						t.Fatalf("%s=%q matches more than one provider for %s", tc.env, id, tc.api)
					}
					route = agentdef.Route{Provider: provider, Model: id}
				}
			}
			entry := deployment.Entry(route)
			if !entry.Vision {
				t.Fatalf("%s=%q requires a %s model table entry with vision: true", tc.env, id, tc.api)
			}
			provider := deployment.Providers[route.Provider]
			provider.BaseURL = strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1")
			if tc.api == agentloop.OpenAIResponses {
				provider.BaseURL += "/v1"
			}
			provider.TokenFile = key
			deployment.Providers[route.Provider] = provider
			model, err := deployment.Model(route)
			if err != nil {
				t.Fatal(err)
			}

			var facts strings.Builder
			labels := []string{"CEDAR", "PEARL", "ZEBRA-4268", "MAPLE", "EMBER", "OPAL", "RUBY", "JADE", "PLUM-7931", "FINCH"}
			for i, label := range labels {
				fmt.Fprintf(&facts, "Record %02d: code %s\n", i+1, label)
			}
			line := "No code was assigned to this part of the shipping ledger. "
			fill := func(n int) string { return strings.Repeat(line, n/len(line)+1)[:n] }
			history := fill(14000) + "\n" + facts.String()
			history += fill(40000 - len(history))
			in := snapFixture(t, history)
			in.Model = modelcall.Route{Model: model, Entry: entry}
			res := runSnap(t, in)
			if len(res.Frames) != 1 {
				t.Fatalf("got %d frames for 40,000 characters, want one", len(res.Frames))
			}
			decodeFrame(t, res.Frames[0])

			for _, vision := range []bool{false, true} {
				req, err := snapRequest("snapcompact", res, tc.api, "",
					"Report the exact codes for records 03 and 09 in the shipping ledger, one numbered record per line. If missing, say UNKNOWN. Do not guess.", vision)
				if err != nil {
					t.Fatal(err)
				}
				for _, msg := range append(req.History, req.Input...) {
					for _, block := range msg.Blocks {
						if strings.Contains(block.Text, labels[2]) || strings.Contains(block.Text, labels[8]) {
							t.Fatal("a code escaped from the image into request text")
						}
					}
				}
				got, err := agentloop.Call(t.Context(), agentloop.CallRequest{Model: model, System: req.System,
					History: req.History, Input: req.Input, OutputTokens: 1024, Time: 90 * time.Second})
				if err != nil || got.Fault != "" || got.Step.Finish != "stop" {
					t.Fatalf("%s %s (with images: %t): finish=%q, status=%d, fault=%q, detail=%s, error=%v",
						tc.api, id, vision, got.Step.Finish, got.Status, got.Fault, got.Detail, err)
				}
				var text strings.Builder
				for _, block := range got.Step.Blocks {
					if block.Kind == agentloop.TextBlock {
						text.WriteString(block.Text)
					}
				}
				answer := text.String()
				var hasThird, hasNinth bool
				for line := range strings.SplitSeq(answer, "\n") {
					hasThird = hasThird || strings.Contains(line, "03") && strings.Contains(line, labels[2])
					hasNinth = hasNinth || strings.Contains(line, "09") && strings.Contains(line, labels[8])
				}
				t.Logf("requested=%s served=%s frames=%d sent_images=%t finish=%s answer=%q", id, got.Step.Model, len(res.Frames), vision, got.Step.Finish, answer)
				if vision && (!hasThird || !hasNinth) {
					t.Fatal("the reply did not associate both codes with their records")
				}
				if !vision && (strings.Contains(answer, labels[2]) || strings.Contains(answer, labels[8])) {
					t.Fatal("a code was readable without its image")
				}
			}
		})
	}
}
