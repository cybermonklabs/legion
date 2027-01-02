package agentrun_test

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/journal"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

type image struct {
	dir     string
	at      time.Time
	states  []agentrun.State
	ends    []journal.End
	started map[string]bool
}

type camera struct {
	t      *testing.T
	r      *rig
	into   string
	mu     sync.Mutex
	images []image
	known  map[string]bool
}

func (c *camera) take() {
	c.mu.Lock()
	defer c.mu.Unlock()
	picture := image{at: time.Now(), started: maps.Clone(c.known)}
	c.r.daemon.set(func(d *daemon) { picture.states, picture.ends = slices.Clone(d.states), slices.Clone(d.got) })
	var err error
	for try := range 20 {
		picture.dir = filepath.Join(c.into, fmt.Sprintf("%d-%d", len(c.images), try))
		if err = os.CopyFS(picture.dir, os.DirFS(c.r.dir)); err == nil {
			c.images = append(c.images, picture)
			return
		}
	}
	c.t.Errorf("no picture of the disk: %v", err)
}

func (c *camera) learn(message string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.known[message] = true
}

var messages = []string{"complete", "chain", "overload", "hold", "busy", "report"}

func TestNoWorkIsLostOrDoneTwiceWhereverTheLauncherDies(t *testing.T) {
	t.Parallel()
	into := t.TempDir()
	var images []image
	synctest.Test(t, func(t *testing.T) { images = scenario(t, into) })
	if len(images) < 40 {
		t.Fatalf("the scenario has %d moments to die at, want each save and each answer", len(images))
	}
	for i, picture := range images {
		t.Run(fmt.Sprintf("moment %d", i), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { recovers(t, picture) })
		})
	}
}

func scenario(t *testing.T, into string) []image {
	r := newRig(t)
	r.keepsLogin = true
	c := &camera{t: t, r: r, into: into, known: make(map[string]bool)}
	r.watch = c.take
	turns, overloaded := 0.0, false
	costs := func(outcome agentruntest.Outcome) agentruntest.Outcome {
		turns++
		outcome.CostUSD = turns
		return outcome
	}
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		switch turn.Text() {
		case "chain":
			return costs(agentruntest.Outcome{Then: func(*agentruntest.Turn) agentruntest.Outcome {
				return costs(agentruntest.Outcome{Then: func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Say("The job is done.")
					return costs(agentruntest.Outcome{})
				}})
			}})
		case "overload":
			if !overloaded {
				overloaded = true
				return costs(agentruntest.Overloaded())
			}
		case "hold":
			turn.Call("sleep 600")
			return costs(turn.Hold())
		case "report":
			r.save(report())
		}
		turn.Say("OK")
		return costs(agentruntest.Outcome{})
	}
	give := func(message string) {
		t.Helper()
		if _, started := r.turn(message, message).next().(launcherwire.TurnStarted); !started {
			t.Fatalf("the message %s got no turn", message)
		}
		c.learn(message)
	}
	r.launch()
	give("complete")
	pass(time.Second)
	give("chain")
	pass(time.Second)
	give("overload")
	pass(time.Minute)
	give("hold")
	r.turn("busy", "busy").next()
	wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
	wantRefused(t, r.turn("busy", "busy").next(), launcherwire.RefusalStopped)
	pass(time.Second)
	r.daemon.dispatchAway(true)
	r.daemon.set(func(d *daemon) { d.down = true })
	give("report")
	pass(time.Minute)
	give("busy")
	pass(time.Minute)
	r.daemon.dispatchAway(false)
	r.daemon.set(func(d *daemon) { d.down = false })
	pass(10 * time.Minute)
	wantReasons(t, r, launcherwire.EndReasonCompleted,
		launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted,
		launcherwire.EndReasonFailed, launcherwire.EndReasonCompleted,
		launcherwire.EndReasonStopped, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted)
	wantOrder(t, r)
	c.take()
	return c.images
}

func wantOrder(t *testing.T, r *rig) {
	t.Helper()
	var before float64
	var told string
	for _, end := range r.daemon.ends() {
		if end.CostUSD == 0 || end.Turn == told {
			continue
		}
		told = end.Turn
		if end.CostUSD != before+1 {
			t.Errorf("the turn %v of the program ended after its turn %v, and the daemon got the ends in another order or lacks one", end.CostUSD, before)
		}
		before = end.CostUSD
	}
}

func recovers(t *testing.T, picture image) {
	time.Sleep(time.Until(picture.at) + time.Millisecond)
	r := newRig(t)
	r.keepsLogin = true
	for _, name := range []string{"config", "journal", "saved"} {
		from := filepath.Join(picture.dir, name)
		if _, err := os.Stat(from); err != nil {
			continue
		}
		if err := os.CopyFS(filepath.Join(r.dir, name), os.DirFS(from)); err != nil {
			t.Fatal(err)
		}
	}
	r.daemon.states, r.daemon.got = picture.states, picture.ends
	r.opened = r.daemon.last().Conversation
	r.launch()
	var gone string
	select {
	case err := <-r.ended:
		if !errors.Is(err, agentrun.ErrConversationGone) {
			t.Fatal(err)
		}
		gone, r.opened = r.opened, ""
		r.launch()
	default:
	}

	started := maps.Clone(picture.started)
	for _, message := range append(slices.Clone(messages), "last", "busy", "hold", "complete", "overload", "report") {
		for try := 0; !started[message]; try++ {
			switch answer := r.turn(message, message).within(launcherwire.RepeatAfter).(type) {
			case launcherwire.TurnStarted:
				started[message] = true
			case launcherwire.TurnRefused:
				if answer.Code != launcherwire.RefusalStopped {
					t.Fatalf("the message %s was refused with %s", message, answer.Code)
				}
			}
			pass(time.Minute)
			if refused := try > 10; refused || message != "last" && !started["last"] && try > 3 {
				break
			}
		}
	}
	pass(time.Hour)

	for _, prompt := range r.prompts() {
		if strings.HasPrefix(prompt, "A message for you is already in this conversation") {
			t.Errorf("the agent was sent back to a message that had its turn: %q", r.prompts())
		}
	}
	shown := r.agent.Shown(r.opened)
	for _, message := range append(slices.Clone(messages), "last") {
		if !started[message] {
			t.Errorf("the message %s never started", message)
		}
		if times := len(shown) - len(slices.DeleteFunc(slices.Clone(shown), func(text string) bool { return text == message })); times != 1 {
			t.Errorf("the message %s is in the conversation %d times, want once: %q", message, times, shown)
		}
	}
	var next uint64 = 1
	for _, end := range r.daemon.ends() {
		// The conversation was not on the disk yet: the program had said that it asks the model, and had not written the
		// prompt. So the launcher opened a new one and gave the daemon the open turn of the old one as interrupted.
		if gone != "" && end.Conversation == gone && end.Reason == launcherwire.EndReasonInterrupted {
			continue
		}
		if end.Conversation != r.opened {
			t.Errorf("the daemon got the end %+v of another conversation", end)
		}
		switch end.Number {
		case next:
			next++
		case next - 1:
		default:
			t.Errorf("the daemon got the end %d where %d is next", end.Number, next)
		}
	}
	wantOrder(t, r)
	if turn := r.running(); turn != "" {
		t.Errorf("the turn %s is still open", turn)
	}
	if err := r.end(); err != nil {
		t.Error(err)
	}
	kept, err := journal.Open(r.settings.Journal, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if open, found := kept.OpenTurn(); found {
		t.Errorf("the journal has the open turn %+v", open)
	}
	if last, _ := kept.LastEnd(); last.Number != next-1 || !last.Confirmed {
		t.Errorf("the last end is %+v, and the daemon has %d", last, next-1)
	}
	for _, name := range files(t, r.settings.Saved, launcherwire.SavedRequestSuffix) {
		if _, err := os.Stat(filepath.Join(r.settings.Saved, name+launcherwire.SavedAnswerSuffix)); err != nil {
			t.Errorf("the saved report has no answer: %v", err)
		}
	}
}

func files(t *testing.T, dir, suffix string) (names []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if stem := name[:len(name)-min(len(name), len(suffix))]; stem+suffix == name && filepath.Ext(stem) == "" {
			names = append(names, stem)
		}
	}
	return names
}
