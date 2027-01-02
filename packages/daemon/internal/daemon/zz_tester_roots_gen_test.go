package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	genParent = "LEGION-541"
	genIdle   = "LEGION-542"
	genFiller = "LEGION-543"
	genBeside = "LEGION-577"
	genBelow  = "LEGION-578"
)

var (
	genOther      = dispatch.Actor{Kind: "session", ID: "ses_other"}
	genThird      = dispatch.Actor{Kind: "session", ID: "ses_third"}
	genWorker     = dispatch.Actor{Kind: "session", ID: "ses-" + xpRoot}
	genController = dispatch.Actor{Kind: "session", ID: "ses_controller"}
	genPod        = dispatch.Actor{Kind: "session", ID: "ses_of_a_person"}
	genDaemon     = dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(xpRoot)}
)

type genState struct {
	status, parent       string
	labeled, bound, free bool
	parentStatus         string
	parentLabeled        bool
	fails                int
	below                bool
	belowLate            bool
	aboveParent          string
	aboveBound           bool
}

type genEvent struct {
	key, kind string
	actor     dispatch.Actor
	payload   map[string]any
	asked     bool
	after     genState
}

func (s *genState) ancestors() []string {
	switch s.parent {
	case "":
		return []string{}
	case xpParent:
		return []string{xpParent, xpStopped}
	case genParent:
		if s.aboveParent != "" {
			return []string{genParent, s.aboveParent}
		}
	}
	return []string{s.parent}
}

func (s *genState) root(kind string, actor dispatch.Actor, changed []string, extra map[string]any) genEvent {
	labels := []string{}
	if s.labeled {
		labels = []string{dispatch.LegionLabel}
	}
	payload := map[string]any{"key": xpRoot, "title": xpRoot, "rank": "Y", "resolved_repo": gcRepo, "labels": labels, "status": s.status, "changed": changed, "parent": nil, "ancestors": s.ancestors()}
	if s.parent != "" {
		payload["parent"] = s.parent
	}
	for k, v := range extra {
		payload[k] = v
	}
	return genEvent{key: xpRoot, kind: kind, actor: actor, payload: payload, after: *s}
}

func (s *genState) above(kind string, changed []string, extra map[string]any) genEvent {
	labels := []string{}
	if s.parentLabeled {
		labels = []string{dispatch.LegionLabel}
	}
	payload := map[string]any{"key": genParent, "title": genParent, "rank": "A", "resolved_repo": gcRepo, "labels": labels, "status": s.parentStatus, "changed": changed, "parent": nil, "ancestors": []string{}}
	if s.aboveParent != "" {
		payload["parent"], payload["ancestors"] = s.aboveParent, []string{s.aboveParent}
	}
	for k, v := range extra {
		payload[k] = v
	}
	return genEvent{key: genParent, kind: kind, actor: gcPerson, payload: payload, after: *s}
}

type genStep func(s *genState) []genEvent

func genMove(status string, actor dispatch.Actor, role string) genStep {
	return func(s *genState) []genEvent {
		if s.status == status {
			return nil
		}
		if role == "" && actor.Kind == "session" && actor.ID != genDaemon.ID && s.parent != "" && dispatch.Parked(status) {
			if status != "backlog" || !slices.Contains([]string{"in_progress", "testing", "retro"}, s.status) {
				return nil
			}
			role = "managing_parent"
		}
		changed, extra := []string{"status"}, map[string]any{}
		if s.status == record.DoneStatus {
			changed, extra["closed_at"] = append(changed, "closed_at"), nil
		}
		if role != "" {
			extra["status_role"] = role
		}
		s.status = status
		events := []genEvent{s.root("issue.updated", actor, changed, extra)}
		if s.below && dispatch.Parked(status) {
			events = append(events, genEvent{key: genBelow, kind: intake.StopReachedEventType, actor: actor, payload: map[string]any{"by": xpRoot, "cause": status}, after: *s})
		}
		return events
	}
}

func genClose(disposition string) genStep {
	return func(s *genState) []genEvent {
		if s.status == record.DoneStatus {
			return nil
		}
		s.status = record.DoneStatus
		s.fails++
		close := map[string]any{"disposition": disposition, "request_id": nil}
		actor := gcPerson
		switch disposition {
		case "verified":
			close["request_id"], actor = "a45df778-7cbd-44bf-88a8-904d3f019d26", genDaemon
		case "cancelled":
			close["reason"] = "The work is not wanted."
		}
		return []genEvent{s.root("issue.closed", actor, []string{"status", "closed_at"},
			map[string]any{"closed_at": time.Date(2026, 12, 27, 13, s.fails, 0, 0, time.UTC), "close": close})}
	}
}

func genParentCloses(disposition, from string) genStep {
	return func(s *genState) []genEvent {
		if s.free || s.parentStatus != from {
			return nil
		}
		s.parentStatus = record.DoneStatus
		request := any(nil)
		if disposition == "verified" {
			request = "a45df778-7cbd-44bf-88a8-904d3f019d26"
		}
		event := s.above("issue.closed", []string{"status", "closed_at"}, map[string]any{"closed_at": time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC),
			"close": map[string]any{"disposition": disposition, "request_id": request}})
		if disposition == "verified" {
			event.actor = genDaemon
		}
		return []genEvent{event}
	}
}

func genFail(retracts bool) genStep {
	return func(s *genState) []genEvent {
		if s.status != record.DoneStatus {
			return nil
		}
		s.fails++
		payload := map[string]any{"issue": xpRoot, "check_issue": xpRoot, "result_id": fmt.Sprintf("3ab0fc1f-926a-4b93-a902-%012d", s.fails),
			"check_block_id": "default-doc", "verdict": "fail", "commit_sha": "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"}
		events := []genEvent{{key: xpRoot, kind: "result.recorded", actor: gcPerson, payload: payload, after: *s}}
		if retracts {
			events = append(events, genEvent{key: xpRoot, kind: "result.retracted", actor: gcPerson, payload: payload, after: *s})
		}
		return events
	}
}

func genLabel(on bool, actor dispatch.Actor, role string) genStep {
	return func(s *genState) []genEvent {
		if s.labeled == on {
			return nil
		}
		s.labeled = on
		extra := map[string]any{"legion_label_change": "added"}
		if !on {
			extra["legion_label_change"] = "removed"
		}
		if role != "" {
			extra["status_role"] = role
		}
		return []genEvent{s.root("issue.updated", actor, []string{"labels"}, extra)}
	}
}

func (s *genState) stopBelow(cause string) []genEvent {
	if s.parent != genParent {
		return nil
	}
	var events []genEvent
	if s.status != record.DoneStatus {
		events = append(events, genEvent{key: xpRoot, kind: intake.StopReachedEventType, actor: gcPerson, payload: map[string]any{"by": genParent, "cause": cause}, after: *s})
	}
	if s.belowLate {
		events = append(events, genEvent{key: genBelow, kind: intake.StopReachedEventType, actor: gcPerson, payload: map[string]any{"by": genParent, "cause": cause}, after: *s})
	}
	return events
}

func genEdit(parent string, actor dispatch.Actor, role string, binds bool) genStep {
	return func(s *genState) []genEvent {
		if s.free {
			return []genEvent{s.root("issue.updated", gcPerson, []string{"title"}, nil)}
		}
		if s.parent == parent {
			return nil
		}
		s.parent, s.bound = parent, binds
		var extra map[string]any
		if role != "" {
			extra = map[string]any{"status_role": role}
		}
		return []genEvent{s.root("issue.updated", actor, []string{"parent"}, extra)}
	}
}

func genQuiet(bound bool) genStep {
	return func(s *genState) []genEvent {
		if s.parent == "" || s.bound == bound {
			return nil
		}
		s.bound = bound
		return []genEvent{{after: *s}}
	}
}

var genSteps = map[string]genStep{
	"P": genMove("backlog", gcPerson, ""), "Pi": genMove("icebox", gcPerson, ""), "Pg": genMove("triage", gcPerson, ""),
	"Ps": genMove("backlog", genOther, ""), "Pc": genMove("backlog", genController, "controller"),
	"T": genMove("todo", gcPerson, ""), "Tc": genMove("todo", genController, "controller"), "Ts": genMove("todo", genOther, ""),
	"Tw": genMove("todo", genWorker, ""), "Tt": genMove("todo", genThird, ""), "Tp": genMove("todo", genPod, "person"),
	"Td": genMove("todo", genDaemon, ""),
	"Ta": func(s *genState) []genEvent {
		events := genMove("todo", genDaemon, "")(s)
		for i := range events {
			events[i].asked = true
		}
		return events
	},
	"I": genMove("in_progress", gcPerson, ""), "Is": genMove("in_progress", genOther, ""), "Id": genMove("in_progress", genDaemon, ""),
	"E": genMove("testing", genOther, ""), "R": genMove("retro", genDaemon, ""),
	"U": genLabel(false, gcPerson, ""), "Uc": genLabel(false, genController, "controller"), "L": genLabel(true, gcPerson, ""), "Ls": genLabel(true, genOther, ""),
	"UP": func(s *genState) []genEvent {
		if !s.labeled || dispatch.Parked(s.status) || s.status == record.DoneStatus {
			return nil
		}
		s.labeled, s.status = false, "backlog"
		return []genEvent{s.root("issue.updated", gcPerson, []string{"status", "labels"}, map[string]any{"legion_label_change": "removed"})}
	},
	"IU": func(s *genState) []genEvent {
		if !s.labeled || s.status == "in_progress" {
			return nil
		}
		changed, extra := []string{"status", "labels"}, map[string]any{"legion_label_change": "removed"}
		if s.status == record.DoneStatus {
			changed, extra["closed_at"] = append(changed, "closed_at"), nil
		}
		s.labeled, s.status = false, "in_progress"
		return []genEvent{s.root("issue.updated", gcPerson, changed, extra)}
	},
	"PU": func(s *genState) []genEvent {
		if !s.labeled || dispatch.Parked(s.status) {
			return nil
		}
		changed, extra := []string{"status", "labels"}, map[string]any{"legion_label_change": "removed"}
		if s.status == record.DoneStatus {
			changed, extra["closed_at"] = append(changed, "closed_at"), nil
		}
		s.labeled, s.status = false, "backlog"
		return []genEvent{s.root("issue.updated", gcPerson, changed, extra)}
	},
	"LT": func(s *genState) []genEvent {
		if s.labeled || s.status == "todo" || s.status == record.DoneStatus {
			return nil
		}
		s.labeled, s.status = true, "todo"
		return []genEvent{s.root("issue.updated", gcPerson, []string{"status", "labels"}, map[string]any{"legion_label_change": "added"})}
	},
	"V": genClose("verified"), "O": genClose("ordinary"), "X": genClose("cancelled"), "F": genFail(false), "Fr": genFail(true),
	"B": func(s *genState) []genEvent {
		if s.status != "backlog" {
			return nil
		}
		if s.free || s.parent == "" {
			return []genEvent{s.root("issue.updated", gcPerson, []string{}, nil)}
		}
		return []genEvent{s.root("issue.updated", gcPerson, []string{}, map[string]any{"status_rights": true})}
	},
	"C": func(s *genState) []genEvent {
		return []genEvent{s.root("issue.updated", genOther, []string{"priority"}, nil)}
	},
	"Ne": func(s *genState) []genEvent {
		if s.free {
			return nil
		}
		return []genEvent{s.above("issue.updated", []string{"title"}, nil)}
	},
	"Nb": func(s *genState) []genEvent {
		if s.free || s.parentStatus != "in_progress" {
			return nil
		}
		s.parentStatus = "backlog"
		return append([]genEvent{s.above("issue.updated", []string{"status"}, nil)}, s.stopBelow("backlog")...)
	},
	"Np": func(s *genState) []genEvent {
		if s.free || s.parentStatus != "in_progress" && s.parentStatus != "todo" {
			return nil
		}
		s.parentStatus = "backlog"
		return append([]genEvent{s.above("issue.updated", []string{"status"}, nil)}, s.stopBelow("backlog")...)
	},
	"Nl": func(s *genState) []genEvent {
		if s.free || !s.parentLabeled || s.parentStatus != "in_progress" {
			return nil
		}
		s.parentLabeled = false
		return append([]genEvent{s.above("issue.updated", []string{"labels"}, map[string]any{"legion_label_change": "removed"})}, s.stopBelow("label_removed")...)
	},
	"Nc": func(s *genState) []genEvent {
		if s.free || s.parentStatus != "in_progress" {
			return nil
		}
		s.parentStatus = record.DoneStatus
		return append([]genEvent{s.above("issue.closed", []string{"status", "closed_at"}, map[string]any{"closed_at": time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC),
			"close": map[string]any{"disposition": "cancelled", "request_id": nil, "reason": "The work is not wanted."}})}, s.stopBelow("cancelled")...)
	},
	"No": genParentCloses("ordinary", "in_progress"), "Nv": genParentCloses("verified", "in_progress"),
	"Mo": genParentCloses("ordinary", "backlog"), "Mv": genParentCloses("verified", "backlog"),
	"Na": func(s *genState) []genEvent {
		if s.free || s.parentLabeled {
			return nil
		}
		s.parentLabeled = true
		return []genEvent{s.above("issue.updated", []string{"labels"}, map[string]any{"legion_label_change": "added"})}
	},
	"Nh": func(s *genState) []genEvent {
		if s.free || s.parent != genIdle || s.status == record.DoneStatus {
			return nil
		}
		return []genEvent{{key: xpRoot, kind: intake.StopReachedEventType, actor: gcPerson, payload: map[string]any{"cause": "backlog"}, after: *s}}
	},
	"Nx": func(s *genState) []genEvent {
		if s.free || s.parent != xpParent || s.status == record.DoneStatus {
			return nil
		}
		return []genEvent{{key: xpRoot, kind: intake.StopReachedEventType, actor: gcPerson, payload: map[string]any{"by": xpStopped, "by_seq": xpBySeq, "cause": "backlog"}, after: *s}}
	},
	"Nr": func(s *genState) []genEvent {
		if s.free || s.parentStatus == "todo" || s.parentStatus == "in_progress" && s.parentLabeled {
			return nil
		}
		var changed []string
		extra := map[string]any{}
		if !s.parentLabeled {
			s.parentLabeled = true
			changed, extra["legion_label_change"] = append(changed, "labels"), "added"
		}
		if s.parentStatus == record.DoneStatus {
			changed, extra["closed_at"] = append(changed, "closed_at"), nil
		}
		s.parentStatus = "todo"
		return []genEvent{s.above("issue.updated", append(changed, "status"), extra)}
	},
	"Nt": func(s *genState) []genEvent {
		if s.free || s.parentStatus != "backlog" {
			return nil
		}
		s.parentStatus = "todo"
		return []genEvent{s.above("issue.updated", []string{"status"}, nil)}
	},
	"Ll": genEdit(genParent, gcPerson, "", false), "Li": genEdit(genIdle, gcPerson, "", false), "Ln": genEdit("", gcPerson, "", false),
	"Lx": genEdit(xpParent, gcPerson, "", false), "Lf": genEdit(genFiller, gcPerson, "", false),
	"Lc": genEdit(genParent, genController, "controller", false), "Lb": genEdit(genParent, gcPerson, "", true),
	"Qb": genQuiet(true), "Qe": genQuiet(false),
}

type genStart struct {
	belowDone bool
	name      string
	state     genState
	row       string
	member    bool
	unseen    bool
}

func genBegins(name string) genStart {
	at := genStart{name: name, state: genState{status: "in_progress", labeled: true, parentStatus: "in_progress", parentLabeled: true}}
	base, row, _ := strings.Cut(name, "/")
	base, at.belowDone = strings.CutSuffix(base, "kiddone")
	base, at.state.belowLate = strings.CutSuffix(base, "kidlate")
	if !at.belowDone && !at.state.belowLate {
		base, at.state.below = strings.CutSuffix(base, "kid")
	}
	base, above, _ := strings.Cut(base, "@")
	if above != "" {
		at.state.aboveParent, at.state.aboveBound = genIdle, above == "bound"
	}
	switch base {
	case "free":
		at.state.free = true
	case "own":
	case "linked":
		at.state.parent = genParent
	case "bound":
		at.state.parent, at.state.bound = genParent, true
	case "member":
		at.state.parent, at.state.bound, at.member = genParent, true, true
	case "loose":
		at.state.parent, at.member = genParent, true
	case "unseen", "unseenlinked":
		at.unseen = true
		if base == "unseenlinked" {
			at.state.parent = genParent
		}
	case "foreign":
		at.state.parent = xpParent
	case "foreignbound":
		at.state.parent, at.state.bound = xpParent, true
	default:
		panic("no start " + name)
	}
	if at.row = row; row == "queued" {
		at.state.status = "todo"
	}
	if at.unseen {
		at.state.status, at.state.labeled = "triage", false
	}
	return at
}

func genRuns(start genStart, codes []string) ([][]genEvent, bool) {
	state := start.state
	var steps [][]genEvent
	for _, code := range codes {
		events := genSteps[code](&state)
		if len(events) == 0 {
			return nil, false
		}
		steps = append(steps, events)
	}
	return steps, true
}

type genBoard struct {
	*xpBoard
	failing sync.Mutex
	method  byte
	left    int
	fired   bool
	reads   int
	asked   map[string][]time.Time
	ended   bool
	hidden  int64
	refused bool
	refusal error
	gone    bool
	unheard int
}

var errGenRefused = &dispatch.Error{Status: 403, Message: "the event range is unavailable"}

// refuse lets every read of a range of the root's log fail from now on, while one event by its id is still answered.
func (b *genBoard) refuse() {
	b.failing.Lock()
	defer b.failing.Unlock()
	b.refused = true
}

func (b *genBoard) refuses(key string) bool {
	b.failing.Lock()
	defer b.failing.Unlock()
	return b.refused && key == xpRoot
}

// away lets the reads of the root's log fail with one error until back: 403 is a refusal, bad a page that cannot be decoded, 503 the answer of a
// Dispatch that restarts, none no answer at all, and gone no answer to any read of the root.
func (b *genBoard) away(kind string) {
	b.failing.Lock()
	defer b.failing.Unlock()
	b.refused, b.gone = true, kind == "gone"
	switch kind {
	case "403":
		b.refusal = errGenRefused
	case "bad":
		b.refusal = errors.New("decode an event of the root: the tester's stand-in Dispatch sent one that no reader knows")
	case "503":
		b.refusal = &dispatch.Error{Status: 503, Message: "the tester's stand-in Dispatch restarts"}
	default:
		b.refusal = &dispatch.TransientError{Err: errors.New("the tester's stand-in Dispatch does not answer")}
	}
}

func (b *genBoard) back() {
	b.failing.Lock()
	defer b.failing.Unlock()
	b.refused, b.gone, b.refusal = false, false, nil
}

func (b *genBoard) refusedWith() error {
	b.failing.Lock()
	defer b.failing.Unlock()
	b.unheard++
	if b.refusal != nil {
		return b.refusal
	}
	return errGenRefused
}

// hide takes one revision of the root out of every read of its log, as a history that Dispatch no longer holds whole.
func (b *genBoard) hide(revision int64) {
	b.failing.Lock()
	defer b.failing.Unlock()
	b.hidden = revision
}

func (b *genBoard) shown(key string, events []json.RawMessage) []json.RawMessage {
	b.failing.Lock()
	defer b.failing.Unlock()
	if key != xpRoot || b.hidden == 0 {
		return events
	}
	var kept []json.RawMessage
	for _, raw := range events {
		var at struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &at); err != nil {
			panic(err)
		}
		if at.Seq != b.hidden {
			kept = append(kept, raw)
		}
	}
	return kept
}

func (b *genBoard) snapshotReads() int {
	b.failing.Lock()
	defer b.failing.Unlock()
	return b.reads
}

// arm makes the nth read of the root by the method that point names fail once: p a page of its log, a its
// log after a sequence, e one event, s its workflow, i its row. Point "none" makes none fail.
func (b *genBoard) arm(point string) {
	b.failing.Lock()
	defer b.failing.Unlock()
	b.method, b.left = 0, 0
	if point != "" && point != "none" {
		b.method, b.left = point[0], int(point[1]-'0')
	}
}

func (b *genBoard) askedFor(method byte, key string) {
	b.failing.Lock()
	defer b.failing.Unlock()
	if b.asked == nil {
		b.asked = map[string][]time.Time{}
	}
	b.asked[string(method)+" "+key] = append(b.asked[string(method)+" "+key], time.Now())
}

// saysAsked counts every read that Dispatch was asked since from, with the shortest and the longest pause between two.
func (b *genBoard) saysAsked(from time.Time) string {
	b.failing.Lock()
	defer b.failing.Unlock()
	var said []string
	for what, times := range b.asked {
		n, least, most := 0, time.Hour, time.Duration(0)
		var last time.Time
		for _, at := range times {
			if at.Before(from) {
				continue
			}
			if n++; n > 1 {
				least, most = min(least, at.Sub(last)), max(most, at.Sub(last))
			}
			last = at
		}
		said = append(said, fmt.Sprintf("%s: %d reads, pause %v to %v, the last %v ago", what, n, least, most, time.Since(last).Round(time.Millisecond)))
	}
	slices.Sort(said)
	return strings.Join(said, "; ")
}

// watch prints, while a settle does not end, what Dispatch is asked and where each goroutine of the issue worker stands.
func (g *genRig) watch() func() {
	from := time.Now()
	done := make(chan struct{})
	go g.endsRetro(from, done)
	go func() {
		for _, after := range []time.Duration{5 * time.Second, 10 * time.Second, 15 * time.Second, 20 * time.Second} {
			select {
			case <-done:
				return
			case <-time.After(after):
			}
			g.queue.mu.Lock()
			waits := fmt.Sprintf("issues %d, retry reads %v, replays %d, admissions %d", len(g.queue.issues), g.queue.retryReads, len(g.queue.retryReplays), len(g.queue.retryAdmissions))
			g.queue.mu.Unlock()
			fmt.Printf("PROBE|%s|after %v|%s|%s\n", g.t.Name(), time.Since(from).Round(time.Second), waits, g.served.saysAsked(from))
			buffer := make([]byte, 8<<20)
			for _, stack := range strings.Split(string(buffer[:runtime.Stack(buffer, true)]), "\n\n") {
				if !strings.Contains(stack, "taskIssueQueue)") {
					continue
				}
				var frames []string
				for _, line := range strings.Split(stack, "\n") {
					if at := strings.TrimSpace(line); strings.Contains(at, ".go:") {
						frames = append(frames, strings.SplitN(at[strings.LastIndex(at, "/")+1:], " ", 2)[0])
					}
				}
				head, _, _ := strings.Cut(stack, "\n")
				fmt.Printf("PROBESTACK|%s|%s|%s\n", g.t.Name(), head, strings.Join(frames, " < "))
			}
		}
	}()
	return func() { close(done) }
}

// endsRetro does what the daemon's supervisor does for a root whose stop is taken: its retro's agent ends and its task
// closes in Dispatch's read. It acts only where the issue worker has read the root more than 200 times in one wait.
func (g *genRig) endsRetro(from time.Time, done <-chan struct{}) {
	for {
		select {
		case <-done:
			return
		case <-time.After(200 * time.Millisecond):
		}
		if g.served.askedSince('s', xpRoot, from) <= 200 {
			continue
		}
		var stopped bool
		if err := g.pool.QueryRow(context.Background(), `select exists (select 1 from issues where key = $1 and stopped_by <> '')`, xpRoot).Scan(&stopped); err != nil || !stopped {
			continue
		}
		g.board.mu.Lock()
		for i := range g.board.tasks {
			g.board.tasks[i].Cancelled = true
		}
		g.board.mu.Unlock()
		g.served.failing.Lock()
		g.served.ended = true
		g.served.failing.Unlock()
		return
	}
}

func (b *genBoard) askedSince(method byte, key string, from time.Time) int {
	b.failing.Lock()
	defer b.failing.Unlock()
	n := 0
	for _, at := range b.asked[string(method)+" "+key] {
		if !at.Before(from) {
			n++
		}
	}
	return n
}

func (b *genBoard) fails(method byte, key string) error {
	b.askedFor(method, key)
	b.failing.Lock()
	defer b.failing.Unlock()
	if key == xpRoot && method == 's' {
		b.reads++
	}
	if key == xpRoot && b.gone {
		b.unheard++
		return b.refusal
	}
	if key != xpRoot || method != b.method || b.left == 0 {
		return nil
	}
	if b.left--; b.left != 0 {
		return nil
	}
	b.fired = true
	return &dispatch.TransientError{Err: errors.New("the tester's stand-in Dispatch does not answer this read once")}
}

func (b *genBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	if err := b.fails('p', key); err != nil {
		return dispatch.EventPage{}, err
	}
	if b.refuses(key) {
		return dispatch.EventPage{}, b.refusedWith()
	}
	page, err := b.xpBoard.EventsPage(ctx, key, after)
	page.Events = b.shown(key, page.Events)
	return page, err
}

func (b *genBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if err := b.fails('a', key); err != nil {
		return nil, err
	}
	if b.refuses(key) {
		return nil, b.refusedWith()
	}
	events, err := b.xpBoard.EventsAfter(ctx, key, after)
	return b.shown(key, events), err
}

func (b *genBoard) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if err := b.fails('e', key); err != nil {
		return nil, false, err
	}
	return b.xpBoard.IssueEvent(ctx, key, id)
}

func (b *genBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	if err := b.fails('s', key); err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	snapshot, err := b.xpBoard.WorkflowSnapshot(ctx, key)
	return genLifecycle(ctx, b.xpBoard, key, snapshot, err)
}

func (b *genBoard) DeliveryRank(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	listed, err := b.ListIssues(ctx, project, nil)
	return rankFromListing(project, returned, starting, holding, waiting, listed), err
}

func (b *genBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if err := b.fails('i', key); err != nil {
		return dispatch.Issue{}, err
	}
	issue, err := b.xpBoard.IssueRow(ctx, key)
	if err == nil {
		issue.Project, _, _ = strings.Cut(key, "-")
	}
	return issue, err
}

type genRig struct {
	lateKid     func()
	lateKidCame bool
	while       string
	*xpRig
	retro           claim.Token
	served          *genBoard
	notices         []string
	moves           []int64
	unread          bool
	row             string
	alone           bool
	state           genState
	owed            []intake.IssueHint
	failing, broken []string
	rounds, seen    int
	tells           bool
}

func newGenRig(t *testing.T, start genStart) *genRig {
	t.Helper()
	g := &genRig{xpRig: newXPRig(t, xpShape{}), state: start.state, row: start.row}
	g.run(`update issues set parent = nullif($2, ''), handout_seq = last_dispatch_seq where key = $1`, xpRoot, start.state.parent)
	defer g.run(`update issues set parent = nullif($2, '') where key = $1`, genParent, start.state.aboveParent)
	putOutboxIssue(t, g.pool, record.NewStore(), record.Issue{Key: genParent, Tree: genParent, Project: "LEGION", Title: genParent, Repo: gcRepo,
		DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", LastDispatchSeq: 1, HandedOver: true})
	g.run(`insert into slots (issue, index, admitted_at) values ($1, 1, now())`, genParent)
	g.run(`update issues set handout_seq = last_dispatch_seq where key = $1`, genParent)
	g.approveParent()

	open := []string{genParent, xpRoot}
	if start.row == "queued" {
		open = open[:1]
		g.run(`delete from slots where issue = $1`, xpRoot)
		g.run(`delete from claims where issue = $1`, xpRoot)
		g.run(`delete from issues where key = $1`, xpRoot)
		if start.unseen {
			g.forget(xpRoot)
		} else {
			putOutboxIssue(t, g.pool, record.NewStore(), record.Issue{Key: xpRoot, Tree: xpRoot, Parent: record.ParentOf(start.state.parent), Project: "LEGION", Title: xpRoot, Repo: gcRepo,
				DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "C", LastDispatchSeq: 1, HandedOver: true})
		}
	}
	if start.member {
		open = open[:1]
		g.run(`update issues set tree = $2, handout_seq = 0 where key = $1`, xpRoot, genParent)
		g.run(`update claims set tree = $2 where issue = $1`, xpRoot, genParent)
	}
	if start.member && start.row != "queued" {
		putOutboxIssue(t, g.pool, record.NewStore(), record.Issue{Key: genFiller, Tree: genFiller, Project: "LEGION", Title: genFiller, Repo: gcRepo,
			DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "B", LastDispatchSeq: 1})
		g.board.put(genFiller, "backlog", "", false)
	}
	for _, tree := range open {
		if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), g.pool, func(ctx context.Context, tx pgx.Tx) error { return openTreeTx(ctx, tx, "LEGION", tree) }); err != nil {
			t.Fatal(err)
		}
	}
	g.served = &genBoard{xpBoard: g.board}
	g.w.dispatch, g.queue.client = g.served, g.served
	g.board.put(genParent, "in_progress", "", true)
	g.board.put(genIdle, "in_progress", "", false)
	if start.state.below {
		putOutboxIssue(t, g.pool, record.NewStore(), record.Issue{Key: genBelow, Tree: xpRoot, Parent: record.ParentOf(xpRoot), Project: "LEGION", Title: genBelow, Repo: gcRepo,
			DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "Z", LastDispatchSeq: 1, HandedOver: true})
		g.run(`insert into slots (issue, index, admitted_at) values ($1, 2, now())`, genBelow)
		g.run(`update issues set handout_seq = last_dispatch_seq where key = $1`, genBelow)
		g.board.put(genBelow, "in_progress", xpRoot, true)
	}
	if start.state.belowLate {
		tree := xpRoot
		if start.member {
			tree = genParent
		}
		g.lateKid = func() {
			g.lateKidCame = true
			putOutboxIssue(t, g.pool, record.NewStore(), record.Issue{Key: genBelow, Tree: tree, Parent: record.ParentOf(xpRoot), Project: "LEGION", Title: genBelow, Repo: gcRepo,
				DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "Z", LastDispatchSeq: 1, HandedOver: true})
			g.run(`insert into slots (issue, index, admitted_at) values ($1, 2, now())`, genBelow)
			g.run(`update issues set handout_seq = last_dispatch_seq where key = $1`, genBelow)
			token := mustClaimToken(t, genBelow, claim.RoleImplementer)
			g.run(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, locator)
				values ($1, 'legion', $2, $3, $4, 1, 'ses-below', '/sessions/below.jsonl', 'idle', 0, 0, 0, 0, $5::jsonb)`, string(token), tree, genBelow, string(claim.RoleImplementer),
				fmt.Sprintf(`{"runtime":"tmux","claim":%q,"incarnation":"1:3"}`, string(token)))
			g.board.put(genBelow, "in_progress", xpRoot, true)
		}
	}
	if start.belowDone {
		putOutboxIssue(t, g.pool, record.NewStore(), record.Issue{Key: genBelow, Tree: xpRoot, Parent: record.ParentOf(xpRoot), Project: "LEGION", Title: genBelow, Repo: gcRepo,
			DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Done, Generation: 1, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "Z", LastDispatchSeq: 1, HandedOver: true})
		g.run(`update issues set handout_seq = last_dispatch_seq where key = $1`, genBelow)
		g.board.put(genBelow, record.DoneStatus, xpRoot, true)
	}
	g.show(start.state)
	g.board.mu.Lock()
	g.board.issues[xpRoot].seq = 0
	g.board.mu.Unlock()
	labels := []string{}
	if start.state.labeled {
		labels = append(labels, dispatch.LegionLabel)
	}
	g.board.store(xpRoot, "issue.created", gcPerson, map[string]any{"key": xpRoot, "title": xpRoot, "rank": "Y", "resolved_repo": gcRepo,
		"status": start.state.status, "parent": start.state.parent, "labels": labels})
	if os.Getenv("GEN_TRACE") != "" {
		g.w.log = slog.New(slog.NewTextHandler(genTrace{t}, nil))
		g.run(`create table gentrace (id bigserial primary key, at timestamptz not null default clock_timestamp(), said text not null)`)
		g.run(`create function gentrace_said(j jsonb) returns text language sql immutable as $f$
			select concat(j->>'key', ' phase ', j->>'phase', ' status ', j->>'status', '/', j->>'dispatch_status', ' gen ', j->>'generation', ' read ', j->>'last_dispatch_seq',
				' stop [', j->>'stopped_by', '] at ', j->>'stop_seq', ' by [', j->>'stop_actor', '] readmitted ', j->>'readmitted_seq', ' tree ', j->>'tree', ' handed ', j->>'handed_over') $f$`)
		g.run(`create function gentrace_note() returns trigger language plpgsql as $f$ begin
			if tg_op = 'INSERT' or gentrace_said(to_jsonb(new)) <> gentrace_said(to_jsonb(old)) then
				insert into gentrace (said) values (gentrace_said(to_jsonb(new))); end if; return null; end $f$`)
		g.run(`create trigger gentrace_note after insert or update on issues for each row execute function gentrace_note()`)
	}
	switch start.row {
	case "":
	case "queued":
		if start.unseen {
			if got := readIssue(t, g.pool, xpRoot); got != nil {
				t.Fatalf("the new issue is recorded already: %+v", got)
			}
		} else if got := g.issue(); got.Phase != phase.Admitted || got.Status != "todo" {
			t.Fatalf("the waiting root is %+v", got)
		}
		putOutboxIssue(t, g.pool, record.NewStore(), record.Issue{Key: genFiller, Tree: genFiller, Project: "LEGION", Title: genFiller, Repo: gcRepo,
			DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: "B", LastDispatchSeq: 1, HandedOver: true})
		g.run(`insert into slots (issue, index, admitted_at) values ($1, 0, now())`, genFiller)
		g.run(`update issues set handout_seq = last_dispatch_seq where key = $1`, genFiller)
		g.board.put(genFiller, "in_progress", "", true)
	case "held":
		g.standAt(phase.Held)
	case "retro":
		g.startRetro(true)
	case "retrowaits":
		g.startRetro(false)
	case "verifyingretro":
		g.standAt(phase.Verifying)
		g.startRetro(true)
	default:
		g.standAt(phase.Phase(start.row))
	}
	return g
}

// standAt puts the root at a phase as its task's steps do: its own state, its task, its hold and its slot say so too.
func (g *genRig) standAt(at phase.Phase) {
	g.t.Helper()
	var handout int64
	if err := g.pool.QueryRow(g.t.Context(), `select handout_seq from issues where key = $1`, xpRoot).Scan(&handout); err != nil {
		g.t.Fatal(err)
	}
	var seeded record.Issue
	if err := store.Transact(pg.InClass(g.t.Context(), pg.ClassFacts), g.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, xpRoot)
		if err != nil || issue == nil {
			return fmt.Errorf("read the root before its seed: %v, recorded %t", err, issue != nil)
		}
		if at == phase.Held {
			issue.Hold = &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated}
		}
		seeded, err = seedIssueAt(ctx, tx, records, *issue, at)
		return err
	}); err != nil {
		g.t.Fatal(err)
	}
	g.run(`update issues set handout_seq = $2 where key = $1`, xpRoot, handout)
	if !record.MainRule.KeepsSlot(seeded) {
		g.run(`delete from slots where issue = $1`, xpRoot)
	}
	if got := g.issue(); got.Phase != at || got.OwnState != seeded.OwnState {
		g.t.Fatalf("the root stands at %s with own state %v, not at %s", got.Phase, got.OwnState, at)
	}
}

// startRetro gives the root a retro whose agent runs: its claim, its launch and the same launch in Dispatch's read.
func (g *genRig) startRetro(runs bool) {
	g.t.Helper()
	const task, attempt, session = "generated/retro/1/default/build", "6f1f6a52-0d43-4a39-9b0c-2f5b8c1d0a02", "ses-retro"
	g.retro = mustClaimToken(g.t, xpRoot, claim.RoleRetro)
	if !runs {
		g.waitingRetro(task, attempt)
		return
	}
	g.run(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, locator)
		values ($1, 'legion', $2, $2, $3, 1, $4, '/sessions/retro.jsonl', 'idle', 0, 0, 0, 0, $5::jsonb)`, string(g.retro), xpRoot, string(claim.RoleRetro), session,
		fmt.Sprintf(`{"runtime":"tmux","claim":%q,"incarnation":"1:2"}`, string(g.retro)))
	g.run(`insert into task_issue_custody (issue) values ($1) on conflict do nothing`, xpRoot)
	g.run(`insert into task_agent_launches (issue, task_key, team_run, attempt, launch, claim_token, session, process_generation, process_locator)
		select $1, $2, t.team_run, $3::uuid, 1, c.token, c.session, c.generation, c.locator from task_issue_custody t, claims c where t.issue = $1 and c.token = $4`,
		xpRoot, task, attempt, string(g.retro))
	var team, binding string
	if err := g.pool.QueryRow(g.t.Context(), `select team_run::text, binding_id::text from task_agent_launches where claim_token = $1`, string(g.retro)).Scan(&team, &binding); err != nil {
		g.t.Fatal(err)
	}
	g.board.mu.Lock()
	defer g.board.mu.Unlock()
	g.board.tasks = []dispatch.WorkflowTaskSlot{{ID: task, Key: task, Role: string(claim.RoleRetro), Attempt: attempt, TeamRun: team, LaunchReady: true, ReadinessRevision: 1}}
	g.board.attempts = []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: task, TeamRun: team, Current: true,
		Definition: dispatch.WorkflowTask{ID: task, BlockID: task, Role: string(claim.RoleRetro), Repository: gcRepo},
		Launches:   []dispatch.WorkflowLaunch{{Number: 1, BindingID: binding, Session: session}}}}
}

// waitingRetro gives the root a retro that no agent has started: its task stands in Dispatch's read with no launch, and
// the root's implementer is the one claim, retired.
func (g *genRig) waitingRetro(task, attempt string) {
	g.t.Helper()
	g.run(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $2, $3, 1, 'ses-implementer', '/sessions/implementer.jsonl', 'failed', 0, 0, 0, 0)
		on conflict (token) do update set state = 'failed', session = excluded.session, session_file = excluded.session_file`,
		string(mustClaimToken(g.t, xpRoot, claim.RoleImplementer)), xpRoot, string(claim.RoleImplementer))
	g.run(`insert into task_issue_custody (issue) values ($1) on conflict do nothing`, xpRoot)
	var team string
	if err := g.pool.QueryRow(g.t.Context(), `select team_run::text from task_issue_custody where issue = $1`, xpRoot).Scan(&team); err != nil {
		g.t.Fatal(err)
	}
	g.board.mu.Lock()
	defer g.board.mu.Unlock()
	g.board.tasks = []dispatch.WorkflowTaskSlot{{ID: task, Key: task, Role: string(claim.RoleRetro), Attempt: attempt, TeamRun: team, LaunchReady: true, ReadinessRevision: 1}}
	g.board.attempts = []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: task, TeamRun: team, Current: true,
		Definition: dispatch.WorkflowTask{ID: task, BlockID: task, Role: string(claim.RoleRetro), Repository: gcRepo}}}
}

// podEnd runs the pass over left pods two times on the root at its end, with every agent of it idle and every queued stop
// taken: while its retro stands in Dispatch's read, and again once it does not.
func (g *genRig) podEnd(retro string) string {
	g.t.Helper()
	if retro != "kept" {
		return "-"
	}
	var said bytes.Buffer
	log := g.w.log
	g.w.log = slog.New(slog.NewTextHandler(&said, &slog.HandlerOptions{Level: slog.LevelDebug}))
	defer func() { g.w.log = log }()
	pods := &releaseRuntime{Runtime: fake.NewRuntime(), sandboxName: "pod-of-the-root"}
	pods.ScriptIssuePod(xpRoot, releasedPodUID)
	g.w.idleStore, g.w.idleRuntime = g.w.bootStore, pods
	pass := func() string {
		g.run(`delete from outbox where issue = $1`, xpRoot)
		g.run(`update claims set activity_at = now(), activity_background = false, activity_kinds = '', state = case when state in ('queued', 'failed', 'exhausted') then state else 'idle' end where issue = $1`, xpRoot)
		g.w.closeLeftPods(g.t.Context())
		var suspends int
		if err := g.pool.QueryRow(g.t.Context(), `select count(*) from outbox where issue = $1 and kind = 'issue_suspend'`, xpRoot).Scan(&suspends); err != nil {
			g.t.Fatal(err)
		}
		if suspends > 0 {
			return "closed"
		}
		return "kept"
	}
	during := pass()
	g.board.mu.Lock()
	g.board.tasks, g.board.attempts = nil, nil
	g.board.mu.Unlock()
	said.Reset()
	after := pass()
	if after == "kept" {
		var phase, status string
		var lingers bool
		if err := g.pool.QueryRow(g.t.Context(), `select phase, status, linger_until is not null from issues where key = $1`, xpRoot).Scan(&phase, &status, &lingers); err != nil {
			g.t.Fatal(err)
		}
		after += fmt.Sprintf("(%s/%s/%t:%s)", phase, status, lingers, strings.Join(strings.Fields(said.String()), "_"))
	}
	return during + "+" + after
}

// retroEnd says what the root's stops sent the retro's agent and its pod: nothing means that both are kept.
func (g *genRig) retroEnd() string {
	g.t.Helper()
	if g.retro == "" {
		return "none"
	}
	rows, err := g.pool.Query(g.t.Context(), `select id, kind, payload from outbox where issue = $1 and kind in ('supervise', 'issue_suspend') order by id`, xpRoot)
	if err != nil {
		g.t.Fatal(err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		stop := record.OutboxRow{Issue: xpRoot}
		err := row.Scan(&stop.ID, &stop.Kind, &stop.Payload)
		return stop, err
	})
	if err != nil {
		g.t.Fatal(err)
	}
	var sent []string
	for _, row := range queued {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			g.t.Fatal(err)
		}
		request, ofAClaim := payload.(record.SuperviseRequest)
		if !ofAClaim {
			sent = append(sent, string(row.Kind))
			continue
		}
		named, err := request.ClaimOf("legion", xpRoot)
		if err != nil {
			g.t.Fatal(err)
		}
		if named == g.retro && request.Op != "start" {
			sent = append(sent, string(request.Op))
		}
	}
	if len(sent) == 0 {
		return "kept"
	}
	return strings.Join(sent, "+")
}

// forget leaves no row of the issue in any table that names an issue, as before Legion ever saw it.
func (g *genRig) forget(key string) {
	g.t.Helper()
	g.run(fmt.Sprintf(`do $$
declare at record; left_over bigint;
begin
	for round in 1..4 loop
		for at in select c.table_name as name from information_schema.columns c join information_schema.tables t using (table_schema, table_name)
			where c.table_schema = current_schema() and c.column_name = 'issue' and t.table_type = 'BASE TABLE' loop
			begin
				execute format('delete from %%I where issue = %%L', at.name, '%[1]s');
			exception when foreign_key_violation then null;
			end;
		end loop;
	end loop;
	for at in select c.table_name as name from information_schema.columns c join information_schema.tables t using (table_schema, table_name)
		where c.table_schema = current_schema() and c.column_name = 'issue' and t.table_type = 'BASE TABLE' loop
		execute format('select count(*) from %%I where issue = %%L', at.name, '%[1]s') into left_over;
		if left_over > 0 then raise exception '%% rows of %% are left in %%', left_over, '%[1]s', at.name; end if;
	end loop;
end $$`, key))
}

func (g *genRig) run(query string, args ...any) {
	g.t.Helper()
	if _, err := g.pool.Exec(g.t.Context(), query, args...); err != nil {
		g.t.Fatalf("%v: %s", err, strings.Join(strings.Fields(query), " "))
	}
}

func (g *genRig) show(state genState) {
	g.board.mu.Lock()
	defer g.board.mu.Unlock()
	root, above := g.board.issues[xpRoot], g.board.issues[genParent]
	root.status, root.parent, root.labeled, root.taskParent = state.status, state.parent, state.labeled, state.bound
	above.status, above.labeled = state.parentStatus, state.parentLabeled
	above.parent, above.taskParent = state.aboveParent, state.aboveBound
	g.state = state
}

func (g *genRig) tell(what string) {
	g.t.Helper()
	if !g.tells {
		return
	}
	got := readIssue(g.t, g.pool, xpRoot)
	if got == nil {
		fmt.Printf("PROBE|%s|%s|no record\n", g.t.Name(), what)
		return
	}
	fmt.Printf("PROBE|%s|%s|dispatch %s parent %q rev %d|record: phase %s status %s dispatch status %s parent %q cursor %d generation %d readmitted %d stop at %d by %q slot %t\n", g.t.Name(), what,
		g.state.status, g.state.parent, g.board.revision(xpRoot), got.Phase, got.Status, got.DispatchStatus, intake.ParentKey(got.Parent), got.LastDispatchSeq, got.Generation, got.ReadmittedSeq, got.StopSeq, got.StoppedBy, g.slotted())
}

func (g *genRig) store(events []genEvent) []intake.IssueHint {
	g.t.Helper()
	defer g.tell("stored in Dispatch")
	var hints []intake.IssueHint
	for _, event := range events {
		if event.kind == "" {
			g.show(event.after)
			continue
		}
		if event.asked {
			recordOwnWriteIn(g.t, g.pool, record.OwnWriteAsker{Issue: xpRoot, ReadingSeq: g.board.revision(xpRoot), Status: "todo",
				Requester: record.RequesterPerson, Person: gcPerson.ID, Operation: fmt.Sprintf("asked-at-%d", g.board.revision(xpRoot))})
		}
		if event.payload["by"] == xpRoot {
			event.payload["by_seq"] = g.board.revision(xpRoot)
		}
		if event.payload["by"] == genParent {
			event.payload["by_seq"] = g.board.revision(genParent)
		}
		g.show(event.after)
		hint := g.board.store(event.key, event.kind, event.actor, event.payload)
		changed, _ := event.payload["changed"].([]string)
		status, _ := event.payload["status"].(string)
		hint.ParentChanged = slices.Contains(changed, "parent")
		hint.Lifecycle = event.kind == "issue.updated" && (event.payload["legion_label_change"] == "removed" ||
			slices.Contains(changed, "status") && (dispatch.Parked(status) || status == "triage" || status == "todo"))
		hints = append(hints, hint)
		if event.key == xpRoot && slices.Contains(changed, "status") {
			g.moves = append(g.moves, hint.Revision)
		}
		if event.kind == intake.StopReachedEventType && event.key == xpRoot {
			g.notices = append(g.notices, intake.DispatchEventID(hint.Event))
		}
	}
	if late := g.lateKid; late != nil && len(events) > 0 {
		g.lateKid = nil
		late()
	}
	return hints
}

func (g *genRig) untaken() int {
	g.t.Helper()
	if len(g.notices) == 0 {
		return 0
	}
	taken, err := intake.Applied(g.t.Context(), g.pool, "dispatch", g.notices)
	if err != nil {
		g.t.Fatal(err)
	}
	left := 0
	for _, id := range g.notices {
		if !taken[id] {
			left++
		}
	}
	return left
}

func (g *genRig) approveParent() {
	g.t.Helper()
	approved := 1
	if err := store.Transact(pg.InClass(g.t.Context(), pg.ClassFacts), g.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutGate(ctx, tx, record.DesignGate{Issue: genParent, Step: record.DesignStepSpec, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26",
			LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true})
	}); err != nil {
		g.t.Fatal(err)
	}
}

func (g *genRig) settle() {
	g.t.Helper()
	defer g.watch()()
	for range 6 {
		(&gcRig{t: g.t, queue: g.queue}).settle()
		switch {
		case g.w.owesIssueReconcile():
			g.w.reconcileOwed(g.t.Context())
		case g.queue.owesRetry():
			g.queue.retry(g.t.Context())
		default:
			return
		}
	}
	(&gcRig{t: g.t, queue: g.queue}).settle()
}

func (g *genRig) deliver(hints ...intake.IssueHint) {
	g.t.Helper()
	g.owed = append(g.owed, hints...)
	for range 3 {
		var again []intake.IssueHint
		g.failing = nil
		for _, hint := range g.owed {
			done := make(chan error, 1)
			if !g.queue.offer(g.t.Context(), hint, func(err error) { done <- err }) {
				g.t.Fatalf("the issue worker refused event %d of %s", hint.Event, hint.Issue)
			}
			if err := <-done; err != nil {
				again, g.failing = append(again, hint), append(g.failing, fmt.Sprintf("%s event %d: %v", hint.Issue, hint.Revision, err))
			}
			g.settle()
			g.tell(fmt.Sprintf("after event %d of %s", hint.Revision, hint.Issue))
		}
		if g.owed = again; len(again) == 0 {
			return
		}
	}
}

// genMovesRoot says that a step moves the root's status.
func genMovesRoot(code string) bool {
	return strings.ContainsRune("PTIERVOX", rune(code[0])) || code == "UP" || code == "LT"
}

// genListsMoves says that a listing of this history can show two or more status moves of the root that
// the daemon has not read, as far as its order alone tells.
func genListsMoves(c genCase) bool {
	kind, which, _ := strings.Cut(c.order, ":")
	unread := 0
	switch kind {
	case "order", "admits", "late", "newest", "twice", "between":
		return false
	case "mode", "fail":
		letters, _, _ := strings.Cut(which, ":")
		for i, code := range c.codes {
			if genMovesRoot(code) {
				unread++
			}
			switch letters[min(i, len(letters)-1)] {
			case 'D', 'd':
				unread = 0
			case 'L', 'l', 'r', 'R', 'b', 'B':
				if unread >= 2 {
					return true
				}
				unread = 0
			}
		}
		return unread >= 2
	}
	for _, code := range c.codes {
		if genMovesRoot(code) {
			unread++
		}
	}
	return unread >= 2
}

// sees notes a listing that shows two or more status moves of a recorded root past its cursor.
func (g *genRig) sees() {
	g.t.Helper()
	recorded := readIssue(g.t, g.pool, xpRoot)
	if recorded == nil {
		return
	}
	unread := 0
	for _, at := range g.moves {
		if at > recorded.LastDispatchSeq {
			unread++
		}
	}
	g.unread = g.unread || unread >= 2
}

func (g *genRig) list(boot bool) {
	g.t.Helper()
	defer g.tell(fmt.Sprintf("after a listing, boot %t", boot))
	g.sees()
	rows, err := g.board.ListIssues(g.t.Context(), "LEGION", nil)
	if err != nil {
		g.t.Fatal(err)
	}
	stepped := boot && os.Getenv("GEN_CATCHUP") == "1"
	if stepped {
		g.w.caughtUp = nil
	}
	if stepped {
		if err := g.w.reconcileTaskAdmissionAtBoot(g.t.Context()); err != nil {
			g.broken = append(g.broken, fmt.Sprintf("boot: %v", err))
		}
	} else if err := g.w.reconcileReadTaskAdmission(g.t.Context(), rows, nil, boot, map[bool]func(string){false: g.w.wakeIssueReconcile}[boot]); err != nil {
		g.broken = append(g.broken, fmt.Sprintf("listing: %v", err))
	}
	if stepped {
		if err := g.w.catchUpAwaiting(g.t.Context()); err != nil {
			g.broken = append(g.broken, fmt.Sprintf("catch-up: %v", err))
		}
		if held := g.w.admission.CatchUpHeld(); len(held) > 0 {
			g.broken = append(g.broken, fmt.Sprintf("the boot still holds %v", held))
		}
	}
	g.settle()
}

func (g *genRig) rows(where string) {
	if os.Getenv("GEN_TRACE") == "" {
		return
	}
	rows, err := g.pool.Query(g.t.Context(), `delete from gentrace returning id, to_char(at at time zone 'UTC', 'HH24:MI:SS.US'), said`)
	if err != nil {
		g.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var at, said string
		if err := rows.Scan(&id, &at, &said); err != nil {
			g.t.Fatal(err)
		}
		g.t.Logf("TRACEROW %s %06d %s", at, id, said)
	}
	g.t.Logf("TRACE ---- %s", where)
}

func (g *genRig) restart() {
	g.t.Helper()
	g.rows("before the restart")
	defer g.rows("after the restart's first listing")
	queue, err := genQueue(newTaskIssueQueue, g.w, g.served)
	if err != nil {
		g.t.Fatal(err)
	}
	queue.life, queue.lifecycleHandlers = g.w.life, g.w.handlers
	g.w.taskIssues, g.queue = queue, queue
	g.list(true)
	if g.state.labeled && slices.Contains([]string{"todo", "in_progress", "testing", "retro"}, g.state.status) {
		g.deliver(intake.IssueHint{Issue: xpRoot, Revision: g.board.revision(xpRoot), Reload: true})
	}
}

func (g *genRig) admit() {
	g.t.Helper()
	defer g.tell("after an admission pass")
	g.passes++
	if _, err := g.w.applyOwedAdmissionPass(g.t.Context(), fmt.Sprintf("generated-%d", g.passes), intake.OwedPass{Since: time.Now()}); err != nil {
		g.broken = append(g.broken, fmt.Sprintf("admission: %v", err))
	}
	drainFixtureRank(g.t, g.pool, g.w.admission, g.served, g.w.handlers...)
	g.settle()
}

type genEnd struct {
	Ends, Tree, Phase, Status, DispatchStatus, StoppedBy, Parent, Told string
	Generation                                                         uint64
	ReadmittedSeq, StopSeq, Cursor                                     int64
	ClosedOnChecks, Lingers, Slotted, Fired                            bool
	Kept, Carried, Starts, AboveStarts, AboveNotices                   int
	Retro, Pod, While, Gate, Above, Below, Failing                     string
}

// writesInProgress says that the daemon queued its own move of the root from todo to in_progress and none
// of a later status, which its outbox takes to Dispatch before the first architect starts.
func (g *genRig) writesInProgress() bool {
	g.t.Helper()
	var status string
	if err := g.pool.QueryRow(g.t.Context(), `select coalesce((select payload->>'status' from outbox where issue = $1 and kind = 'dispatch_status' order by id desc limit 1), '')`,
		xpRoot).Scan(&status); err != nil {
		g.t.Fatal(err)
	}
	return status == "in_progress"
}

func (g *genRig) gate(got record.Issue) string {
	g.t.Helper()
	serving := got.Generation - 1
	if got.Readmitted() == nil {
		if g.row != "queued" || got.Phase != phase.Admitted {
			return "first run"
		}
		serving = 0
	}
	start := func() error {
		return g.w.checkArchitectProcessStart(g.t.Context(), supervise.Claim{Token: mustClaimToken(g.t, xpRoot, claim.RoleArchitect), Project: "legion", Tree: got.Tree, Issue: xpRoot,
			Role: claim.RoleArchitect, Generation: got.Generation, ServingGeneration: serving, State: supervise.StateLaunching})
	}
	err := start()
	if err != nil && g.writesInProgress() {
		g.board.setStatus(xpRoot, "in_progress")
		err = start()
		g.board.setStatus(xpRoot, g.state.status)
	}
	if err != nil {
		return "waits, " + strings.NewReplacer("|", "/", ":", ",", "}", ")", "{", "(").Replace(err.Error())
	}
	return "starts"
}

// heldAtEnd names the change after the readmission of a root that holds a slot, up to Dispatch's newest revision, which its start gate refuses.
func (g *genRig) heldAtEnd() string {
	g.t.Helper()
	got := readIssue(g.t, g.pool, xpRoot)
	if got == nil || !g.slotted() || got.ReadmittedSeq == 0 || !claim.IsTreeRoot(got.Key, got.Tree) {
		return ""
	}
	return genHeldBy(g, got.ReadmittedSeq)
}

func (g *genRig) end() genEnd {
	g.t.Helper()
	if readIssue(g.t, g.pool, xpRoot) == nil {
		return genEnd{Ends: "unrecorded", Failing: strings.Join(append(slices.Clone(g.failing), g.broken...), "; ")}
	}
	got := g.issue()
	end := genEnd{Tree: got.Tree, Phase: string(got.Phase), Status: got.Status, DispatchStatus: got.DispatchStatus, StoppedBy: got.StoppedBy, Parent: intake.ParentKey(got.Parent), Told: got.ToldParent,
		Generation: got.Generation, ReadmittedSeq: got.ReadmittedSeq, StopSeq: got.StopSeq, Cursor: got.LastDispatchSeq,
		ClosedOnChecks: got.ClosedOnChecksAt != nil, Lingers: got.Lingers(), Slotted: g.slotted(), Fired: g.served.fired, Failing: strings.Join(append(slices.Clone(g.failing), g.broken...), "; ")}
	if err := g.pool.QueryRow(g.t.Context(), `select (select count(*) from defects where issue = $1 and kind = 'check'),
		(select count(*) from defects where issue = $1 and kind = 'check' and carried_by = $2),
		(select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'),
		(select count(*) from outbox where issue = $3 and kind = 'supervise' and payload->>'op' = 'start'),
		(select count(*) from outbox where issue = $3 and kind = 'notice')`,
		xpRoot, got.Generation, genParent).Scan(&end.Kept, &end.Carried, &end.Starts, &end.AboveStarts, &end.AboveNotices); err != nil {
		g.t.Fatal(err)
	}
	if above := readIssue(g.t, g.pool, genParent); above != nil {
		end.Above = fmt.Sprintf("%s/%s/%s/%d", above.Phase, above.Status, above.StoppedBy, above.Generation)
	}
	if below := readIssue(g.t, g.pool, genBelow); below != nil {
		end.Below = fmt.Sprintf("%s/%s/%s/%d", below.Phase, below.Status, below.StoppedBy, below.Generation)
		if g.lateKidCame {
			var work string
			if err := g.pool.QueryRow(g.t.Context(), `select coalesce((select string_agg(distinct kind || coalesce('.' || (payload->>'op'), ''), '+') from outbox
				where issue = $1 and kind in ('supervise', 'issue_suspend') and coalesce(payload->>'op', '') <> 'start'), 'goes-on') || ',slot:' || exists(select 1 from slots where issue = $1)::text`, genBelow).Scan(&work); err != nil {
				g.t.Fatal(err)
			}
			end.Below += "/work:" + work
		}
	}
	switch {
	case !claim.IsTreeRoot(got.Key, got.Tree) && record.InWorkflow(got) && got.StoppedBy == "":
		end.Ends = "memberruns"
	case !claim.IsTreeRoot(got.Key, got.Tree) && !record.InWorkflow(got):
		end.Ends = "memberstopped"
	case record.InWorkflow(got) && end.Slotted && got.StoppedBy == "":
		end.Ends = "runs"
	case !end.Slotted && (!record.InWorkflow(got) || got.Phase == phase.Admitted && got.StoppedBy != ""):
		end.Ends = "stopped"
	default:
		end.Ends = "between"
	}
	end.Retro = g.retroEnd()
	if end.Ends == "runs" || end.Ends == "memberruns" && got.Phase == phase.Admitted && end.Starts > 0 {
		end.Gate = g.gate(got)
	}
	return end
}

func (g *genRig) play(letter byte, step []genEvent) (late []intake.IssueHint) {
	g.t.Helper()
	hints := g.store(step)
	switch letter {
	case 'd':
		g.deliver(hints...)
	case 'D':
		g.deliver(hints...)
		g.admit()
	case 'l':
		g.list(false)
	case 'L':
		g.list(false)
		g.admit()
	case 'b':
		g.list(false)
		g.deliver(hints...)
		g.admit()
	case 'B':
		g.list(false)
		g.admit()
		g.deliver(hints...)
		g.admit()
	case 'r':
		g.restart()
	case 'R':
		g.restart()
		g.deliver(hints...)
		g.admit()
	case 'q':
		return hints
	case 'x':
	default:
		g.t.Fatalf("no mode %q", letter)
	}
	return nil
}

func (g *genRig) read(order string, steps [][]genEvent) {
	g.t.Helper()
	all := func() []intake.IssueHint {
		var hints []intake.IssueHint
		for _, step := range steps {
			hints = append(hints, g.store(step)...)
		}
		return hints
	}
	kind, which, _ := strings.Cut(order, ":")
	switch kind {
	case "order":
		for _, step := range steps {
			g.deliver(g.store(step)...)
		}
	case "admits":
		for _, step := range steps {
			g.deliver(g.store(step)...)
			g.admit()
		}
	case "late":
		g.deliver(all()...)
	case "newest":
		hints := all()
		slices.Reverse(hints)
		g.deliver(hints...)
	case "listed":
		hints := all()
		g.list(false)
		g.deliver(hints...)
	case "listedpass":
		hints := all()
		g.list(false)
		g.admit()
		g.deliver(hints...)
	case "restart":
		hints := all()
		g.restart()
		g.deliver(hints...)
	case "between":
		for _, step := range steps {
			hints := g.store(step)
			g.list(false)
			g.deliver(hints...)
		}
	case "twice":
		hints := all()
		g.deliver(append(slices.Clone(hints), hints...)...)
	case "mode", "gap", "lost", "refuse", "spoilt", "hide0", "hide1", "hide2", "hide3":
		if kind == "refuse" {
			g.served.refuse()
		}
		if kind == "spoilt" {
			g.served.away("bad")
		}
		var late []intake.IssueHint
		for i, step := range steps {
			late = append(late, g.play(which[min(i, len(which)-1)], step)...)
			if os.Getenv("GEN_TRACE") != "" {
				g.t.Logf("TRACE step %d of %s: %+v", i, which, g.end())
			}
			if kind == "gap" && i == 1 || kind == "lost" && i == 0 || kind == fmt.Sprintf("hide%d", i) {
				g.served.hide(g.board.revision(xpRoot))
			}
		}
		g.deliver(late...)
	case "away403", "awaybad", "away503", "awaynone", "awaygone":
		for i, step := range steps {
			if i == len(steps)-1 {
				g.served.away(strings.TrimPrefix(kind, "away"))
			}
			g.play(which[min(i, len(which)-1)], step)
		}
		for range 2 {
			g.list(false)
			g.admit()
			g.deliver()
		}
		g.served.failing.Lock()
		unheard := g.served.unheard
		g.served.failing.Unlock()
		during := g.end()
		g.while = fmt.Sprintf("%s/gen%d/%d_reads_failed/%d_events_owed", during.Ends, during.Generation, unheard, len(g.owed))
		g.served.back()
		g.broken = nil
		g.deliver()
		g.admit()
		g.list(false)
		g.admit()
	case "fail":
		letters, point, _ := strings.Cut(which, ":")
		g.alone = true
		var late []intake.IssueHint
		for i, step := range steps {
			if i == len(steps)-1 {
				g.served.arm(point)
			}
			late = append(late, g.play(letters[min(i, len(letters)-1)], step)...)
		}
		g.deliver(late...)
		g.settle()
		g.served.arm("none")
	case "only":
		hints := all()
		if n, _ := strconv.Atoi(which); n < len(hints) {
			g.deliver(hints[n])
		}
	case "but":
		hints := all()
		if n, _ := strconv.Atoi(which); n < len(hints) {
			g.deliver(slices.Delete(slices.Clone(hints), n, n+1)...)
		}
	case "listings":
		all()
		for before := g.end(); ; {
			g.list(false)
			g.admit()
			g.deliver()
			after := g.end()
			if after == before {
				break
			}
			if g.rounds++; g.rounds > 12 {
				g.broken = append(g.broken, "listings do not settle")
				break
			}
			before = after
		}
	default:
		g.t.Fatalf("no order %q", order)
	}
}

func genFinish(g *genRig) genEnd {
	g.t.Helper()
	g.broken = nil
	if g.row == "queued" {
		g.run(`delete from slots where issue = $1`, genFiller)
		g.run(`delete from issues where key = $1`, genFiller)
		g.board.setStatus(genFiller, record.DoneStatus)
	}
	if g.alone {
		g.admit()
		g.settle()
		g.admit()
		return g.end()
	}
	g.list(false)
	g.admit()
	g.deliver()
	g.admit()
	return g.end()
}

type genCase struct {
	set, start, order string
	codes             []string
}

func genCases() []genCase {
	var cases []genCase
	seen := map[string]bool{}
	add := func(set, start string, orders []string, codes ...string) {
		if _, ok := genRuns(genBegins(start), codes); !ok {
			return
		}
		for _, order := range orders {
			key := start + " " + strings.Join(codes, ".") + " " + order
			if strings.HasPrefix(set, "kidway") || slices.Contains([]string{"deciding", "decidingabove", "kidfirst", "muststay", "noticehidden", "boundclosed", "retroendkid", "donekid", "grandkid", "parkedagain", "closedkid", "parentedit", "rootplain", "rootkid", "rootkidclose", "kidroot", "kidrootmore", "kidback", "kidstay", "kidout", "kidmore", "backagain", "heldrule", "queuedchild", "sessiontodo", "inorder", "gateopen", "onecut", "wayout", "plainrestart", "parklate", "hangs", "laststop", "closeagain", "retroends", "retrolists", "checkparked", "stuckcheck", "trace", "firstlabel", "labelfirst", "rootnotice", "listedtodo", "listedfree", "gap", "gaplink", "gapagain", "gapverify", "gaptodo", "gapstop", "gapback", "plain", "gapasked", "gapclosed", "gapguard", "gapguard2", "boundplain", "retrokept", "relabel", "hiddenclose", "hiddenread", "away", "spoilt", "refused", "ownsession"}, set) {
				key = set + " " + key
			}
			if !seen[key] {
				seen[key] = true
				cases = append(cases, genCase{set: set, start: start, order: order, codes: slices.Clone(codes)})
			}
		}
	}
	var unseen []string
	for _, x := range "DqxrL" {
		for _, y := range "DqxrL" {
			unseen = append(unseen, "mode:"+string(x)+string(y))
			for _, z := range "DqxrL" {
				unseen = append(unseen, "mode:"+string(x)+string(y)+string(z))
			}
		}
	}
	for _, above := range []string{"Nb", "Nl", "Nc"} {
		orders := append([]string{"order", "admits", "late", "newest", "listed", "listedpass", "restart", "between", "twice"}, unseen...)
		add("unseen", "unseen/queued", orders, above, "Ll", "LT")
		add("unseen", "unseen/queued", orders, "Ll", above, "LT")
		add("unseen", "unseen/queued", orders, "Ll", "LT")
		add("unseen", "unseen/queued", orders, "LT")
		add("unseen", "unseenlinked/queued", orders, above, "LT")
		add("unseenstop", "unseenlinked/queued", orders, "LT", above)
		add("unseenstop", "unseen/queued", orders, "Ll", "LT", above)
		add("unseenstop", "unseen/queued", orders, "LT", "Ll", above)
		for _, stop := range []string{"P", "U", "X"} {
			add("unseenstop", "unseen/queued", orders, "LT", stop)
			add("unseenstop", "unseenlinked/queued", orders, "LT", stop)
			add("unseenstop", "unseen/queued", orders, above, "Ll", "LT", stop)
			add("unseenstop", "unseenlinked/queued", orders, above, "LT", stop)
		}
	}
	missed := []string{"mode:DxD", "mode:DxL", "mode:xxD", "mode:Dqd", "mode:DqD", "mode:DDD"}
	for _, start := range []string{"free", "own", "linked", "bound", "foreign", "foreignbound"} {
		for _, x := range []string{"P", "Pi", "Ps", "Pc", "O", "V", "U", "Nb", "Nx"} {
			for _, y := range []string{"T", "Ta", "LT", "Tc", "Ts"} {
				for _, edit := range []string{"Ln", "Ll", "Lx", "Li", "Lc", "Lb"} {
					add("missed", start, missed, x, y, edit)
				}
			}
		}
	}
	steps := []string{"P", "Pi", "Pg", "Ps", "Pc", "T", "Tc", "Ts", "Tt", "Tp", "Ta", "I", "Is", "Id", "E", "R", "U", "Uc", "L", "Ls", "UP", "LT", "V", "O", "X", "F", "Fr", "B", "C", "Nb", "Nl", "Nc", "Nh", "Nt"}
	few := []string{"P", "Ps", "Pi", "T", "Tc", "Ts", "U", "L", "V", "O", "Is", "B", "F"}
	common := []string{"order", "late", "listed", "listings"}
	rare := []string{"newest", "listedpass", "restart", "between", "twice", "admits", "only:0", "only:1", "only:2", "but:0", "but:1", "but:2"}
	variants := func(set string, orders []string, before []string, last string) {
		n := len(before)
		put := func(edit string, at int) []string {
			return slices.Insert(slices.Clone(append(slices.Clone(before), last)), at, edit)
		}
		add(set, "free", orders, put("Ln", 1)...)
		for at := 0; at <= n+1; at++ {
			add(set, "own", orders, put("Ll", at)...)
		}
		add(set, "linked", orders, put("Ln", 1)...)
		add(set, "linked", orders, put("Li", 1)...)
		add(set, "own", orders, put("Li", 1)...)
		add(set, "own", orders, put("Lb", 1)...)
		add(set, "bound", orders, append(slices.Clone(before), last)...)
		add(set, "bound", orders, append(append(slices.Clone(before), last), "Qe")...)
		add(set, "bound", orders, put("Ln", 1)...)
		add(set, "linked", orders, put("Qb", 1)...)
		add(set, "linked", orders, slices.Concat([]string{"Ln"}, before, []string{"Ll", last})...)
		add(set, "own", orders, slices.Concat([]string{"Ll"}, before, []string{"Ln", last})...)
		add(set, "own", orders, slices.Concat([]string{"Ll"}, before, []string{last, "Ln"})...)
		add(set, "own", orders, slices.Concat([]string{"Lc"}, before, []string{last})...)
	}
	minor := []string{"Uc", "Ls", "Fr", "C", "E", "R", "Id", "Tt", "I", "O", "Pc"}
	for _, x := range steps {
		for _, y := range steps {
			if !slices.Contains(minor, x) || !slices.Contains(minor, y) {
				variants("pairs", common, []string{x}, y)
			}
		}
	}
	for _, x := range few {
		for _, y := range few {
			for _, z := range []string{"T", "P", "V"} {
				put := []string{x, y, z}
				add("triples", "free", common[1:], slices.Insert(slices.Clone(put), 1, "Ln")...)
				for at := range 4 {
					add("triples", "own", common[1:], slices.Insert(slices.Clone(put), at, "Ll")...)
				}
				add("triples", "linked", common[1:], slices.Insert(slices.Clone(put), 2, "Ln")...)
				add("triples", "bound", common[1:], put...)
			}
		}
	}
	for _, x := range few {
		for _, y := range []string{"T", "P", "V", "Ts", "U"} {
			variants("orders", rare, []string{x}, y)
		}
	}
	modes := func(n int, of string) []string {
		out := []string{""}
		for range n {
			var next []string
			for _, head := range out {
				for _, mode := range of {
					next = append(next, head+string(mode))
				}
			}
			out = next
		}
		for i := range out {
			out[i] = "mode:" + out[i]
		}
		return out
	}
	some := []string{"P", "Ps", "T", "Ts", "Tc", "Ta", "V", "O", "I", "Is", "U", "L", "LT", "B", "Nb"}
	three, four := modes(3, "DLxq"), modes(4, "DLx")
	for _, x := range some {
		for _, y := range some {
			add("modes", "free", three, x, "Ln", y)
			add("modes", "own", three, x, "Ll", y)
			add("modes", "own", three, x, y, "Ll")
			add("modes", "linked", three, x, "Ln", y)
			add("modes", "bound", modes(2, "DLxq"), x, y)
			for _, z := range some {
				if !strings.HasPrefix(x+y+z, "T") && !strings.Contains(y+z, "T") {
					continue
				}
				add("modes3", "free", three, x, y, z)
				add("modes3", "linked", three, x, y, z)
				add("modes3", "bound", modes(3, "DLx"), x, y, z)
				if len(x+y+z) <= 4 {
					add("modes3", "own", four, x, "Ll", y, z)
				}
			}
		}
	}
	for _, x := range []string{"P", "Ps", "V"} {
		for _, y := range []string{"T", "Ta"} {
			for _, z := range []string{"P", "O", "V", "X", "U"} {
				for _, last := range []string{"T", "Tc", "Ts", "Ta"} {
					add("modes4", "free", four, x, y, z, last)
					add("modes4", "linked", four, x, y, z, last)
				}
			}
		}
	}
	every := slices.Concat(common, rare)
	for _, x := range []string{"P", "Pi", "Ps", "Pc", "O", "V", "U", "I", "Nx"} {
		for _, y := range []string{"T", "Ta", "Tc", "Ts", "P", "V"} {
			for _, start := range []string{"foreign", "foreignbound", "linked"} {
				add("foreign", start, every, x, "Ln", y)
				add("foreign", start, every, x, y, "Ln")
				add("foreign", start, every, "Ln", x, y)
				add("foreign", start, three, x, "Ln", y)
				add("foreign", start, three, x, y, "Ln")
				if start == "foreignbound" || !slices.Contains([]string{"P", "Ps", "O", "V"}, x) || y != "T" && y != "Ta" {
					continue
				}
				for _, z := range []string{"I", "P", "O", "T"} {
					add("foreign", start, four, x, "Ln", y, z)
				}
			}
			add("foreign", "linked", every, x, "Lx", y)
			add("foreign", "own", every, x, "Lx", y)
			add("foreign", "own", every, "Lx", x, "Ln", y)
			add("foreign", "own", four, "Lx", x, "Ln", y)
			add("foreign", "foreign", every, x, y)
			add("foreign", "foreignbound", every, x, y)
			add("foreign", "foreign", every, x, "Ll", y)
			add("foreign", "foreign", three, x, "Ll", y)
			add("foreign", "linked", three, x, "Lx", y)
			add("foreign", "own", three, x, "Lx", y)
		}
	}
	two := modes(2, "DLxqr")
	for _, start := range []string{"free", "own", "linked", "bound", "foreign"} {
		for _, x := range []string{"P", "Pi", "Ps", "Pc", "U", "Uc", "V", "O", "X", "Nb", "Nl", "Nc", "Nx", "I", "Is", "Ll", "Ln", "Lx", "Qb", "C"} {
			add("queued", start+"/queued", append([]string{"order", "listings", "restart"}, modes(1, "DLxqr")...), x)
			add("attodo", start, append([]string{"listings"}, two...), "T", x)
			for _, y := range []string{"T", "Ta", "Tc", "Ts", "P", "LT", "Nb", "Nc", "Ln", "Ll"} {
				add("queued", start+"/queued", append(slices.Clone(every), two...), x, y)
				add("attodo", start, append(slices.Clone(every), three...), "T", x, y)
			}
		}
	}
	short := modes(3, "DLx")
	for _, start := range []string{"own", "linked", "foreign"} {
		for _, a := range []string{"Ll", "Li", "Lx", "Ln", "Lc"} {
			for _, b := range []string{"Ll", "Li", "Lx", "Ln", "Lc"} {
				if a == b {
					continue
				}
				add("parents", start, append(slices.Clone(every), two...), a, b)
				for _, x := range []string{"P", "T", "V", "Nb"} {
					add("parents", start, append(slices.Clone(common), short...), x, a, b)
					add("parents", start, append(slices.Clone(common), short...), a, x, b)
					add("parents", start, append(slices.Clone(common), short...), a, b, x)
				}
				add("parents", start, four, "P", a, b, "T")
				add("parents", start, four, a, "P", b, "T")
			}
		}
	}
	for _, start := range []string{"bound", "foreignbound", "linked", "own"} {
		var bind []string
		switch start {
		case "linked":
			bind = []string{"Qb"}
		case "own":
			bind = []string{"Lb"}
		}
		for _, first := range []string{"V", "O"} {
			for _, x := range []string{"P", "Ps", "T", "Ts", "Tc", "Ta", "I", "Is", "F", "U", "Qe", "Ln"} {
				for _, again := range []string{"O", "X", "V"} {
					put := append(slices.Clone(bind), first, x, again)
					add("bclose", start, append(slices.Clone(every), short...), put...)
					for _, last := range []string{"T", "Ta", "Tc", "Ts", "P", "Ln", "Qe"} {
						add("bclose", start, slices.Concat(common, []string{"restart", "listedpass", "newest", "between", "twice", "admits", "mode:DxL", "mode:xDL", "mode:DLD", "mode:xxL"}), append(slices.Clone(put), last)...)
					}
				}
			}
		}
		for _, x := range []string{"T", "Ta", "Tc", "Ts", "P", "Qe", "Ln"} {
			add("bclose", start, append(slices.Clone(every), two...), append(slices.Clone(bind), "O", x)...)
			add("bclose", start, append(slices.Clone(every), two...), append(slices.Clone(bind), "V", x)...)
		}
	}
	for _, start := range []string{"own", "linked", "foreign"} {
		for _, x := range []string{"V", "P", "O"} {
			for _, y := range []string{"T", "Tc", "Ta"} {
				for _, edit := range []string{"Ll", "Ln", "Lx", "Li"} {
					for _, lost := range modes(3, "Dqx") {
						add("heal", start, []string{lost + "D", lost + "L"}, x, y, edit, "Id")
						add("heal", start, []string{lost + "D", lost + "L"}, x, edit, y, "Id")
					}
				}
			}
		}
	}
	points := []string{"none", "p1", "p2", "p3", "p4", "a1", "a2", "s1", "s2", "s3", "i1", "i2", "e1"}
	failed := func(first, last string) (orders []string) {
		for _, a := range first {
			for _, b := range last {
				for _, point := range points {
					orders = append(orders, fmt.Sprintf("fail:%c%c:%s", a, b, point))
				}
			}
		}
		return orders
	}
	for _, start := range []string{"free", "own", "linked", "bound", "foreign"} {
		for _, x := range []string{"P", "Ps", "V", "O", "U", "T", "Nb", "Nx"} {
			for _, y := range []string{"T", "Ta", "P", "O", "V", "U"} {
				add("fails", start, failed("Dx", "LDr"), x, y)
				switch start {
				case "own":
					add("fails", start, failed("Dx", "LD"), "Ll", x, y)
				case "linked", "foreign":
					add("fails", start, failed("Dx", "LD"), "Ln", x, y)
				case "bound":
					add("fails", start, failed("Dx", "LD"), "Qe", x, y)
				}
				if x == "V" || x == "O" {
					for _, z := range []string{"O", "V", "T"} {
						if y != z {
							add("fails", start, failed("Dx", "L"), x, y, z)
						}
					}
				}
			}
		}
		for _, x := range []string{"P", "V", "O", "T", "U", "Ln", "Ll", "Lx", "Qb"} {
			add("fails", start, failed("D", "LDr"), x)
		}
	}
	leaves := []string{"Ln", "Lx", "Li", "Lf"}
	for _, start := range []string{"member", "loose"} {
		alone := []string{"P", "Pi", "Ps", "Pc", "T", "Ta", "Tc", "Ts", "Tt", "Tp", "LT", "UP", "U", "Uc", "L", "Ls", "V", "O", "X", "F", "Nb", "Nl", "Nc", "Nt", "I", "Id", "Is", "C", "E", "R", "Ll", "Lb", "Qb", "Qe"}
		pair := append(slices.Clone(common), "admits", "restart", "between", "mode:DD", "mode:DL", "mode:LD", "mode:Dr", "mode:rD", "mode:xD", "mode:qD", "mode:xr")
		for _, x := range alone {
			add("stays", start, append(slices.Clone(every), two...), x)
			for _, y := range alone {
				add("stays", start, pair, x, y)
			}
		}
		some := []string{"P", "Ps", "T", "Ta", "Ts", "V", "O", "U", "L", "Nb", "Nc", "Nt", "C"}
		for _, x := range some {
			for _, y := range some {
				for _, z := range some {
					add("stays3", start, append(slices.Clone(common), "admits", "restart", "between"), x, y, z)
				}
			}
		}
	}
	for _, off := range []string{"U", "Uc"} {
		for _, on := range []string{"L", "LT"} {
			for _, tail := range [][]string{{}, {"C"}, {"C", "C"}, {"C", "C", "C"}} {
				for _, start := range []string{"member", "loose"} {
					for _, leave := range []string{"Ln", "Lf"} {
						add("leftwait", start, []string{"order", "mode:dxxD", "mode:dxxL", "mode:dxxr", "mode:dxxDL", "mode:dxxDr", "mode:dxxDLD", "mode:dxxDrD", "mode:DxxDL"}, append([]string{leave, off, on}, tail...)...)
					}
				}
				for _, start := range []string{"own", "linked", "own/queued", "linked/queued"} {
					add("leftwait", start, []string{"order", "mode:xxD", "mode:xxL", "mode:xxDL", "mode:xxDr", "mode:xxDLD"}, append([]string{off, on}, tail...)...)
					add("leftwait", start, []string{"order", "mode:DDxxD", "mode:DDxxL", "mode:DDxxDL", "mode:DDxxDr", "mode:DDxxDLD", "mode:dxxxDL"}, append([]string{"P", "T", off, on}, tail...)...)
				}
			}
		}
	}
	for _, start := range []string{"own", "free", "linked", "foreign", "bound", "own/queued", "free/queued", "linked/queued", "foreign/queued", "bound/queued", "member", "loose"} {
		orders := append([]string{"order", "admits", "late", "newest", "listed", "listedpass", "restart", "between", "listings", "twice"}, modes(2, "DLxqr")...)
		for _, off := range []string{"U", "Uc", "UP"} {
			for _, back := range [][]string{{"LT"}, {"L", "T"}, {"L", "Ta"}, {"Ta", "L"}, {"T", "L"}, {"P", "LT"}, {"P", "L", "T"}, {"P", "T", "L"}, {"L", "P", "T"}} {
				add("labeltodo", start, orders, append([]string{off}, back...)...)
			}
			for _, x := range []string{"Ll", "Ln", "Nb", "C"} {
				add("labeltodo", start, orders, x, off, "LT")
				add("labeltodo", start, orders, off, x, "LT")
				add("labeltodo", start, orders, off, "LT", x)
				if x == "Ll" || x == "Ln" {
					add("labeltodo", start, []string{"order", "restart", "listings", "mode:DL", "mode:Dr", "mode:DLD", "mode:DrD", "mode:DD"}, x, off)
				}
			}
		}
	}
	parkoff := []string{"order", "admits", "between", "late", "listings", "restart", "mode:dddd", "mode:ddDD", "mode:DDDD", "mode:ddLL", "mode:ddrr", "mode:ddxD"}
	then := [][]string{{}, {"T"}, {"Ta"}, {"LT"}, {"L"}, {"L", "T"}, {"T", "L"}, {"V"}, {"C"}, {"UP"}}
	for _, start := range []string{"own/queued", "free/queued", "linked/queued", "foreign/queued", "own", "linked", "bound"} {
		for _, x := range then {
			add("parkoff", start, parkoff, append([]string{"UP"}, x...)...)
			add("parkoff", start, parkoff, append([]string{"P", "T", "UP"}, x...)...)
			add("parkoff", start, parkoff, append([]string{"C", "UP"}, x...)...)
		}
	}
	for _, start := range []string{"member", "loose"} {
		for _, leave := range [][]string{{"Ln"}, {"Lf"}, {"Nb", "T"}, {"Nc", "Ta"}, {"Nb", "Ps", "T"}, {"X", "Nc", "T"}, {"T", "Ln"}} {
			for _, x := range then {
				add("parkoff", start, parkoff, append(append(slices.Clone(leave), "UP"), x...)...)
			}
		}
	}
	for _, start := range []string{"member", "loose"} {
		orders := []string{"order", "admits", "between", "late", "listings", "restart", "mode:dddd", "mode:dddD", "mode:ddDD", "mode:dDDD", "mode:DDDD", "mode:ddLL", "mode:ddrr", "mode:ddxD", "mode:dxxD"}
		for _, leave := range []string{"Ln", "Lf"} {
			for _, off := range []string{"U", "Uc"} {
				add("leftlabel", start, orders, leave, off)
				for _, x := range []string{"L", "LT", "T", "C", "P", "V", "O", "Nb"} {
					add("leftlabel", start, orders, leave, off, x)
					for _, y := range []string{"L", "LT", "T", "Ta", "C"} {
						add("leftlabel", start, orders, leave, off, x, y)
					}
				}
			}
		}
	}
	for _, start := range []string{"free", "own", "linked", "bound", "foreign", "foreignbound", "free/queued", "own/queued", "linked/queued", "bound/queued", "foreign/queued", "member", "loose"} {
		threes := []string{"mode:DDD", "mode:DDL", "mode:DLD", "mode:LDD", "mode:LLL", "mode:xDD", "mode:xxD", "mode:DxD", "mode:qDD", "mode:DqD", "mode:DDr", "mode:Drr", "mode:rrr", "mode:xLD", "mode:DLL", "mode:xxL"}
		for _, off := range []string{"U", "Uc"} {
			for _, on := range []string{"L", "Ls"} {
				add("labelback", start, append(slices.Clone(every), two...), off, on)
				for _, x := range []string{"C", "E", "R", "P", "Ps", "T", "Nb", "Nc", "Ll", "Ln", "Id"} {
					orders := append([]string{"order", "admits", "late", "newest", "listed", "listings", "restart", "between"}, threes...)
					add("labelback", start, orders, x, off, on)
					add("labelback", start, orders, off, x, on)
					add("labelback", start, orders, off, on, x)
				}
				add("labelback", start, []string{"order", "listings", "restart", "between", "mode:DDDD", "mode:LLLL", "mode:xxxL", "mode:DDxx", "mode:xxDD"}, off, on, off, on)
			}
		}
	}
	for _, start := range []string{"free", "own", "linked", "bound", "foreign", "foreignbound", "own/queued", "linked/queued", "member", "loose"} {
		for _, end := range []string{"V", "O", "X"} {
			for _, off := range []string{"U", "Uc"} {
				for _, back := range []string{"T", "Ta", "Tc", "Ts", "Tt", "L", "LT"} {
					orders := append(slices.Clone(every), "mode:DDD", "mode:DDL", "mode:DLD", "mode:LDD", "mode:LLL", "mode:DqD", "mode:qDD", "mode:DxD", "mode:xDD", "mode:DDr", "mode:Drr", "mode:rrr")
					add("closedoff", start, orders, end, off, back)
					add("closedoff", start, orders, end, off, back, "L")
				}
			}
		}
	}
	for _, start := range []string{"member", "loose"} {
		for _, leave := range leaves {
			add("members", start, append(slices.Clone(every), two...), leave)
			for _, x := range []string{"P", "Ps", "Pc", "T", "Ta", "Tc", "Ts", "U", "V", "O", "X", "Nb", "Nc", "Id", "Is", "C", "E", "Ll", "Lb"} {
				add("members", start, append(slices.Clone(every), two...), leave, x)
				add("members", start, append(slices.Clone(every), two...), x, leave)
			}
			fewer := []string{"P", "Ps", "T", "Ta", "V", "O", "U", "Nb", "Ll", "Lb", "C"}
			for _, x := range fewer {
				for _, y := range fewer {
					orders := append(slices.Clone(common), "admits", "restart", "between")
					add("members", start, orders, leave, x, y)
					add("members", start, orders, x, leave, y)
					add("members", start, orders, x, y, leave)
				}
			}
			if leave != "Ln" && leave != "Lf" {
				continue
			}
			add("memberfails", start, failed("Dx", "LDr"), leave)
			for _, x := range []string{"P", "Ps", "T", "U", "V", "O", "C", "Nb"} {
				add("memberfails", start, failed("Dx", "LDr"), leave, x)
				add("memberfails", start, failed("Dx", "LDr"), x, leave)
			}
		}
	}
	for _, start := range []string{"member/queued", "loose/queued"} {
		for _, codes := range [][]string{{"U"}, {"Uc"}, {"UP"}, {"P"}, {"U", "L"}, {"U", "C"}, {"C", "U"}, {"UP", "LT"}, {"P", "T"}, {"Ln", "U"}, {"U", "Ln"}, {"Nb"}} {
			add("queuedchild", start, []string{"order", "admits", "late", "listed", "listings", "restart", "mode:D", "mode:L", "mode:r", "mode:x", "mode:DL", "mode:Dr", "mode:LD", "mode:xL"}, codes...)
		}
	}
	for _, start := range []string{"free", "own", "linked", "bound", "foreign", "own/queued", "linked/queued", "bound/queued"} {
		for _, off := range []string{"P", "Ps", "O", "V", "U"} {
			for _, back := range [][]string{{"T"}, {"Tc"}, {"LT"}, {"L", "P", "T"}} {
				for _, then := range [][]string{{"U", "L"}, {"Uc", "L"}, {"UP", "L"}, {"P"}, {"Ps"}, {"Nb"}, {"O"}, {"V"}, {"Ps", "Ta"}, {"U", "L", "C"}, {"P", "C"}} {
					codes := slices.Concat([]string{off}, back, then)
					orders := []string{"order", "late", "listed", "listedpass", "listings", "restart", "mode:" + strings.Repeat("x", len(codes)-1) + "L", "mode:D" + strings.Repeat("x", len(codes)-1), "mode:L" + strings.Repeat("x", len(codes)-1),
						"mode:D" + strings.Repeat("x", len(codes)-2) + "L", "mode:D" + strings.Repeat("x", len(codes)-2) + "r"}
					add("heldrule", start, orders, codes...)
				}
			}
		}
	}
	for _, start := range []string{"own", "linked", "bound", "foreign", "own/queued", "linked/queued"} {
		for _, back := range [][]string{{"P", "T"}, {"U", "LT"}, {"O", "T"}, {"V", "T"}, {"T"}} {
			for _, stop := range []string{"O", "X", "V"} {
				for _, then := range [][]string{{"I"}, {"Is"}, {"I", "C"}, {"I", "T"}, {"Is", "T"}, {"I", "P", "T"}} {
					codes := slices.Concat(back, []string{stop}, then)
					n := len(codes)
					add("heldrule", start, []string{"order", "late", "newest", "listed", "listedpass", "listings", "restart", "mode:" + strings.Repeat("x", n-1) + "L",
						"mode:" + strings.Repeat("D", n-2) + "xD", "mode:" + strings.Repeat("D", n-2) + "xL", "mode:" + strings.Repeat("D", n-2) + "qD", "mode:" + strings.Repeat("D", n-2) + "xr"}, codes...)
				}
			}
			for _, above := range []string{"Nb", "Nl", "Nc"} {
				codes := append(slices.Clone(back), above)
				n := len(codes)
				add("heldrule", start, []string{"order", "late", "newest", "listings", "restart", "mode:" + strings.Repeat("D", n-2) + "qD", "mode:" + strings.Repeat("D", n-2) + "xD", "mode:" + strings.Repeat("D", n-2) + "xL", "mode:" + strings.Repeat("L", n-2) + "qD"}, codes...)
			}
		}
	}
	for _, start := range []string{"own", "linked", "bound", "foreign"} {
		for _, off := range []string{"P", "Ps"} {
			for _, closes := range []string{"O", "X"} {
				for _, edit := range [][]string{nil, {"C"}, {"Ll"}, {"Ln"}, {"Qb"}} {
					for _, by := range []string{"Ts", "Tc"} {
						codes := slices.Concat([]string{off, "T", closes}, edit, []string{by})
						n := len(codes) - 2
						add("sessiontodo", start, []string{"order", "late", "newest", "listed", "listings", "restart", "mode:D" + strings.Repeat("x", n) + "D", "mode:D" + strings.Repeat("x", n) + "L",
							"mode:D" + strings.Repeat("q", n) + "D", "mode:DD" + strings.Repeat("x", n-1) + "D"}, codes...)
					}
				}
			}
		}
	}
	labelOrders := append([]string{"order", "admits", "late", "newest", "listed", "listedpass", "restart", "between", "twice"}, unseen...)
	for _, closes := range []string{"Nc", "No", "Nv", "Nb", "Nl"} {
		add("firstlabel", "unseenlinked/queued", labelOrders, "T", closes, "L")
		add("firstlabel", "unseenlinked/queued", labelOrders, closes, "T", "L")
		add("firstlabel", "unseenlinked/queued", labelOrders, "T", "Qb", closes, "L")
		add("firstlabel", "unseen/queued", labelOrders, "T", "Ll", closes, "L")
		add("firstlabel", "unseen/queued", labelOrders, "T", closes, "Ll", "L")
	}
	firstOrders := []string{"order", "admits", "late", "newest", "listed", "listedpass", "restart", "between", "twice", "listings"}
	for _, x := range "DqxrLbB" {
		for _, y := range "DqxrLbB" {
			firstOrders = append(firstOrders, "mode:"+string(x)+string(y))
			for _, z := range "DqxrLbB" {
				firstOrders = append(firstOrders, "mode:"+string(x)+string(y)+string(z))
			}
		}
	}
	for _, start := range []string{"unseen/queued", "unseenlinked/queued"} {
		for _, codes := range [][]string{{"L", "T"}, {"P", "L", "T"}, {"L", "P", "T"}, {"L", "C", "T"}, {"L", "T", "C"}, {"P", "L", "C", "T"}, {"P", "L", "T", "C"},
			{"L", "T", "P", "T"}, {"L", "Ts"}, {"L", "Tc"}, {"P", "L", "Ts"}, {"P", "L", "Tc"}, {"P", "L", "Ll", "T"}, {"P", "L", "Nb", "T"}, {"P", "L", "T", "P"}} {
			add("labelfirst", start, firstOrders, codes...)
		}
	}
	for _, start := range []string{"own", "linked", "bound", "foreign"} {
		for _, closes := range []string{"O", "X"} {
			for _, codes := range [][]string{{closes, "Tw"}, {closes, "C", "Tw"}, {closes, "Tw", "C"}, {"P", "T", closes, "Tw"}} {
				n := len(codes) - 1
				add("ownsession", start, []string{"order", "late", "newest", "listed", "listedpass", "listings", "restart", "twice", "mode:" + strings.Repeat("D", n) + "L", "mode:" + strings.Repeat("D", n) + "xL",
					"mode:" + strings.Repeat("D", n) + "b", "mode:" + strings.Repeat("D", n) + "r"}, codes...)
			}
		}
	}
	noticeOrders := []string{"order", "admits", "late", "newest", "listed", "listedpass", "restart", "between", "twice", "listings"}
	for _, x := range "DqxrLbB" {
		for _, y := range "DqxrLbB" {
			noticeOrders = append(noticeOrders, "mode:D"+string(x)+string(y), "mode:D"+string(x)+string(x)+string(y), "mode:"+string(x)+string(x)+string(y))
		}
	}
	kidOrders := []string{"order", "late", "listed", "listings", "restart", "between"}
	for _, mode := range []string{"DLx", "BBx", "DBx", "bbx", "Dbx", "LLx", "DDx", "Dxx", "xxx", "xxL", "DxL", "DxD", "xxD", "rrx"} {
		kidOrders = append(kidOrders, "mode:"+mode)
	}
	kidAdd := func(set, start string, parts ...string) {
		codes := strings.FieldsFunc(strings.Join(parts, "."), func(r rune) bool { return r == '.' })
		if _, ok := genRuns(genBegins(start), codes); ok {
			add(set, start, kidOrders, codes...)
		}
	}
	for _, start := range []string{"member", "loose", "linked/queued", "bound/queued"} {
		for _, stop := range []string{"Nb", "Nl", "Nc", "No", "Nv"} {
			for _, before := range []string{"", "P.T", "O.T", "V.T"} {
				for _, after := range []string{"", "T", "P.T", "O.T", "V.T", "P", "O", "V"} {
					kidAdd("kidback", start, before, stop, after, "Nr")
					kidAdd("kidstay", start, before, stop, after)
				}
			}
			for _, before := range []string{"P", "Ps", "Pc", "Pi", "O", "V", "T.P", "T.O"} {
				for _, after := range []string{"", "T", "Ta", "Td", "Ts", "Tt", "Tc", "Ts.P.T", "C"} {
					kidAdd("kidout", start, before, stop, after)
					kidAdd("kidout", start, before, stop, after, "Nr")
				}
			}
			for _, before := range []string{"", "P", "O", "V", "P.T", "O.T", "V.T", "U", "U.LT", "U.O.T", "Ps.T"} {
				for _, after := range []string{"", "T", "P.T", "O.T", "V.T", "P", "O", "V", "Ta", "P.Ta", "O.Ta", "Ts", "Tc", "I", "U.LT", "C.T", "T.C"} {
					for _, last := range []string{"", "T", "P.T", "C"} {
						kidAdd("kidmore", start, before, stop, after, "Nr", last)
					}
				}
			}
		}
	}
	rootOrders := slices.Clone(kidOrders)
	for _, x := range "DLxrb" {
		for _, y := range "DLxrb" {
			rootOrders = append(rootOrders, "mode:"+string(x)+string(y))
		}
	}
	for _, start := range []string{"linked", "linked/queued", "bound", "bound/queued", "member", "loose"} {
		for _, stop := range []string{"Nb", "Nl", "Nc"} {
			for _, before := range []string{"", "I", "P.T.Id"} {
				for _, todo := range []string{"Tc", "Ts", "Td", "Ta", "T"} {
					for _, last := range []string{"", "Nr", "C"} {
						set := "kidroot"
						if stop != "Nb" || before == "P.T.Id" || last == "C" {
							set = "kidrootmore"
						}
						codes := strings.FieldsFunc(strings.Join([]string{before, stop, todo, last}, "."), func(r rune) bool { return r == '.' })
						if _, ok := genRuns(genBegins(start), codes); ok {
							add(set, start, rootOrders, codes...)
						}
					}
				}
			}
		}
	}
	for _, start := range []string{"bound/queued", "linked/queued", "member", "loose"} {
		base, row, _ := strings.Cut(start, "/")
		if row != "" {
			row = "/" + row
		}
		for _, above := range []string{"", "@linked", "@bound"} {
			child := base + above + row
			for _, codes := range []string{"I.Nb.T.Nr", "I.Nb.Ta.Nr", "I.Nb.T", "P.T.I.Nb.T.Nr", "O.T.I.Nb.T.Nr", "O.Nb.T.Nr", "P.Nb.T.Nr", "V.Nb.T.Nr", "O.Nb.T", "U.O.Nb.T.Nt", "U.P.Nb.T.Nt", "U.V.Nb.T.Nt", "U.O.Nb.T",
				"O.Nb.T.Nr.P.T", "U.O.Nb.T.Nt.P.T", "U.O.Nb.T.Nt.L.P.T", "I.Nb.T.Nr.P.T", "U.O.T.Nb.P.T.Nt",
				"I.Nb.T.Mo.Nr", "I.Nb.Mo.T.Nr", "I.Nb.T.Mv.Nr", "I.Nb.Mv.T.Nr", "O.Nb.T.Mo.Nr", "U.O.T.Nb.P.T.Mo.Nr", "U.O.T.Nb.Mo.P.T.Nr", "U.O.T.Nb.P.T.Mv.Nr",
				"I.Nl.T", "O.Nl.T", "P.Nl.T", "O.T.I.Nl.T", "I.Nl.P.T", "U.O.T.Nl.P.T", "I.Nl.T.Na", "I.Nl.T.Nr", "O.Nl.T.Na", "U.O.T.Nl.P.T.Na", "U.O.T.Nl.P.T.Nr"} {
				parts := strings.Split(codes, ".")
				if _, ok := genRuns(genBegins(child), parts); !ok {
					fmt.Printf("GENSKIP|%s %s\n", child, codes)
					continue
				}
				add(map[bool]string{true: "deciding", false: "decidingabove"}[above == ""], child, []string{"order", "late", "listings", "restart", "mode:Dx", "mode:Dxx", "mode:xx", "mode:bx", "mode:BBx", "mode:DBx", "mode:bbx", "mode:Dbx", "mode:LLx", "mode:DLx", "mode:DDDx", "mode:DDDDx"}, parts...)
			}
		}
		for _, stop := range []string{"Nb", "Nl", "Nc", "No", "Nv"} {
			for _, before := range []string{"I", "P.T.I", "O.T.I", "V.T.I"} {
				for _, after := range []string{"", "T", "P.T", "O.T", "V.T", "P", "O", "V"} {
					codes := strings.FieldsFunc(strings.Join([]string{before, stop, after, "Nr"}, "."), func(r rune) bool { return r == '.' })
					if _, ok := genRuns(genBegins(start), codes); ok {
						add("kidfirst", start, append(slices.Clone(kidOrders), "mode:Dx", "mode:xx"), codes...)
					}
				}
			}
		}
	}
	for _, start := range []string{"bound/queued", "linked/queued", "bound@linked/queued", "linked@linked/queued", "member@linked"} {
		for _, tail := range []string{"L", "L.P.T", "P.LT", "C"} {
			for _, codes := range []string{"U.O.Nb.T.Nt", "U.O.Nb.T", "U.O.T.Nl.P.T.Na", "U.V.Nb.T.Nt", "U.O.T.Nb.P.T.Mv.Nr"} {
				if _, ok := genRuns(genBegins(start), append(strings.Split(codes, "."), strings.Split(tail, ".")...)); ok {
					add("kidwayb-"+tail, start, []string{"order", "restart", "mode:DLx", "mode:LLx", "mode:Dbx"}, strings.Split(codes, ".")...)
				}
			}
		}
	}
	for _, start := range []string{"bound/queued", "linked/queued", "bound@linked/queued", "linked@linked/queued", "bound@bound/queued", "linked@bound/queued"} {
		for _, codes := range []string{"I.Nb.T.Nr", "I.Nb.Ta.Nr", "I.Nb.Mv.T.Nr", "I.Nb.T.Mv.Nr", "I.Nb.Mo.T.Nr", "I.Nb.T.Mo.Nr", "I.Nl.T.Nr"} {
			parts := strings.Split(codes, ".")
			if _, ok := genRuns(genBegins(start), append(slices.Clone(parts), "Ne")); !ok {
				fmt.Printf("GENSKIP|%s %s.Ne\n", start, codes)
				continue
			}
			add("kidwayb-Ne", start, []string{"order", "mode:Dx", "mode:Dxx"}, parts...)
			add("kidwayb-Ne.P.T", start, []string{"order", "mode:Dx", "mode:Dxx"}, parts...)
			gap := "mode:D" + strings.Repeat("x", len(parts)-2)
			add("parentedit", start, []string{gap + "xD", gap + "LD", gap + "xd", gap + "RD"}, append(slices.Clone(parts), "Ne")...)
		}
	}
	for _, start := range []string{"bound/queued", "linked/queued", "bound@linked/queued", "bound@bound/queued", "member", "bound"} {
		for _, codes := range []string{"I.Nb.V.T.Nr", "I.Nb.O.T.Nr", "I.Nl.V.T.Nr", "I.Nl.O.T.Nr", "I.Nb.X.T.Nr", "I.Nb.V.Ta.Nr", "I.Nb.V.Ts.Nr", "I.Nb.V.Tc.Nr", "I.Nb.P.T.Nr", "I.Nb.V.T.Nr.P.T"} {
			for _, tail := range []string{"Ne", "P.T"} {
				if _, ok := genRuns(genBegins(start), append(strings.Split(codes, "."), strings.Split(tail, ".")...)); !ok {
					fmt.Printf("GENSKIP|%s %s then %s\n", start, codes, tail)
					continue
				}
				add("kidwayc-"+tail, start, []string{"order", "mode:xxD", "mode:xxd", "mode:xxb", "mode:xxDL"}, strings.Split(codes, ".")...)
			}
		}
	}
	for _, start := range []string{"bound/queued", "linked/queued", "bound@linked/queued", "linked@linked/queued"} {
		for _, codes := range []string{"U.O.Nb.T", "U.O.Nb.T.Nt", "U.V.Nb.T.Nt"} {
			for _, tail := range []string{"L.P.T", "L.Nt.P.T", "L.Np.Nt.P.T", "L.Nt.Np.Nt.P.T", "L.O.T", "L.V.T", "L.X.T", "L.P.T.P.T"} {
				if _, ok := genRuns(genBegins(start), append(strings.Split(codes, "."), strings.Split(tail, ".")...)); !ok {
					fmt.Printf("GENSKIP|%s %s then %s\n", start, codes, tail)
					continue
				}
				add("kidwayo-"+tail, start, []string{"restart", "order", "mode:LLx"}, strings.Split(codes, ".")...)
			}
		}
	}
	for _, start := range []string{"bound/queued", "linked/queued", "bound@linked/queued", "linked@linked/queued", "bound@bound/queued", "linked@bound/queued"} {
		for _, before := range []string{"I.Nb.O", "I.Nb.V", "I.Nb.X", "I.O.Nb", "O.Nb", "V.Nb", "U.O.Nb"} {
			for _, rest := range []string{"Mv.T.Nr", "Mv.Nr.T", "Mo.T.Nr", "Mo.Nr.T", "T.Nr", "Nr.T"} {
				codes := strings.Split(before+"."+rest, ".")
				if _, ok := genRuns(genBegins(start), codes); !ok {
					fmt.Printf("GENSKIP|%s %s.%s\n", start, before, rest)
					continue
				}
				add("closedkid", start, []string{"order", "listings", "restart", "mode:Dx", "mode:Dxx", "mode:DDx", "mode:DDDx", "mode:xx", "mode:xxD", "mode:DxD", "mode:LLx"}, codes...)
				for _, tail := range []string{"Ne", "P.T", "Ne.P.T", "Np", "Ne.Np", "Ne.Ne"} {
					if _, ok := genRuns(genBegins(start), append(slices.Clone(codes), strings.Split(tail, ".")...)); !ok {
						fmt.Printf("GENSKIP|%s %s then %s\n", start, strings.Join(codes, "."), tail)
						continue
					}
					add("kidwayg-"+tail, start, []string{"mode:Dx", "mode:Dxx", "mode:xx", "restart"}, codes...)
				}
			}
		}
	}
	for _, start := range []string{"bound/queued", "bound", "bound/planning", "bound/retro", "bound/verifyingretro", "bound/retrowaits", "bound@linked/queued", "linked/queued", "linked/retro"} {
		for _, codes := range []string{"U.L.O.T", "U.L.V.T", "U.L.X.T", "U.L.O", "U.L.V", "U.L.X", "U.L.C.O.T", "U.L.C.V.T", "Nb.V", "Nl.V", "Nb.V.T", "Nl.V.T", "Nb.O.T", "Nb.Nt.V", "Nb.Nt.V.T", "P.V", "P.V.T", "P.T.V", "P.T.O.T", "Nb.P.V", "P.Nb.V"} {
			parts := strings.Split(codes, ".")
			if _, ok := genRuns(genBegins(start), parts); !ok {
				fmt.Printf("GENSKIP|%s %s\n", start, codes)
				continue
			}
			orders := []string{"order", "restart", "listings", "late", "mode:xD", "mode:xxD", "mode:xxDL", "mode:xxxD", "mode:xxL", "mode:xxb", "mode:xxr", "mode:xxDx"}
			add("boundclosed", start, orders, parts...)
		}
	}
	for _, start := range []string{"bound/queued", "linked/queued", "bound@linked/queued", "linked@linked/queued"} {
		for _, codes := range []string{"U.O.Nb.T", "U.O.Nb.T.Nt", "U.V.Nb.T.Nt"} {
			for _, tail := range []string{"kidwayx-L.P.T", "kidwayr-L.P.T", "kidwayt-L.P.T", "kidwayu-L.P.T", "kidwayx-L.V.T", "kidwayr-L.V.T", "kidwayr-L.O.T", "kidwayx-L.O.T"} {
				add(tail, start, []string{"restart", "order", "mode:LLx"}, strings.Split(codes, ".")...)
			}
		}
		for _, codes := range []string{"O.T.Nb", "P.T.Nb", "V.T.Nb", "O.T.Nl", "P.T.Nl", "V.T.Nl", "O.Nb", "V.Nb", "U.O.Nb", "U.O.T.Nb", "I.O.T.Nb", "I.P.T.Nb", "O.T.Nb.C", "P.T.Nb.C"} {
			parts := strings.Split(codes, ".")
			if _, ok := genRuns(genBegins(start), parts); !ok {
				fmt.Printf("GENSKIP|%s %s\n", start, codes)
				continue
			}
			add("muststay", start, []string{"order", "late", "listings", "restart", "mode:Dx", "mode:DDx", "mode:xx", "mode:xxD", "mode:DLx", "mode:LLx", "mode:DDL", "mode:DDr"}, parts...)
			if at := slices.IndexFunc(parts, func(code string) bool { return code == "Nb" || code == "Nl" }); at >= 2 && at <= 3 {
				hide := fmt.Sprintf("hide%d:", at)
				add("noticehidden", start, []string{hide + "x", hide + "Dx", hide + "DDx", hide + "L", hide + "DL", hide + "DDL", hide + "xxL", hide + "xxxD"}, parts...)
			}
		}
	}
	for _, start := range []string{"linked", "linked/planning", "linked/accepting", "linked/merging", "linked/verifying"} {
		for _, codes := range []string{"P.V.T", "P.O.T", "V.P.T", "P.V", "P.T"} {
			add("rootplain", start, append(slices.Clone(kidOrders), "mode:Dx", "mode:xx"), strings.Split(codes, ".")...)
		}
	}
	for _, base := range []string{"linkedkidlate", "boundkidlate", "memberkidlate", "loosekidlate", "linked@linkedkidlate", "bound@linkedkidlate"} {
		for _, codes := range []string{"O.Nb", "V.Nb", "X.Nb", "O.Nb.T", "V.Nb.T", "X.Nb.T", "O.Nb.T.Nr", "V.Nb.T.Nr", "O.Nb.Nr.T", "O.T.Nb", "O.Nl.T"} {
			parts := strings.Split(codes, ".")
			if _, ok := genRuns(genBegins(base), parts); !ok {
				fmt.Printf("GENSKIP|%s %s\n", base, codes)
				continue
			}
			add("grandkid", base, []string{"order", "late", "listings", "restart", "mode:Dx", "mode:DxD", "mode:DxL", "mode:DDx", "mode:xx"}, parts...)
		}
	}
	for _, start := range []string{"bound/queued", "bound@linked/queued", "bound@bound/queued", "member/queued"} {
		for _, codes := range []string{"Nb.O.T", "Nb.V.T", "Nl.V.T", "Nl.O.T", "Nb.X.T"} {
			if _, ok := genRuns(genBegins(start), append(strings.Split(codes, "."), "P", "T")); !ok {
				fmt.Printf("GENSKIP|%s %s\n", start, codes)
				continue
			}
			add("kidwayc-P.T", start, []string{"mode:xD", "order"}, strings.Split(codes, ".")...)
		}
	}
	for _, base := range []string{"linkedkiddone", "boundkiddone", "ownkiddone"} {
		for _, row := range []string{"", "/planning", "/accepting", "/merging", "/verifying", "/retro", "/verifyingretro", "/retrowaits"} {
			for _, codes := range []string{"P.V.T", "P.O.T", "P.X.T", "P.V", "V.P.T", "V.T", "P.T", "U.V.LT"} {
				parts := strings.Split(codes, ".")
				if _, ok := genRuns(genBegins(base+row), parts); !ok {
					fmt.Printf("GENSKIP|%s %s\n", base+row, codes)
					continue
				}
				add("donekid", base+row, []string{"order", "late", "listings", "restart", "mode:xx", "mode:xxL", "mode:xxR", "mode:xxr", "mode:xxD", "mode:Dx", "mode:LL"}, parts...)
			}
			for _, codes := range []string{"P.V.T.C", "P.O.T.C", "P.X.T.C", "P.V.T.C.P", "P.O.T.C.P", "P.V.C", "P.T.C", "P.T.C.P"} {
				parts := strings.Split(codes, ".")
				if _, ok := genRuns(genBegins(base+row), parts); !ok {
					fmt.Printf("GENSKIP|%s %s\n", base+row, codes)
					continue
				}
				left := "mode:" + strings.Repeat("x", slices.Index(parts, "C")-1) + "L"
				add("donekid", base+row, []string{"order", left + "D", left + "LD", left + "RD", left + "b", "mode:" + strings.Repeat("x", slices.Index(parts, "C")) + "D"}, parts...)
			}
			for _, codes := range []string{"P.V.T.P", "P.O.T.P", "P.V.T.P.T", "P.O.T.P.T", "P.T.P", "P.V.T.V", "P.V.T.P.C", "P.V.T.P.T.C"} {
				parts := strings.Split(codes, ".")
				if _, ok := genRuns(genBegins(base+row), parts); !ok {
					fmt.Printf("GENSKIP|%s %s\n", base+row, codes)
					continue
				}
				left := "mode:" + strings.Repeat("x", slices.Index(parts, "T")) + "L"
				add("parkedagain", base+row, []string{"order", left + "x", left + "xL", left + "xR", left + "xD", left + "L", left + "D"}, parts...)
			}
		}
	}
	for _, base := range []string{"freekid", "ownkid", "linkedkid", "boundkid", "free", "own", "linked", "bound"} {
		for _, codes := range []string{"P.T", "P.T.P.T", "P.T.C", "Pi.T", "Pc.T", "P.O.T", "P.X.T", "P.V.T", "P.T.V.T", "V.P.T"} {
			start, parts := base+"/verifyingretro", strings.Split(codes, ".")
			if _, ok := genRuns(genBegins(start), append(slices.Clone(parts), "P", "T")); !ok {
				fmt.Printf("GENSKIP|%s %s\n", start, codes)
				continue
			}
			add("retroendkid", start, append(slices.Clone(kidOrders), "mode:Dx", "mode:xx", "mode:xL", "mode:xD", "mode:LL", "mode:bb"), parts...)
		}
	}
	for _, base := range []string{"freekid", "ownkid", "linkedkid", "boundkid"} {
		for _, row := range []string{"", "/planning", "/testing", "/reviewing", "/accepting", "/merging", "/verifying", "/retro", "/verifyingretro"} {
			for _, codes := range []string{"P", "P.T", "P.T.P.T", "P.T.C", "Pi.T", "Pc.T"} {
				add("rootkid", base+row, append(slices.Clone(kidOrders), "mode:Dx", "mode:xx", "mode:xL", "mode:xD", "mode:LL", "mode:bb"), strings.Split(codes, ".")...)
			}
			for _, codes := range []string{"P.V.T", "P.O.T", "P.X.T", "V.P.T", "V.T", "O.T", "P.T.V.T", "U.V.LT", "C.P.V.T"} {
				if _, ok := genRuns(genBegins(base+row), strings.Split(codes, ".")); !ok {
					fmt.Printf("GENSKIP|%s %s\n", base+row, codes)
					continue
				}
				add("rootkidclose", base+row, append(slices.Clone(kidOrders), "mode:Dx", "mode:xx", "mode:xL", "mode:xD", "mode:LL", "mode:bb"), strings.Split(codes, ".")...)
			}
		}
	}
	for _, start := range []string{"bound/queued", "linked/queued", "member", "loose"} {
		for _, tail := range []string{"P.T", "O.T", "I.T", "L", "L.P.T", "P.LT", "C"} {
			add("kidway-"+tail, start, []string{"order", "mode:BBx", "mode:DBx", "mode:bbx", "mode:Dbx", "mode:LLx", "mode:DLx"}, "U", "O", "T", "Nb", "P", "T", "Nt")
		}
		for _, tail := range []string{"P.T", "C"} {
			add("kidway-"+tail, start, []string{"order", "mode:BBx", "mode:DBx", "mode:bbx", "mode:Dbx", "mode:LLx", "mode:DLx"}, "O", "T", "Nb", "P", "T", "Nt")
		}
	}
	for _, start := range []string{"bound/queued", "linked/queued", "member", "loose"} {
		add("backagain", start, noticeOrders, "U", "O", "T", "Nb", "P", "T", "Nt")
		add("backagain", start, noticeOrders, "U", "O", "T", "Nb", "P", "T")
	}
	for _, start := range []string{"linked", "foreign", "linked/queued", "bound"} {
		for _, closes := range []string{"O", "V"} {
			for _, stop := range []string{"Nb", "Nx"} {
				for _, then := range [][]string{{}, {"C"}, {"P", "T"}, {"C", "P", "T"}, {"P", "T", "C"}, {"I", "T"}} {
					rows := [][]string{{closes, "T", stop}, {closes, "U", "T", stop}, {"U", closes, "T", stop}}
					for i, row := range rows {
						if i > 0 && (len(then) == 3 || slices.Contains(then, "I")) {
							continue
						}
						codes := slices.Concat(row, then)
						if _, ok := genRuns(genBegins(start), codes); !ok && (stop == "Nb" || start == "foreign") {
							panic("the notice set holds a history that cannot happen: " + start + " " + strings.Join(codes, "."))
						}
						add("rootnotice", start, noticeOrders, codes...)
					}
				}
			}
		}
	}
	for _, start := range []string{"linked", "linked/queued", "foreign"} {
		for _, closes := range []string{"O", "X", "V"} {
			for _, then := range [][]string{{"Nb", "I", "T"}, {"I", "Nb", "T"}, {"Nb", "I", "T", "C"}, {"I", "Nb", "T", "C"}} {
				codes := slices.Concat([]string{closes, "T"}, then)
				if _, ok := genRuns(genBegins(start), codes); !ok {
					panic("the listed todo set holds a history that cannot happen: " + start + " " + strings.Join(codes, "."))
				}
				add("listedtodo", start, noticeOrders, codes...)
			}
		}
	}
	for _, closes := range []string{"O", "X", "V"} {
		for _, then := range [][]string{{"I", "T"}, {"I", "T", "C"}, {"C", "I", "T"}, {"P", "T"}} {
			codes := slices.Concat([]string{closes, "T"}, then)
			if _, ok := genRuns(genBegins("free"), codes); !ok {
				panic("the free set holds a history that cannot happen: " + strings.Join(codes, "."))
			}
			add("listedfree", "free", noticeOrders, codes...)
		}
	}
	for _, start := range []string{"free", "own", "linked", "foreign", "bound"} {
		for _, closes := range []string{"O", "X", "V"} {
			for _, then := range [][]string{{"C", "T"}, {"C", "T", "I", "T"}, {"T", "I", "T"}, {"C", "T", "C"}, {"C", "P"}, {"C", "T", "P"}, {"T", "I", "P"}, {"C", "T", "I", "T", "P"}} {
				codes := slices.Concat([]string{closes}, then)
				if _, ok := genRuns(genBegins(start), codes); !ok {
					continue
				}
				unseen := "D" + strings.Repeat("x", len(codes)-2)
				var orders []string
				for _, last := range "lLr" {
					orders = append(orders, "gap:"+unseen+string(last), "lost:"+unseen+string(last), "mode:"+unseen+string(last))
				}
				add("gap", start, orders, codes...)
			}
		}
	}
	behind := func(first string, steps int) []string {
		letters := []string{first}
		for i := 1; i < steps; i++ {
			each := "DxLr"
			if i == steps-1 {
				each = "DLlr"
			}
			var more []string
			for _, was := range letters {
				for _, letter := range each {
					more = append(more, was+string(letter))
				}
			}
			letters = more
		}
		return letters
	}
	for _, at := range []struct {
		starts []string
		links  []string
	}{{[]string{"own", "own/queued"}, []string{"Ll", "Lx", "Lb"}}, {[]string{"linked", "linked/queued", "bound"}, []string{"Ln", "Lx"}}, {[]string{"foreign", "foreign/queued"}, []string{"Ln", "Ll"}}} {
		for _, start := range at.starts {
			for _, link := range at.links {
				stop := map[string]string{"Ll": "Nb", "Lb": "Nb", "Lx": "Nx"}[link]
				thens := [][]string{{"P"}, {"Ps"}, {"U"}, {"T"}, {"P", "T"}}
				if stop != "" {
					thens = append(thens, []string{stop}, []string{stop, "T"})
				}
				for _, then := range thens {
					for _, codes := range [][]string{slices.Concat([]string{"C", link}, then), slices.Concat([]string{link}, then)} {
						if _, ok := genRuns(genBegins(start), codes); !ok {
							continue
						}
						var orders []string
						for _, letters := range behind("x", len(codes)) {
							orders = append(orders, "lost:"+letters, "mode:"+letters)
						}
						add("gaplink", start, orders, codes...)
					}
				}
				var parked []string
				for _, letters := range behind("x", 3) {
					parked = append(parked, "gap:D"+letters, "mode:D"+letters)
				}
				add("gaplink", start, parked, "P", "C", link, "T")
			}
		}
	}
	for _, at := range []struct {
		start, kind, first string
		codes              []string
	}{
		{"foreign", "lost:", "x", []string{"Ll", "Nb", "T", "T"}}, {"foreign", "lost:", "x", []string{"Ll", "Nb", "T", "P", "T"}}, {"foreign", "lost:", "x", []string{"Ll", "Nb", "T", "Nt", "P", "T"}}, {"foreign", "lost:", "x", []string{"Ll", "Nb", "T", "Ln", "P", "T"}}, {"foreign", "lost:", "x", []string{"Ll", "Nb", "T", "Ln"}}, {"foreign", "lost:", "x", []string{"Ll", "Nb", "T", "Nt"}},
		{"own", "gap:D", "x", []string{"P", "C", "Ll", "T", "P", "T"}}, {"own", "gap:D", "x", []string{"P", "C", "Lx", "T", "P", "T"}},
	} {
		if _, ok := genRuns(genBegins(at.start), at.codes); !ok {
			continue
		}
		steps := len(at.codes)
		if at.kind == "gap:D" {
			steps--
		}
		var orders []string
		for _, letters := range behind(at.first, steps) {
			if steps > 5 && letters[1] != 'x' {
				continue
			}
			orders = append(orders, at.kind+letters, strings.Replace(strings.Replace(at.kind, "lost:", "mode:", 1), "gap:", "mode:", 1)+letters)
		}
		add("gapagain", at.start, orders, at.codes...)
	}
	for _, start := range []string{"linked/verifying", "foreign/verifying", "own/verifying", "bound/verifying", "linked"} {
		for _, codes := range [][]string{{"V", "Ts"}, {"V", "T"}, {"V", "C", "Ts"}, {"V", "C", "T"}, {"V", "Ts", "C"}, {"V", "T", "C"}, {"V", "P", "T"}} {
			if _, ok := genRuns(genBegins(start), codes); !ok {
				panic("the verifying set holds a history that cannot happen: " + start + " " + strings.Join(codes, "."))
			}
			var orders []string
			for _, letters := range behind("x", len(codes)) {
				orders = append(orders, "lost:"+letters, "mode:"+letters)
			}
			add("gapverify", start, orders, codes...)
		}
	}
	for _, at := range []struct{ start, link, stop, back string }{{"foreign", "Ll", "Nb", "Nt"}, {"own", "Ll", "Nb", "Nt"}, {"own", "Lx", "Nx", ""}, {"linked", "Lx", "Nx", ""}} {
		rows := [][]string{{"T", "P"}, {"T", "Ps"}, {"T", at.stop}, {"T", "V"}, {"T", "O"}, {at.stop, "T", "P"}, {at.stop, "T", "Ps"}, {at.stop, "T", "V"}, {at.stop, "T", "O"}, {"V", "Ts"}, {"V", "Tc"}, {"V", "T"}, {at.stop, "Ts"}, {at.stop, "Tc"}, {"P", "Ts"}}
		if at.back != "" {
			rows = append(rows, []string{at.stop, "T", at.back, at.stop})
		}
		for _, then := range rows {
			codes := append([]string{at.link}, then...)
			if _, ok := genRuns(genBegins(at.start), codes); !ok {
				fmt.Printf("GENSKIP|%s %s\n", at.start, strings.Join(codes, "."))
				continue
			}
			var orders []string
			for _, letters := range behind("x", len(codes)) {
				orders = append(orders, "lost:"+letters, "mode:"+letters)
			}
			add("gaptodo", at.start, orders, codes...)
		}
		for _, codes := range [][]string{{at.link, at.stop, "T"}, {at.link, "P", "T"}} {
			if _, ok := genRuns(genBegins(at.start), codes); !ok {
				fmt.Printf("GENSKIP|%s %s\n", at.start, strings.Join(codes, "."))
				continue
			}
			var orders []string
			for _, letters := range []string{"xqD", "xqL", "xql", "xqr", "xqd"} {
				orders = append(orders, "lost:"+letters, "mode:"+letters)
			}
			add("gaptodo", at.start, orders, codes...)
		}
	}
	hidden := func(set, start, kind string, steps int, codes ...string) {
		if _, ok := genRuns(genBegins(start), codes); !ok {
			fmt.Printf("GENSKIP|%s %s\n", start, strings.Join(codes, "."))
			return
		}
		var orders []string
		for _, letters := range behind("x", steps) {
			if kind == "gap:" {
				letters = "D" + letters
			}
			orders = append(orders, kind+letters, "mode:"+letters)
		}
		add(set, start, orders, codes...)
	}
	for _, at := range []struct{ start, stop, back string }{{"linked", "Nb", "Nt"}, {"bound", "Nb", "Nt"}, {"foreign", "Nx", ""}} {
		rows := [][]string{{"P"}, {"Ps"}, {"Pc"}, {"U"}, {"V"}, {"O"}, {at.stop}, {"P", "T"}, {"Ps", "T"}, {"Ps", "Ts"}, {"V", "T"}, {"V", "Ts"}, {at.stop, "T"}, {at.stop, "P"}, {at.stop, "Ts"}}
		for _, then := range rows {
			for _, start := range []string{at.start, at.start + "/queued"} {
				hidden("gapstop", start, "lost:", 1+len(then), append([]string{"C"}, then...)...)
			}
			hidden("gapstop", at.start, "gap:", 1+len(then), append([]string{"T", "C"}, then...)...)
		}
		for _, codes := range [][]string{{"Pi", "Ps", "Ts"}, {"Pi", "Ps", "T"}, {"Pi", "Ts"}, {"Pi", "Tc"}, {"P", "Ts"}} {
			hidden("gapstop", at.start, "lost:", len(codes), codes...)
			hidden("gapstop", at.start+"/queued", "lost:", len(codes), codes...)
		}
	}
	for _, codes := range [][]string{{"Ll", "Nb", "T", "Nt", "P", "T"}, {"Ll", "Nb", "T", "Ln", "P", "T"}, {"Ll", "Nb", "Nt", "P", "T"}, {"Ll", "Nb", "Ln", "P", "T"}, {"Ll", "Nb", "T", "Nt", "T"}} {
		if _, ok := genRuns(genBegins("foreign"), codes); !ok {
			fmt.Printf("GENSKIP|foreign %s\n", strings.Join(codes, "."))
			continue
		}
		var orders []string
		for _, letters := range behind("x", len(codes)) {
			if letters[1] != 'x' {
				orders = append(orders, "lost:"+letters)
			}
		}
		add("gapback", "foreign", orders, codes...)
	}
	for _, at := range []struct {
		start, codes string
		own          []string
	}{
		{"linked", "V.Li.Lb.T", []string{"mode:xLll"}},
		{"linked", "T.Qb.U.L", []string{"mode:lqLD"}},
		{"linked", "V.Ps.T.Qb", []string{"mode:lDxD"}},
		{"linked", "V.Li.P.T.Lb", []string{"mode:rdLdD"}},
		{"own", "V.Lb.T", []string{"mode:LDr", "mode:LDq", "mode:Lrq"}},
		{"linked", "T.V.Uc.Ln.T.Ls", []string{"mode:rDLDDr"}},
		{"own", "Pg.R.V.Lb.Nl.T", []string{"mode:xdlqDL"}},
		{"linked", "Pc.V.Qb.T", []string{"mode:DLxd"}},
		{"own", "Nl.V.Lb.T", []string{"mode:lDLq"}},
		{"linked", "Qb.Li.V.Pg.Lb.T", []string{"mode:rllrDD"}},
		{"own", "Ta.V.Li.T.Lb", []string{"mode:DLrxd"}},
		{"linked", "V.Li.E.T.Qb", []string{"mode:qqdLD"}},
		{"own", "C.Lc.V.T.Qb", []string{"mode:LlLdq"}},
		{"bound", "V.Fr.T", []string{"mode:DLx"}},
		{"linked", "V.Fr.U.T.Ls", []string{"mode:rxDxl"}},
		{"own", "Tp.V.Li.T.Qb", []string{"mode:LllLD"}},
		{"own", "Lb.E.V.C.T", []string{"mode:qrdLr"}},
		{"linked", "V.Qb.T", []string{"mode:LDd"}},
	} {
		codes := strings.Split(at.codes, ".")
		orders := append([]string{"order", "admits", "listings", "restart"}, at.own...)
		for _, letter := range "DLlr" {
			orders = append(orders, "mode:"+strings.Repeat(string(letter), len(codes)))
		}
		add("plain", at.start, orders, codes...)
	}
	for _, at := range []struct{ start, hides, stop, back string }{
		{"foreign", "Ll", "Nb", "Nt"}, {"own", "Ll", "Nb", "Nt"}, {"own", "Lx", "Nx", ""}, {"linked", "Lx", "Nx", ""},
		{"linked", "C", "Nb", "Nt"}, {"bound", "C", "Nb", "Nt"}, {"foreign", "C", "Nx", ""},
	} {
		rows := [][]string{{at.stop, "Ta"}, {"P", "Ta"}, {"Ta", "P"}, {"Ta", at.stop}, {at.stop, "Ta", "P"}, {"V", "Ta"}}
		if at.back != "" {
			rows = append(rows, []string{at.stop, "Ta", at.back})
		}
		for _, then := range [][]string{{at.stop, "T", "P", "Ta"}, {at.stop, "Ta", "P", "Ta"}} {
			codes := append([]string{at.hides}, then...)
			var orders []string
			for _, letters := range behind("x", len(codes)) {
				orders = append(orders, "lost:"+letters)
			}
			add("gapasked", at.start, orders, codes...)
		}
		for _, then := range rows {
			hidden("gapasked", at.start, "lost:", 1+len(then), append([]string{at.hides}, then...)...)
		}
		var late []string
		for _, letters := range []string{"xqD", "xqL", "xql", "xqr", "xqd"} {
			late = append(late, "lost:"+letters, "mode:"+letters)
		}
		add("gapasked", at.start, late, at.hides, at.stop, "Ta")
	}
	for _, start := range []string{"linked", "foreign", "bound", "linked/verifying", "foreign/verifying", "own/verifying", "bound/verifying"} {
		for _, codes := range [][]string{{"V", "Ta"}, {"V", "C", "Ta"}, {"V", "P", "Ta"}, {"O", "Ta"}, {"X", "Ta"}} {
			hidden("gapclosed", start, "lost:", len(codes), codes...)
		}
	}
	for _, at := range []struct{ start, hides, stop string }{{"linked", "C", "Nb"}, {"bound", "C", "Nb"}, {"foreign", "C", "Nx"}, {"foreign", "Ll", "Nb"}, {"own", "Ll", "Nb"}} {
		for _, then := range [][]string{{"V", "T", at.stop, "Ta"}, {"V", "T", "P", "Ta"}, {"V", "Ts", at.stop, "Ta"}, {"V", at.stop, "Ta"}, {"T", "V", "Ta"}, {at.stop, "Td"}, {"P", "Td"}, {at.stop, "T", "P", "Td"}} {
			codes := append([]string{at.hides}, then...)
			if _, ok := genRuns(genBegins(at.start), codes); !ok {
				fmt.Printf("GENSKIP|%s %s\n", at.start, strings.Join(codes, "."))
				continue
			}
			var orders []string
			for _, letters := range behind("x", len(codes)) {
				orders = append(orders, "lost:"+letters)
			}
			add("gapguard", at.start, orders, codes...)
		}
	}
	for _, start := range []string{"bound", "linked"} {
		for _, codes := range [][]string{{"V", "T", "P", "Ta"}, {"V", "T", "Id", "P", "Ta"}, {"C", "V", "T", "P", "Ta"}, {"V", "T", "P", "T"}, {"V", "T", "Id", "P", "T"}} {
			if _, ok := genRuns(genBegins(start), codes); !ok {
				panic("the bound set holds a history that cannot happen: " + start + " " + strings.Join(codes, "."))
			}
			orders := []string{"mode:" + strings.Repeat("D", len(codes)), "mode:" + strings.Repeat("L", len(codes)), "mode:" + strings.Repeat("r", len(codes))}
			for i := range codes {
				for _, letter := range "Lrx" {
					if i == len(codes)-1 && letter == 'x' {
						continue
					}
					one := []rune(strings.Repeat("D", len(codes)))
					one[i] = letter
					orders = append(orders, "mode:"+string(one))
				}
			}
			add("boundplain", start, orders, codes...)
		}
	}
	spread := func(prefix, letters, last string, steps int) []string {
		orders := []string{prefix}
		for i := range steps {
			each := letters
			if i == steps-1 {
				each = last
			}
			var more []string
			for _, was := range orders {
				for _, letter := range each {
					more = append(more, was+string(letter))
				}
			}
			orders = more
		}
		return orders
	}
	refusedDice := rand.New(rand.NewPCG(8526, 66))
	for _, start := range []string{"free", "own", "own/verifying", "linked", "linked/verifying", "foreign", "bound"} {
		for _, codes := range [][]string{{"V", "T"}, {"V", "C", "T"}, {"V", "P", "T"}, {"V", "T", "P"}, {"V", "T", "P", "T"}, {"V", "T", "I", "T"}, {"V", "C", "T", "P"}, {"V", "C", "T", "I", "T"}, {"V", "T", "C"}, {"O", "T"}, {"O", "C", "T"}, {"X", "T"},
			{"P", "T"}, {"T", "P"}, {"C", "P"}, {"C", "P", "T"}, {"P", "T", "P"}, {"U", "L", "T"}, {"V", "Ta"}, {"V", "C", "Ta"}, {"V", "Ts"}, {"P", "Ta"}, {"C", "P", "Ta"}, {"V"}, {"P"}, {"O"}, {"U"}, {"Nb"}, {"Nx"},
			{"Nb", "T"}, {"Nx", "T"}, {"Nb", "Ta"}, {"Nx", "Ta"}, {"C", "Nb", "T"}, {"C", "Nx", "T"}, {"Nb", "Nt"}, {"C", "Nb", "Ta"}, {"Ll", "Nb", "T"}, {"Ll", "V", "T"}, {"T", "Nb"}, {"T", "Nx"}, {"Nb", "T", "P"}, {"Nb", "T", "P", "T"}} {
			if _, ok := genRuns(genBegins(start), codes); !ok {
				fmt.Printf("GENSKIP|%s %s\n", start, strings.Join(codes, "."))
				continue
			}
			all := spread("", "DxLr", "DLlr", len(codes))
			refusedDice.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
			all = all[:min(len(all), 64)]
			var orders []string
			for _, letters := range all {
				orders = append(orders, "refuse:"+letters)
				if len(codes) > 1 && !strings.HasPrefix(start, "linked") && start != "foreign" && start != "bound" {
					orders = append(orders, "gap:"+letters, "lost:"+letters)
				}
			}
			add("refused", start, orders, codes...)
		}
		add("refused", start, spread("refuse:", "DxLr", "DLlr", 2), "C", "U")
	}
	for _, c := range slices.Clone(cases) {
		if kind, letters, _ := strings.Cut(c.order, ":"); c.set == "refused" && kind == "refuse" && slices.Contains([]string{"P", "U", "O", "V", "Nb", "Nx"}, c.codes[len(c.codes)-1]) {
			add("spoilt", c.start, []string{"spoilt:" + letters}, c.codes...)
		}
	}
	for _, start := range []string{"linked", "foreign", "bound", "own", "linked/verifying", "foreign/verifying", "bound/verifying", "own/verifying"} {
		for _, codes := range [][]string{{"V", "T"}, {"V", "Ps", "T"}, {"V", "T", "C"}, {"V", "C", "T"}, {"V", "Ll", "T"}, {"V", "Ln", "T"}, {"V", "Lb", "T"}, {"V", "Ts"}, {"V", "Tc"},
			{"V", "T", "P"}, {"V", "T", "Ps"}, {"V", "T", "Pc"}, {"V", "T", "U"}, {"V", "T", "O"}, {"V", "T", "X"}, {"V", "T", "V"}, {"V", "T", "Nb"}, {"V", "T", "Nx"}, {"V", "T", "Ln"}, {"V", "T", "Ll"}, {"V", "T", "Lb"}, {"V", "T", "P", "T"}, {"V", "T", "U", "L"}} {
			n := len(codes)
			orders := []string{"order", "mode:" + strings.Repeat("D", n), "mode:" + strings.Repeat("D", n-1) + "x", "mode:" + strings.Repeat("D", n-1) + "L", "mode:" + strings.Repeat("D", n-1) + "r", "mode:" + strings.Repeat("x", n-1) + "D"}
			if n > 2 {
				orders = append(orders, "mode:DD"+strings.Repeat("x", n-2), "mode:DL"+strings.Repeat("x", n-2), "mode:xL"+strings.Repeat("x", n-2))
			}
			add("gateopen", start, orders, codes...)
		}
	}
	for _, start := range []string{"bound", "bound/verifying", "linked", "foreign", "own"} {
		for _, codes := range [][]string{{"V", "PU"}, {"V", "PU", "L"}, {"V", "PU", "LT"}, {"V", "PU", "L", "T"}, {"V", "IU"}, {"V", "IU", "L"}, {"V", "IU", "LT"}, {"V", "IU", "L", "T"}} {
			var orders []string
			for _, letters := range behind("x", len(codes)) {
				orders = append(orders, "lost:"+letters, "mode:"+letters)
			}
			add("onecut", start, append(orders, "order"), codes...)
		}
		for _, letters := range []string{"xDDDD", "xxDDD", "xxxDD", "xxxxD", "xxxxL", "xxxxr", "xDxDD", "xxDxD", "xxLDD", "xxrDD", "xLDDD", "xrDDD", "xxDLD"} {
			add("onecut", start, []string{"lost:" + letters, "mode:" + letters}, "V", "P", "U", "L", "T")
		}
	}
	for _, start := range []string{"free", "own", "linked", "bound", "foreign", "own/queued", "linked/queued", "foreign/queued"} {
		for _, end := range []string{"O", "X"} {
			for _, y := range "DxrLR" {
				for _, z := range "DxrLR" {
					add("wayout", start, []string{"mode:DD" + string(y) + string(z)}, end, "U", "Ta", "L")
				}
			}
			for _, tail := range [][]string{{"P", "T"}, {"P", "Ta"}, {"I", "T"}, {"I", "Ta"}, {"U", "L"}, {"U", "LT"}, {"P", "T", "P", "Ta"}} {
				for _, letter := range []string{"D", "L", "r", "R"} {
					add("wayout", start, []string{"mode:DDrr" + strings.Repeat(letter, len(tail)), "mode:DDrr" + strings.Repeat("x", len(tail)-1) + letter, "mode:DDRR" + strings.Repeat(letter, len(tail)), "mode:DDRR" + strings.Repeat("x", len(tail)-1) + letter}, append([]string{end, "U", "Ta", "L"}, tail...)...)
				}
			}
		}
	}
	for _, start := range []string{"free", "own", "linked", "bound", "foreign", "own/queued", "linked/queued", "foreign/queued"} {
		for _, stop := range []string{"P", "Ps", "O", "V"} {
			for _, back := range []string{"Ta", "Tc", "T"} {
				add("plainrestart", start, []string{"mode:Dr", "mode:rr", "mode:xr", "mode:Lr", "mode:DD", "mode:DL", "mode:DR", "mode:RR", "mode:xR", "mode:LR"}, stop, back)
			}
		}
	}
	for _, start := range []string{"free", "own", "linked", "bound", "foreign"} {
		for _, back := range []string{"Ta", "T"} {
			for _, stop := range []string{"Pi", "P", "Ps"} {
				for _, before := range [][]string{{"T", "Is"}, {"Is"}, {"T", "Id"}, {"I"}} {
					n := len(before)
					for _, lead := range []string{"r", "D"} {
						for _, mid := range []string{"d", "D", "x"} {
							for _, read := range []string{"r", "R", "D", "L"} {
								letters := "mode:" + strings.Repeat(lead, n) + mid + read
								codes := append(slices.Clone(before), back, stop)
								add("parklate", start, []string{letters}, codes...)
								add("parklate", start, []string{letters + "D", letters + "L"}, append(slices.Clone(codes), "Id")...)
							}
						}
					}
				}
			}
		}
	}
	for _, row := range []string{"", "/planning", "/testing", "/reviewing", "/accepting", "/merging", "/verifying", "/retro"} {
		for _, at := range [][]string{{"own", "Ll"}, {"own", "Lx"}, {"linked", "Ln"}, {"linked", "Lx"}, {"foreign", "Ln"}, {"foreign", "Ll"}, {"own", "C"}, {"linked", "C"}, {"foreign", "C"}} {
			for _, end := range []string{"O", "X"} {
				three := []string{"listed", "listedpass", "late", "order", "restart", "listings", "mode:xxl", "mode:xxL", "mode:xxr", "mode:xxR", "mode:xxb", "mode:xxB", "mode:lqq", "mode:Dxl", "mode:DxL", "mode:xLL", "mode:LLL", "mode:DLL"}
				for _, back := range []string{"T", "Ta", "Ts"} {
					add("hangs", at[0]+row, three, end, at[1], back)
					add("hangs", at[0]+row, three, at[1], end, back)
				}
				add("hangs", at[0]+row, []string{"mode:xxlD", "mode:xxlL", "mode:xxLD", "mode:xxLL"}, end, at[1], "T", "C")
				add("hangs", at[0]+row, []string{"mode:xxlDD", "mode:xxlxL", "mode:xxLDD", "mode:xxLLL"}, end, at[1], "T", "P", "T")
			}
			add("hangs", at[0]+row, []string{"listed", "late", "mode:l", "mode:L", "mode:r"}, "O", "T")
			add("hangs", at[0]+row, []string{"listed", "late", "mode:l", "mode:L", "mode:r"}, "O", "Ts")
		}
	}
	for _, row := range []string{"/held", "/planning", "/testing", "/reviewing", "/accepting", "/merging", "/verifying", "/retro"} {
		for _, at := range [][]string{{"own", "Ll"}, {"linked", "Ln"}, {"bound", "C"}, {"free", "Ll"}} {
			for _, stop := range []string{"P", "Pi", "Ps", "Pc", "Pg", "U", "Nb", "Nc", "Nl", "Nx", "V", "O", "X"} {
				add("laststop", at[0]+row, []string{"mode:D", "mode:d", "mode:l", "mode:L", "mode:r", "mode:R", "mode:x", "mode:b"}, stop)
				for _, before := range []string{"C", at[1]} {
					add("laststop", at[0]+row, []string{"listed", "late", "order", "restart", "listings", "mode:xl"}, before, stop)
				}
			}
			for _, stop := range []string{"P", "Ps", "V", "O", "X", "U"} {
				for _, back := range []string{"T", "Ta", "Ts", "Tc", "LT"} {
					if (stop == "U") == (back == "LT") {
						add("laststop", at[0]+row, []string{"listed", "late", "order", "restart", "listings", "mode:xl"}, stop, back)
					}
				}
			}
		}
	}
	for _, row := range []string{"/accepting", "/merging", "/verifying"} {
		for _, at := range [][]string{{"own", "Ll"}, {"linked", "Ln"}, {"free", "Ll"}} {
			for _, end := range []string{"O", "X"} {
				for _, back := range []string{"T", "Ts"} {
					add("closeagain", at[0]+row, []string{"mode:xxLDD", "mode:xxlDD", "mode:xxDDD", "mode:xxDLL", "mode:xxRDD"}, end, at[1], "T", end, back)
					add("closeagain", at[0]+row, []string{"mode:xLDD", "mode:xlDD", "mode:xDDD", "mode:xDLL", "mode:xRDD"}, end, "T", end, back)
				}
			}
		}
	}
	for _, row := range []string{"/retro", "/verifyingretro", "/retrowaits"} {
		for _, root := range []string{"own", "free", "linked", "bound"} {
			for _, stop := range []string{"P", "Pi", "Ps", "Pc", "O", "V"} {
				for _, back := range []string{"T", "Ta", "Ts"} {
					for _, set := range []string{"retroends", "retrolists"} {
						add(set, root+row, []string{"order", "late", "listed", "listings", "restart"}, stop, back)
					}
				}
			}
		}
	}
	for _, row := range []string{"/verifying", "/verifyingretro", "/accepting", "/merging", "/planning"} {
		for _, root := range []string{"own", "free", "linked", "bound", "foreign"} {
			for _, stop := range []string{"P", "Pi", "Ps", "Pc", "Pg"} {
				for _, back := range []string{"T", "Ta", "Ts", "Tc", "I"} {
					add("checkparked", root+row, []string{"order", "late", "listed", "listings", "restart"}, stop, back)
				}
				for _, out := range [][]string{{"T", "P", "T"}, {"T", "O", "T"}, {"T", "X", "T"}, {"T", "I", "T"}, {"T", "C", "T"}} {
					add("checkparked", root+row, []string{"order", "late", "listings", "restart"}, append([]string{stop}, out...)...)
				}
			}
		}
	}
	for _, row := range []string{"own/verifying", "free/verifying", "linked/verifying", "bound/verifying", "foreign/verifying", "own/verifyingretro", "free/verifyingretro"} {
		for _, after := range [][]string{{}, {"V"}, {"X"}, {"O"}, {"C"}, {"I"}, {"P"}, {"P", "T"}, {"Pc", "T"}, {"V", "T"}, {"X", "T"}, {"O", "T"}, {"I", "P", "T"}} {
			add("stuckcheck", row, []string{"order", "late", "listings", "restart"}, append([]string{"Pc", "T"}, after...)...)
		}
		for _, other := range [][]string{{"P", "T"}, {"Ps", "T"}, {"Pc", "Tc"}, {"Pc", "Ta"}, {"Pc", "Ts"}, {"Pc", "I"}} {
			add("stuckcheck", row, []string{"order", "late", "restart"}, other...)
		}
	}
	add("trace", "own/verifying", []string{"listed", "late", "listedpass"}, "O", "Ll", "T")
	add("trace", "linked/accepting", []string{"listed"}, "O", "Ln", "T")
	add("trace", "own/merging", []string{"listed"}, "O", "Ll", "T")
	for _, start := range []string{"bound/verifying", "bound", "linked/verifying", "own/verifying"} {
		add("inorder", start, []string{"order", "mode:DDD", "mode:DDL", "mode:DLD", "mode:DLL", "mode:DDr", "mode:Drr", "mode:xDD", "mode:xrl"}, "V", "P", "T")
	}
	for _, base := range []string{"free", "own", "linked", "foreign", "bound"} {
		for _, row := range []string{"retro", "verifyingretro", "retrowaits"} {
			for _, codes := range [][]string{{"V"}, {"V", "U"}, {"U", "V"}, {"V", "C"}, {"C", "V"}, {"V", "Nb"}, {"V", "Nx"}, {"V", "Ll"}, {"V", "Lx"}, {"V", "Ln"}, {"V", "P"}, {"V", "Ts"}, {"V", "T"}, {"V", "Tc"}, {"V", "Ta"}, {"V", "C", "Ts"}, {"V", "Ts", "U"}, {"V", "P", "Ts"}, {"V", "P", "U"},
				{"O"}, {"O", "U"}, {"U", "O"}, {"O", "Ts"}, {"C", "O", "U"}, {"O", "C", "U"}, {"V", "T", "O"}, {"V", "Ts", "O"}, {"C", "O"}, {"O", "P"},
				{"V", "U", "L"}, {"V", "C", "U"}, {"C", "V", "U"}, {"C", "U", "V"}, {"V", "Nb", "U"}, {"V", "Nx", "U"}} {
				start := base + "/" + row
				if _, ok := genRuns(genBegins(start), codes); !ok {
					fmt.Printf("GENSKIP|%s %s\n", start, strings.Join(codes, "."))
					continue
				}
				letters := map[int]string{1: "", 2: "DdxLlrq", 3: "DxLrq"}[len(codes)]
				orders := spread("mode:", letters, map[int]string{1: "DdLlr", 2: "DdLlrq", 3: "DLr"}[len(codes)], len(codes))
				if codes[0] == "C" {
					for _, order := range behind("x", len(codes)) {
						orders = append(orders, "lost:"+order)
					}
				}
				add("retrokept", start, orders, codes...)
			}
		}
	}
	for _, start := range []string{"free", "own", "linked", "foreign", "bound"} {
		for _, todo := range []string{"T", "Ts"} {
			var after, hidden []string
			for _, close := range "DLx" {
				for _, off := range "DLx" {
					for _, on := range "DLx" {
						for _, last := range "DL" {
							letters := string(close) + string(off) + string(on) + string(last)
							after, hidden = append(after, "mode:"+letters), append(hidden, "lost:x"+letters)
						}
					}
				}
			}
			add("relabel", start, after, "V", "U", "L", todo)
			add("relabel", start, hidden, "C", "V", "U", "L", todo)
		}
	}
	for _, start := range []string{"free", "own", "linked", "foreign", "bound"} {
		for _, before := range []string{"C", "T", "Nb", "Ll", "Lx", "Ln", "Lb"} {
			for _, after := range [][]string{{"T"}, {"Tc"}, {"Ta"}, {"C", "T"}, {"P", "T"}} {
				orders := spread("gap:", map[int]string{1: "DLxr", 2: "DLx"}[len(after)], map[int]string{1: "DLr", 2: "DL"}[len(after)], len(after)+2)
				add("hiddenclose", start, orders, append([]string{before, "V"}, after...)...)
				if len(after) == 1 {
					add("hiddenclose", start, orders, append([]string{before, "O"}, after...)...)
				}
			}
		}
		for _, after := range [][]string{{"T"}, {"Ta"}, {"Ll", "T"}, {"Lx", "T"}, {"Ln", "T"}, {"C", "T"}} {
			add("hiddenclose", start, spread("lost:", "DLxr", "DLr", len(after)+1), append([]string{"V"}, after...)...)
		}
	}
	hides := func(start, letters string, codes ...string) {
		for step := range len(codes) - 1 {
			add("hiddenread", start, spread(fmt.Sprintf("hide%d:", step), letters, letters, len(codes)), codes...)
		}
	}
	for _, start := range []string{"free", "own", "linked", "foreign", "bound"} {
		for _, other := range []string{"C", "T", "Nb", "Ll", "Lx", "Ln", "Lb", "P"} {
			for _, last := range []string{"T", "Ta", "Tc", "P"} {
				hides(start, "DLr", other, "V", last)
				hides(start, "DLr", "V", other, last)
			}
			hides(start, "DLr", other, "O", "T")
			hides(start, "DLr", "O", other, "T")
			hides(start, "DLr", "T", other, "P")
			hides(start, "DLr", "P", other, "T")
		}
		for _, before := range []string{"C", "Ll", "Ln"} {
			for _, between := range []string{"C", "P", "T", "Ln", "Ts"} {
				for _, last := range []string{"T", "P"} {
					hides(start, "DL", before, "V", between, last)
				}
			}
		}
	}
	for _, start := range []string{"free", "own", "linked", "foreign", "bound"} {
		for _, before := range []string{"C", "Ll", "Lx", "Ln", "Lb"} {
			for _, stop := range []string{"Nb", "Nx", "P", "U", "O"} {
				add("hiddenread", start, spread("gap:", "DLxr", "DLxr", 3), before, stop, "T")
			}
		}
		for _, todo := range []string{"T", "Ta"} {
			add("hiddenread", start, spread("hide2:", "DL", "DLx", 3), "V", todo, "C")
			add("hiddenread", start, spread("hide2:", "DL", "DLx", 3), "P", todo, "C")
			for _, link := range []string{"Ll", "Ln"} {
				add("hiddenread", start, spread("hide3:", "DL", "DLx", 4), link, "V", todo, "C")
			}
		}
	}
	for _, start := range []string{"free", "own", "linked", "linked/verifying", "foreign", "bound"} {
		for _, stop := range []string{"P", "V"} {
			for _, kind := range []string{"away403:", "awaybad:", "away503:", "awaynone:", "awaygone:"} {
				add("away", start, spread(kind, "DL", "DLx", 2), stop, "T")
			}
		}
	}
	guardDice := rand.New(rand.NewPCG(8526, 33))
	for _, at := range []struct{ start, hides, stop string }{{"linked", "C", "Nb"}, {"bound", "C", "Nb"}, {"foreign", "C", "Nx"}, {"foreign", "Ll", "Nb"}, {"own", "Ll", "Nb"}} {
		for _, todo := range []string{"T", "Ts"} {
			codes := []string{at.hides, "V", todo, "Id", at.stop, "Ta"}
			if _, ok := genRuns(genBegins(at.start), codes); !ok {
				panic("the guard set holds a history that cannot happen: " + at.start + " " + strings.Join(codes, "."))
			}
			all := behind("x", len(codes))
			guardDice.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
			var orders []string
			for _, letters := range all[:min(len(all), 256)] {
				orders = append(orders, "lost:"+letters)
			}
			add("gapguard2", at.start, orders, codes...)
		}
	}
	seed, _ := strconv.ParseUint(os.Getenv("GEN_SEED"), 10, 64)
	childDice := rand.New(rand.NewPCG(seed, 8527))
	draw := func(of ...string) string { return of[childDice.IntN(len(of))] }
	for tries, found := 0, 0; found < 3500 && tries < 1000000; tries++ {
		start := draw("member", "loose")
		var codes []string
		var mode strings.Builder
		for range 4 + childDice.IntN(2) {
			step := draw("P", "Pi", "Ps", "Pc", "T", "Ta", "Tc", "Ts", "Tt", "LT", "U", "Uc", "L", "Ls", "UP", "V", "O", "X", "F", "Fr", "Nb", "Nl", "Nc", "Nt", "I", "Id", "Is", "C", "E", "R", "Lb", "Qb", "Qe")
			if childDice.IntN(3) == 0 {
				step = draw("T", "P", "V", "F", "Nb", "Ts", "Ps")
			}
			codes = append(codes, step)
			mode.WriteByte("dDDlLxqr"[childDice.IntN(8)])
		}
		before := len(cases)
		add("staysrandom", start, []string{"order", "late", "newest", "restart", "between", "listings", "mode:" + mode.String()}, codes...)
		if len(cases) > before {
			found++
		}
	}
	dice := rand.New(rand.NewPCG(seed, 8526))
	edits := []string{"Ll", "Li", "Ln", "Lc", "Lb", "Qb", "Qe"}
	pick := func(of []string) string { return of[dice.IntN(len(of))] }
	for tries, found := 0, 0; found < 40000 && tries < 4000000; tries++ {
		start := pick([]string{"free", "own", "own", "linked", "linked", "bound"})
		var codes []string
		var mode strings.Builder
		for range 3 + dice.IntN(4) {
			step := pick(steps)
			if dice.IntN(4) == 0 {
				step = pick(edits)
			} else if dice.IntN(3) == 0 {
				step = pick([]string{"T", "P", "T", "V", "O", "Ta"})
			}
			codes = append(codes, step)
			mode.WriteByte("dDDlLxqr"[dice.IntN(8)])
		}
		before := len(cases)
		add("random", start, []string{"mode:" + mode.String()}, codes...)
		found += len(cases) - before
	}
	for _, row := range []string{"held", "planning", "testing", "reviewing", "verifying", "retro", "merging", "accepting"} {
		for _, x := range few {
			for _, y := range []string{"T", "P", "Tc", "Ts", "V"} {
				for _, start := range []string{"free/" + row, "own/" + row} {
					edit := "Ll"
					add("starts", start, common, x, edit, y)
				}
				add("starts", "linked/"+row, common, x, "Ln", y)
			}
		}
	}
	return cases
}

func TestAPersonsTodoOnANewIssueStartsAfterARestart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, start, codes, order string }{
		{"kind 1: linked to a parked parent, all of it first read at a restart", "unseen/queued", "Nb.Ll.LT", "restart"},
		{"kind 1: under a parent whose close was lost", "unseenlinked/queued", "Nc.LT", "mode:xr"},
		{"kind 2: under a parent whose park was lost", "unseenlinked/queued", "Nb.LT", "mode:xr"},
		{"control: a new issue with no parent at a restart", "unseen/queued", "LT", "restart"},
		{"control: kind 1 with the todo delivered", "unseen/queued", "Nb.Ll.LT", "mode:xD"},
		{"control: the closed parent with the todo delivered", "unseenlinked/queued", "Nc.LT", "mode:xD"},
		{"control: kind 2 with the todo delivered", "unseenlinked/queued", "Nb.LT", "mode:xD"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := genBegins(c.start)
			steps, ok := genRuns(start, strings.Split(c.codes, "."))
			if !ok {
				t.Fatal("the history cannot happen")
			}
			g := newGenRig(t, start)
			g.read(c.order, steps)
			if got := genFinish(g); got.Ends != "runs" && got.Ends != "memberruns" || got.Gate != "starts" {
				t.Errorf("the person's todo never starts: %+v", got)
			}
		})
	}
}

func genRestarts(order string) bool {
	kind, letters, _ := strings.Cut(order, ":")
	return kind == "restart" || (kind == "mode" || kind == "fail") && strings.ContainsAny(strings.SplitN(letters, ":", 2)[0], "rR")
}

func genBoundRoot(c genCase) bool {
	return strings.HasPrefix(c.start, "bound") || strings.HasPrefix(c.start, "foreignbound") || slices.Contains(c.codes, "Lb") || slices.Contains(c.codes, "Qb")
}

func genClosedThenMoved(codes []string) bool {
	closed := slices.IndexFunc(codes, func(code string) bool { return slices.Contains([]string{"V", "O", "X"}, code) })
	return closed >= 0 && slices.ContainsFunc(codes[closed+1:], func(code string) bool {
		return slices.Contains([]string{"I", "Is", "Id", "Nb", "Nl", "Nc", "Nh", "Nx"}, code)
	})
}

func TestGeneratedRootHistories(t *testing.T) {
	t.Parallel()
	part, _ := strconv.Atoi(os.Getenv("GEN_PART"))
	parts, _ := strconv.Atoi(os.Getenv("GEN_PARTS"))
	set, only := os.Getenv("GEN_SET"), os.Getenv("GEN_ONLY")
	n, taken := 0, 0
	for _, c := range genCases() {
		if set != "" && !slices.Contains(strings.Split(set, ","), c.set) {
			continue
		}
		name := c.start + " " + strings.Join(c.codes, ".") + " " + c.order
		if only != "" && !slices.ContainsFunc(strings.Split(only, "|"), func(part string) bool { return strings.Contains(name, part) }) {
			continue
		}
		if os.Getenv("GEN_RESTARTS") == "1" && c.set != "queuedchild" && !genRestarts(c.order) && !genClosedThenMoved(c.codes) && !genBoundRoot(c) {
			continue
		}
		if touch := os.Getenv("GEN_TOUCH"); touch != "" && (touch == "yes") != genListsMoves(c) {
			continue
		}
		if n++; parts > 1 && n%parts != part {
			continue
		}
		taken++
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := genBegins(c.start)
			steps, ok := genRuns(start, c.codes)
			if !ok {
				t.Fatal("the history cannot happen")
			}
			g := newGenRig(t, start)
			g.tells = c.set == "trace"
			g.tell("at the start")
			g.read(c.order, steps)
			first := g.end()
			got := genFinish(g)
			held := g.heldAtEnd()
			again := genFinish(g)
			if later := g.heldAtEnd(); later != "" {
				t.Errorf("GENHELD|%s|%s|%s|%s|holds a slot though %s|before the last pass %s", c.set, c.start, strings.Join(c.codes, "."), c.order, later, held)
			}
			got.While = g.while
			if c.set == "gateopen" {
				said := strings.ReplaceAll(first.Gate, " ", "_")
				got.While = first.Ends + "-before-" + said[:min(len(said), 60)]
			}
			if g.served.ended {
				got.While += "waited-for-the-release"
			}
			got.Pod = g.podEnd(got.Retro)
			g.rows("the history is over")
			t.Logf("GEN|%s|%s|%s|%s|%+v", c.set, c.start, strings.Join(c.codes, "."), c.order, got)
			if c.set == "stuckcheck" {
				stuck := strings.Join(append(slices.Clone(g.failing), g.broken...), "; ")
				root := readIssue(g.t, g.pool, xpRoot)
				g.run(`delete from slots where issue = $1`, genParent)
				g.board.put(genBeside, "backlog", "", true)
				g.board.setStatus(genBeside, "todo")
				began := time.Now()
				beside := g.board.store(genBeside, "issue.updated", gcPerson, map[string]any{"key": genBeside, "title": genBeside, "rank": "B", "resolved_repo": gcRepo,
					"labels": []string{dispatch.LegionLabel}, "status": "todo", "changed": []string{"status"}, "parent": nil, "ancestors": []string{}})
				g.deliver(beside)
				g.list(false)
				g.admit()
				var starts int
				var slotted bool
				if err := g.pool.QueryRow(g.t.Context(), `select (select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'),
					exists(select 1 from slots where issue = $1)`, genBeside).Scan(&starts, &slotted); err != nil {
					g.t.Fatal(err)
				}
				said := "not recorded"
				if other := readIssue(g.t, g.pool, genBeside); other != nil {
					said = fmt.Sprintf("%s gen%d read%d slot %t starts %d", other.Phase, other.Generation, other.LastDispatchSeq, slotted, starts)
				}
				t.Logf("GENBESIDE|%s|%s|%s|%s|%s/%s gen%d read%d of %d stopped by %q parked %t|%s|beside: %s after %s|%s", c.set, c.start, strings.Join(c.codes, "."), c.order,
					again.Ends, root.Phase, root.Generation, root.LastDispatchSeq, g.board.revision(xpRoot), root.StoppedBy, record.VerificationParked(*root), again.Gate, said, time.Since(began).Round(time.Millisecond), stuck)
			}
			if name, tail, ok := strings.Cut(c.set, "-"); ok && strings.HasPrefix(name, "kidway") {
				steps, ok := genRuns(start, append(slices.Clone(c.codes), strings.Split(tail, ".")...))
				if !ok {
					t.Fatal("the way out cannot happen")
				}
				for i, step := range steps[len(c.codes):] {
					letter := byte('D')
					if name == "kidwayx" || name == "kidwayr" || (name == "kidwayt" || name == "kidwayu") && i == len(steps)-len(c.codes)-1 {
						letter = 'x'
					}
					g.owed = append(g.owed, g.play(letter, step)...)
					g.rows("one more step is over")
				}
				if name == "kidwayr" || name == "kidwayu" {
					g.restart()
				}
				genFinish(g)
				g.rows("all is over")
				say := func(set string, was genEnd, now genEnd) {
					t.Logf("GENWAY|%s|%s|%s|%s|%s by %q read%d|%s by %q read%d gen%d %s|slot %t starts %d parent %s starts %d|%s", set, c.start, strings.Join(c.codes, "."), c.order,
						was.Ends, was.StoppedBy, was.Cursor, now.Ends, now.StoppedBy, now.Cursor, now.Generation, now.Gate, now.Slotted, now.Starts, now.Above, now.AboveStarts, now.Failing)
				}
				after := genFinish(g)
				say(c.set, again, after)
				g.run(`update issues set phase = 'implementing' where key = $1 and phase = 'admitted'`, genParent)
				g.approveParent()
				g.run(`delete from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, genParent)
				genFinish(g)
				say(c.set+"+parent", again, genFinish(g))
			}
			if c.set == "retroends" || c.set == "retrolists" || c.set == "retroendkid" {
				more, ok := genRuns(start, append(slices.Clone(c.codes), "P", "T"))
				if !ok {
					t.Fatal("the second todo cannot happen")
				}
				g.board.mu.Lock()
				for i := range g.board.tasks {
					g.board.tasks[i].Cancelled = true
				}
				g.board.mu.Unlock()
				if c.set == "retrolists" {
					g.owed = nil
				}
				ended := genFinish(g)
				ended = genFinish(g)
				second := ended
				if ended.Gate != "starts" && ended.Gate != "first run" {
					g.owed = append(g.owed, g.play('D', more[len(more)-2])...)
					g.owed = append(g.owed, g.play('D', more[len(more)-1])...)
					second = genFinish(g)
				}
				t.Logf("GENRETRO|%s|%s|%s|%s|%s/%s gen%d read%d %s|%s/%s gen%d read%d %s %s|%s/%s gen%d read%d %s %s", c.set, c.start, strings.Join(c.codes, "."), c.order,
					again.Ends, again.Phase, again.Generation, again.Cursor, again.Gate,
					ended.Ends, ended.Phase, ended.Generation, ended.Cursor, ended.Gate, ended.Failing,
					second.Ends, second.Phase, second.Generation, second.Cursor, second.Gate, second.Failing)
			}
			if again.Ends != got.Ends || again.Generation != got.Generation || again.Starts != got.Starts {
				t.Logf("GENMOVES|%s|%s|%s|%s|%+v|first %+v", c.set, c.start, strings.Join(c.codes, "."), c.order, again, first)
			}
			g.list(false)
			g.list(false)
			before := g.served.snapshotReads()
			g.list(false)
			if g.unread {
				t.Logf("GENTOUCH|%s|%s|%s|%s", c.set, c.start, strings.Join(c.codes, "."), c.order)
			}
			if reads, left := g.served.snapshotReads()-before, g.untaken(); reads > 0 || left > 0 || c.set == "rootnotice" || c.set == "listedtodo" || c.set == "listedfree" || c.set == "gap" || c.set == "gaplink" || c.set == "gapagain" || c.set == "gapverify" || c.set == "gaptodo" || c.set == "gapstop" || c.set == "gapback" || c.set == "gapasked" || c.set == "gapclosed" || c.set == "gapguard" || c.set == "gapguard2" || c.set == "boundplain" || c.set == "retrokept" || c.set == "refused" {
				at, labelled, stop, listed := int64(-1), false, int64(0), g.board.revision(xpRoot)
				if recorded := readIssue(g.t, g.pool, xpRoot); recorded != nil {
					at, labelled, stop = recorded.LastDispatchSeq, recorded.HandedOver, recorded.StopSeq
				}
				t.Logf("GENREREAD|%s|%s|%s|%s|%d|%d|read %d of %d|board label %t|record label %t|stop at %d%s", c.set, c.start, strings.Join(c.codes, "."), c.order, reads, left, at, listed, g.state.labeled, labelled, stop, genShowsLifecycle(g))
			}
		})
	}
	t.Logf("GENCOUNT|%s|part %d of %d|%d of %d cases", set, part, parts, taken, n)
}

func genQueue[F any](build func(*workflowRuntime, dispatch.TaskIssueClient, F) (*taskIssueQueue, error), w *workflowRuntime, client dispatch.TaskIssueClient) (*taskIssueQueue, error) {
	var apply F
	kind := reflect.TypeOf(apply)
	reflect.ValueOf(&apply).Elem().Set(reflect.MakeFunc(kind, func([]reflect.Value) []reflect.Value { return []reflect.Value{reflect.Zero(kind.Out(0))} }))
	return build(w, client, apply)
}

type genTrace struct{ t *testing.T }

func (w genTrace) Write(line []byte) (int, error) {
	w.t.Log("TRACE " + string(line))
	return len(line), nil
}

func genHeldBy(*genRig, int64) string { return "" }

type genLifecyclePayload struct {
	Status            string          `json:"status"`
	Parent            string          `json:"parent"`
	Labels            []string        `json:"labels"`
	Changed           []string        `json:"changed"`
	WriterRole        string          `json:"status_role"`
	Rights            bool            `json:"status_rights"`
	LegionLabelChange string          `json:"legion_label_change"`
	TodoAfterStop     json.RawMessage `json:"todo_after_stop"`
	Close             struct {
		Disposition string `json:"disposition"`
		RequestID   string `json:"request_id"`
	} `json:"close"`
	ClosedAt string `json:"closed_at"`
	Notice   struct {
		By    string
		BySeq int64
		Cause string
	} `json:"-"`
}

// genLifecycle fills the lifecycle of a workflow read as Dispatch's server does: the fold below is the server's own, over the board's events.
func genLifecycle(ctx context.Context, b *xpBoard, key string, snapshot dispatch.WorkflowSnapshot, err error) (dispatch.WorkflowSnapshot, error) {
	if err != nil {
		return snapshot, err
	}
	page, err := b.EventsPage(ctx, key, 0)
	if err != nil {
		return snapshot, err
	}
	var state report.TaskLifecycle
	var edits []genLogged
	var parentChange, labelChange, ownStop int64
	for _, raw := range page.Events {
		var at struct {
			ID      int64                     `json:"id"`
			Seq     int64                     `json:"seq"`
			Type    string                    `json:"type"`
			Actor   report.TaskLifecycleActor `json:"actor"`
			Payload json.RawMessage           `json:"payload"`
		}
		if err := json.Unmarshal(raw, &at); err != nil {
			return snapshot, err
		}
		if at.Seq > snapshot.Revision {
			continue
		}
		event := &report.TaskLifecycleEvent{ID: at.ID, Seq: at.Seq, Actor: at.Actor}
		var payload genLifecyclePayload
		switch at.Type {
		case "issue.stopped":
			var notice struct {
				By    string `json:"by"`
				BySeq int64  `json:"by_seq"`
				Cause string `json:"cause"`
			}
			if err := json.Unmarshal(at.Payload, &notice); err != nil {
				return snapshot, err
			}
			payload.Notice.By, payload.Notice.BySeq, payload.Notice.Cause = notice.By, notice.BySeq, notice.Cause
		case "issue.updated", "issue.closed":
			if err := json.Unmarshal(at.Payload, &payload); err != nil {
				return snapshot, err
			}
			event.Status, event.Parent, event.WriterRole = payload.Status, payload.Parent, payload.WriterRole
			event.Labeled = slices.ContainsFunc(payload.Labels, func(label string) bool { return strings.EqualFold(label, "legion") })
		case "result.recorded", "result.retracted":
			edit := genLogged{ref: report.TaskLifecycleEventRef{ID: at.ID, Seq: at.Seq}, kind: at.Type}
			if err := json.Unmarshal(at.Payload, &edit.result); err != nil {
				return snapshot, err
			}
			edits = append(edits, edit)
			continue
		default:
			continue
		}
		edits = append(edits, genLogged{ref: report.TaskLifecycleEventRef{ID: at.ID, Seq: at.Seq}, kind: at.Type, actor: at.Actor, payload: payload, labeled: event.Labeled})
		state = genFoldLifecycle(state, key, at.Type, event, payload, at.Type == "issue.closed" && payload.Close.Disposition == "cancelled")
		if at.Type == "issue.updated" && slices.Contains(payload.Changed, "parent") {
			parentChange = at.Seq
		}
		if payload.LegionLabelChange != "" {
			labelChange = at.Seq
		}
		if event.By == key && (event.Cause == "backlog" || event.Cause == "label_removed") {
			ownStop = at.Seq
		}
	}
	state.Readmission = genReadmission(key, edits, max(ownStop, state.CloseSeq), snapshot.Parent != nil, parentChange)
	state.Readmission.ParentChangeSeq = parentChange
	state.Readmission.RootStartFenceSeq = max(state.Readmission.RootStartFenceSeq, parentChange, labelChange)
	snapshot.Lifecycle = &state
	return snapshot, nil
}

func genFoldLifecycle(state report.TaskLifecycle, issue, kind string, event *report.TaskLifecycleEvent, payload genLifecyclePayload, stops bool) report.TaskLifecycle {
	moved := slices.Contains(payload.Changed, "status")
	person := event.Actor.Kind == "user" && event.Actor.ID != ""
	controller := event.WriterRole == "controller"
	switch {
	case kind == "issue.stopped":
		event.By, event.BySeq, event.Cause = payload.Notice.By, payload.Notice.BySeq, payload.Notice.Cause
	case kind == "issue.closed":
		state.CloseSeq = event.Seq
		state.UnattributedTodo = nil
		if stops {
			event.Cause = "cancelled"
		}
	case payload.LegionLabelChange == "removed":
		event.Cause = "label_removed"
	case event.Status == "backlog" && payload.Rights && !moved:
		event.Cause, event.ExplicitStop = "backlog", true
	case stops || moved && slices.Contains([]string{"backlog", "icebox", "triage"}, event.Status):
		event.Cause = "backlog"
	}
	if event.Cause != "" {
		if kind != "issue.stopped" {
			event.By, event.BySeq = issue, event.Seq
		}
		state.Last = event
		state.UnattributedTodo = nil
		if event.WriterRole == "managing_parent" && !event.ExplicitStop && event.Cause == "backlog" {
			return state
		}
		if state.Holding == nil {
			state.Holding = event
		}
		if state.Holding.By == event.By || kind == "issue.stopped" {
			state.HoldSeq = event.Seq
		}
		if state.Holding != event && genOwnsLifecycleStop(state.Holding, issue) &&
			(kind == "issue.stopped" || event.Actor != state.Holding.Actor || controller) {
			if kind != "issue.stopped" && (person || controller) {
				state.Holding = event
			} else {
				held := *state.Holding
				held.Actor, held.WriterRole = report.TaskLifecycleActor{}, ""
				state.Holding = &held
			}
		}
		return state
	}
	if kind == "issue.updated" && (slices.Contains(payload.Changed, "parent") || payload.LegionLabelChange != "") {
		state.UnattributedTodo = nil
	}
	if kind != "issue.updated" || event.Status != "todo" || state.Holding == nil {
		return state
	}
	if moved {
		state.UnattributedTodo = nil
	}
	proof, _ := strconv.ParseInt(string(payload.TodoAfterStop), 10, 64)
	child := payload.Parent != ""
	if !child && moved && !controller && event.Actor.Kind == "session" {
		if event.Actor.ID == genDaemon.ID {
			state.UnattributedTodo = &report.TaskLifecycleEventRef{ID: event.ID, Seq: event.Seq}
			return state
		}
	}
	if person && proof > 0 && proof == state.HoldSeq {
		event.StopProof = proof
	} else if !moved || !person && !(child && (controller || genOwnsLifecycleStop(state.Holding, issue) && event.Actor == state.Holding.Actor)) {
		return state
	}
	event.By, event.BySeq, event.ClearsSeq = state.Holding.By, state.Holding.BySeq, state.HoldSeq
	state.Holding, state.Resumed, state.HoldSeq = nil, event, 0
	state.UnattributedTodo = nil
	return state
}

func genOwnsLifecycleStop(event *report.TaskLifecycleEvent, issue string) bool {
	return event.By == issue && event.Actor.Kind == "session" && event.Actor.ID != "" && event.WriterRole != "controller"
}

func genShowsLifecycle(g *genRig) string {
	snapshot, err := g.served.WorkflowSnapshot(g.t.Context(), xpRoot)
	if err != nil || snapshot.Lifecycle == nil {
		return "|lifecycle missing"
	}
	fact := snapshot.Lifecycle.Readmission
	return fmt.Sprintf("|lifecycle last %t holding %t resumed %t readmission close %t clear %t todo %t", snapshot.Lifecycle.Last != nil, snapshot.Lifecycle.Holding != nil, snapshot.Lifecycle.Resumed != nil,
		fact != nil && fact.Close != nil, fact != nil && fact.CloseClear != nil, fact != nil && fact.Todo != nil)
}

type genLogged struct {
	ref     report.TaskLifecycleEventRef
	kind    string
	actor   report.TaskLifecycleActor
	payload genLifecyclePayload
	labeled bool
	result  struct {
		Issue      string `json:"issue"`
		CheckIssue string `json:"check_issue"`
		ResultID   string `json:"result_id"`
		Check      string `json:"check_block_id"`
		Verdict    string `json:"verdict"`
		Commit     string `json:"commit_sha"`
	}
}

func (e genLogged) moved() bool {
	return e.kind == "issue.updated" && slices.Contains(e.payload.Changed, "status")
}

func (e genLogged) parked() bool {
	return slices.Contains([]string{"backlog", "icebox", "triage"}, e.payload.Status)
}

// genReadmission answers what the query task_readmission.sql of Dispatch answers over the board's events.
func genReadmission(issue string, edits []genLogged, after int64, bound bool, parentChange int64) *report.TaskReadmission {
	person := func(e genLogged) bool { return e.actor.Kind == "user" && e.actor.ID != "" }
	daemon := func(e genLogged) bool { return e.actor.Kind == "session" && e.actor.ID == genDaemon.ID }
	controller := func(e genLogged) bool { return e.payload.WriterRole == "controller" }
	root := func(e genLogged) bool { return e.payload.Parent == "" || !bound && e.ref.Seq > parentChange }
	fact := &report.TaskReadmission{}
	var closed, clear, todo *genLogged
	for i, e := range edits {
		if e.kind == "issue.closed" || e.moved() && !(daemon(e) && e.payload.Status == "in_progress") {
			fact.RootStartFenceSeq = e.ref.Seq
		}
		if e.moved() && !(e.parked() || e.payload.Status == "todo" && (person(e) || controller(e) || daemon(e))) {
			fact.InvalidRootMoveSeq = e.ref.Seq
		}
		if e.kind == "issue.closed" && e.payload.Status == "done" && e.payload.Close.Disposition == "verified" && e.payload.ClosedAt != "" &&
			len(e.payload.Close.RequestID) == 36 && (root(e) || daemon(e) || person(e)) {
			if closed != nil && root(*closed) {
				fact.PreviousRootCloseSeq = closed.ref.Seq
			}
			closed = &edits[i]
		}
	}
	if closed == nil {
		return fact
	}
	wasRoot := root(*closed)
	fact.Close, fact.CloseWasRoot = &closed.ref, wasRoot
	for i, e := range edits {
		if e.ref.Seq > closed.ref.Seq && e.moved() {
			if slices.Contains(e.payload.Changed, "closed_at") && (person(e) || controller(e)) && (e.payload.Status == "todo" || wasRoot && e.parked()) {
				clear = &edits[i]
				fact.CloseClear = &clear.ref
			}
			break
		}
	}
	for i, e := range edits {
		if clear != nil && e.ref.Seq >= clear.ref.Seq && e.ref.Seq > after && e.moved() && e.payload.Status == "todo" && e.payload.Parent == closed.payload.Parent &&
			(person(e) || controller(e) && !daemon(e) && (!wasRoot || e.ref.Seq == clear.ref.Seq)) && (!wasRoot || e.labeled) {
			todo = &edits[i]
			fact.Todo = &todo.ref
		}
	}
	if todo == nil {
		return fact
	}
	var retracted []genLogged
	for _, e := range edits {
		if e.ref.Seq > closed.ref.Seq && e.kind == "result.retracted" && (wasRoot || e.result.CheckIssue == issue && e.result.Issue == issue) {
			retracted = append(retracted, e)
			fact.Retractions = append(fact.Retractions, e.ref)
		}
		if e.kind == "issue.stopped" && !wasRoot && e.ref.Seq > todo.ref.Seq {
			fact.ReachedStops = append(fact.ReachedStops, e.ref)
		}
	}
	for _, e := range edits {
		if e.ref.Seq <= closed.ref.Seq || e.ref.Seq >= clear.ref.Seq || e.kind != "result.recorded" || e.result.Verdict != "fail" ||
			!wasRoot && (e.result.CheckIssue != issue || e.result.Issue != issue) {
			continue
		}
		withdrawn := slices.ContainsFunc(retracted, func(r genLogged) bool {
			return r.ref.Seq > e.ref.Seq && r.result.ResultID == e.result.ResultID && r.result.Check == e.result.Check && (r.result.Commit == "" || r.result.Commit == e.result.Commit)
		})
		if withdrawn {
			fact.WithdrawnFailures = append(fact.WithdrawnFailures, e.ref)
		} else {
			fact.Failures = append(fact.Failures, e.ref)
		}
	}
	return fact
}
