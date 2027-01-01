package main

import (
	"context"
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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fold"
)

const (
	kindWithhold = "withhold"
	kindUnknown  = "unknown"
)

const defaultWindow = 10 * time.Minute

const (
	eventArmed   = "switch-armed"
	eventChanged = "call-changed"
	eventEnded   = "switch-ended"
)

const (
	actionWithheld      = "withheld"
	actionReleased      = "released"
	actionCallerLeft    = "caller-left-not-sent"
	actionNotSent       = "forward-failed-not-sent"
	actionMergeableNull = "mergeable-null"
	actionNotRewritten  = "not-rewritten"
	actionRefused       = "refused-405-not-sent"
	actionPassed        = "passed"
)

const (
	reasonWindowEnded = "window-ended"
	reasonDisarmed    = "disarmed"
)

const logTime = "2006-01-02T15:04:05.000000000Z07:00"

type callKind int

const (
	callOther callKind = iota
	callPullRead
	callMerge
)

type call struct {
	kind   callKind
	repo   string
	number int
}

func classify(method, path string) call {
	parts := strings.Split(path, "/")
	if len(parts) < 6 || len(parts) > 7 || parts[0] != "" || parts[1] != "repos" || parts[4] != "pulls" {
		return call{}
	}
	owner, name := parts[2], parts[3]
	if owner == "" || name == "" || strings.ContainsRune(owner, '%') || strings.ContainsRune(name, '%') {
		return call{}
	}
	number, err := strconv.Atoi(parts[5])
	if err != nil || number <= 0 || strconv.Itoa(number) != parts[5] {
		return call{}
	}
	c := call{repo: owner + "/" + name, number: number}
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

type armedSwitch struct {
	id        int
	kind      string
	repo      string
	number    int
	window    time.Duration
	armedAt   time.Time
	windowEnd time.Time
	expiry    clock.Timer
	merges    int
	ended     chan struct{}
	reason    string
}

func (s *armedSwitch) matches(c call) bool {
	return fold.EqualASCII(s.repo, c.repo) && s.number == c.number
}

func (s *armedSwitch) release() string {
	if s.reason == reasonDisarmed {
		return "the switch was disarmed"
	}
	return "the window ended"
}

type decision struct {
	hold    *armedSwitch
	unknown *armedSwitch
	refused bool
	pass    *armedSwitch
}

type entry struct {
	Time      string   `json:"time"`
	Event     string   `json:"event"`
	Switch    int      `json:"switch"`
	Kind      string   `json:"kind"`
	Repo      string   `json:"repo"`
	Number    int      `json:"number"`
	Duration  string   `json:"duration,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	Method    string   `json:"method,omitempty"`
	Path      string   `json:"path,omitempty"`
	Action    string   `json:"action,omitempty"`
	HeldUntil string   `json:"held_until,omitempty"`
	HeldFor   *float64 `json:"held_for,omitempty"`
	Status    int      `json:"status,omitempty"`
	Detail    string   `json:"detail,omitempty"`
}

type switchboard struct {
	clock clock.Clock
	repos []string
	out   io.Writer
	wake  chan struct{}

	mu      sync.Mutex
	next    int
	armed   []*armedSwitch
	entries [][]byte
	written int
	wrote   chan struct{}
}

func newSwitchboard(c clock.Clock, repos []string, out io.Writer) *switchboard {
	b := &switchboard{clock: c, repos: repos, out: out, next: 1, wake: make(chan struct{}, 1), wrote: make(chan struct{})}
	if out != nil {
		go b.writeOut()
	}
	return b
}

func (b *switchboard) locked(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f()
}

func (b *switchboard) writeOut() {
	for range b.wake {
		for {
			b.mu.Lock()
			lines := b.entries[b.written:len(b.entries):len(b.entries)]
			b.mu.Unlock()
			if len(lines) == 0 {
				break
			}
			for _, line := range lines {
				_, _ = fmt.Fprintf(b.out, "%s\n", line)
			}
			b.mu.Lock()
			b.written += len(lines)
			close(b.wrote)
			b.wrote = make(chan struct{})
			b.mu.Unlock()
		}
	}
}

func (b *switchboard) awaitWritten(ctx context.Context) bool {
	for {
		b.mu.Lock()
		done, wrote := b.out == nil || b.written == len(b.entries), b.wrote
		b.mu.Unlock()
		if done {
			return true
		}
		select {
		case <-wrote:
		case <-ctx.Done():
			return false
		}
	}
}

func (b *switchboard) plan(c call, method, path string, released bool) decision {
	if c.kind == callOther {
		return decision{}
	}
	var d decision
	b.locked(func() { d = b.planLocked(c, method, path, released) })
	return d
}

func (b *switchboard) planLocked(c call, method, path string, released bool) decision {
	now := b.clock.Now()
	var d decision
	for _, s := range b.armed {
		if !s.matches(c) {
			continue
		}
		switch {
		case s.kind == kindWithhold && c.kind == callPullRead && !released:
			if s.windowEnd.IsZero() {
				s.windowEnd = now.Add(s.window)
				s.expiry = b.clock.AfterFunc(s.window, func() { b.expire(s) })
			}
			if !now.Before(s.windowEnd) {
				continue
			}
			d.hold = s
			e := b.changedLine(s, method, path, actionWithheld)
			e.HeldUntil = s.windowEnd.UTC().Format(logTime)
			b.appendLocked(e)
		case s.kind == kindUnknown && c.kind == callPullRead:
			d.unknown = s
		case s.kind == kindUnknown && c.kind == callMerge:
			s.merges++
			if s.merges > 1 {
				d.pass = s
				continue
			}
			d.refused = true
			e := b.changedLine(s, method, path, actionRefused)
			e.Status = http.StatusMethodNotAllowed
			b.appendLocked(e)
		}
	}
	if d.hold != nil {
		d.unknown = nil
	}
	return d
}

func (b *switchboard) expire(s *armedSwitch) {
	b.locked(func() {
		i := slices.Index(b.armed, s)
		if i < 0 {
			return
		}
		b.armed = slices.Delete(b.armed, i, i+1)
		b.endLocked(s, reasonWindowEnded)
	})
}

func (b *switchboard) endLocked(s *armedSwitch, reason string) {
	s.reason = reason
	e := b.switchLine(s, eventEnded)
	e.Reason = reason
	b.appendLocked(e)
	close(s.ended)
}

func (b *switchboard) switchLine(s *armedSwitch, event string) entry {
	return entry{Time: b.clock.Now().UTC().Format(logTime), Event: event, Switch: s.id, Kind: s.kind, Repo: s.repo, Number: s.number}
}

func (b *switchboard) changedLine(s *armedSwitch, method, path, action string) entry {
	e := b.switchLine(s, eventChanged)
	e.Method, e.Path, e.Action = method, path, action
	return e
}

func (b *switchboard) callChanged(s *armedSwitch, method, path, action string, fill func(*entry)) {
	b.locked(func() {
		e := b.changedLine(s, method, path, action)
		if fill != nil {
			fill(&e)
		}
		b.appendLocked(e)
	})
}

func (b *switchboard) appendLocked(e entry) {
	line, err := json.Marshal(e)
	if err != nil {
		return
	}
	b.entries = append(b.entries, line)
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

type arming struct {
	Kind     string `json:"kind"`
	Repo     string `json:"repo"`
	Number   int    `json:"number"`
	Duration string `json:"duration,omitempty"`
}

type switchView struct {
	ID         int        `json:"id"`
	Kind       string     `json:"kind"`
	Repo       string     `json:"repo"`
	Number     int        `json:"number"`
	Duration   string     `json:"duration,omitempty"`
	ArmedAt    time.Time  `json:"armed_at"`
	WindowEnds *time.Time `json:"window_ends,omitempty"`
	MergeCalls *int       `json:"merge_calls,omitempty"`
}

func (s *armedSwitch) view() switchView {
	v := switchView{ID: s.id, Kind: s.kind, Repo: s.repo, Number: s.number, ArmedAt: s.armedAt.UTC()}
	switch s.kind {
	case kindWithhold:
		v.Duration = s.window.String()
		if !s.windowEnd.IsZero() {
			end := s.windowEnd.UTC()
			v.WindowEnds = &end
		}
	case kindUnknown:
		merges := s.merges
		v.MergeCalls = &merges
	}
	return v
}

type refusal struct {
	status int
	reason string
}

func (b *switchboard) arm(a arming) (switchView, *refusal) {
	switch a.Kind {
	case kindWithhold, kindUnknown:
	default:
		return switchView{}, &refusal{http.StatusBadRequest, fmt.Sprintf("kind %q is neither %q nor %q", a.Kind, kindWithhold, kindUnknown)}
	}
	owner, name, ok := strings.Cut(a.Repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return switchView{}, &refusal{http.StatusBadRequest, fmt.Sprintf("repo %q is not owner/name", a.Repo)}
	}
	allowed := slices.IndexFunc(b.repos, func(repo string) bool { return fold.EqualASCII(repo, a.Repo) })
	if allowed < 0 {
		return switchView{}, &refusal{http.StatusForbidden, fmt.Sprintf("repo %q is not one of the repositories this proxy may change (--repos %s)", a.Repo, strings.Join(b.repos, ","))}
	}
	if a.Number <= 0 {
		return switchView{}, &refusal{http.StatusBadRequest, "number must name a pull request: a whole number above 0"}
	}
	window := time.Duration(0)
	switch {
	case a.Kind == kindUnknown && a.Duration != "":
		return switchView{}, &refusal{http.StatusBadRequest, "an unknown switch takes no duration: it stays armed until it is disarmed"}
	case a.Kind == kindWithhold && a.Duration == "":
		window = defaultWindow
	case a.Kind == kindWithhold:
		parsed, err := time.ParseDuration(a.Duration)
		if err != nil || parsed <= 0 {
			return switchView{}, &refusal{http.StatusBadRequest, fmt.Sprintf("duration %q is no positive Go duration such as 10m", a.Duration)}
		}
		window = parsed
	}
	var view switchView
	var refused *refusal
	b.locked(func() { view, refused = b.armLocked(a.Kind, b.repos[allowed], a.Number, window) })
	return view, refused
}

func (b *switchboard) armLocked(kind, repo string, number int, window time.Duration) (switchView, *refusal) {
	for _, s := range b.armed {
		if s.kind == kind && s.matches(call{repo: repo, number: number}) {
			return switchView{}, &refusal{http.StatusConflict, fmt.Sprintf("switch %d already is a %s switch for %s#%d", s.id, s.kind, s.repo, s.number)}
		}
	}
	s := &armedSwitch{id: b.next, kind: kind, repo: repo, number: number, window: window, armedAt: b.clock.Now(), ended: make(chan struct{})}
	b.next++
	b.armed = append(b.armed, s)
	e := b.switchLine(s, eventArmed)
	if s.kind == kindWithhold {
		e.Duration = s.window.String()
	}
	b.appendLocked(e)
	return s.view(), nil
}

func (b *switchboard) disarm(drop func(*armedSwitch) bool) []switchView {
	var dropped []switchView
	b.locked(func() { dropped = b.disarmLocked(drop) })
	return dropped
}

func (b *switchboard) disarmLocked(drop func(*armedSwitch) bool) []switchView {
	dropped := []switchView{}
	b.armed = slices.DeleteFunc(b.armed, func(s *armedSwitch) bool {
		if !drop(s) {
			return false
		}
		if s.expiry != nil {
			s.expiry.Stop()
		}
		dropped = append(dropped, s.view())
		b.endLocked(s, reasonDisarmed)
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

func (b *switchboard) control(caPEM []byte) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /switches", func(w http.ResponseWriter, r *http.Request) {
		var a arming
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		decoder.DisallowUnknownFields()
		err := decoder.Decode(&a)
		if err == nil {
			if _, extra := decoder.Token(); !errors.Is(extra, io.EOF) {
				err = errors.New("the body holds more than one JSON value")
				var tooLarge *http.MaxBytesError
				if errors.As(extra, &tooLarge) {
					err = extra
				}
			}
		}
		if err != nil {
			status := http.StatusBadRequest
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				status = http.StatusRequestEntityTooLarge
			}
			http.Error(w, "the body is no arming: "+err.Error(), status)
			return
		}
		view, refused := b.arm(a)
		if refused != nil {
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
		writeJSON(w, http.StatusOK, b.disarm(func(*armedSwitch) bool { return true }))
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
