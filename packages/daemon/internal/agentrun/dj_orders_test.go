package agentrun_test

// Random orders of the events of an agent, by a tester of INFRA-8609. The file builds on a commit
// with and without Settings.NewWorkspace: only dj_newdisk_test.go sets djNewWorkspace.

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

// djNewWorkspace sets Settings.NewWorkspace. It stays nil on a commit that has no such field.
var djNewWorkspace func(*agentrun.Settings, time.Time)

const (
	djSeeds      = 150
	djSteps      = 12
	djSentenceAt = "Your workspace was made anew at "
	djSentenceOn = ". The files and commits that you had not pushed before are gone, whatever this conversation says of them. Look at what is there before you go on."
	djStoppedAt  = "The stop ended your background "
)

func djSentence(made time.Time) string {
	return djSentenceAt + made.UTC().Format(time.RFC3339) + djSentenceOn
}

type djMessage struct {
	id, text string
	started  bool
	answers  []string
}

type djDriver struct {
	t      *testing.T
	r      *rig
	mode   string
	polite bool
	hooked bool
	rng    *rand.Rand

	mu         sync.Mutex
	refuseNext bool
	refused    map[string]int
	stopJob    string

	steps      []string
	messages   []*djMessage
	made       time.Time
	owed       bool
	first      bool
	size       int64
	seen       int
	jobs       int
	violations []string
	delays     []string
	notes      []string
}

func djBlocks(blocks []acp.ContentBlock) []string {
	var texts []string
	for _, block := range blocks {
		if block.Text != nil {
			texts = append(texts, block.Text.Text)
		}
	}
	return texts
}

func djIsNote(line string) bool {
	return strings.HasPrefix(line, djSentenceAt) || strings.HasPrefix(line, djStoppedAt)
}

// djSplit gives the lines of the notes in front of a prompt and the blocks after them.
func djSplit(blocks []string) (notes, rest []string) {
	if len(blocks) > 0 {
		lines := strings.Split(blocks[0], "\n")
		if !slices.ContainsFunc(lines, func(line string) bool { return !djIsNote(line) }) {
			return lines, blocks[1:]
		}
	}
	return nil, blocks
}

func (d *djDriver) play(turn *agentruntest.Turn) agentruntest.Outcome {
	text := turn.Text()
	_, rest := djSplit(djBlocks(turn.Prompt))
	var outcome agentruntest.Outcome
	switch {
	case strings.HasPrefix(strings.TrimSpace(strings.Join(rest, "\n")), "/"):
		turn.Compaction("in_progress")
		turn.Say("This is a summary.")
		turn.Compaction("completed")
		return agentruntest.Outcome{}
	case strings.Contains(text, "#HIDE#"):
		outcome = turn.Hold()
	case strings.Contains(text, "#HOLD#"):
		turn.Show()
		outcome = turn.Hold()
	case strings.Contains(text, "#FAILHIDE#"):
		return agentruntest.Overloaded()
	case strings.Contains(text, "#FAIL#"):
		turn.Show()
		return agentruntest.Overloaded()
	default:
		return turn.Reply("Done.")
	}
	d.mu.Lock()
	name := d.stopJob
	d.stopJob = ""
	d.mu.Unlock()
	if name != "" {
		d.r.stopEnds(name)
	}
	return outcome
}

func (d *djDriver) refuse(prompt string) *acp.RequestError {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.refuseNext {
		return nil
	}
	d.refuseNext = false
	d.refused[prompt]++
	return agentruntest.Overloaded().Error
}

func (d *djDriver) prompts() [][]string {
	var all [][]string
	for _, request := range d.r.agent.Requests() {
		if request.Method != acp.AgentMethodSessionPrompt {
			continue
		}
		var prompt acp.PromptRequest
		if err := json.Unmarshal(request.Params, &prompt); err != nil {
			d.t.Fatal(err)
		}
		all = append(all, djBlocks(prompt.Prompt))
	}
	return all
}

func djAnswer(s *stream[launcherwire.TurnAnswer]) launcherwire.TurnAnswer {
	select {
	case answer, open := <-s.answers:
		if open {
			return answer
		}
	default:
	}
	return nil
}

// deliver sends the message of a person once, as the daemon does, and says whether the agent was busy.
func (d *djDriver) deliver(m *djMessage) (busy bool) {
	s := send(d.r, launcherwire.TurnRequest{ID: uuid.NewString(), Conversation: d.r.opened, Message: m.id,
		Blocks: []acp.ContentBlock{acp.TextBlock(m.text)}}, launcherwire.DecodeTurnAnswer)
	synctest.Wait()
	answer := djAnswer(s)
	if answer == nil {
		pass(time.Minute)
		answer = djAnswer(s)
	}
	_ = s.conn.Close()
	switch a := answer.(type) {
	case launcherwire.TurnStarted:
		m.started = true
		m.answers = append(m.answers, "started")
	case launcherwire.TurnBusy:
		if running := d.r.running(); a.Turn == running {
			m.answers = append(m.answers, "busy with the running turn")
		} else {
			m.answers = append(m.answers, fmt.Sprintf("busy while the daemon knows the turn %q", running))
		}
		return true
	case launcherwire.TurnRefused:
		m.answers = append(m.answers, "refused "+fmt.Sprint(a.Code))
	case nil:
		m.answers = append(m.answers, "none")
	default:
		m.answers = append(m.answers, fmt.Sprintf("%T", a))
	}
	return false
}

// flush sends the messages that have no turn yet, oldest first, while the agent is free.
func (d *djDriver) flush() {
	for _, m := range d.messages {
		if m.started {
			continue
		}
		if d.r.running() != "" || d.deliver(m) || !m.started {
			return
		}
		pass(time.Minute)
	}
}

func (d *djDriver) conversationSize() int64 {
	info, err := os.Stat(filepath.Join(d.r.agent.ConfigDir, "projects", "-scripted", d.r.opened+".jsonl"))
	if err != nil {
		return -1
	}
	return info.Size()
}

// recompute is what a new launcher finds: the workspace is newer than the last line of the conversation
// while the program wrote nothing since the new disk.
func (d *djDriver) recompute() {
	if !d.hooked || d.made.IsZero() {
		return
	}
	made := time.Time{}
	if d.conversationSize() == d.size {
		made = d.made
	}
	djNewWorkspace(&d.r.settings, made)
}

func (d *djDriver) newDisk() {
	if err := d.r.end(); err != nil {
		d.notes = append(d.notes, "the end before the new disk returned "+err.Error())
	}
	entries, err := os.ReadDir(d.r.dir)
	if err != nil {
		d.t.Fatal(err)
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "config", "role.md", "work":
			continue
		}
		if err := os.RemoveAll(filepath.Join(d.r.dir, entry.Name())); err != nil {
			d.t.Fatal(err)
		}
	}
	pass(time.Hour)
	d.made = time.Now().UTC()
	d.size = d.conversationSize()
	if d.hooked {
		djNewWorkspace(&d.r.settings, d.made)
		d.owed, d.first = true, true
	}
	d.r.launch()
}

func (d *djDriver) message(kind string) *djMessage {
	n := len(d.messages)
	m := &djMessage{id: "m" + strconv.Itoa(n), text: fmt.Sprintf("[m%d] Do part %d. %s", n, n, kind)}
	if kind == "/compact" {
		m.text = fmt.Sprintf("/compact keep [m%d]", n)
	}
	d.messages = append(d.messages, m)
	return m
}

func (d *djDriver) step() {
	roll := d.rng.IntN(20)
	name := "prompt-ok"
	switch {
	case roll < 1:
		name = "newdisk"
	case roll < 4:
		name = "prompt-ok"
	case roll < 6:
		name = "prompt-hold"
	case roll < 7:
		name = "prompt-hide"
	case roll < 8:
		name = "prompt-fail"
	case roll < 9:
		name = "prompt-failhide"
	case roll < 10:
		name = "compact"
	case roll < 11:
		name = "refuse"
	case roll < 12:
		name = "program-dies"
	case roll < 13:
		name = "launcher-dies"
	case roll < 15:
		name = "stop"
	case roll < 16:
		name = "stop-job"
	case roll < 18:
		name = "job-ends"
	}
	running := d.r.running()
	if d.polite && running != "" && (strings.HasPrefix(name, "prompt-") || name == "compact") {
		kind := map[string]string{"prompt-ok": "Reply.", "prompt-hold": "#HOLD#", "prompt-hide": "#HIDE#", "prompt-fail": "#FAIL#",
			"prompt-failhide": "#FAILHIDE#", "compact": "/compact"}[name]
		d.message(kind)
		name += "(waits)"
	}
	switch name {
	case "newdisk":
		if d.mode == "nodisk" {
			name += "(skip)"
			break
		}
		d.newDisk()
	case "prompt-ok":
		d.deliver(d.message("Reply."))
	case "prompt-hold":
		d.deliver(d.message("#HOLD#"))
	case "prompt-hide":
		d.deliver(d.message("#HIDE#"))
	case "prompt-fail":
		d.deliver(d.message("#FAIL#"))
	case "prompt-failhide":
		d.deliver(d.message("#FAILHIDE#"))
	case "compact":
		d.deliver(d.message("/compact"))
	case "refuse":
		d.mu.Lock()
		d.refuseNext = true
		d.mu.Unlock()
	case "program-dies":
		d.r.crash()
		d.recompute()
		d.r.launch()
	case "launcher-dies":
		d.recompute()
		d.r.dies()
	case "stop", "stop-job":
		if running == "" {
			name += "(skip)"
			break
		}
		if name == "stop-job" {
			d.jobs++
			d.mu.Lock()
			d.stopJob = "S" + strconv.Itoa(d.jobs)
			d.mu.Unlock()
		}
		d.r.stopTurn(running).next()
	case "job-ends":
		d.jobs++
		d.r.jobEnds("job:c"+strconv.Itoa(d.jobs), fmt.Sprintf("The background command `c%d` ended after your turn, with exit code 0. Its output:\n\nBGW%d", d.jobs, d.jobs))
	}
	d.steps = append(d.steps, name)
	pass(time.Minute)
	d.flush()
	pass(time.Minute)
	d.absorb()
}

// absorb checks each new prompt against what the agent has heard so far.
func (d *djDriver) absorb() {
	prompts := d.prompts()
	for ; d.seen < len(prompts); d.seen++ {
		blocks := prompts[d.seen]
		joined := strings.Join(blocks, "\n")
		notes, rest := djSplit(blocks)
		restText := strings.Join(rest, "\n")
		command := strings.HasPrefix(strings.TrimSpace(restText), "/")
		said, inNotes, wrong := 0, 0, 0
		for _, line := range strings.Split(joined, "\n") {
			if strings.HasPrefix(line, djSentenceAt) {
				said++
			}
		}
		for _, line := range notes {
			if strings.HasPrefix(line, djSentenceAt) {
				inNotes++
				if line != djSentence(d.made) {
					wrong++
				}
			}
		}
		where := fmt.Sprintf("prompt %d %q", d.seen+1, joined)
		bad := func(what string) { d.violations = append(d.violations, what+": "+where) }
		if said != inNotes {
			bad("the sentence stands outside the notes in front of the prompt")
		}
		if said > 1 {
			bad("the sentence stands more than once")
		}
		if wrong > 0 {
			bad("the sentence names another time than " + d.made.Format(time.RFC3339))
		}
		if said > 0 && strings.TrimSpace(restText) == "" {
			bad("a turn for the sentence alone")
		}
		if said > 0 && command {
			bad("the sentence goes with a command")
		}
		if said > 0 && !d.owed {
			bad("the sentence after the agent heard it, or without a new workspace")
		}
		if d.owed && !command {
			if said == 0 {
				if d.first {
					bad("the first prompt after the new disk lacks the sentence")
				} else {
					d.delays = append(d.delays, where)
				}
			}
			d.first = false
		}
		d.mu.Lock()
		refused := d.refused[joined] > 0
		if refused {
			d.refused[joined]--
		}
		d.mu.Unlock()
		hidden := strings.Contains(restText, "#HIDE#") || strings.Contains(restText, "#FAILHIDE#")
		if said > 0 && !refused && !hidden {
			d.owed = false
		}
	}
}

var (
	djUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	djCall = regexp.MustCompile(`toolu_[0-9a-f]{32}`)
)

func djNormalize(prompts [][]string) [][]string {
	names := map[string]string{}
	rename := func(found string) string {
		if _, ok := names[found]; !ok {
			names[found] = "<id" + strconv.Itoa(len(names)+1) + ">"
		}
		return names[found]
	}
	out := make([][]string, len(prompts))
	for i, blocks := range prompts {
		for _, block := range blocks {
			out[i] = append(out[i], djCall.ReplaceAllStringFunc(djUUID.ReplaceAllStringFunc(block, rename), rename))
		}
	}
	return out
}

func (d *djDriver) finish(seed uint64, rep int) {
	for range 12 {
		if running := d.r.running(); running != "" {
			d.r.stopTurn(running).next()
			pass(time.Minute)
		}
		d.flush()
		pass(time.Minute)
		if d.r.running() == "" && !slices.ContainsFunc(d.messages, func(m *djMessage) bool { return !m.started }) {
			break
		}
	}
	d.absorb()
	prompts := d.prompts()
	shown := d.r.agent.Shown(d.r.opened)
	counts := map[string]int{}
	answers := map[string][]string{}
	for _, m := range d.messages {
		answers[m.id] = m.answers
		if !m.started {
			d.notes = append(d.notes, "no turn started for the message "+m.id)
		}
		if !slices.ContainsFunc(prompts, func(blocks []string) bool { return strings.Contains(strings.Join(blocks, "\n"), m.text) }) {
			d.notes = append(d.notes, "the program never got the message "+m.id)
		}
		for _, row := range shown {
			if strings.Contains(row, m.text) {
				counts[m.id]++
			}
		}
	}
	var ends []string
	for _, end := range d.r.daemon.ends() {
		ends = append(ends, string(end.Reason))
	}
	line, err := json.Marshal(map[string]any{
		"mode": d.mode, "polite": d.polite, "seed": seed, "rep": rep, "hooked": d.hooked, "steps": d.steps, "prompts": djNormalize(prompts),
		"counts": counts, "answers": answers, "ends": ends, "violations": d.violations, "delays": d.delays, "notes": d.notes,
	})
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Logf("DJOUT %s", line)
	for _, violation := range d.violations {
		d.t.Errorf("seed %d in mode %s (polite %t) after the steps %q: %s", seed, d.mode, d.polite, d.steps, violation)
	}
}

// djVerbose names the runs whose runner writes its log into the test's output.
var djVerbose = map[string]bool{"nodisk/eager/122/0": true, "nodisk/eager/121/0": true}

func djRun(t *testing.T, mode string, polite bool, seed uint64, rep int) {
	r, _ := scripted(t)
	style := map[bool]string{false: "eager", true: "polite"}[polite]
	if !djVerbose[fmt.Sprintf("%s/%s/%d/%d", mode, style, seed, rep)] {
		r.settings.Log = slog.New(slog.DiscardHandler)
	}
	d := &djDriver{t: t, r: r, mode: mode, polite: polite, hooked: djNewWorkspace != nil && mode == "newdisk",
		rng: rand.New(rand.NewPCG(seed, 8609)), refused: map[string]int{}}
	r.agent.Play = d.play
	r.agent.Refuse = d.refuse
	r.launch()
	d.deliver(d.message("Reply."))
	d.steps = append(d.steps, "earlier-work")
	pass(time.Minute)
	d.absorb()
	if mode != "nodisk" {
		d.newDisk()
		d.steps = append(d.steps, "newdisk")
		pass(time.Minute)
		d.absorb()
	}
	for range djSteps {
		d.step()
	}
	d.finish(seed, rep)
}

// TestDJRandomOrders runs each seed twice in each mode: newdisk (the workspace is newer than the last line),
// olddisk (the disk is new, the workspace is older than the last line) and nodisk (no new disk at all). An eager
// person sends a message also while a turn runs; a polite one only while the agent is free.
func TestDJRandomOrders(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"newdisk", "olddisk", "nodisk"} {
		for _, polite := range []bool{false, true} {
			style := map[bool]string{false: "eager", true: "polite"}[polite]
			for seed := uint64(1); seed <= djSeeds; seed++ {
				for rep := range 2 {
					t.Run(fmt.Sprintf("%s/%s/%d/%d", mode, style, seed, rep), func(t *testing.T) {
						t.Parallel()
						synctest.Test(t, func(t *testing.T) { djRun(t, mode, polite, seed, rep) })
					})
				}
			}
		}
	}
}
