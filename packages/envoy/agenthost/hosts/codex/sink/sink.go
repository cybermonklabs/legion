// Package sink shows Envoy messages in one Codex thread.
//
// A message goes into the thread's disk inbox under PLUGIN_DATA, in the files that the Codex
// PostToolUse hook (agenthost/hooks) reads. While a turn runs, the hook moves it from waiting/ to
// taken/ and shows it; the message counts as shown once the hook's context is in the rollout. While
// no turn runs, the Sink moves it from waiting/ to queued/ and gives it to `codex queue`. A rename
// decides which side has a message. The Sink saves each queue run before it starts, so a later Sink
// on the same files knows of a run whose end it did not see, and it gives a message again only when
// neither the rollout nor Codex's queue shows the earlier run and that run can no longer land.
package sink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	runIDMax       = 40 * time.Second
	queueLookAgain = 10 * time.Second
	firstPause     = 2 * time.Second
	longestPause   = time.Minute
	defaultPoll    = 250 * time.Millisecond
	defaultLand    = 10 * time.Second
	remoteVar      = "LEGION_CODEX_QUEUE_REMOTE"
)

// Config is what a Sink needs of its thread. PluginData is the plugin data directory (PLUGIN_DATA)
// that the Codex hooks share; Thread is the Codex thread id and Session the Envoy session (the thread
// when empty); Rollout is the thread's rollout path, which also tells whether a turn runs; CodexHome,
// Executable ("codex" when empty) and Env make the `codex queue` command, with the endpoint from
// LEGION_CODEX_QUEUE_REMOTE in Env. Run and Queue replace the command runner and the reader of
// Codex's queue, and Now the clock. Poll is the pause between two looks (250 ms when zero), and
// LandWithin how long after a queue run ended, or could last have run, its message may still land
// (10 s when zero); a negative LandWithin holds such a message until the rollout or the queue shows it.
type Config struct {
	PluginData string
	Thread     string
	Session    string
	Rollout    string
	CodexHome  string
	Executable string
	Env        []string
	Run        Runner
	Queue      QueueReader
	Now        func() time.Time
	Log        *slog.Logger
	Poll       time.Duration
	LandWithin time.Duration
}

// Sink delivers the messages of one Codex thread: it queues a message with `codex queue` while the
// thread is idle, and leaves it in the thread's disk inbox for the PostToolUse hook while a turn runs.
type Sink struct {
	cfg   Config
	inbox string
	long  string
	env   []string
	args  []string
	view  *rollout

	mu     sync.Mutex
	byName map[string]*entry
	byID   map[string]*entry
	shown  map[string]bool
	lastMS int64
	closed bool

	kick       chan struct{}
	stop       context.CancelFunc
	done       chan struct{}
	pause      time.Duration
	pauseUntil time.Time
}

type entry struct {
	id      string
	name    string
	calls   []func(abi.Evidence)
	earlier bool
	ranHere bool
	held    held
	final   bool
	told    bool
	looked  time.Time
	lookOK  bool
	arg     string
	argOf   string
}

type tell struct {
	calls  []func(abi.Evidence)
	status string
}

var _ abi.Sink = (*Sink)(nil)

// New checks cfg, takes up what an earlier Sink left in the thread's inbox and starts the Sink's worker.
func New(cfg Config) (*Sink, error) {
	switch {
	case cfg.PluginData == "":
		return nil, errors.New("the Codex sink needs the plugin data directory")
	case cfg.Thread == "":
		return nil, errors.New("the Codex sink needs the thread id")
	case cfg.Rollout == "":
		return nil, errors.New("the Codex sink needs the thread's rollout path")
	case cfg.CodexHome == "":
		return nil, errors.New("the Codex sink needs the thread's CODEX_HOME")
	}
	if cfg.Session == "" {
		cfg.Session = cfg.Thread
	}
	if cfg.Executable == "" {
		cfg.Executable = "codex"
	}
	env := commandEnv(cfg.Env, cfg.CodexHome)
	args := []string{"queue"}
	if remote := lookupEnv(env, remoteVar); remote != "" {
		if !strings.HasPrefix(remote, "unix://") || !filepath.IsAbs(strings.TrimPrefix(remote, "unix://")) {
			return nil, errors.New("LEGION_CODEX_QUEUE_REMOTE must name an absolute Unix socket")
		}
		args = append(args, "--remote", remote)
	}
	args = append(args, "--thread", cfg.Thread)
	if cfg.Run == nil {
		cfg.Run = RunCommand
	}
	if cfg.Queue == nil {
		cfg.Queue = AppServerQueue(cfg.Executable, env)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Poll <= 0 {
		cfg.Poll = defaultPoll
	}
	if cfg.LandWithin == 0 {
		cfg.LandWithin = defaultLand
	}
	s := &Sink{
		cfg:    cfg,
		inbox:  filepath.Join(cfg.PluginData, "codex-inbox", encodedSegment(cfg.Thread)),
		long:   filepath.Join(cfg.PluginData, "codex-long-messages"),
		env:    env,
		args:   args,
		view:   newRollout(cfg.Rollout),
		byName: map[string]*entry{},
		byID:   map[string]*entry{},
		shown:  map[string]bool{},
		kick:   make(chan struct{}, 1),
		done:   make(chan struct{}),
	}
	if err := s.recover(); err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	s.stop = stop
	go s.work(ctx)
	return s, nil
}

func commandEnv(env []string, home string) []string {
	out := make([]string, 0, len(env)+1)
	for _, each := range env {
		if !strings.HasPrefix(each, "CODEX_HOME=") {
			out = append(out, each)
		}
	}
	return append(out, "CODEX_HOME="+home)
}

func lookupEnv(env []string, name string) string {
	value := ""
	for _, each := range env {
		if rest, ok := strings.CutPrefix(each, name+"="); ok {
			value = rest
		}
	}
	return value
}

func (s *Sink) lane(lane, name string) string { return filepath.Join(s.inbox, lane, name) }

func (s *Sink) recover() error {
	for _, lane := range []string{"waiting", "queued", "held"} {
		if err := os.MkdirAll(filepath.Join(s.inbox, lane), 0o700); err != nil {
			return err
		}
	}
	now := s.cfg.Now()
	known := map[string]*entry{}
	for _, name := range listJSON(filepath.Join(s.inbox, "held")) {
		record, err := readHeld(s.lane("held", name))
		if err != nil {
			s.cfg.Log.Warn("a Codex held record cannot be read", "file", name, "error", err)
			continue
		}
		known[name] = &entry{id: record.ID, name: name, earlier: true, final: record.final()}
	}
	for _, lane := range []string{"waiting", "taken", "queued"} {
		for _, name := range listJSON(filepath.Join(s.inbox, lane)) {
			it, _, err := readItem(s.lane(lane, name))
			if err != nil || it.Status {
				continue
			}
			e := known[name]
			if e == nil {
				e = &entry{id: it.ID, name: name, earlier: true}
				known[name] = e
			}
			if e.final {
				_ = os.Remove(s.lane(lane, name))
				if lane == "taken" {
					forgetTakes(s.inbox, name)
				}
				continue
			}
			if last := e.held.last(); lane == "queued" && (last == nil || !unclear(last.Outcome)) {
				if err := os.Rename(s.lane("queued", name), s.lane("waiting", name)); err != nil {
					return err
				}
			}
		}
	}
	for name, e := range known {
		inInbox := exists(s.lane("waiting", name)) || exists(s.lane("taken", name)) || exists(s.lane("queued", name))
		old := now.Sub(time.UnixMilli(e.held.At)) > contracts.DeliveryDuplicateWindow
		if !inInbox && !e.final {
			if last := e.held.last(); last == nil || !unclear(last.Outcome) {
				if old {
					_ = os.Remove(s.lane("held", name))
				}
				continue
			}
			e.final = true
		}
		if e.final && old {
			_ = os.Remove(s.lane("held", name))
			continue
		}
		s.add(e)
	}
	return nil
}

func (s *Sink) add(e *entry) {
	if !e.final {
		s.byName[e.name] = e
	}
	if e.id != "" {
		s.byID[e.id] = e
	}
}

func (s *Sink) nextName() string {
	ms := s.cfg.Now().UnixMilli()
	if ms <= s.lastMS {
		ms = s.lastMS + 1
	}
	s.lastMS = ms
	return fmt.Sprintf("%015d-%s.json", ms, randomHex(4))
}

// Deliver puts m in the thread's inbox and returns; settled hears once Codex has the message. A message
// the Sink already delivered, or an earlier Sink did, is answered abi.AlreadyApplied.
func (s *Sink) Deliver(ctx context.Context, m abi.Message, settled func(abi.Evidence)) error {
	if settled == nil {
		settled = func(abi.Evidence) {}
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("the Codex sink is closed")
	}
	if e := s.byID[m.ID]; e != nil && m.ID != "" {
		if e.final {
			s.mu.Unlock()
			settled(abi.Evidence{Status: abi.AlreadyApplied})
			return nil
		}
		e.calls = append(e.calls, settled)
		waiting := e.told
		s.mu.Unlock()
		if waiting {
			settled(abi.Evidence{Status: abi.Waiting})
		}
		s.wake()
		return nil
	}
	name := s.nextName()
	data, err := json.Marshal(struct {
		Content string `json:"content"`
		ID      string `json:"envoyMessageId"`
	}{m.Text, m.ID})
	if err == nil {
		err = writeAtomic(s.lane("waiting", name), data)
	}
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("could not put the message in the Codex inbox: %w", err)
	}
	s.add(&entry{id: m.ID, name: name, calls: []func(abi.Evidence){settled}})
	s.mu.Unlock()
	s.wake()
	return nil
}

// Withdraw drops a message that still waits in the inbox. A message that the hook took, or that
// `codex queue` may have, stays.
func (s *Sink) Withdraw(id string, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.byID[id]
	if e == nil || e.final || id == "" {
		return
	}
	if err := os.Remove(s.lane("waiting", e.name)); err != nil {
		s.cfg.Log.Info("a Codex message could not be withdrawn", "message", id, "why", why, "error", err)
		return
	}
	_ = os.Remove(s.lane("held", e.name))
	delete(s.byName, e.name)
	delete(s.byID, id)
	s.cfg.Log.Info("withdrew a Codex message", "message", id, "why", why)
}

// Sources reads from which sessions the thread's transcript comes, as the session-start hook kept it
// beside the rollout; with no readable record it answers one incomplete source with no sessions.
func (s *Sink) Sources(ctx context.Context) ([]abi.Source, error) {
	return readSources(s.cfg.Rollout, s.cfg.Session)
}

// Close stops the worker and waits for it. Messages not yet shown stay in the inbox for a later Sink.
func (s *Sink) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.stop()
	<-s.done
	return nil
}

func (s *Sink) wake() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func fire(tells []tell) {
	for _, each := range tells {
		for _, call := range each.calls {
			call(abi.Evidence{Status: each.status})
		}
	}
}

func (s *Sink) work(ctx context.Context) {
	defer close(s.done)
	timer := time.NewTimer(s.cfg.Poll)
	defer timer.Stop()
	for {
		var tick <-chan time.Time
		if s.step(ctx) {
			timer.Reset(s.cfg.Poll)
			tick = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
		case <-tick:
		}
	}
}

func (s *Sink) refresh() {
	s.view.read()
	for _, text := range s.view.takeHooks() {
		var kept struct {
			Items []item `json:"items"`
		}
		data, err := os.ReadFile(filepath.Join(s.inbox, "contexts", digest(text)+".json"))
		if err != nil || json.Unmarshal(data, &kept) != nil {
			continue
		}
		s.mu.Lock()
		for _, it := range kept.Items {
			if it.ID != "" && !it.Status {
				s.shown[it.ID] = true
			}
		}
		s.mu.Unlock()
	}
}

func (s *Sink) pending() []*entry {
	names := make([]string, 0, len(s.byName))
	for name := range s.byName {
		names = append(names, name)
	}
	slices.Sort(names)
	entries := make([]*entry, 0, len(names))
	for _, name := range names {
		entries = append(entries, s.byName[name])
	}
	return entries
}

func (s *Sink) step(ctx context.Context) bool {
	s.refresh()
	now := s.cfg.Now()
	var tells []tell
	var look []*entry
	s.mu.Lock()
	for _, e := range s.pending() {
		if e.id != "" && s.shown[e.id] {
			s.settle(e, now, "", &tells)
			continue
		}
		last := e.held.last()
		if last == nil || !unclear(last.Outcome) {
			continue
		}
		if s.view.claim(last.Text, last.At) {
			s.settle(e, now, "landed", &tells)
			continue
		}
		if s.mustLook(e, now) {
			look = append(look, e)
		} else if !e.told {
			e.told = true
			tells = append(tells, tell{slices.Clone(e.calls), abi.Waiting})
		}
	}
	s.mu.Unlock()
	fire(tells)
	if len(look) > 0 {
		s.lookInQueue(ctx, look)
	}
	s.returnLostTakes()
	if !s.view.running && !s.cfg.Now().Before(s.pauseUntil) {
		s.sweep(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.byName) > 0 || len(listJSON(filepath.Join(s.inbox, "waiting"))) > 0
}

func (s *Sink) deadline(r run) time.Time {
	end := r.Ended
	if end == 0 {
		end = r.At + runIDMax.Milliseconds()
	}
	return time.UnixMilli(end).Add(s.cfg.LandWithin)
}

func (s *Sink) mustLook(e *entry, now time.Time) bool {
	if e.looked.IsZero() || !e.lookOK && now.Sub(e.looked) >= queueLookAgain {
		return true
	}
	deadline := s.deadline(*e.held.last())
	return s.cfg.LandWithin >= 0 && !now.Before(deadline) && e.looked.Before(deadline)
}

func (s *Sink) status(e *entry) string {
	if e.ranHere || !e.earlier {
		return abi.Applied
	}
	return abi.AlreadyApplied
}

func (s *Sink) settle(e *entry, now time.Time, outcome string, tells *[]tell) {
	if outcome == "" {
		e.held.Shown = "hook"
	} else {
		e.held.last().Outcome = outcome
	}
	e.held.ID, e.held.Name, e.held.At = e.id, e.name, now.UnixMilli()
	if err := s.writeHeld(e); err != nil {
		s.cfg.Log.Warn("could not save how a Codex message was shown", "message", e.id, "error", err)
	}
	for _, lane := range []string{"waiting", "taken", "queued"} {
		_ = os.Remove(s.lane(lane, e.name))
	}
	forgetTakes(s.inbox, e.name)
	e.final = true
	delete(s.byName, e.name)
	*tells = append(*tells, tell{e.calls, s.status(e)})
	e.calls = nil
}

func (s *Sink) writeHeld(e *entry) error {
	data, err := json.Marshal(e.held)
	if err != nil {
		return err
	}
	return writeAtomic(s.lane("held", e.name), data)
}

func (s *Sink) lookInQueue(ctx context.Context, look []*entry) {
	list, err := s.cfg.Queue(ctx, s.cfg.Thread)
	if err != nil {
		s.cfg.Log.Warn("could not read the Codex queue", "thread", s.cfg.Thread, "error", err)
	}
	now := s.cfg.Now()
	taken := make([]bool, len(list))
	var tells []tell
	s.mu.Lock()
	for _, e := range look {
		last := e.held.last()
		if e.final || s.byName[e.name] != e || last == nil || !unclear(last.Outcome) {
			continue
		}
		e.looked, e.lookOK = now, err == nil
		if err == nil {
			if index := claimQueued(list, taken, *last); index >= 0 {
				taken[index] = true
				s.settle(e, now, "queued", &tells)
				continue
			}
			if s.cfg.LandWithin >= 0 && !now.Before(s.deadline(*last)) {
				s.giveAgain(e, now)
				continue
			}
		}
		if !e.told {
			e.told = true
			tells = append(tells, tell{slices.Clone(e.calls), abi.Waiting})
		}
	}
	s.mu.Unlock()
	fire(tells)
}

func (s *Sink) giveAgain(e *entry, now time.Time) {
	queued := s.lane("queued", e.name)
	if err := markRepeat(queued); err != nil {
		s.cfg.Log.Error("could not give a Codex message again", "message", e.id, "error", err)
		if errors.Is(err, os.ErrNotExist) {
			delete(s.byName, e.name)
			if s.byID[e.id] == e {
				delete(s.byID, e.id)
			}
		}
		return
	}
	e.held.last().Outcome = "lost"
	e.held.At = now.UnixMilli()
	if err := s.writeHeld(e); err != nil {
		s.cfg.Log.Warn("could not save a lost Codex queue run", "message", e.id, "error", err)
	}
	if err := os.Rename(queued, s.lane("waiting", e.name)); err != nil {
		s.cfg.Log.Error("could not give a Codex message again", "message", e.id, "error", err)
		return
	}
	e.told, e.looked, e.lookOK = false, time.Time{}, false
	s.cfg.Log.Warn("a Codex queue run left no trace; the message goes again as a possible repeat", "message", e.id)
}

func (s *Sink) returnLostTakes() {
	s.mu.Lock()
	entries := s.pending()
	s.mu.Unlock()
	for _, e := range entries {
		taken := s.lane("taken", e.name)
		if !exists(taken) || !takeLost(s.inbox, e.name) {
			continue
		}
		if err := markRepeat(taken); err != nil {
			s.cfg.Log.Warn("could not take back a lost Codex hook take", "message", e.id, "error", err)
			continue
		}
		if err := os.Rename(taken, s.lane("waiting", e.name)); err != nil {
			s.cfg.Log.Warn("could not take back a lost Codex hook take", "message", e.id, "error", err)
			continue
		}
		forgetTakes(s.inbox, e.name)
		s.cfg.Log.Warn("the hook that took a Codex message ended before it showed it; the message goes again as a possible repeat", "message", e.id)
	}
}

func (s *Sink) hold(now time.Time) {
	s.pause = min(max(2*s.pause, firstPause), longestPause)
	s.pauseUntil = now.Add(s.pause)
}

func (s *Sink) sweep(ctx context.Context) {
	for _, name := range listJSON(filepath.Join(s.inbox, "waiting")) {
		if ctx.Err() != nil {
			return
		}
		s.refresh()
		if s.view.running {
			return
		}
		it, _, err := readItem(s.lane("waiting", name))
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				s.cfg.Log.Warn("a Codex inbox item cannot be read", "file", name, "error", err)
			}
			continue
		}
		if it.Status {
			continue
		}
		if err := os.Rename(s.lane("waiting", name), s.lane("queued", name)); err != nil {
			continue
		}
		if !s.queue(ctx, name, it) {
			return
		}
	}
}

func (s *Sink) queue(ctx context.Context, name string, it item) bool {
	now := s.cfg.Now()
	s.mu.Lock()
	e := s.byName[name]
	if e == nil {
		if known := s.byID[it.ID]; known != nil && it.ID != "" && known.final {
			s.mu.Unlock()
			_ = os.Remove(s.lane("queued", name))
			return true
		}
		e = &entry{id: it.ID, name: name, earlier: true}
		s.add(e)
	}
	content := it.shown()
	if e.argOf != content {
		arg, err := fitArgument(content, s.long, now)
		if err != nil {
			s.mu.Unlock()
			s.cfg.Log.Warn("could not fit a Codex message to codex queue", "message", e.id, "error", err)
			s.putBack(name, now)
			return false
		}
		e.arg, e.argOf = arg, content
	}
	e.held.ID, e.held.Name, e.held.At = e.id, name, now.UnixMilli()
	e.held.Runs = append(e.held.Runs, run{Text: e.arg, At: now.UnixMilli()})
	if err := s.writeHeld(e); err != nil {
		e.held.Runs = e.held.Runs[:len(e.held.Runs)-1]
		s.mu.Unlock()
		s.cfg.Log.Warn("could not save a Codex queue run before it starts", "message", e.id, "error", err)
		s.putBack(name, now)
		return false
	}
	e.ranHere, e.told, e.looked, e.lookOK = true, false, time.Time{}, false
	command := Command{Path: s.cfg.Executable, Args: append(slices.Clone(s.args), "--message="+e.arg), Env: slices.Clone(s.env)}
	s.mu.Unlock()
	exit, runErr := s.cfg.Run(ctx, command)
	now = s.cfg.Now()
	outcome := outcomeOf(exit, runErr)
	var tells []tell
	s.mu.Lock()
	last := e.held.last()
	last.Ended, last.Outcome = now.UnixMilli(), outcome
	if runErr != nil {
		last.Said = tail(runErr.Error(), 500)
	} else {
		last.Said = tail(exit.Stdout+exit.Stderr, 500)
	}
	switch outcome {
	case "queued":
		s.settle(e, now, "queued", &tells)
		s.pause = 0
	case "refused", "not-run":
		e.held.At = now.UnixMilli()
		if err := s.writeHeld(e); err != nil {
			s.cfg.Log.Warn("could not save a Codex queue run", "message", e.id, "error", err)
		}
		s.mu.Unlock()
		s.cfg.Log.Warn("codex queue did not take a message; it waits", "message", e.id, "outcome", outcome, "said", last.Said)
		s.putBack(name, now)
		return false
	default:
		e.held.At = now.UnixMilli()
		if err := s.writeHeld(e); err != nil {
			s.cfg.Log.Warn("could not save a Codex queue run", "message", e.id, "error", err)
		}
		s.cfg.Log.Warn("codex queue ended unclearly", "message", e.id, "code", exit.Code, "signal", exit.Signal, "said", last.Said)
	}
	s.mu.Unlock()
	fire(tells)
	return true
}

func (s *Sink) putBack(name string, now time.Time) {
	if err := os.Rename(s.lane("queued", name), s.lane("waiting", name)); err != nil {
		s.cfg.Log.Error("could not put a Codex message back in waiting", "file", name, "error", err)
	}
	s.hold(now)
}
