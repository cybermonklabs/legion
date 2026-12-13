package going_test

import (
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestRunReportsTheMarkdownEngineFailureOnce(t *testing.T) {
	const marker = "GOING_ENGINE_FAILURE_CHILD"
	if mode := os.Getenv(marker); mode != "" {
		var logged logtest.Buffer
		logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
		engine, err := mdengine.Shared()
		if err != nil {
			t.Fatal(err)
		}
		if mode != "control" {
			engine.Close()
		}
		reply := "answer"
		if mode == "write" {
			reply += " "
		}
		model := goingtest.NewModel(t, goingtest.Reply{Text: reply})
		answerer := testAnswerer(t, model, going.AnswererConfig{})
		stream := &answerStream{}
		if err := answerer.Run(t.Context(), testReads().request("who owns it"), stream.emit); err != nil {
			t.Fatal(err)
		}
		if mode != "control" {
			if got := stream.code(t); got != contracts.GoingErrorAnswerFailed {
				t.Errorf("fault=%q", got)
			}
			if len(stream.events) != 1 || stream.count(contracts.GoingEventEnd) != 0 {
				t.Errorf("events=%v", stream.names())
			}
			if got := strings.Count(logged.String(), mdengine.ErrClosed.Error()); got != 1 {
				t.Errorf("closed-engine log count=%d in %q", got, logged.String())
			}
		} else if stream.terminal(t).Name != contracts.GoingEventEnd {
			t.Error("control did not end normally")
		}
		encoded, err := json.Marshal(stream.events)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(os.Getenv("GOING_ENGINE_FAILURE_FRAMES"), encoded, 0600); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, mode := range []string{"write", "close", "control"} {
		t.Run(mode, func(t *testing.T) {
			frames := filepath.Join(t.TempDir(), "frames.json")
			child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRunReportsTheMarkdownEngineFailureOnce$")
			child.Dir = t.TempDir()
			child.Env = append(os.Environ(), marker+"="+mode, "GOING_ENGINE_FAILURE_FRAMES="+frames)
			output, err := child.CombinedOutput()
			if err != nil {
				t.Fatalf("child %s: %v\n%s", mode, err, output)
			}
			encoded, err := os.ReadFile(frames)
			if err != nil {
				t.Fatal(err)
			}
			var events []struct {
				Name string `json:"name"`
				Data struct {
					Code string `json:"code"`
				} `json:"data"`
			}
			if err := json.Unmarshal(encoded, &events); err != nil {
				t.Fatal(err)
			}
			if mode == "control" {
				if len(events) == 0 || events[len(events)-1].Name != contracts.GoingEventEnd {
					t.Fatalf("control frames=%s", encoded)
				}
			} else if len(events) != 1 || events[0].Name != contracts.GoingEventError || events[0].Data.Code != contracts.GoingErrorAnswerFailed {
				t.Fatalf("failure frames=%s", encoded)
			}
		})
	}
}
