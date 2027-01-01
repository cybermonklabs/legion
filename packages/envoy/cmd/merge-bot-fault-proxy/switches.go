package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// The kinds of switch. A withhold switch holds the reads of one pull request unanswered for a
// window; an unknown switch answers those reads with "mergeable": null, GitHub's UNKNOWN, and
// refuses the first merge call of that pull request with 405.
const (
	kindWithhold = "withhold"
	kindUnknown  = "unknown"
)

// defaultWindow is how long a withhold switch holds a pull request's reads when its arming names
// no duration.
const defaultWindow = 10 * time.Minute

// The events of the log (the package comment states the format).
const (
	eventArmed   = "switch-armed"
	eventChanged = "call-changed"
	eventEnded   = "switch-ended"
)

// The actions of a call-changed line.
const (
	actionWithheld      = "withheld"
	actionReleased      = "released"
	actionCallerLeft    = "caller-left-not-sent"
	actionMergeableNull = "mergeable-null"
	actionRefused       = "refused-405-not-sent"
	actionPassed        = "passed"
)

// The reasons of a switch-ended line.
const (
	reasonWindowEnded = "window-ended"
	reasonDisarmed    = "disarmed"
)

// logTime is how a log line writes a time: RFC 3339 in UTC, with all nine digits of the
// nanoseconds.
const logTime = "2006-01-02T15:04:05.000000000Z07:00"

// callKind is what a switch can change: a read of one pull request (GET
// /repos/{owner}/{repo}/pulls/{number}) and a merge call of one (PUT
// /repos/{owner}/{repo}/pulls/{number}/merge). Every other call is callOther, which no switch
// matches.
type callKind int

const (
	callOther callKind = iota
	callPullRead
	callMerge
)

// call is what classify reads of a request: its kind, the repository its path names, as
// owner/name, and the pull request number.
type call struct {
	kind   callKind
	repo   string
	number int
}

// classify reads the call a request makes. The number must be written as strconv.Itoa writes it,
// so one pull request has one path.
func classify(method, path string) call {
	parts := strings.Split(path, "/")
	if len(parts) < 6 || len(parts) > 7 || parts[0] != "" || parts[1] != "repos" || parts[2] == "" || parts[3] == "" || parts[4] != "pulls" {
		return call{}
	}
	number, err := strconv.Atoi(parts[5])
	if err != nil || number <= 0 || strconv.Itoa(number) != parts[5] {
		return call{}
	}
	c := call{repo: parts[2] + "/" + parts[3], number: number}
	switch {
	case len(parts) == 6 && method == http.MethodGet:
		c.kind = callPullRead
	case len(parts) == 7 && parts[6] == "merge" && method == http.MethodPut:
		c.kind = callMerge
	default:
		return call{}
	}
	return c
}

// armedSwitch is one switch from its arming to its end.
type armedSwitch struct {
	id      int
	kind    string
	repo    string
	number  int
	window  time.Duration
	armedAt time.Time
	// windowEnd is when a withhold switch stops holding reads and ends: zero until its first
	// matching read, and that read's time plus window after it. expiry ends it then.
	windowEnd time.Time
	expiry    clock.Timer
	// merges counts an unknown switch's matching merge calls.
	merges int
	// disarmed closes when the switch is disarmed, which releases each read it holds.
	disarmed chan struct{}
}

// matches says whether c names the switch's pull request. Repository names compare without
// regard to case, as GitHub compares them.
func (s *armedSwitch) matches(c call) bool {
	return strings.EqualFold(s.repo, c.repo) && s.number == c.number
}

// plan is what the armed switches do to one call.
type plan struct {
	// hold is the withhold switch that holds the call, until holdUntil.
	hold      *armedSwitch
	holdUntil time.Time
	// unknown is the unknown switch that answers the read with "mergeable": null.
	unknown *armedSwitch
	// refuse is the unknown switch that answers the merge call with 405.
	refuse *armedSwitch
	// pass is the unknown switch that lets a later merge call through and logs it.
	pass *armedSwitch
}

// entry is one line of the log. Each line has the fields up to Number; the fields after them are
// those of its event and action.
type entry struct {
	Time   string `json:"time"`
	Event  string `json:"event"`
	Switch int    `json:"switch"`
	Kind   string `json:"kind"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	// Duration is a withhold switch's window, on its switch-armed line.
	Duration string `json:"duration,omitempty"`
	// Reason is why a switch ended, on its switch-ended line.
	Reason string `json:"reason,omitempty"`
	// Method, Path and Action are on each call-changed line.
	Method string `json:"method,omitempty"`
	Path   string `json:"path,omitempty"`
	Action string `json:"action,omitempty"`
	// HeldUntil is when a withheld read will be released, on its withheld line.
	HeldUntil string `json:"held_until,omitempty"`
	// HeldFor is how many seconds a released read was held, on its released line.
	HeldFor *float64 `json:"held_for,omitempty"`
	// Status is the status the caller received: on a mergeable-null, refused-405-not-sent or
	// passed line.
	Status int `json:"status,omitempty"`
	// Detail says more about the change, on a released or mergeable-null line.
	Detail string `json:"detail,omitempty"`
}

// switchboard holds the armed switches and the log of their events.
type switchboard struct {
	clock clock.Clock
	// repos are the repositories a switch may name.
	repos []string
	// out receives each log line as it is written.
	out io.Writer

	mu      sync.Mutex
	next    int
	armed   []*armedSwitch
	entries [][]byte
}

func newSwitchboard(c clock.Clock, repos []string, out io.Writer) *switchboard {
	return &switchboard{clock: c, repos: repos, out: out, next: 1}
}

// plan says what the armed switches do to c, and moves their state: a withhold switch's window
// starts at its first matching read, and an unknown switch counts its merge calls.
func (b *switchboard) plan(c call) plan {
	if c.kind == callOther {
		return plan{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock.Now()
	var p plan
	for _, s := range b.armed {
		if !s.matches(c) {
			continue
		}
		switch {
		case s.kind == kindWithhold && c.kind == callPullRead:
			if s.windowEnd.IsZero() {
				s.windowEnd = now.Add(s.window)
				ending := s
				s.expiry = b.clock.AfterFunc(s.window, func() { b.expire(ending) })
			}
			if now.Before(s.windowEnd) {
				p.hold, p.holdUntil = s, s.windowEnd
			}
		case s.kind == kindUnknown && c.kind == callPullRead:
			p.unknown = s
		case s.kind == kindUnknown && c.kind == callMerge:
			s.merges++
			if s.merges == 1 {
				p.refuse = s
			} else {
				p.pass = s
			}
		}
	}
	return p
}

// expire ends a withhold switch whose window has ended.
func (b *switchboard) expire(s *armedSwitch) {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := slices.Index(b.armed, s)
	if i < 0 {
		return
	}
	b.armed = slices.Delete(b.armed, i, i+1)
	e := b.switchLine(s, eventEnded)
	e.Reason = reasonWindowEnded
	b.writeLocked(e)
}

// switchLine is a line of s with the fields every line has.
func (b *switchboard) switchLine(s *armedSwitch, event string) entry {
	return entry{Time: b.clock.Now().UTC().Format(logTime), Event: event, Switch: s.id, Kind: s.kind, Repo: s.repo, Number: s.number}
}

// callChanged writes the call-changed line of the change action that s made to r; fill sets the
// fields of that action.
func (b *switchboard) callChanged(s *armedSwitch, r *http.Request, action string, fill func(*entry)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.switchLine(s, eventChanged)
	e.Method, e.Path, e.Action = r.Method, r.URL.Path, action
	if fill != nil {
		fill(&e)
	}
	b.writeLocked(e)
}

func (b *switchboard) writeLocked(e entry) {
	line, err := json.Marshal(e)
	if err != nil {
		return
	}
	b.entries = append(b.entries, line)
	if b.out != nil {
		_, _ = fmt.Fprintf(b.out, "%s\n", line)
	}
}

// arming is the body of POST /switches.
type arming struct {
	Kind     string `json:"kind"`
	Repo     string `json:"repo"`
	Number   int    `json:"number"`
	Duration string `json:"duration,omitempty"`
}

// switchView is a switch as the control listener shows it.
type switchView struct {
	ID         int        `json:"id"`
	Kind       string     `json:"kind"`
	Repo       string     `json:"repo"`
	Number     int        `json:"number"`
	Duration   string     `json:"duration,omitempty"`
	ArmedAt    time.Time  `json:"armed_at"`
	WindowEnds *time.Time `json:"window_ends,omitempty"`
	MergeCalls int        `json:"merge_calls,omitempty"`
}

func (s *armedSwitch) view() switchView {
	v := switchView{ID: s.id, Kind: s.kind, Repo: s.repo, Number: s.number, ArmedAt: s.armedAt.UTC(), MergeCalls: s.merges}
	if s.kind == kindWithhold {
		v.Duration = s.window.String()
	}
	if !s.windowEnd.IsZero() {
		end := s.windowEnd.UTC()
		v.WindowEnds = &end
	}
	return v
}

// errRefused is an arming the control listener refuses, with the status it answers.
type errRefused struct {
	status int
	reason string
}

func (e *errRefused) Error() string { return e.reason }

// arm adds the switch a names, and writes its switch-armed line.
func (b *switchboard) arm(a arming) (switchView, error) {
	switch a.Kind {
	case kindWithhold, kindUnknown:
	default:
		return switchView{}, &errRefused{http.StatusBadRequest, fmt.Sprintf("kind %q is neither %q nor %q", a.Kind, kindWithhold, kindUnknown)}
	}
	owner, name, ok := strings.Cut(a.Repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return switchView{}, &errRefused{http.StatusBadRequest, fmt.Sprintf("repo %q is not owner/name", a.Repo)}
	}
	if !slices.ContainsFunc(b.repos, func(repo string) bool { return strings.EqualFold(repo, a.Repo) }) {
		return switchView{}, &errRefused{http.StatusForbidden, fmt.Sprintf("repo %q is not one of the repositories this proxy may change (--repos %s)", a.Repo, strings.Join(b.repos, ","))}
	}
	if a.Number <= 0 {
		return switchView{}, &errRefused{http.StatusBadRequest, "number must name a pull request: a whole number above 0"}
	}
	window := time.Duration(0)
	switch {
	case a.Kind == kindUnknown && a.Duration != "":
		return switchView{}, &errRefused{http.StatusBadRequest, "an unknown switch takes no duration: it stays armed until it is disarmed"}
	case a.Kind == kindWithhold && a.Duration == "":
		window = defaultWindow
	case a.Kind == kindWithhold:
		parsed, err := time.ParseDuration(a.Duration)
		if err != nil || parsed <= 0 {
			return switchView{}, &errRefused{http.StatusBadRequest, fmt.Sprintf("duration %q is no positive Go duration such as 10m", a.Duration)}
		}
		window = parsed
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.armed {
		if s.kind == a.Kind && s.matches(call{repo: a.Repo, number: a.Number}) {
			return switchView{}, &errRefused{http.StatusConflict, fmt.Sprintf("switch %d already is a %s switch for %s#%d", s.id, s.kind, s.repo, s.number)}
		}
	}
	s := &armedSwitch{id: b.next, kind: a.Kind, repo: a.Repo, number: a.Number, window: window, armedAt: b.clock.Now(), disarmed: make(chan struct{})}
	b.next++
	b.armed = append(b.armed, s)
	e := b.switchLine(s, eventArmed)
	if s.kind == kindWithhold {
		e.Duration = s.window.String()
	}
	b.writeLocked(e)
	return s.view(), nil
}

// disarm ends the switches drop names, releases each read they hold, and writes their
// switch-ended lines.
func (b *switchboard) disarm(drop func(*armedSwitch) bool) []switchView {
	b.mu.Lock()
	defer b.mu.Unlock()
	var dropped []switchView
	b.armed = slices.DeleteFunc(b.armed, func(s *armedSwitch) bool {
		if !drop(s) {
			return false
		}
		if s.expiry != nil {
			s.expiry.Stop()
		}
		close(s.disarmed)
		dropped = append(dropped, s.view())
		e := b.switchLine(s, eventEnded)
		e.Reason = reasonDisarmed
		b.writeLocked(e)
		return true
	})
	return dropped
}

func (b *switchboard) views() []switchView {
	b.mu.Lock()
	defer b.mu.Unlock()
	views := make([]switchView, 0, len(b.armed))
	for _, s := range b.armed {
		views = append(views, s.view())
	}
	return views
}

func (b *switchboard) log() [][]byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.entries)
}

// control is the handler of the control listener:
//
//	POST   /switches       arm a switch: {"kind", "repo", "number", "duration"}
//	GET    /switches       the armed switches
//	DELETE /switches/{id}  disarm one switch
//	DELETE /switches       disarm every switch
//	GET    /log            the log, one JSON object a line, oldest first
//	GET    /ca.pem         the proxy's CA certificate
//	GET    /healthz        200 while the proxy runs
func (b *switchboard) control(caPEM []byte) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /switches", func(w http.ResponseWriter, r *http.Request) {
		var a arming
		decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<16))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&a); err != nil {
			http.Error(w, "the body is no arming: "+err.Error(), http.StatusBadRequest)
			return
		}
		view, err := b.arm(a)
		var refused *errRefused
		if errors.As(err, &refused) {
			http.Error(w, refused.reason, refused.status)
			return
		}
		writeJSON(w, http.StatusCreated, view)
	})
	mux.HandleFunc("GET /switches", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, b.views())
	})
	mux.HandleFunc("DELETE /switches/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil {
			http.Error(w, "the switch id is no number", http.StatusBadRequest)
			return
		}
		dropped := b.disarm(func(s *armedSwitch) bool { return s.id == id })
		if len(dropped) == 0 {
			http.Error(w, fmt.Sprintf("no switch %d is armed", id), http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, dropped[0])
	})
	mux.HandleFunc("DELETE /switches", func(w http.ResponseWriter, _ *http.Request) {
		dropped := b.disarm(func(*armedSwitch) bool { return true })
		if dropped == nil {
			dropped = []switchView{}
		}
		writeJSON(w, http.StatusOK, dropped)
	})
	mux.HandleFunc("GET /log", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		for _, line := range b.log() {
			_, _ = fmt.Fprintf(w, "%s\n", line)
		}
	})
	mux.HandleFunc("GET /ca.pem", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-pem-file")
		_, _ = w.Write(caPEM)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	return mux
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}
