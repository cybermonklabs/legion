package agentrun_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/codex"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

// overCodex starts and opens as the stand-in for Claude Code does, and reads the updates and the files of Codex. Codex
// did not write the messages that no recording has.
type overCodex struct {
	agentrun.Program
	codex *codex.Codex
}

func (p overCodex) Update(update acpclient.Update) agentrun.Signal { return p.codex.Update(update) }
func (p overCodex) Nested(update acpclient.Update) bool            { return p.codex.Nested(update) }
func (p overCodex) Background() []agentrun.Job                     { return p.codex.Background() }
func (p overCodex) Extension(m string, params json.RawMessage) agentrun.Signal {
	return p.codex.Extension(m, params)
}
func (p overCodex) Ending(response acp.PromptResponse, err error) journal.Ending {
	return p.codex.Ending(response, err)
}

func (p overCodex) Shows(conversation string, sent []string) (agentrun.Shown, error) {
	if shown, err := p.codex.Shows(conversation, sent); shown.ID != "" || err != nil {
		return shown, err
	}
	return p.Program.Shows(conversation, sent)
}

func onCodex(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.wrap = func(program agentrun.Program) agentrun.Program {
		reader, err := codex.Prepare(codex.Settings{
			Adapter:     []string{"/opt/node/bin/node", "/opt/codex-acp/dist/index.js"},
			Codex:       "/opt/codex/bin/codex",
			Environment: r.settings.Environment,
			Directory:   r.settings.Directory,
			Home:        filepath.Join(r.dir, "codex"),
			Socket:      r.settings.Socket,
			RoleText:    filepath.Join(r.dir, "role.md"),
			Model:       "openai/gpt-6-luna",
		})
		if err != nil {
			t.Fatal(err)
		}
		return overCodex{program, reader}
	}
	return r
}

func (r *rig) codexSays(line recorded) {
	said := r.copied(line.Update)
	if line.From == "" {
		r.agent.Send(said)
	} else {
		r.agent.SendFrom(r.opened+":subagent:"+line.From, said)
	}
	synctest.Wait()
}

// copied gives a part of a recorded line that the caller can change, with the ID of this conversation.
func (r *rig) copied(part map[string]any) (copied map[string]any) {
	text, err := json.Marshal(part)
	if err == nil {
		err = json.Unmarshal([]byte(strings.ReplaceAll(string(text), "ROOT", r.opened)), &copied)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return copied
}

// codexWrites writes a row into the file of its thread. The times in a row count from the first line of the recording.
func (r *rig) codexWrites(line recorded, start time.Time, ids map[string]string) {
	at := func(ms any) time.Time { return start.Add(time.Duration(ms.(float64) * float64(time.Millisecond))) }
	row := r.copied(line.Row)
	payload := row["payload"].(map[string]any)
	for _, key := range []string{"started_at_ms", "completed_at_ms"} {
		if ms, found := payload[key]; found {
			payload[key] = at(ms).UnixMilli()
		}
	}
	if item, found := payload["item"].(map[string]any); found && item["client_id"] != nil {
		item["client_id"] = ids[item["client_id"].(string)]
	}
	row["timestamp"] = at(row["at"]).UTC().Format(time.RFC3339Nano)
	text, err := json.Marshal(row)
	if err != nil {
		r.t.Fatal(err)
	}
	thread := line.From
	if thread == "" {
		thread = r.opened
	}
	directory := filepath.Join(r.dir, "codex", "sessions", "2026", "12", "31")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		r.t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(directory, "rollout-2026-12-31T00-00-00-"+thread+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := file.Write(append(text, '\n')); err != nil {
		r.t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		r.t.Fatal(err)
	}
}

// What a stop ends stays ended on Codex too, which starts no turn by itself. In prompts stands each prompt after the
// first one of the test: a message by its name, "result" for a turn that the launcher starts with the result of a command,
// "subagent" for one with the word that a subagent ended,
// and "note" before a message that takes such a result, or the word that the stop ended a subagent, with it.
func TestWhatAStopEndsStaysEndedOnCodex(t *testing.T) {
	t.Parallel()
	const completed, stopped = launcherwire.EndReasonCompleted, launcherwire.EndReasonStopped
	const read = legionacp.OutcomeInjected
	type after map[string]string
	type ends []launcherwire.EndReason
	for name, want := range map[string]struct {
		ends    ends
		prompts []string
		after   after
		gives   string
	}{
		"a-command-ends-after-the-stop":                               {ends{stopped}, []string{"p1", "note Go on."}, after{"p1": read}, "WB46B0B"},
		"a-command-ends-after-the-next-message":                       {ends{stopped, completed, completed}, []string{"p1", "p2", "result", "Go on."}, after{"p1": read, "p2": read}, "WCB7402"},
		"a-command-ends-before-the-next-message":                      {ends{stopped, completed}, []string{"p1", "note p2", "Go on."}, after{"p1": read, "p2": read}, "WD58F3E"},
		"a-command-ends-in-the-stopped-turn":                          {ends{stopped, completed}, []string{"p1", "note p2", "Go on."}, after{"p1": read, "p2": read}, "W5CE932"},
		"begun-after-the-stop":                                        {ends{stopped}, []string{"p1", "Go on."}, after{"p1": read}, ""},
		"a-new-message-after-the-stopped-one":                         {ends{stopped, completed}, []string{"p1", "p2", "Go on."}, after{"p1": read, "p2": read}, ""},
		"a-steered-message-before-the-row-of-the-message":             {ends{stopped, completed}, []string{"p1", "p3", "Go on."}, after{"p1": read, "p2": free, "p3": read}, ""},
		"a-steered-message-before-the-first-word":                     {ends{stopped, completed}, []string{"p1", "p3", "Go on."}, after{"p1": read, "p2": free, "p3": read}, ""},
		"a-steered-message-after-the-first-word":                      {ends{stopped, completed}, []string{"p1", "p3", "Go on."}, after{"p1": read, "p2": free, "p3": read}, ""},
		"a-steered-message-that-comes-in-with-the-stop":               {ends{stopped, completed}, []string{"p1", "p3", "Go on."}, after{"p1": read, "p2": read, "p3": read}, ""},
		"a-steered-message-while-a-command-holds-the-turn":            {ends{stopped, completed}, []string{"p1", "p3", "Go on."}, after{"p1": read, "p2": free, "p3": read}, ""},
		"a-steered-message-that-the-model-got":                        {ends{stopped, completed}, []string{"p1", "p3", "Go on."}, after{"p1": read, "p2": read, "p3": read}, ""},
		"a-steered-message-that-the-model-answers":                    {ends{stopped, completed}, []string{"p1", "note p3", "Go on."}, after{"p1": read, "p2": read, "p3": read}, ""},
		"a-subagent-left-a-command":                                   {ends{stopped}, []string{"p1", "note Go on.", "subagent"}, after{"p1": read}, "W02AED0"},
		"a-command-ends-in-a-compaction":                              {ends{completed, completed, completed, completed}, []string{"p1", "p2", "/compact", "result", "Go on."}, after{"p1": read, "p2": read}, "WF3D194"},
		"a-command-ends-while-codex-compacts":                         {ends{completed, completed, completed, completed}, []string{"p1", "p2", "p3", "result", "Go on."}, after{"p1": read, "p2": read, "p3": read}, "WC2C587"},
		"a-subagent-ends-while-codex-compacts":                        {ends{completed, completed, completed, completed}, []string{"p1", "p2", "p3", "subagent", "Go on."}, after{"p1": read, "p2": read, "p3": read}, ""},
		"a-command-ends-before-the-next-message-on-0.171.0":           {ends{stopped, completed}, []string{"p1", "note p2", "Go on."}, after{"p1": read, "p2": read}, "WEDB27A"},
		"a-command-ends-in-the-stopped-turn-on-0.171.0":               {ends{stopped, completed}, []string{"p1", "note p2", "Go on."}, after{"p1": read, "p2": read}, "W163C69"},
		"a-steered-message-while-a-command-holds-the-turn-on-0.171.0": {ends{stopped, completed}, []string{"p1", "p3", "Go on."}, after{"p1": read, "p2": read, "p3": read}, ""},
		"a-subagent-waits-for-its-command":                            {ends{stopped}, []string{"p1", "note Go on."}, after{"p1": read}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := onCodex(t)
				v := r.play(readRecorded(t, filepath.Join("codex-stops", name)), byAPerson)
				pass(time.Hour)
				wantReasons(t, r, append([]launcherwire.EndReason{completed}, want.ends...)...)
				for message, state := range want.after {
					v.steer(message, message, state)
				}
				r.turn("m-9", "Go on.").next()
				pass(time.Minute)
				var got []string
				all := r.prompts()[1:]
				for _, prompt := range all {
					lines := strings.Split(prompt, "\n")
					switch last := lines[len(lines)-1]; {
					case strings.HasPrefix(prompt, agentrun.UnreadNote), strings.HasPrefix(prompt, agentrun.StoppedNote):
						got = append(got, "note "+last)
					case strings.HasPrefix(prompt, "Your background subagent "):
						got = append(got, "subagent")
					case strings.HasPrefix(prompt, "Your background "):
						got = append(got, "result")
					default:
						got = append(got, last)
					}
				}
				if !slices.Equal(got, want.prompts) || strings.Count(strings.Join(all, "\n"), "Its output:\n\n"+want.gives) != min(len(want.gives), 1) {
					t.Errorf("the prompts are %q, want %q: %q", got, want.prompts, all)
				}
			})
		})
	}
}

// A stop of the controller lets the launcher give the results at once. Each comes once, and nothing that was stopped again.
func TestWhatTheControllerEndsStaysEndedOnCodex(t *testing.T) {
	t.Parallel()
	for name, lines := range codexStops(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := onCodex(t)
				r.play(lines, byTheController)
				pass(time.Hour)
				r.worksOn()
				all := strings.Join(r.prompts(), "\n") + "\n"
				left := false // The subagent ended. Only what it leaves running then is a job of the agent.
				ended := slices.ContainsFunc(lines, func(l recorded) bool {
					state, _ := l.Update["state"].(map[string]any)
					left = left || state["state"] == "idle"
					row, _ := json.Marshal(l.Row)
					return (l.From == "" || left) && strings.Contains(string(row), `"exit_code":0`)
				})
				if got := strings.Count(all, "ended with exit code 0"); got > 1 || (got == 1) != ended {
					t.Errorf("the command ended: %t, and its result came %d times: %q", ended, got, r.prompts())
				}
				for _, line := range lines {
					if text := cmp.Or(line.Text, line.ID) + "\n"; line.Launcher == "prompt" && strings.Count(all, text) != 1 {
						t.Errorf("the message %q went out %d times: %q", text, strings.Count(all, text), r.prompts())
					}
				}
			})
		})
	}
}

func codexStops(t *testing.T) map[string][]recorded {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join("testdata", "codex-stops", "*.jsonl"))
	if len(files) == 0 {
		t.Fatal("no recorded file")
	}
	all := make(map[string][]recorded)
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".jsonl")
		all[name] = readRecorded(t, filepath.Join("codex-stops", name))
	}
	return all
}

// The launcher dies after any of the recorded lines between the stop and the next message. It starts nothing. The next message
// brings the word about the jobs that ran, or whose results it does not have.
func TestWhatAStopEndsStaysEndedAfterADeathOnCodex(t *testing.T) {
	t.Parallel()
	for name, lines := range codexStops(t) {
		stop := slices.IndexFunc(lines, func(l recorded) bool { return l.Launcher == "cancel" })
		for at := stop; at >= 0 && at < len(lines) && (at == stop || lines[at].Launcher == ""); at++ {
			t.Run(fmt.Sprintf("%s after %d", name, at+1), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := onCodex(t)
					r.play(lines[:at+1], byAPerson)
					sent := len(r.prompts())
					r.dies()
					pass(time.Minute)
					if got := r.prompts()[sent:]; len(got) != 0 {
						t.Fatalf("after its restart the launcher sent %q", got)
					}
					r.worksOn()
				})
			})
		}
	}
}
