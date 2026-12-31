package agentrun_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

// A recorded line is one that passed between a launcher, the adapter and the program around a person's stop, or around a
// compaction in which a job ended, or a row that Codex wrote into its own files. From is the thread of the subagent that such
// a line belongs to. The files are in testdata/claude-code-stops and testdata/codex-stops. The first line of each names the
// programs and the day. Files in the directory not-seen are written by hand, in the same form: no run has shown these orders.
type recorded struct {
	At       float64        `json:"ms"`
	Launcher string         `json:"launcher"` // prompt, steer or cancel
	Adapter  string         `json:"adapter"`  // answers
	Claude   map[string]any `json:"claude"`
	Update   map[string]any `json:"update"`
	Row      map[string]any `json:"row"`
	From     string         `json:"from"`
	Text     string         `json:"text"` // of a prompt that is a command
	ID       string         `json:"id"`
	Result   string         `json:"result"`
}

func (l recorded) says(kind string) bool {
	return l.Claude["subtype"] == kind || l.Claude["state"] == kind
}

func readRecorded(t *testing.T, name string) (lines []recorded) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range bytes.Split(bytes.TrimSpace(data), []byte("\n"))[1:] {
		var line recorded
		if err := json.Unmarshal(text, &line); err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		lines = append(lines, line)
	}
	return lines
}

// play lets the launcher send and stop where the recorded one did, and gives it each line of the adapter and of Claude
// Code at its time, with this launcher's IDs. It returns the viewer that sent the messages.
// The stand-in answers a turn that the launcher starts by itself at once.
func (r *rig) play(lines []recorded, cancel func(r *rig, turn string), after ...func(r *rig, line int)) *viewer {
	t := r.t
	t.Helper()
	r.agent.Steering, r.agent.Commands = true, []string{"compact"}
	r.launch()
	r.turn("m-0", "Hello.").next() // A restart opens only a conversation that has something in it.
	pass(time.Second)
	var asked string
	ids, answers := make(map[string]string), make(map[string]func(string))
	r.agent.Aside = func(id string, answer func(string)) {
		if asked == "" {
			go answer("end_turn")
			return
		}
		ids[asked], answers[asked] = id, answer
	}
	v, start := r.view("write"), time.Now()
	for at, line := range lines {
		pass(time.Until(start.Add(time.Duration(line.At * float64(time.Millisecond)))))
		switch {
		case line.Launcher == "cancel":
			before := cancels(r)
			cancel(r, r.running())
			synctest.Wait()
			if cancels(r) == before {
				t.Fatal("the stop did not reach the program")
			}
		case line.Launcher != "":
			asked = line.ID
			if line.Launcher == "prompt" {
				v.prompt(line.ID, cmp.Or(line.Text, line.ID))
			} else {
				v.asks(line.ID, line.ID)
			}
			if ids[line.ID] == "" {
				t.Fatalf("the launcher did not send %s", line.ID)
			}
			asked = ""
		case line.Adapter != "":
			answers[line.ID](line.Result)
			synctest.Wait()
		case line.Update != nil:
			r.codexSays(line)
		case line.Row != nil:
			r.codexWrites(line, start, ids)
		default:
			said := make(map[string]any)
			for key, value := range line.Claude {
				said[key] = value
			}
			if id, named := said["command_uuid"].(string); named {
				said["command_uuid"] = ids[id]
				if line.says("started") {
					r.agent.Write(ids[id], id)
				}
			}
			if named, found := said["user_message_uuids"].([]any); found {
				var real []any
				for _, id := range named {
					real = append(real, ids[id.(string)])
				}
				said["user_message_uuids"] = real
			}
			r.agent.Raw(said)
			synctest.Wait()
		}
		for _, look := range after {
			look(r, at+1)
		}
	}
	r.agent.Aside = nil
	return v
}

func byAPerson(r *rig, turn string) { r.stopTurn(turn) }

func byTheController(r *rig, turn string) {
	go func() { _, _ = r.daemon.orders().CancelTurn(r.t.Context(), r.opened, turn) }()
}

// worksOn shows that the launcher could have started a turn: it does so for the next message.
func (r *rig) worksOn() {
	r.t.Helper()
	before := len(r.prompts())
	r.turn("m-9", "Go on.").next()
	pass(time.Minute)
	if got := r.prompts(); len(got) != before+1 || !strings.Contains(got[before], "Go on.") {
		r.t.Fatalf("after the stop the next message gave the prompts %q", got[before:])
	}
}

// left is what a launcher that dies leaves: its journal, the conversation, and the ends that the daemon has.
type left struct {
	line       int
	dir, files string
	ends       []journal.End
}

func (r *rig) leaves(line int) left {
	r.t.Helper()
	now := left{line: line, dir: r.t.TempDir(), ends: r.daemon.ends()}
	err := errors.Join(os.CopyFS(filepath.Join(now.dir, "journal"), os.DirFS(r.settings.Journal)), os.CopyFS(filepath.Join(now.dir, "config"), os.DirFS(r.agent.ConfigDir)))
	files := os.DirFS(now.dir)
	err = errors.Join(err, fs.WalkDir(files, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(files, path)
		now.files += path + string(data)
		return err
	}))
	if err != nil {
		r.t.Fatal(err)
	}
	now.files += fmt.Sprint(len(now.ends))
	return now
}

func (r *rig) comesBack(from left) {
	r.t.Helper()
	err := errors.Join(r.end(), os.RemoveAll(r.settings.Journal), os.RemoveAll(r.agent.ConfigDir))
	err = errors.Join(err, os.CopyFS(r.settings.Journal, os.DirFS(filepath.Join(from.dir, "journal"))), os.CopyFS(r.agent.ConfigDir, os.DirFS(filepath.Join(from.dir, "config"))))
	if err != nil {
		r.t.Fatal(err)
	}
	r.daemon.set(func(d *daemon) { d.got = from.ends })
	r.launch()
}

// running gives the background jobs that the last list in these lines names.
func running(lines []recorded) (tasks []any) {
	for _, line := range lines {
		if listed, found := line.Claude["tasks"].([]any); found {
			tasks = listed
		}
	}
	return tasks
}

// What a stop ends stays ended, in each order that Claude Code was seen to say it in. In ends, each turn of the
// recording stands with its end, in the order in which the daemon hears of them. After says of each message what a
// client hears that sends it again: read, held until a turn ends well, or free to start a turn.
func TestWhatAStopEndsStaysEnded(t *testing.T) {
	t.Parallel()
	const completed, stopped = launcherwire.EndReasonCompleted, launcherwire.EndReasonStopped
	const read = legionacp.OutcomeInjected
	type after map[string]string
	for name, want := range map[string]struct {
		ends  []launcherwire.EndReason
		after after
	}{
		"dropped":                                                    {[]launcherwire.EndReason{stopped, stopped}, after{"p1": held}},
		"dropped-then-a-new-message":                                 {[]launcherwire.EndReason{stopped, stopped, completed}, after{"p1": free, "p2": read}},
		"begun-after-the-stop":                                       {[]launcherwire.EndReason{stopped, stopped}, after{"p1": read}},
		"begun-before-the-stop":                                      {[]launcherwire.EndReason{stopped}, after{"p1": read}},
		"after-the-request":                                          {[]launcherwire.EndReason{stopped}, after{"p1": read}},
		"in-a-tool-call":                                             {[]launcherwire.EndReason{stopped}, after{"p1": read}},
		"a-new-message-before-the-stopped-one-begins":                {[]launcherwire.EndReason{stopped, completed}, after{"p1": read, "p2": read}},
		"a-new-message-while-the-stopped-one-ends":                   {[]launcherwire.EndReason{stopped, completed}, after{"p1": read, "p2": read}},
		"in-the-end-of-the-message-before":                           {[]launcherwire.EndReason{completed, stopped, stopped}, after{"p1": read, "p2": read}},
		"a-steered-message-after-the-first-word":                     {[]launcherwire.EndReason{stopped}, after{"p1": read, "p2": held}},
		"a-steered-message-before-the-first-word":                    {[]launcherwire.EndReason{stopped}, after{"p1": read, "p2": held}},
		"a-steered-message-before-the-first-word-then-a-new-message": {[]launcherwire.EndReason{stopped, completed}, after{"p1": read, "p2": free, "p3": read}},
		"a-steered-message-runs-on":                                  {[]launcherwire.EndReason{stopped, stopped}, after{"p1": read, "p2": read}},
		"a-steered-message-runs-on-together-with-a-new-message":      {[]launcherwire.EndReason{stopped, completed}, after{"p1": read, "p2": read, "p3": read}},
		"a-steered-message-runs-after-the-result":                    {[]launcherwire.EndReason{stopped, stopped}, after{"p1": read, "p2": read}},
		"a-steered-message-begins-after-the-stop":                    {[]launcherwire.EndReason{stopped, stopped}, after{"p1": read, "p2": read}},
		"the-message-completes-after-the-stop":                       {[]launcherwire.EndReason{stopped, stopped}, after{"p1": read, "p2": held}},
		"dropped-in-the-turn-of-a-job-that-completes":                {[]launcherwire.EndReason{completed, stopped, stopped}, after{"p1": read, "p2": held}},
		"a-job-completed-before-the-stop":                            {[]launcherwire.EndReason{completed, stopped, completed}, after{"p1": read, "p2": read}},
		"a-job-completes-after-the-stop":                             {[]launcherwire.EndReason{completed, stopped, stopped, stopped}, after{"p1": read, "p2": read}},
		"a-message-behind-the-end-of-a-job":                          {[]launcherwire.EndReason{completed, stopped, stopped}, after{"p1": read, "p2": held}},
		"a-subagent-ends-after-the-stop":                             {[]launcherwire.EndReason{stopped, completed}, after{"p1": read}},
		"two-subagents-one-ends-after-the-stop":                      {[]launcherwire.EndReason{completed, stopped, completed}, after{"p1": read}},
		"a-job-ends-in-the-stopped-turn":                             {[]launcherwire.EndReason{completed, stopped, completed}, after{"p1": read, "p2": read}},
		"a-command-ends-after-the-stop":                              {[]launcherwire.EndReason{completed, stopped, completed}, after{"p1": read, "p2": read}},
		"a-subagent-ends-after-the-stop-of-a-later-message":          {[]launcherwire.EndReason{completed, stopped, completed}, after{"p1": read, "p2": read}},
		"a-job-ended-and-its-turn-begins-after-the-stop":             {[]launcherwire.EndReason{completed, stopped, stopped}, after{"p1": read, "p2": held}},
		"a-job-ended-and-its-turn-begins-with-the-stop":              {[]launcherwire.EndReason{completed, stopped, stopped}, after{"p1": read, "p2": held}},
		"a-subagent-ended-and-its-turn-begins-after-the-stop":        {[]launcherwire.EndReason{completed, stopped, stopped}, after{"p1": read, "p2": held}},
		"a-command-and-a-subagent-that-ends-after-the-stop":          {[]launcherwire.EndReason{completed, stopped, completed}, after{"p1": read}},
		"a-stop-in-a-compaction":                                     {[]launcherwire.EndReason{completed, stopped, completed}, after{"p1": read}},
		"a-command-ends-in-a-compaction":                             {[]launcherwire.EndReason{completed, completed, completed}, after{"p1": read}},
		"a-command-ends-while-claude-compacts":                       {[]launcherwire.EndReason{completed, completed, completed}, after{"p1": read, "p2": read}},
		"a-subagent-ends-while-claude-compacts":                      {[]launcherwire.EndReason{completed, completed, completed}, after{"p1": read, "p2": read}},
		"a-command-ends-while-claude-compacts-and-the-turn-goes-on":  {[]launcherwire.EndReason{completed, completed}, after{"p1": read, "p2": read}},
		"a-subagent-ends-while-claude-compacts-and-the-turn-goes-on": {[]launcherwire.EndReason{completed, completed}, after{"p1": read, "p2": read}},
		"a-subagent-ends-in-a-compaction":                            {[]launcherwire.EndReason{completed, completed, completed}, after{"p1": read}},

		"not-seen/the-stopped-message-fails":                   {[]launcherwire.EndReason{stopped, stopped}, after{"p1": read}},
		"not-seen/begun-after-the-whole-turn-of-a-new-message": {[]launcherwire.EndReason{stopped, completed, stopped}, after{"p1": read, "p2": read}},
		"not-seen/a-steered-message-fails-after-the-stop":      {[]launcherwire.EndReason{stopped, stopped}, after{"p1": read, "p2": read}},
		"not-seen/a-late-steered-message-fails-after-the-stop": {[]launcherwire.EndReason{stopped, stopped}, after{"p1": read, "p2": read}},
		"not-seen/a-job-failed-before-the-stop":                {[]launcherwire.EndReason{completed, stopped, stopped, stopped}, after{"p1": read, "p2": read}},
	} {
		for by, cancel := range map[string]func(*rig, string){"a person": byAPerson, "the controller": byTheController} {
			t.Run(name+" by "+by, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					lines, r := readRecorded(t, filepath.Join("claude-code-stops", name)), newRig(t)
					v := r.play(lines, cancel)
					pass(time.Hour)
					sent := 1 + len(slices.DeleteFunc(slices.Clone(lines), func(l recorded) bool { return l.Launcher != "prompt" }))
					if got := r.prompts(); len(got) != sent {
						t.Fatalf("the program got %d prompts, want %d: %q", len(got), sent, got)
					}
					wantReasons(t, r, append([]launcherwire.EndReason{completed}, want.ends...)...)
					for message, state := range want.after {
						v.steer(message, message, state)
					}
					if len(running(lines)) == 0 {
						wantHeld(t, r)
					}
					r.worksOn()
				})
			})
		}
	}
}

// The launcher dies after any of the recorded lines between the stop and the next message. Then it starts nothing. The next
// message brings the word about a job that ran at the death. Two deaths that leave the same files are one.
func TestWhatAStopEndsStaysEndedAfterADeath(t *testing.T) {
	t.Parallel()
	directory := filepath.Join("testdata", "claude-code-stops")
	seen, _ := filepath.Glob(filepath.Join(directory, "*.jsonl"))
	unseen, _ := filepath.Glob(filepath.Join(directory, "not-seen", "*.jsonl"))
	if len(seen) == 0 || len(unseen) == 0 {
		t.Fatalf("%d recorded files, and %d of orders that nobody has seen", len(seen), len(unseen))
	}
	for _, file := range append(seen, unseen...) {
		name := strings.TrimSuffix(strings.TrimPrefix(file, directory+string(filepath.Separator)), ".jsonl")
		diesAfterTheStop(t, name, readRecorded(t, filepath.Join("claude-code-stops", name)), newRig)
	}
}

func diesAfterTheStop(t *testing.T, name string, lines []recorded, launcher func(*testing.T) *rig) {
	t.Helper()
	stop := slices.IndexFunc(lines, func(l recorded) bool { return l.Launcher == "cancel" })
	if stop < 0 {
		return
	}
	next := stop + 1
	for next < len(lines) && lines[next].Launcher == "" {
		next++
	}
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var deaths []left
			r := launcher(t)
			r.play(lines[:next], byAPerson, func(r *rig, line int) {
				if line <= stop {
					return
				}
				if now := r.leaves(line); len(deaths) == 0 || now.files != deaths[len(deaths)-1].files {
					deaths = append(deaths, now)
				}
			})
			for _, death := range deaths {
				sent := len(r.prompts())
				r.comesBack(death)
				pass(time.Minute) // A new try comes at once after a restart, and 5 seconds after an error.
				if got := r.prompts()[sent:]; len(got) != 0 {
					t.Fatalf("the launcher died after line %d, and after its restart it sent %q", death.line, got)
				}
				r.worksOn()
			}
			t.Logf("%d deaths after %d lines", len(deaths), next-stop)
		})
	})
}

// A compaction after a stop, of a person or of the daemon, is no reason to start what was stopped, or to give a result that
// waits for the next message.
func TestACompactionAfterAStopStartsNothing(t *testing.T) {
	t.Parallel()
	for directory, launcher := range map[string]func(*testing.T) *rig{"claude-code-stops": newRig, "codex-stops": onCodex} {
		files, _ := filepath.Glob(filepath.Join("testdata", directory, "*.jsonl"))
		if len(files) == 0 {
			t.Fatal("no recorded file")
		}
		for _, file := range files {
			name := filepath.Join(directory, strings.TrimSuffix(filepath.Base(file), ".jsonl"))
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := launcher(t)
					r.play(readRecorded(t, name), byAPerson)
					pass(time.Minute)
					before := len(r.prompts())
					r.compact()
					pass(time.Minute)
					if got := r.prompts()[before:]; len(got) != 1 || !strings.HasPrefix(got[0], "/compact") {
						t.Fatalf("with a compaction after the stop the launcher sent %q", got)
					}
				})
			})
		}
	}
}
