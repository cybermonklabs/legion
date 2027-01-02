// Package claude serves a person's Claude Code session: the mod-link server on the session's Unix socket, and the abi.Sink that delivers Envoy messages to the session through its mod.
package claude

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agenthost/abi/mod"
)

// PollHoldVariable names the environment variable that shortens how long the link holds a mod's poll, in milliseconds.
const PollHoldVariable = "CLAUDE_ENVOY_MOD_POLL_HOLD_MS"

const (
	apartRead   = 250 * time.Millisecond
	turnEnd     = time.Second
	turnEndHold = 50 * time.Millisecond
)

var (
	// ErrRequestNotSent reports a request that never reached the mod, so the mod did nothing with it.
	ErrRequestNotSent = errors.New("the mod request was not sent")
	// ErrRequestUnanswered reports a request the mod took and did not answer; the mod may have acted on it.
	ErrRequestUnanswered = errors.New("the mod did not answer")
	// ErrRequestLate reports a request the mod took and did not answer in time.
	ErrRequestLate = fmt.Errorf("%w in time", ErrRequestUnanswered)
	// ErrRequestGone reports a request whose mod the link gave up after two missed looks.
	ErrRequestGone = fmt.Errorf("%w: the mod that took the request is gone", ErrRequestUnanswered)
)

// ModError is the mod's own refusal of a request.
type ModError struct {
	Call    string
	Message string
}

func (e *ModError) Error() string { return fmt.Sprintf("the mod could not %s: %s", e.Call, e.Message) }

// Options configures the link and sink of one terminal session of Claude Code.
type Options struct {
	// SessionID is the Claude Code session the terminal started with.
	SessionID string
	// EnvoySessionID is the Envoy session of the terminal; Sources leaves it out. It defaults to the Claude Code session.
	EnvoySessionID string
	// Getenv reads the environment that names the socket's base directory; it defaults to os.Getenv.
	Getenv func(string) string
	// HandoffFile is the file where SessionStart writes the terminal's current session id, ${CLAUDE_PLUGIN_DATA}/sessions/<claude-pid>/session-id.
	HandoffFile string
	// Warn reports what the link cannot do; it defaults to standard error.
	Warn func(string)
	// Attribute answers the mod's row attribution; without it every row is answered as not saved.
	Attribute func(context.Context, mod.RowAttribution) (mod.RowAttributionAnswer, error)
}

type presence struct {
	path      string
	sessionID string
}

type request struct {
	wire   mod.Request
	done   chan struct{}
	value  json.RawMessage
	err    error
	taker  *holder
	queued bool
}

type handout struct {
	mod      string
	poll     float64
	requests []mod.Request
}

type link struct {
	options Options
	warn    func(string)
	hold    time.Duration
	away    time.Duration
	now     func() time.Time

	mu          sync.Mutex
	places      map[string]*place
	present     *presence
	movedAt     time.Time
	said        string
	seat        *seat
	queued      []*request
	pending     map[string]*request
	refused     map[string]bool
	taken       map[string]float64
	handedOut   *handout
	turnEndedAt time.Time
	closed      bool
	reading     *time.Timer
	observers   []func(mod.Event)
	givenUpTo   []func(*holder)
	gone        []*holder

	looking sync.Mutex
	stop    chan struct{}
	ticking sync.WaitGroup
}

func pollHold(getenv func(string) string, warn func(string)) time.Duration {
	const defaultMS = mod.PollHoldMS
	raw := getenv(PollHoldVariable)
	if raw == "" {
		return defaultMS * time.Millisecond
	}
	if regexp.MustCompile(`^[1-9]\d*$`).MatchString(raw) {
		if named, err := strconv.Atoi(raw); err == nil && named <= defaultMS {
			return time.Duration(named) * time.Millisecond
		}
	}
	warn(fmt.Sprintf("%s=%s is no whole number of milliseconds from 1 to %d written in digits, so the wait stays %d ms", PollHoldVariable, raw, defaultMS, defaultMS))
	return defaultMS * time.Millisecond
}

func startLink(options Options) *link {
	if options.Getenv == nil {
		options.Getenv = os.Getenv
	}
	warn := options.Warn
	if warn == nil {
		warn = func(text string) { fmt.Fprintf(os.Stderr, "claude-envoy: %s\n", text) }
	}
	hold := pollHold(options.Getenv, warn)
	l := &link{
		options: options,
		warn:    warn,
		hold:    hold,
		away:    2 * hold,
		now:     time.Now,
		places:  map[string]*place{},
		pending: map[string]*request{},
		refused: map[string]bool{},
		taken:   map[string]float64{},
		stop:    make(chan struct{}),
	}
	l.seat = newSeat(l.now, l.away, func(gone *holder) { l.gone = append(l.gone, gone) })
	l.looking.Lock()
	l.take(options.SessionID)
	l.looking.Unlock()
	l.ticking.Add(1)
	go l.tick()
	return l
}

func (l *link) unlock() {
	gone, listeners := l.gone, slices.Clone(l.givenUpTo)
	l.gone = nil
	l.mu.Unlock()
	for _, holder := range gone {
		for _, listener := range listeners {
			listener(holder)
		}
	}
}

func (l *link) observe(observer func(mod.Event)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.observers = append(l.observers, observer)
}

func (l *link) onGivenUp(listener func(*holder)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.givenUpTo = append(l.givenUpTo, listener)
}

func (l *link) tick() {
	defer l.ticking.Done()
	ticker := time.NewTicker(l.hold)
	defer ticker.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-ticker.C:
		}
		l.mu.Lock()
		if l.seat.missedTwoLooks() {
			l.givesUpGone()
		}
		l.unlock()
		l.look("")
	}
}

func (l *link) givesUpGone() {
	gone := l.seat.holder
	l.seat.givesUp()
	for id, waiting := range l.pending {
		if waiting.taker != gone {
			continue
		}
		delete(l.pending, id)
		finish(waiting, nil, fmt.Errorf("%w: %s", ErrRequestGone, waiting.wire.Call))
	}
}

func finish(r *request, value json.RawMessage, err error) {
	r.value, r.err = value, err
	close(r.done)
}

func (l *link) namedSession() string {
	if l.options.HandoffFile == "" {
		return ""
	}
	text, err := os.ReadFile(l.options.HandoffFile)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(text))
}

func (l *link) say(text string) {
	l.mu.Lock()
	same := text == l.said
	l.said = text
	l.mu.Unlock()
	if !same {
		l.warn(text)
	}
}

func (l *link) leaveOthers() {
	for path, p := range l.places {
		if l.present != nil && path == l.present.path {
			continue
		}
		delete(l.places, path)
		go p.end(l.hold)
	}
}

func seconds(d time.Duration) string {
	return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) + " s"
}

func (l *link) take(session string) {
	path, pathErr := mod.SocketPath(session, l.options.Getenv)
	l.mu.Lock()
	present := l.present
	_, placed := l.places[path]
	l.mu.Unlock()
	without := "no link to this session's Claude Code mod; the session runs on without one"
	if present != nil {
		without = fmt.Sprintf("the link to Claude Code stays at %s, the socket of an earlier session", present.path)
	}
	if pathErr != nil {
		l.say(fmt.Sprintf("%s — no socket path for this session: %v", without, pathErr))
		return
	}
	if present != nil && path == present.path {
		return
	}
	if !placed {
		wanted := ""
		if present == nil {
			wanted = session
		}
		p, err := bind(path, wanted, l.handler)
		if err != nil {
			if errors.Is(err, errSocketInUse) {
				l.mu.Lock()
				l.seat.shares()
				l.unlock()
			}
			l.say(fmt.Sprintf("%s, and tries again every %s — %v", without, seconds(l.hold), err))
			return
		}
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			p.end(0)
			return
		}
		l.places[path] = p
		l.mu.Unlock()
	}
	l.mu.Lock()
	l.said = ""
	l.present = &presence{path: path, sessionID: session}
	l.movedAt = l.now()
	l.seat.answersPolls()
	if l.seat.holder.name == "" {
		l.leaveOthers()
	}
	l.unlock()
}

func (l *link) isHeldBack() bool {
	return len(l.queued) > 0 && !l.seat.holder.apartSince.IsZero()
}

func (l *link) readsSoon() {
	if l.reading != nil || l.closed || !l.isHeldBack() {
		return
	}
	l.reading = time.AfterFunc(apartRead, func() {
		l.looking.Lock()
		defer l.looking.Unlock()
		l.mu.Lock()
		l.reading = nil
		held := !l.closed && l.isHeldBack()
		l.mu.Unlock()
		if !held {
			return
		}
		session := l.namedSession()
		l.mu.Lock()
		l.seat.serves(session)
		l.wake()
		l.readsSoon()
		l.unlock()
	})
}

func (l *link) look(wanted string) {
	l.looking.Lock()
	defer l.looking.Unlock()
	session := l.namedSession()
	l.mu.Lock()
	l.seat.serves(session)
	if l.closed {
		l.unlock()
		return
	}
	if l.now().Sub(l.movedAt) >= l.away {
		l.leaveOthers()
	}
	present := l.present
	mayMove := l.seat.holder.name == "" || (present != nil && wanted == present.sessionID)
	l.unlock()
	if present == nil {
		l.take(cmp.Or(session, l.options.SessionID))
	} else if mayMove && session != "" {
		l.take(session)
	}
	l.mu.Lock()
	l.wake()
	l.readsSoon()
	l.unlock()
}

func (l *link) takeQueued() []mod.Request {
	requests := make([]mod.Request, 0, len(l.queued))
	for _, queued := range l.queued {
		queued.queued = false
		if _, ok := l.pending[queued.wire.ID]; ok {
			queued.taker = l.seat.holder
		}
		requests = append(requests, queued.wire)
	}
	l.queued = nil
	return requests
}

func (l *link) wake() {
	h := l.seat.holder
	if len(l.queued) == 0 || !h.apartSince.IsZero() {
		return
	}
	for poll := range h.polls {
		delete(h.polls, poll)
		poll.timer.Stop()
		poll.answer(l.takeQueued())
		return
	}
}

func (l *link) refuses(instance string, isPoll, namesSession bool, path string) (int, string) {
	switch l.seat.admits(instance, isPoll, namesSession) {
	case admitted:
		return 0, ""
	case unnamed:
		return mod.StatusUnnamed, ""
	case dismissed:
		l.leaveOthers()
		return mod.StatusTaken, ""
	}
	if l.refused[instance] {
		return mod.StatusTaken, ""
	}
	l.refused[instance] = true
	return mod.StatusTaken, fmt.Sprintf("a second Claude Code mod (%s) posted to a link mod %s holds, so two processes booted on one session id; it is refused (%s)", instance, l.seat.holder.name, path)
}

func (l *link) reportSessionID(session string) {
	if session == l.seat.holder.session {
		return
	}
	l.seat.names(session)
	go l.look("")
}

func (l *link) handler(path string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recover() != nil {
				answer(w, http.StatusInternalServerError, refusal("the mod link failed"))
			}
		}()
		l.serve(path, w, r)
	})
}

type errorBody struct {
	Error string `json:"error"`
}

func refusal(text string) errorBody { return errorBody{Error: text} }

var ok = mod.AckBody{OK: true}

func answer(w http.ResponseWriter, status int, body any) {
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(body); err != nil {
		status, text = http.StatusInternalServerError, *bytes.NewBufferString(`{"error":"the mod link failed"}`)
	}
	out := bytes.TrimSuffix(text.Bytes(), []byte("\n"))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	w.Header().Set("Connection", "close")
	w.WriteHeader(status)
	_, _ = w.Write(out)
}

func isPostRoute(route string) bool {
	switch route {
	case mod.RouteEvents, mod.RouteResults, mod.RouteRequests, mod.RouteRowAttribution, mod.RouteLeave:
		return true
	}
	return false
}

func readBody(body io.Reader) ([]byte, bool, error) {
	text, err := io.ReadAll(io.LimitReader(body, 3*mod.PostCharsMax+1))
	if err != nil {
		return nil, false, err
	}
	if len(text) > 3*mod.PostCharsMax {
		return nil, true, nil
	}
	units := 0
	for rest := text; len(rest) > 0; {
		r, size := utf8.DecodeRune(rest)
		rest = rest[size:]
		units++
		if r > 0xFFFF {
			units++
		}
	}
	return text, units > mod.PostCharsMax, nil
}

func jsNumber(values []string) float64 {
	if len(values) == 0 {
		return math.NaN()
	}
	text := strings.TrimSpace(strings.Join(values, ", "))
	if text == "" {
		return 0
	}
	number, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return math.NaN()
	}
	return number
}

func isSafeInteger(number float64) bool {
	return number == math.Trunc(number) && math.Abs(number) <= 1<<53-1
}

func object(text []byte) map[string]json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(text, &fields) != nil {
		return nil
	}
	return fields
}

func isArray(raw json.RawMessage) bool {
	trimmed := bytes.TrimLeft(raw, " \t\r\n")
	return len(trimmed) > 0 && trimmed[0] == '['
}

func stringField(fields map[string]json.RawMessage, name string) (string, bool) {
	var value string
	raw, present := fields[name]
	if !present || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

func readEvents(fields map[string]json.RawMessage) ([]mod.Event, bool) {
	raw, present := fields["events"]
	var items []json.RawMessage
	if !present || !isArray(raw) || json.Unmarshal(raw, &items) != nil {
		return nil, false
	}
	events := make([]mod.Event, 0, len(items))
	for _, item := range items {
		kind, named := stringField(object(item), "kind")
		if !named {
			continue
		}
		var event mod.Event
		if json.Unmarshal(item, &event) != nil {
			event = mod.Event{}
			for field, value := range object(item) {
				_ = json.Unmarshal(fmt.Appendf(nil, `{%q:%s}`, field, value), &event)
			}
		}
		event.Kind = mod.EventKind(kind)
		events = append(events, event)
	}
	return events, true
}

func readResults(fields map[string]json.RawMessage) ([]mod.Result, bool) {
	raw, present := fields["results"]
	var items []json.RawMessage
	if !present || !isArray(raw) || json.Unmarshal(raw, &items) != nil {
		return nil, false
	}
	results := make([]mod.Result, 0, len(items))
	for _, item := range items {
		result := object(item)
		id, named := stringField(result, "id")
		var succeeded bool
		if !named || json.Unmarshal(result["ok"], &succeeded) != nil {
			continue
		}
		failure, _ := stringField(result, "error")
		results = append(results, mod.Result{ID: id, OK: succeeded, Value: result["value"], Error: failure})
	}
	return results, true
}

func readRowAttribution(fields map[string]json.RawMessage) (mod.RowAttribution, bool) {
	token, _ := stringField(fields, "token")
	phase, _ := stringField(fields, "phase")
	door, _ := stringField(fields, "door")
	uuid, _ := stringField(fields, "uuid")
	if token == "" {
		return mod.RowAttribution{}, false
	}
	switch phase {
	case "before-write":
		return mod.RowAttribution{Token: token, Phase: phase, Door: mod.DoorNote}, door == string(mod.DoorNote)
	case "after-write":
		return mod.RowAttribution{Token: token, Phase: phase, Door: mod.DoorNote, UUID: uuid}, door == string(mod.DoorNote) && uuid != ""
	case "before-next":
		var submitted bool
		if uuid == "" || !slices.Contains(mod.AppendDoors(), mod.AppendDoor(door)) || json.Unmarshal(fields["submitted"], &submitted) != nil {
			return mod.RowAttribution{}, false
		}
		return mod.RowAttribution{Token: token, Phase: phase, Door: mod.AppendDoor(door), UUID: uuid, Submitted: &submitted}, true
	}
	return mod.RowAttribution{}, false
}

func (l *link) isClosed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

var closedBody = refusal("the mod link is closed")

func (l *link) serve(path string, w http.ResponseWriter, r *http.Request) {
	route := r.URL.Path
	if l.isClosed() {
		answer(w, http.StatusServiceUnavailable, closedBody)
		return
	}
	if route == mod.RouteHealth && r.Method == http.MethodGet {
		answer(w, http.StatusOK, mod.HealthBody{Link: mod.HealthMarker, SessionID: l.namedSession()})
		return
	}
	if r.Method != http.MethodPost || !isPostRoute(route) {
		answer(w, http.StatusNotFound, refusal(fmt.Sprintf("no route %s %s", r.Method, route)))
		return
	}
	instances := r.Header.Values(mod.InstanceHeader)
	named, instance := len(instances) > 0, strings.Join(instances, ", ")
	var looked chan struct{}
	if route == mod.RouteRequests {
		looked = make(chan struct{})
		go func() {
			defer close(looked)
			l.look("")
		}()
	}
	text, tooLong, err := readBody(r.Body)
	if looked != nil {
		<-looked
	}
	if l.isClosed() {
		answer(w, http.StatusServiceUnavailable, closedBody)
		return
	}
	if route == mod.RouteRequests && r.Context().Err() != nil {
		return
	}
	if err != nil {
		answer(w, http.StatusInternalServerError, refusal("the mod link failed"))
		return
	}
	if tooLong {
		answer(w, http.StatusRequestEntityTooLarge, refusal(fmt.Sprintf("the body holds more than %d characters", mod.PostCharsMax)))
		return
	}
	if len(text) == 0 {
		text = []byte("{}")
	}
	if !json.Valid(text) {
		answer(w, http.StatusBadRequest, refusal("the body is not JSON"))
		return
	}
	fields := object(text)
	if route == mod.RouteLeave {
		wanted, _ := stringField(fields, "sessionId")
		l.mu.Lock()
		l.seat.shares()
		l.unlock()
		go l.look(wanted)
		answer(w, http.StatusOK, ok)
		return
	}
	events, carriesEvents := readEvents(fields)
	if route != mod.RouteEvents {
		carriesEvents = false
	}
	number := jsNumber(r.Header.Values(mod.NumberHeader))
	l.mu.Lock()
	if named && carriesEvents && number <= l.taken[instance] {
		l.unlock()
		answer(w, http.StatusOK, ok)
		return
	}
	isFree := route == mod.RouteRowAttribution && l.seat.holder.name == ""
	if named && route != mod.RouteResults && !isFree {
		namesSession := slices.ContainsFunc(events, func(event mod.Event) bool {
			return event.Kind == mod.EventHello || event.Kind == mod.EventSessionID
		})
		status, warning := l.refuses(instance, route == mod.RouteRequests, carriesEvents && namesSession, path)
		if status != 0 {
			l.unlock()
			if warning != "" {
				l.warn(warning)
			}
			answer(w, status, refusal("this link does not serve this mod"))
			return
		}
	}
	switch route {
	case mod.RouteRowAttribution:
		if !isFree || !named {
			l.seat.hears()
		}
		l.unlock()
		l.attribute(w, r, fields)
	case mod.RouteEvents:
		l.seat.hears()
		if !carriesEvents {
			l.unlock()
			answer(w, http.StatusBadRequest, refusal("the body carries no events"))
			return
		}
		l.takeEvents(w, instance, named, number, events)
	case mod.RouteResults:
		l.takeResults(w, fields)
	default:
		l.takePoll(w, r, path, instance, named, number)
	}
}

func (l *link) attribute(w http.ResponseWriter, r *http.Request, fields map[string]json.RawMessage) {
	row, valid := readRowAttribution(fields)
	if !valid {
		answer(w, http.StatusBadRequest, refusal("the body names no row"))
		return
	}
	reply := mod.RowAttributionAnswer{}
	if l.options.Attribute != nil {
		var err error
		if reply, err = l.options.Attribute(r.Context(), row); err != nil {
			answer(w, http.StatusInternalServerError, refusal("the mod link failed"))
			return
		}
	}
	answer(w, http.StatusOK, reply)
}

func (l *link) takeEvents(w http.ResponseWriter, instance string, named bool, number float64, events []mod.Event) {
	if named && isSafeInteger(number) {
		l.taken[instance] = number
	}
	heard := make([]mod.Event, 0, len(events))
	for _, event := range events {
		if event.Kind == mod.EventSessionID && event.SessionID == l.seat.holder.session {
			continue
		}
		if event.Kind == mod.EventHello || event.Kind == mod.EventSessionID {
			l.reportSessionID(event.SessionID)
		}
		if event.Kind == mod.EventTurnComplete {
			l.turnEndedAt = l.now()
			l.seat.answersPolls()
		}
		heard = append(heard, event)
	}
	observers := slices.Clone(l.observers)
	l.unlock()
	for _, event := range heard {
		for _, observer := range observers {
			observer(event)
		}
	}
	answer(w, http.StatusOK, ok)
}

func (l *link) takeResults(w http.ResponseWriter, fields map[string]json.RawMessage) {
	results, valid := readResults(fields)
	if !valid {
		l.unlock()
		answer(w, http.StatusBadRequest, refusal("the body carries no results"))
		return
	}
	for _, result := range results {
		waiting, pending := l.pending[result.ID]
		if !pending {
			continue
		}
		delete(l.pending, result.ID)
		if result.OK {
			finish(waiting, result.Value, nil)
		} else {
			finish(waiting, nil, &ModError{Call: waiting.wire.Call, Message: result.Error})
		}
	}
	l.unlock()
	answer(w, http.StatusOK, ok)
}

func (l *link) takePoll(w http.ResponseWriter, r *http.Request, path, instance string, named bool, number float64) {
	l.seat.hears()
	l.seat.answersPolls()
	again := func() []mod.Request {
		if l.handedOut == nil || l.handedOut.mod != instance || l.handedOut.poll != number {
			return nil
		}
		var still []mod.Request
		for _, handed := range l.handedOut.requests {
			if _, pending := l.pending[handed.ID]; pending {
				still = append(still, handed)
			}
		}
		return still
	}
	answered := make(chan mod.RequestsBody, 1)
	poll := &heldPoll{}
	poll.answer = func(taken []mod.Request) {
		if poll.answered {
			return
		}
		poll.answered = true
		requests := append(again(), taken...)
		if named {
			l.handedOut = &handout{mod: instance, poll: number, requests: requests}
		}
		body := mod.RequestsBody{Requests: append([]mod.Request{}, requests...)}
		if l.present != nil && path != l.present.path {
			body.SocketPath = l.present.path
		}
		answered <- body
	}
	h := l.seat.holder
	switch {
	case l.present == nil || path != l.present.path:
		poll.answer(nil)
	case len(l.queued) > 0 && h.apartSince.IsZero():
		l.leaveOthers()
		poll.answer(l.takeQueued())
	case len(again()) > 0:
		l.leaveOthers()
		poll.answer(nil)
	default:
		l.leaveOthers()
		wait := l.hold
		if l.now().Sub(l.turnEndedAt) < turnEnd {
			wait = min(wait, turnEndHold)
		}
		poll.timer = time.AfterFunc(wait, func() {
			l.mu.Lock()
			if _, held := h.polls[poll]; held {
				delete(h.polls, poll)
				poll.answer(nil)
			}
			l.unlock()
		})
		h.polls[poll] = struct{}{}
		l.readsSoon()
	}
	l.unlock()
	select {
	case body := <-answered:
		answer(w, http.StatusOK, body)
	case <-r.Context().Done():
		l.mu.Lock()
		if _, held := h.polls[poll]; held {
			delete(h.polls, poll)
			poll.timer.Stop()
		}
		l.unlock()
	}
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func (l *link) send(call string, args json.RawMessage) (*request, error) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, fmt.Errorf("%w: the mod link is closed", ErrRequestNotSent)
	}
	if l.present == nil {
		l.mu.Unlock()
		return nil, fmt.Errorf("%w: this session has no link to Claude Code", ErrRequestNotSent)
	}
	sent := &request{wire: mod.Request{ID: newID(), Call: call, Args: args}, done: make(chan struct{}), queued: true}
	l.pending[sent.wire.ID] = sent
	l.queued = append(l.queued, sent)
	l.wake()
	l.readsSoon()
	l.unlock()
	go l.look("")
	return sent, nil
}

func (l *link) wait(ctx context.Context, sent *request, timeout time.Duration) (json.RawMessage, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-sent.done:
		return sent.value, sent.err
	case <-ctx.Done():
	case <-timer.C:
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case <-sent.done:
		return sent.value, sent.err
	default:
	}
	delete(l.pending, sent.wire.ID)
	if at := slices.Index(l.queued, sent); at >= 0 {
		l.queued = slices.Delete(l.queued, at, at+1)
		finish(sent, nil, fmt.Errorf("%w: the mod request %s was not sent before its %s timeout", ErrRequestNotSent, sent.wire.Call, timeout))
	} else {
		finish(sent, nil, fmt.Errorf("%w: the mod did not answer %s within %s", ErrRequestLate, sent.wire.Call, timeout))
	}
	return sent.value, sent.err
}

func (l *link) cancel(sent *request) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	at := slices.Index(l.queued, sent)
	if at < 0 {
		return false
	}
	l.queued = slices.Delete(l.queued, at, at+1)
	delete(l.pending, sent.wire.ID)
	finish(sent, nil, fmt.Errorf("%w: the mod request %s was withdrawn before it was sent", ErrRequestNotSent, sent.wire.Call))
	return true
}

func (l *link) takerOf(sent *request) *holder {
	l.mu.Lock()
	defer l.mu.Unlock()
	return sent.taker
}

func (l *link) connected() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.closed && l.seat.isConnected()
}

func (l *link) sessionID() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seat.holder.session
}

func (l *link) socketPath() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.present == nil {
		return ""
	}
	return l.present.path
}

func (l *link) close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	close(l.stop)
	if l.reading != nil {
		l.reading.Stop()
	}
	for _, queued := range l.queued {
		delete(l.pending, queued.wire.ID)
		finish(queued, nil, fmt.Errorf("%w: the mod link closed before the request was sent", ErrRequestNotSent))
	}
	l.queued = nil
	for id, waiting := range l.pending {
		delete(l.pending, id)
		finish(waiting, nil, fmt.Errorf("%w: the mod link closed before the mod answered", ErrRequestUnanswered))
	}
	l.seat.answersPolls()
	places := l.places
	l.places = map[string]*place{}
	l.unlock()
	l.looking.Lock()
	l.looking.Unlock()
	for _, p := range places {
		_ = p.server.Close()
	}
	l.ticking.Wait()
}
