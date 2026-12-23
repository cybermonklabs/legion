package claudebridge

import (
	"testing"
)

// of type last. Pane summaries and names of models are included; a taken delivery's card is not
// (cardFrame). The gate is open, so the replay writes its last line too.
func framesThrough(r *rig, n int, last string) []map[string]any {
	r.t.Helper()
	r.open()
	var frames []map[string]any
	for seen := 0; seen < n; {
		frame := r.nextRaw()
		if cardFrame(frame) {
			continue
		}
		frames = append(frames, frame)
		if frame["type"] == last {
			seen++
		}
	}
	return frames
}

func setModelsOf(frames []map[string]any) (models []string, before bool) {
	ended := false
	for _, frame := range frames {
		switch frame["type"] {
		case "message_end":
			ended = true
		case "legion_set_model":
			if len(models) == 0 {
				before = !ended
			}
			provider, _ := frame["provider"].(string)
			id, _ := frame["id"].(string)
			models = append(models, provider+"/"+id)
		}
	}
	return models, before
}

func answersOf(frames []map[string]any) []string {
	var models []string
	for _, frame := range frames {
		if !answerFrame(frame) {
			continue
		}
		message, _ := frame["message"].(map[string]any)
		provider, _ := message["provider"].(string)
		model, _ := message["model"].(string)
		models = append(models, provider+"/"+model)
	}
	return models
}

func holdsSetModel(t *testing.T, frames []map[string]any, want string) {
	t.Helper()
	models, before := setModelsOf(frames)
	switch {
	case len(models) != 1 || models[0] != want:
		t.Errorf("the bridge named the set models %q in %d legion_set_model frames, want one naming %s", models, len(models), want)
	case !before:
		t.Errorf("the bridge named the set model %s after a message_end, want it before every message_end", want)
	}
}

func TestTheBridgeEndsEachResponseOfBackgroundTurnOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.task("t1", backgroundTurn)
	frames := framesThrough(r, 2, "agent_end")
	holdsSetModel(t, frames, "anthropic/claude-sonnet-4-5")
	answers := answersOf(frames)
	if len(answers) != 3 {
		t.Errorf("%d message_end frames name a model, want 3, one for each response: %q", len(answers), answers)
	}
	for _, model := range answers {
		if model != "anthropic/claude-sonnet-4-5" {
			t.Errorf("a message_end names %s, want anthropic/claude-sonnet-4-5", model)
		}
	}
}

// the response a model wrote is an answer. The result's error message_end names the model that
// wrote it, the last to answer the turn, so the daemon reads that the provider failed the turn.
func TestARefusalTurnEndsOnlyTheResponseAModelWrote(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.task("t1", "replay refusal-turn.jsonl")
	frames := framesThrough(r, 1, "agent_end")
	holdsSetModel(t, frames, "anthropic/claude-sonnet-4-5")
	if answers := answersOf(frames); len(answers) != 1 || answers[0] != "anthropic/claude-sonnet-4-5" {
		t.Errorf("the message_end frames name %q, want one naming anthropic/claude-sonnet-4-5 and none naming <synthetic>", answers)
	}
	failures := 0
	for _, frame := range frames {
		message, _ := frame["message"].(map[string]any)
		if frame["type"] != "message_end" || message["stopReason"] != "error" {
			continue
		}
		failures++
		if message["provider"] != "anthropic" || message["model"] != "claude-sonnet-4-5" {
			t.Errorf("the result's error message_end %v, want it naming anthropic's claude-sonnet-4-5", frame)
		}
	}
	if failures != 1 {
		t.Errorf("%d error message_end frames, want 1 for the result", failures)
	}
}

func TestASubagentLineEndsNoResponse(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.task("t1", "replay subagent-turn.jsonl")
	frames := framesThrough(r, 1, "agent_end")
	holdsSetModel(t, frames, "anthropic/claude-model")
	answers := answersOf(frames)
	if len(answers) != 4 {
		t.Errorf("%d message_end frames name a model, want 4, one for each response of the main conversation and none for the subagent's: %q", len(answers), answers)
	}
	for _, model := range answers {
		if model != "anthropic/claude-served-model" {
			t.Errorf("a message_end names %s, want anthropic/claude-served-model, the model that served each response", model)
		}
	}
}

func TestAResponseThatAToolResultSplitsEndsOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.task("t1", backgroundDuringPrompt)
	if answers := answersOf(framesThrough(r, 1, "agent_end")); len(answers) != 2 {
		t.Errorf("%d message_end frames name a model, want 2, one for each response: %q", len(answers), answers)
	}
}

func TestACommandsInitBeforeAnyTurnNamesTheSetModel(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.task("t1", "replay command-init-first.jsonl")
	holdsSetModel(t, framesThrough(r, 1, "agent_end"), "anthropic/claude-command-stand-in")
}
