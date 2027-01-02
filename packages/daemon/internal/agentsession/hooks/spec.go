// Package hooks runs hooks written in Claude Code's JSON format for the agent harness. It turns a
// Claude Code hooks object into specs, matches a spec to a tool call or a session point, gives the
// hook Claude Code's input on stdin, runs it in a process group of its own under a deadline of at
// most 30 seconds, and reads its exit code and output by Claude Code's rules (Parse). One rule is
// the harness's own: a PreToolUse hook that fails, times out or answers what the harness cannot do
// refuses the call, as Claude Code's onFailure "block" does, always. Hooks compiled into the
// binary (RegisterGo) run under the same contract, in the driver.
package hooks

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Event is a point of a session where hooks run.
type Event string

// The events the harness runs hooks at.
const (
	PreToolUse    Event = "PreToolUse"
	PostToolUse   Event = "PostToolUse"
	Stop          Event = "Stop"
	SessionStart  Event = "SessionStart"
	SubagentStart Event = "SubagentStart"
)

// Events is every event the harness runs hooks at, in the order a session meets them.
var Events = []Event{SessionStart, SubagentStart, PreToolUse, PostToolUse, Stop}

// Placement is where a hook runs: beside the executor, in the workspace, or in the driver.
type Placement string

const (
	PlacementExecutor Placement = "executor"
	PlacementDriver   Placement = "driver"
)

// Source is where a hook was configured: the deployment's configuration, the agent definition, or
// an installed bundle. Root and DataDir are a bundle's directory and its data directory.
type Source struct {
	Kind                string
	Name, Root, DataDir string
}

// The kinds of Source.
const (
	SourceDeployment = "deployment"
	SourceDefinition = "definition"
	SourceBundle     = "bundle"
)

// The handler types the harness runs: a process, or a Go hook compiled into the binary.
const (
	TypeCommand = "command"
	TypeLegion  = "legion"
)

// MaxTimeout is the longest a hook runs, and how long one runs whose handler sets no timeout.
// Claude Code's default of 600 seconds would hold a tool call ten minutes on a hung guard.
const MaxTimeout = 30 * time.Second

// Spec is one hook handler as the harness runs it.
type Spec struct {
	// ID is the first 12 hex digits of the SHA-256 of the source's kind and name, the event, the
	// matcher, the handler's index, its command (a Go hook's name) and its args: a session's
	// facts name a hook by it.
	ID      string
	Source  Source
	Event   Event
	Matcher string
	// Type is TypeCommand or TypeLegion.
	Type    string
	Command string
	// Args is the exec form's argument list when non-nil; Command runs under `sh -c` otherwise.
	Args []string
	// GoName is the RegisterGo name of a TypeLegion hook.
	GoName  string
	Timeout time.Duration
	// Placement is the handler's legionPlacement, PlacementExecutor when it sets none. A Go hook
	// runs in the driver.
	Placement Placement
	// BlockOnFailure is the handler's onFailure "block": a failed run does what exit 2 does on its
	// event (Parse). Every PreToolUse spec acts so whatever it sets.
	BlockOnFailure bool
	// ToolProcesses requests an executor-side snapshot of the separate tool user's held scripts.
	ToolProcesses bool
}

func (s Spec) deadline() time.Duration {
	if s.Timeout <= 0 || s.Timeout > MaxTimeout {
		return MaxTimeout
	}
	return s.Timeout
}

// handler is one hook handler as a Claude Code configuration writes it: the fields the harness
// reads, and those it refuses.
type handler struct {
	Type          string          `json:"type"`
	Command       string          `json:"command"`
	Args          []string        `json:"args"`
	Name          string          `json:"name"`
	Timeout       *float64        `json:"timeout"`
	Placement     Placement       `json:"legionPlacement"`
	If            json.RawMessage `json:"if"`
	Async         bool            `json:"async"`
	AsyncRewake   bool            `json:"asyncRewake"`
	Shell         string          `json:"shell"`
	OnFailure     string          `json:"onFailure"`
	ToolProcesses bool            `json:"legionToolProcesses"`
}

type matcherGroup struct {
	Matcher string            `json:"matcher"`
	Hooks   []json.RawMessage `json:"hooks"`
}

// RefusedError is a hooks object the harness refuses whole: each part it cannot run, as
// "<where>: <what>".
type RefusedError struct {
	Parts []string
}

func (e *RefusedError) Error() string {
	return "the harness refuses these hook parts: " + strings.Join(e.Parts, "; ")
}

// ParseHooks reads a Claude Code hooks object ({"<event>": [{"matcher", "hooks": [handler]}]}) of
// src into specs, each event's in configuration order, the events in Events order. It refuses the
// whole object, naming every such part, when one names an event the harness does not run, a
// handler type other than command and legion, a field that changes when or how a hook runs that the
// harness does not carry out (if, async, asyncRewake, shell powershell, onFailure continue on
// PreToolUse), a ${user_config.*} placeholder, a matcher Go cannot compile, or a Go hook no package
// registered. A hook that can block left out would let through what it guards, so no part is
// skipped.
func ParseHooks(src Source, raw json.RawMessage) ([]Spec, error) {
	var byEvent map[string][]json.RawMessage
	if err := json.Unmarshal(raw, &byEvent); err != nil {
		return nil, &RefusedError{Parts: []string{"hooks: " + err.Error()}}
	}
	var refused []string
	for name := range byEvent {
		if !slices.Contains(Events, Event(name)) {
			refused = append(refused, "event "+name)
		}
	}
	var specs []Spec
	for _, ev := range Events {
		index := 0
		for gi, rawGroup := range byEvent[string(ev)] {
			where := fmt.Sprintf("%s[%d]", ev, gi)
			var group matcherGroup
			dec := json.NewDecoder(bytes.NewReader(rawGroup))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&group); err != nil {
				refused = append(refused, where+": "+err.Error())
				continue
			}
			if ev != Stop {
				if _, err := compileMatcher(group.Matcher); err != nil {
					refused = append(refused, where+": "+err.Error())
				}
			}
			for hi, rawHandler := range group.Hooks {
				var h handler
				if err := json.Unmarshal(rawHandler, &h); err != nil {
					refused = append(refused, fmt.Sprintf("%s.hooks[%d]: %v", where, hi, err))
					index++
					continue
				}
				s, parts := newSpec(src, ev, group.Matcher, index, h)
				for _, part := range parts {
					refused = append(refused, fmt.Sprintf("%s.hooks[%d]: %s", where, hi, part))
				}
				specs = append(specs, s)
				index++
			}
		}
	}
	if len(refused) > 0 {
		slices.Sort(refused)
		return nil, &RefusedError{Parts: refused}
	}
	return specs, nil
}

// newSpec is the spec of h, the index-th handler of event ev in src, with every part of it the
// harness refuses.
func newSpec(src Source, ev Event, m string, index int, h handler) (Spec, []string) {
	var refused []string
	s := Spec{Source: src, Event: ev, Matcher: m, Type: h.Type, Timeout: MaxTimeout, Placement: PlacementExecutor,
		BlockOnFailure: h.OnFailure == "block"}
	switch h.Placement {
	case "":
	case PlacementExecutor, PlacementDriver:
		s.Placement = h.Placement
	default:
		refused = append(refused, fmt.Sprintf("legionPlacement %q", h.Placement))
	}
	switch h.Type {
	case TypeCommand:
		s.Command, s.Args = h.Command, h.Args
		if strings.TrimSpace(h.Command) == "" {
			refused = append(refused, "a command hook with no command")
		}
	case TypeLegion:
		s.GoName, s.Placement = h.Name, PlacementDriver
		if _, ok := lookupGo(h.Name); !ok {
			refused = append(refused, fmt.Sprintf("no in-binary hook is named %q", h.Name))
		}
		if h.Placement == PlacementExecutor {
			refused = append(refused, "legionPlacement executor on an in-binary hook, which runs in the driver")
		}
	default:
		refused = append(refused, "type "+h.Type)
	}
	if h.ToolProcesses {
		if ev != PreToolUse || s.Type != TypeCommand || s.Placement != PlacementExecutor {
			refused = append(refused, "legionToolProcesses requires an executor-side PreToolUse command")
		}
		s.ToolProcesses = true
	}
	if h.Timeout != nil {
		// Compared in seconds, so a huge timeout cannot overflow a Duration, and a tiny one is no
		// zero, which deadline reads as unset.
		switch {
		case *h.Timeout <= 0:
			refused = append(refused, fmt.Sprintf("timeout %v", *h.Timeout))
		case *h.Timeout < MaxTimeout.Seconds():
			s.Timeout = max(time.Duration(*h.Timeout*float64(time.Second)), time.Nanosecond)
		}
	}
	if present(h.If) {
		refused = append(refused, "if")
	}
	if h.Async {
		refused = append(refused, "async")
	}
	if h.AsyncRewake {
		refused = append(refused, "asyncRewake")
	}
	if h.Shell == "powershell" {
		refused = append(refused, "shell powershell")
	}
	switch {
	case h.OnFailure == "continue" && ev == PreToolUse:
		refused = append(refused, "onFailure continue")
	case h.OnFailure != "" && h.OnFailure != "continue" && h.OnFailure != "block":
		refused = append(refused, fmt.Sprintf("onFailure %q", h.OnFailure))
	}
	if strings.Contains(strings.Join(append([]string{h.Command}, h.Args...), "\x00"), "${user_config.") {
		refused = append(refused, "${user_config.*}")
	}
	command := s.Command
	if s.Type == TypeLegion {
		command = s.GoName
	}
	if s.ToolProcesses {
		command += "\x00legionToolProcesses"
	}
	s.ID = specID(src, ev, m, index, command, s.Args)
	return s, refused
}

// specID is a spec's ID: the handler's index is its place among every handler of ev in src, so
// two handlers of one source and event never share one.
func specID(src Source, ev Event, m string, index int, command string, args []string) string {
	sum := sha256.New()
	// An array of JSON values separates every part, and null tells the shell form from an empty
	// exec form's [].
	_ = json.NewEncoder(sum).Encode([]any{src.Kind, src.Name, ev, m, index, command, args})
	return hex.EncodeToString(sum.Sum(nil))[:12]
}
