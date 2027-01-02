package hook

import (
	"context"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agenthost/dispatchsettings"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	answersByMs         = 800
	answersLeastWaitMs  = 150
	answersStopBeforeMs = 130
	answersSaveBeforeMs = 80
	answersLeastReadMs  = 80
	answersTimingFile   = "ENVOY_ANSWERS_TIMING_FILE"
	answersBangWhat     = `a "!" command in envoy.json`
	answersOldRelease   = "the refresher's list came from an earlier release and could not be checked against this session's takes"
)

func init() {
	register(Duty{
		Name:  "answers",
		Short: "Add what people wrote to this session in Dispatch (SessionStart, SubagentStart)",
		Hosts: []Host{Claude, Codex},
		Run:   runAnswers,
	})
}

var answersInputSchema = []zodField{
	{Key: "hook_event_name", Enum: []string{"SessionStart", "SubagentStart"}},
	{Key: "session_id", Min: 1},
	{Key: "cwd", Optional: true},
}

type answersTiming struct {
	run       *Run
	file      string
	on        bool
	mu        sync.Mutex
	waits     []any
	refresher any
}

func newAnswersTiming(run *Run) *answersTiming {
	file, on := run.Lookup(answersTimingFile)
	return &answersTiming{run: run, file: file, on: on}
}

func (t *answersTiming) now() float64 { return answersMs(t.run.SinceStart()) }

func (t *answersTiming) armed(kind string, limit, capMs, leastMs, at float64) float64 {
	ms := math.Max(leastMs, math.Min(capMs, math.Max(0, answersRound(limit-at))))
	if t.on {
		t.mu.Lock()
		t.waits = append(t.waits, hookkit.Object{{Key: "kind", Value: kind}, {Key: "at", Value: at}, {Key: "ms", Value: ms}, {Key: "limit", Value: limit}})
		t.mu.Unlock()
	}
	return ms
}

func (t *answersTiming) nameRefresher(pid int) {
	if !t.on {
		return
	}
	var started any
	if ticks, ok := t.run.ProcStarted(pid); ok {
		started = ticks
	}
	t.mu.Lock()
	t.refresher = hookkit.Object{{Key: "pid", Value: float64(pid)}, {Key: "started", Value: started}}
	t.mu.Unlock()
	t.write(hookkit.Object{})
}

func (t *answersTiming) write(fields hookkit.Object) {
	if !t.on {
		return
	}
	t.mu.Lock()
	waits := append([]any{}, t.waits...)
	refresher := t.refresher
	t.mu.Unlock()
	timing := append(append(hookkit.Object{}, fields...), hookkit.Field{Key: "waits", Value: waits}, hookkit.Field{Key: "refresher", Value: refresher})
	_ = answersWriteAtomically(t.file, hookkit.StringifyValue(timing))
}

type answersDeadlines struct {
	by   float64
	stop float64
	save float64
}

func answersDeadlinesFor(began float64) answersDeadlines {
	by := math.Max(answersByMs, began+answersLeastWaitMs)
	stop := math.Max(by-answersStopBeforeMs, began+answersLeastReadMs)
	return answersDeadlines{by: by, stop: stop, save: math.Max(by-answersSaveBeforeMs, stop)}
}

func answersReadDeadline(by, now float64) float64 {
	return math.Max(answersLeastWaitMs, answersRound(by-now))
}

func runAnswers(ctx context.Context, run *Run) int {
	timing := newAnswersTiming(run)
	began := timing.now()
	deadlines := answersDeadlinesFor(began)
	by := deadlines.by
	process := &answersProcess{run: run}
	var printed any
	if err := answersHook(ctx, run, process, timing, deadlines, &printed); err != nil {
		run.Err("envoy: people's answers were not added — " + run.Held.MessageFor(err) + "\n")
	}
	process.close()
	timing.write(hookkit.Object{
		{Key: "began", Value: began},
		{Key: "printed", Value: printed},
		{Key: "ended", Value: timing.now()},
		{Key: "deadline", Value: by},
	})
	return 0
}

func answersHook(ctx context.Context, run *Run, process *answersProcess, timing *answersTiming, deadlines answersDeadlines, printed *any) error {
	value, err := run.ParseInput()
	if err != nil {
		return err
	}
	object, err := parseZodObject(value, answersInputSchema)
	if err != nil {
		return err
	}
	event, _ := optionalString(object, "hook_event_name")
	session, _ := optionalString(object, "session_id")
	var cwd *string
	if text, ok := optionalString(object, "cwd"); ok {
		cwd = &text
	}
	if pod, ok := run.podSession(); ok {
		session = pod
	}
	directory := run.projectDirectory(run.cwdOr(cwd))
	message := answersMessage(ctx, run, process, timing, session, directory, deadlines)
	if message.err != nil {
		return message.err
	}
	if message.notice != nil {
		run.Err("envoy: " + *message.notice + "\n")
	}
	if message.text != nil {
		run.OutRaw(hookkit.StringifyValue(hookkit.Object{{Key: "hookSpecificOutput", Value: hookkit.Object{
			{Key: "hookEventName", Value: event},
			{Key: "additionalContext", Value: *message.text},
		}}}))
	}
	*printed = timing.now()
	settle := timing.armed("settle", deadlines.save, math.Inf(1), 0, timing.now())
	timer := time.NewTimer(answersDuration(settle))
	defer timer.Stop()
	select {
	case <-process.settled():
	case <-timer.C:
	}
	return nil
}

type answersLeft struct {
	url         string
	what        string
	deviceLogin bool
}

func answersMessage(ctx context.Context, run *Run, process *answersProcess, timing *answersTiming, session, directory string, deadlines answersDeadlines) answersRead {
	env := run.SettingsEnv()
	file := dispatchsettings.SessionConfigFile(string(run.Host), env)
	result := dispatchsettings.Resolve(ctx, file, env, dispatchsettings.Options{
		Cwd:      directory,
		Session:  session,
		Commands: func() dispatchsettings.CommandMode { return dispatchsettings.KeepCommands },
		Held:     &run.Held,
		Stderr:   run.Held.Writer(run.Stderr),
	})
	dispatch := result.Dispatch
	var left *answersLeft
	switch {
	case dispatch.Enabled:
		if dispatch.Broker != nil && dispatch.Broker.DeviceLogin {
			left = &answersLeft{url: dispatch.URL, what: DeviceLoginRead, deviceLogin: true}
		}
	case dispatch.Error != nil:
		url, ok := dispatchsettings.ResolveURL(ctx, file, env, dispatchsettings.Options{
			Cwd:    directory,
			Held:   &run.Held,
			Stderr: run.Held.Writer(run.Stderr),
		})
		if ok {
			left = &answersLeft{url: url, what: answersBangWhat}
		}
	}
	var leftURL *string
	if left != nil {
		leftURL = &left.url
		refreshed, reason := answersRefreshed(ctx, run, timing, session, directory, left, deadlines)
		if reason == "" {
			return answersAfterTakes(run, refreshed, session)
		}
		dispatch = dispatchsettings.Settings{Error: &reason}
	}
	now := timing.now()
	deadline := answersReadDeadline(deadlines.by, now)
	wait := timing.armed("read", deadlines.stop, math.Inf(1), 0, now)
	read := process.readSessionAnswers(ctx, answersReadOptions{
		session:         session,
		dispatch:        dispatch,
		dispatchURL:     leftURL,
		deadlineMs:      deadline,
		waitMs:          wait,
		includeSnapshot: true,
	})
	return answersAfterTakes(run, read, session)
}

func answersRefreshed(ctx context.Context, run *Run, timing *answersTiming, session, directory string, left *answersLeft, deadlines answersDeadlines) (answersRead, string) {
	outcome, reason := AwaitReader(ctx, run, ReaderRequest{
		Session:     session,
		Cwd:         directory,
		DispatchURL: left.url,
		What:        left.what,
		DeviceLogin: left.deviceLogin,
		By:          answersDuration(deadlines.by),
		Until:       answersDuration(deadlines.stop),
		Since:       ProcessStarted(),
		Started:     timing.nameRefresher,
		Pause: func(now time.Duration) time.Duration {
			return answersDuration(timing.armed("refresher", deadlines.stop, readerPollMs, 0, answersMs(now)))
		},
	})
	if outcome == nil {
		return answersRead{}, reason
	}
	read := answersRead{text: outcome.Text, notice: outcome.Notice, reason: outcome.Reason}
	if read.reason == nil && read.text != nil {
		read.reason = answersReadLineFailure(*read.text)
	}
	if outcome.Snapshot != hookkit.Undefined || read.text == nil || !strings.HasPrefix(*read.text, sessionAnswersMarker) {
		if snapshot, ok := answersSnapshotOf(outcome.Snapshot); ok {
			read.snapshot = snapshot
		}
		return read, ""
	}
	snapshot := answersRecoverSnapshot(run, *read.text, session, left.url, read.reason)
	if snapshot == nil {
		return answersRead{}, answersOldRelease
	}
	read.snapshot = snapshot
	return read, ""
}

func answersRecoverSnapshot(run *Run, text, session, url string, reason *string) *answersSnapshot {
	directory, err := run.SessionDirectory(session)
	if err != nil {
		return nil
	}
	cache := answersReadCache(directory, url)
	if cache == nil {
		return nil
	}
	process := &answersProcess{run: run}
	options := hookkit.Object{
		{Key: "now", Value: process.windowEnd(cache.asOf)},
		{Key: "total", Value: cache.total},
	}
	if cache.asOf != nil {
		options = append(options, hookkit.Field{Key: "asOf", Value: *cache.asOf})
	}
	if reason != nil {
		options = append(options, hookkit.Field{Key: "cached", Value: hookkit.Object{{Key: "readAt", Value: cache.readAt}, {Key: "reason", Value: *reason}}})
	}
	withoutCommand := reason != nil && (*reason == noAnswersRouteReason || *reason == noAnswersRouteReason+".")
	options = append(options, hookkit.Field{Key: "withoutCommand", Value: withoutCommand})
	rendered, shown, err := answersRender(cache.items, answersOptions{object: options})
	if err != nil || rendered == nil || *rendered != text {
		return nil
	}
	return &answersSnapshot{items: cache.items, options: answersOptions{object: options}, shown: shown}
}

func answersAfterTakes(run *Run, read answersRead, session string) answersRead {
	if read.err != nil || read.snapshot == nil {
		return read
	}
	printed, err := answersPrintedTargeted(read.snapshot)
	if err != nil {
		return answersRead{err: err}
	}
	var candidates []any
	var owners []int
	for position, item := range printed {
		final, err := answerHasFinalOutcome(item)
		if err != nil {
			return answersRead{err: err}
		}
		if final {
			continue
		}
		if id := answerField(item, "id"); !answersCandidate(candidates, id) {
			candidates = append(candidates, id)
			owners = append(owners, position)
		}
	}
	if len(candidates) == 0 {
		return read
	}
	takes := takenMessages(run, session, candidates)
	taken := func(int, any) bool { return false }
	if takes.err != nil {
		takes.print(run, func(at takesStep) bool { return at.before(takes.failed) })
		run.Err("envoy: could not read message takes; targeted messages without a final command outcome left out — " + run.Held.MessageFor(takes.err) + "\n")
		if read.pending {
			takes.print(run, func(at takesStep) bool { return !at.before(takes.failed) })
		}
	} else {
		takes.print(run, func(takesStep) bool { return true })
		taken = answersTaken(takes, candidates, owners)
	}
	filtered, err := answersTakesFilter(read, taken)
	if err != nil {
		return answersRead{err: err}
	}
	return filtered
}

func answersCandidate(candidates []any, id any) bool {
	for _, candidate := range candidates {
		if jsStrictEqual(candidate, id) {
			return true
		}
	}
	return false
}

func answersTaken(takes *takesRead, candidates []any, owners []int) func(int, any) bool {
	positions := map[int]bool{}
	var values []any
	for _, index := range takes.marked {
		switch candidates[index].(type) {
		case string:
		case hookkit.Object, []any:
			positions[owners[index]] = true
		default:
			values = append(values, candidates[index])
		}
	}
	return func(position int, item any) bool {
		switch id := answerField(item, "id").(type) {
		case string:
			return takes.ids[id]
		case hookkit.Object, []any:
			return positions[position]
		default:
			return answersCandidate(values, id)
		}
	}
}
